package server

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/device"
	"Ascend-device-plugin/pkg/kubeclient"
	"ascend-common/api"
)

func TestAllocateRejectsOccupiedDevice(t *testing.T) {
	originalOption := common.ParamOption
	originalHolders := deviceHolders
	t.Cleanup(func() {
		common.ParamOption = originalOption
		deviceHolders = originalHolders
	})
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.PresetVDevice = true
	deviceHolders = func([]int) (map[int][]string, bool) {
		return map[int][]string{1: {"moby-a"}}, true
	}

	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, device.NewHwAscend910Manager())
	mockGetNPUsFunc := mockGetNPUs()
	defer mockGetNPUsFunc.Reset()
	mockActivePodList := mockGetActivePodListCache(mockPods)
	defer mockActivePodList.Reset()
	mockUpdatePod := mockTryUpdatePodAnnotation(nil)
	defer mockUpdatePod.Reset()
	mockFilter := mockFilterPods(mockPods)
	defer mockFilter.Reset()
	mockSlowNodeFunc := mockSetSlowNodeNoticeEnv()
	defer mockSlowNodeFunc.Reset()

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
}

func TestAllocateRetryAfterConflict(t *testing.T) {
	originalOption := common.ParamOption
	originalHolders := deviceHolders
	t.Cleanup(func() {
		common.ParamOption = originalOption
		deviceHolders = originalHolders
	})
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.PresetVDevice = true
	common.ParamOption.UseAscendDocker = false
	common.ParamOption.RealCardType = api.Ascend910A
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""

	pod := v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "conflict-retry", Namespace: "test", UID: types.UID("pod-a"),
			Annotations: map[string]string{
				common.PodPredicateTime: "5",
				api.HuaweiAscend910:     api.Ascend910 + "-1",
			},
		},
		Spec: v1.PodSpec{Containers: []v1.Container{{Resources: v1.ResourceRequirements{
			Limits: v1.ResourceList{v1.ResourceName(api.HuaweiAscend910): resource.MustParse("1")},
		}}}},
	}
	currentPod := *pod.DeepCopy()
	var predicateUpdates []string
	updatePatch := gomonkey.ApplyMethod(new(kubeclient.ClientK8s), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, pod *v1.Pod, annotation map[string]string) error {
			value := annotation[common.PodPredicateTime]
			predicateUpdates = append(predicateUpdates, value)
			currentPod.Annotations[common.PodPredicateTime] = value
			return nil
		})
	defer updatePatch.Reset()
	podListPatch := gomonkey.ApplyMethod(new(kubeclient.ClientK8s), "GetActivePodListCache",
		func(_ *kubeclient.ClientK8s) []v1.Pod { return []v1.Pod{currentPod} })
	defer podListPatch.Reset()
	mockGetNPUsFunc := mockGetNPUs()
	defer mockGetNPUsFunc.Reset()
	mockSlowNodeFunc := mockSetSlowNodeNoticeEnv()
	defer mockSlowNodeFunc.Reset()

	occupied := true
	deviceHolders = func([]int) (map[int][]string, bool) {
		if occupied {
			holders := make(map[int][]string, len(devices))
			for id := range devices {
				holders[id] = []string{"moby-a"}
			}
			return holders, true
		}
		return nil, true
	}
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
	if currentPod.Annotations[common.PodPredicateTime] != "5" {
		t.Fatalf("predicate time was not restored: %v, updates=%v", currentPod.Annotations, predicateUpdates)
	}

	occupied = false
	resp, err := ps.Allocate(context.Background(), request)
	if err != nil {
		t.Fatalf("retry after conflict failed: %v", err)
	}
	if got := resp.ContainerResponses[0].Envs[api.AscendVisibleDevicesEnv]; got != "1" {
		t.Fatalf("retry mounted wrong device: %s", got)
	}
	if got := ps.klt2RealDevMap[api.Ascend910+"-0"]; got != api.Ascend910+"-1" {
		t.Fatalf("retry recorded wrong mapping: %s", got)
	}
	maxUint := strconv.FormatUint(math.MaxUint64, common.BaseDec)
	if len(predicateUpdates) != 3 || predicateUpdates[0] != maxUint || predicateUpdates[1] != "5" ||
		predicateUpdates[2] != maxUint {
		t.Fatalf("unexpected predicate updates: %v", predicateUpdates)
	}
}
