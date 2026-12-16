package server

import (
	"context"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	v1 "k8s.io/api/core/v1"
	"k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/device"
	"Ascend-device-plugin/pkg/kubeclient"
	"ascend-common/api"
)

func TestAllocateRejectsOccupiedDevice(t *testing.T) {
	prepareSelection(t)
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		return map[int][]string{0: {"moby-a"}}, true
	}
	pod := selectPod("occupied", api.Ascend910+"-0", "5")
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return []v1.Pod{pod}, nil })
	defer patchLive.Reset()
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, _ map[string]string) error { return nil })
	defer patchUpdate.Reset()
	setStrictPodResources(t, map[string]PodDevice{}, nil)
	mockGetNPUsFunc := mockGetNPUs()
	defer mockGetNPUsFunc.Reset()
	mockSlowNodeFunc := mockSetSlowNodeNoticeEnv()
	defer mockSlowNodeFunc.Reset()

	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(&kubeclient.ClientK8s{})
	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, manager)
	requests := &v1beta1.AllocateRequest{ContainerRequests: []*v1beta1.ContainerAllocateRequest{{
		DevicesIDs: []string{api.Ascend910 + "-0"},
	}}}
	resp, err := ps.Allocate(context.Background(), requests)
	if err == nil || !strings.Contains(err.Error(), "already mounted") {
		t.Fatalf("expect occupied device error, got resp=%v err=%v", resp, err)
	}
	if resp != nil {
		t.Fatal("conflicting allocation returned a response")
	}
	if len(ps.klt2RealDevMap) != 0 {
		t.Fatalf("conflicting allocation changed device map: %v", ps.klt2RealDevMap)
	}
	if !ps.podConsumed(pod.UID) {
		t.Fatal("failed binding must keep the consumed marker")
	}
}

func TestAllocateRetryAfterConflict(t *testing.T) {
	prepareSelection(t)
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	occupied := true
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		if occupied {
			return map[int][]string{1: {"moby-a"}}, true
		}
		return nil, true
	}
	pod := selectPod("conflict-retry", api.Ascend910+"-1", "5")
	livePods := []v1.Pod{pod}
	var predicateUpdates []string
	updatePatch := gomonkey.ApplyMethod(new(kubeclient.ClientK8s), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, target *v1.Pod, annotation map[string]string) error {
			value := annotation[common.PodPredicateTime]
			predicateUpdates = append(predicateUpdates, value)
			for i := range livePods {
				if livePods[i].UID == target.UID {
					livePods[i].Annotations[common.PodPredicateTime] = value
				}
			}
			return nil
		})
	defer updatePatch.Reset()
	podListPatch := gomonkey.ApplyMethod(new(kubeclient.ClientK8s), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return livePods, nil })
	defer podListPatch.Reset()
	setStrictPodResources(t, map[string]PodDevice{}, nil)
	mockGetNPUsFunc := mockGetNPUs()
	defer mockGetNPUsFunc.Reset()
	mockSlowNodeFunc := mockSetSlowNodeNoticeEnv()
	defer mockSlowNodeFunc.Reset()

	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(&kubeclient.ClientK8s{})
	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, manager)
	request := &v1beta1.AllocateRequest{ContainerRequests: []*v1beta1.ContainerAllocateRequest{{
		DevicesIDs: []string{api.Ascend910 + "-0"},
	}}}
	if _, err := ps.Allocate(context.Background(), request); err == nil ||
		!strings.Contains(err.Error(), "already mounted") {
		t.Fatalf("expect occupied device error, got %v", err)
	}
	if len(ps.klt2RealDevMap) != 0 {
		t.Fatalf("conflicting allocation changed device map: %v", ps.klt2RealDevMap)
	}
	maxUint := strconv.FormatUint(math.MaxUint64, common.BaseDec)
	if len(predicateUpdates) != 1 || predicateUpdates[0] != maxUint {
		t.Fatalf("failed binding must not roll back predicate time: %v", predicateUpdates)
	}
	if !ps.podConsumed(pod.UID) {
		t.Fatal("failed binding must not release the rejected pod")
	}
	if len(ps.reservations) != 0 {
		t.Fatalf("conflicting allocation must not write a reservation: %v", ps.reservations)
	}

	occupied = false
	newPod := selectPod("conflict-retry-new", api.Ascend910+"-1", "6")
	livePods = []v1.Pod{newPod}
	resp, err := ps.Allocate(context.Background(), request)
	if err != nil {
		t.Fatalf("retry with a new pod failed: %v", err)
	}
	if got := resp.ContainerResponses[0].Envs[api.AscendVisibleDevicesEnv]; got != "1" {
		t.Fatalf("retry mounted wrong device: %s", got)
	}
	if got := ps.klt2RealDevMap[api.Ascend910+"-0"]; got != api.Ascend910+"-1" {
		t.Fatalf("retry recorded wrong mapping: %s", got)
	}
	if len(predicateUpdates) != 2 || predicateUpdates[1] != maxUint {
		t.Fatalf("unexpected predicate updates: %v", predicateUpdates)
	}
}
