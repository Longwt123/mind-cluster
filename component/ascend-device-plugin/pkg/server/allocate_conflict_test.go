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
	var predicateUpdates []string
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, annotation map[string]string) error {
			predicateUpdates = append(predicateUpdates, annotation[common.PodPredicateTime])
			return nil
		})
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
	if ps.podConsumed(pod.UID) {
		t.Fatal("failed allocation must unmark the consumed pod")
	}
	maxUint := strconv.FormatUint(math.MaxUint64, common.BaseDec)
	if len(predicateUpdates) != 2 || predicateUpdates[0] != maxUint || predicateUpdates[1] != "5" {
		t.Fatalf("failed allocation must restore predicate time, got %v", predicateUpdates)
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
	if len(predicateUpdates) != 2 || predicateUpdates[0] != maxUint || predicateUpdates[1] != "5" {
		t.Fatalf("failed binding must restore predicate time: %v", predicateUpdates)
	}
	if ps.podConsumed(pod.UID) {
		t.Fatal("failed binding must release the rejected pod")
	}
	if len(ps.reservations) != 0 {
		t.Fatalf("conflicting allocation must not write a reservation: %v", ps.reservations)
	}

	occupied = false
	resp, err := ps.Allocate(context.Background(), request)
	if err != nil {
		t.Fatalf("retry with the same pod failed: %v", err)
	}
	if got := resp.ContainerResponses[0].Envs[api.AscendVisibleDevicesEnv]; got != "1" {
		t.Fatalf("retry mounted wrong device: %s", got)
	}
	if got := ps.klt2RealDevMap[api.Ascend910+"-0"]; got != api.Ascend910+"-1" {
		t.Fatalf("retry recorded wrong mapping: %s", got)
	}
	if len(predicateUpdates) != 3 || predicateUpdates[2] != maxUint {
		t.Fatalf("unexpected predicate updates: %v", predicateUpdates)
	}
	if !ps.podConsumed(pod.UID) {
		t.Fatal("successful allocation must mark the pod consumed")
	}
}

func TestAllocateWaitsForMountedCandidateRelease(t *testing.T) {
	prepareSelection(t)
	guardWaitRetries = 3
	guardWaitInterval = 0
	deviceHolders = func(ids []int) (map[int][]string, bool) {
		holders := make(map[int][]string, len(ids))
		for _, id := range ids {
			holders[id] = []string{"ctr-old"}
		}
		return holders, true
	}
	scans := 0
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		scans++
		if scans < 3 {
			return map[int][]string{0: {"ctr-old"}}, true
		}
		return nil, true
	}
	pod := selectPod("teardown-race", api.Ascend910+"-0", "5")
	livePods := []v1.Pod{pod}
	var predicateUpdates []string
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return livePods, nil })
	t.Cleanup(patchLive.Reset)
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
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
	t.Cleanup(patchUpdate.Reset)
	setStrictPodResources(t, map[string]PodDevice{}, nil)
	mockGetNPUsFunc := mockGetNPUs()
	t.Cleanup(mockGetNPUsFunc.Reset)
	mockSlowNodeFunc := mockSetSlowNodeNoticeEnv()
	t.Cleanup(mockSlowNodeFunc.Reset)

	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(&kubeclient.ClientK8s{})
	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, manager)
	request := &v1beta1.AllocateRequest{ContainerRequests: []*v1beta1.ContainerAllocateRequest{{
		DevicesIDs: []string{api.Ascend910 + "-0"},
	}}}
	resp, err := ps.Allocate(context.Background(), request)
	if err != nil {
		t.Fatalf("teardown race should succeed after holder release: %v", err)
	}
	if scans != 3 {
		t.Fatalf("expected guard to wait for holder release, scans=%d", scans)
	}
	if got := resp.ContainerResponses[0].Envs[api.AscendVisibleDevicesEnv]; got != "0" {
		t.Fatalf("mounted wrong device: %s", got)
	}
	maxUint := strconv.FormatUint(math.MaxUint64, common.BaseDec)
	if len(predicateUpdates) != 1 || predicateUpdates[0] != maxUint {
		t.Fatalf("successful wait must keep predicate bound: %v", predicateUpdates)
	}
	if !ps.podConsumed(pod.UID) {
		t.Fatal("successful allocation must mark the pod consumed")
	}
}

func TestAllocateTimesOutOnOccupiedDeviceAndRollsBack(t *testing.T) {
	prepareSelection(t)
	guardWaitRetries = 2
	guardWaitInterval = 0
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	scans := 0
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		scans++
		return map[int][]string{1: {"moby-a"}}, true
	}
	pod := selectPod("still-occupied", api.Ascend910+"-1", "5")
	livePods := []v1.Pod{pod}
	var predicateUpdates []string
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return livePods, nil })
	t.Cleanup(patchLive.Reset)
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, annotation map[string]string) error {
			predicateUpdates = append(predicateUpdates, annotation[common.PodPredicateTime])
			return nil
		})
	t.Cleanup(patchUpdate.Reset)
	setStrictPodResources(t, map[string]PodDevice{}, nil)
	mockGetNPUsFunc := mockGetNPUs()
	t.Cleanup(mockGetNPUsFunc.Reset)
	mockSlowNodeFunc := mockSetSlowNodeNoticeEnv()
	t.Cleanup(mockSlowNodeFunc.Reset)

	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(&kubeclient.ClientK8s{})
	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, manager)
	request := &v1beta1.AllocateRequest{ContainerRequests: []*v1beta1.ContainerAllocateRequest{{
		DevicesIDs: []string{api.Ascend910 + "-0"},
	}}}
	_, err := ps.Allocate(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "already mounted") {
		t.Fatalf("expected occupied error after wait timeout, got %v", err)
	}
	if scans != 2 {
		t.Fatalf("expected bounded waits, scans=%d", scans)
	}
	if len(ps.reservations) != 0 || len(ps.klt2RealDevMap) != 0 {
		t.Fatalf("failed allocation left state behind: reservations=%v map=%v", ps.reservations, ps.klt2RealDevMap)
	}
	maxUint := strconv.FormatUint(math.MaxUint64, common.BaseDec)
	if len(predicateUpdates) != 2 || predicateUpdates[0] != maxUint || predicateUpdates[1] != "5" {
		t.Fatalf("failed allocation must restore predicate time: %v", predicateUpdates)
	}
	if ps.podConsumed(pod.UID) {
		t.Fatal("failed allocation must unmark consumed pod")
	}
}
