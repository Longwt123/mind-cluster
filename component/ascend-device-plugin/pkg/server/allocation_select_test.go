package server

import (
	"context"
	"reflect"
	"testing"
	"time"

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

func selectPod(name, podDevice, predicateTime string) v1.Pod {
	return v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "argo", UID: types.UID("uid-" + name),
			Annotations: map[string]string{
				common.PodPredicateTime: predicateTime,
				api.HuaweiAscend910:     podDevice,
			},
		},
		Spec: v1.PodSpec{Containers: []v1.Container{{Resources: v1.ResourceRequirements{
			Limits: v1.ResourceList{v1.ResourceName(api.HuaweiAscend910): resource.MustParse("1")},
		}}}},
	}
}

func selectServer(t *testing.T, pods []v1.Pod) *PluginServer {
	t.Helper()
	patchCache := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetActivePodListCache",
		func(_ *kubeclient.ClientK8s) []v1.Pod { return pods })
	t.Cleanup(patchCache.Reset)
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return pods, nil })
	t.Cleanup(patchLive.Reset)
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, _ map[string]string) error { return nil })
	t.Cleanup(patchUpdate.Reset)

	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(&kubeclient.ClientK8s{})
	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, manager)
	ps.klt2RealDevMap = make(map[string]string)
	return ps
}

func prepareSelection(t *testing.T) {
	t.Helper()
	option := common.ParamOption
	holders := deviceHolders
	t.Cleanup(func() {
		common.ParamOption = option
		deviceHolders = holders
	})
	common.ParamOption.PresetVDevice = true
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.UseAscendDocker = false
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
}

func TestSelectPodByRequestedDevices(t *testing.T) {
	pod := selectPod("batch-2", api.Ascend910+"-1", "2")
	if !podDevicesMatchRequest(api.Ascend910, []string{api.Ascend910 + "-1"}, &pod) {
		t.Fatal("identical device sets must match")
	}
	if podDevicesMatchRequest(api.Ascend910, []string{api.Ascend910 + "-2"}, &pod) {
		t.Fatal("different device sets must not match")
	}
	reordered := selectPod("batch-3", api.Ascend910+"-1,"+api.Ascend910+"-2", "3")
	if !podDevicesMatchRequest(api.Ascend910, []string{api.Ascend910 + "-2", api.Ascend910 + "-1"}, &reordered) {
		t.Fatal("device order must not matter")
	}
}

func TestDoWithVolcanoSchedulePrefersExactDeviceMatch(t *testing.T) {
	prepareSelection(t)
	// 同一批三个 1 卡 pod 落到同一节点：只能按设备身份选，不能按卡数取"最老"
	pods := []v1.Pod{
		selectPod("batch-0", api.Ascend910+"-0", "100"),
		selectPod("batch-1", api.Ascend910+"-1", "100"),
		selectPod("batch-2", api.Ascend910+"-2", "100"),
	}
	ps := selectServer(t, pods)

	allocated, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-2"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "batch-2" {
		t.Fatalf("expected pod carrying the requested device, got %v", chosen)
	}
	if len(allocated) != 1 || allocated[0] != api.Ascend910+"-2" {
		t.Fatalf("unexpected allocated devices: %v", allocated)
	}
}

func TestDoWithVolcanoScheduleSkipsMountedCandidate(t *testing.T) {
	prepareSelection(t)
	// 请求的设备没有 pod 精确匹配，退化为按卡数匹配时必须跳过设备已被挂载的 pod
	deviceHolders = func(ids []int) (map[int][]string, bool) {
		holders := make(map[int][]string, len(ids))
		for _, id := range ids {
			if id == 0 {
				holders[id] = []string{"ctr-old"}
			}
		}
		return holders, true
	}
	pods := []v1.Pod{
		selectPod("mounted", api.Ascend910+"-0", "100"),
		selectPod("pending", api.Ascend910+"-1", "200"),
	}
	ps := selectServer(t, pods)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "pending" {
		t.Fatalf("mounted candidate must be skipped, got %v", chosen)
	}
}

func TestDoWithVolcanoScheduleFallsBackToBlockedCandidate(t *testing.T) {
	prepareSelection(t)
	deviceHolders = func(ids []int) (map[int][]string, bool) {
		holders := make(map[int][]string, len(ids))
		for _, id := range ids {
			holders[id] = []string{"ctr-old"}
		}
		return holders, true
	}
	ps := selectServer(t, []v1.Pod{selectPod("mounted", api.Ascend910+"-0", "100")})

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "mounted" {
		t.Fatalf("fallback must keep the only candidate so the guard can reject it, got %v", chosen)
	}
}

func TestDoWithVolcanoScheduleSkipsReservedCandidate(t *testing.T) {
	prepareSelection(t)
	pods := []v1.Pod{
		selectPod("reserved", api.Ascend910+"-0", "100"),
		selectPod("free", api.Ascend910+"-1", "200"),
	}
	ps := selectServer(t, pods)
	ps.reservations = map[int]deviceReservation{
		0: {podUID: "uid-other", expiresAt: time.Now().Add(time.Minute)},
	}

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "free" {
		t.Fatalf("reserved candidate must be skipped, got %v", chosen)
	}
}

func TestDoWithVolcanoScheduleSkipsConsumedCandidate(t *testing.T) {
	prepareSelection(t)
	pods := []v1.Pod{
		selectPod("consumed", api.Ascend910+"-0", "100"),
		selectPod("pending", api.Ascend910+"-1", "200"),
	}
	ps := selectServer(t, pods)
	ps.markPodConsumed("uid-consumed")

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "pending" {
		t.Fatalf("consumed candidate must be skipped, got %v", chosen)
	}
}

func TestDoWithVolcanoScheduleMarksPickedPodConsumed(t *testing.T) {
	prepareSelection(t)
	ps := selectServer(t, []v1.Pod{selectPod("batch-0", api.Ascend910+"-0", "100")})

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-0"})
	if err != nil || chosen == nil {
		t.Fatalf("unexpected result: chosen=%v err=%v", chosen, err)
	}
	if !ps.podConsumed(chosen.UID) {
		t.Fatal("picked pod must not be a candidate for the next Allocate call")
	}
	if _, _, again, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-0"}); err == nil && again != nil {
		t.Fatalf("consumed pod was handed out twice: %v", again.Name)
	}
}

func TestAllocateKeepsPodDeviceAnnotation(t *testing.T) {
	prepareSelection(t)
	common.ParamOption.RealCardType = api.Ascend910A
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""

	pod := selectPod("no-rewrite", api.Ascend910+"-1", "5")
	var writtenKeys []string
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, annotation map[string]string) error {
			for key := range annotation {
				writtenKeys = append(writtenKeys, key)
			}
			return nil
		})
	t.Cleanup(patchUpdate.Reset)
	patchCache := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetActivePodListCache",
		func(_ *kubeclient.ClientK8s) []v1.Pod { return []v1.Pod{pod} })
	t.Cleanup(patchCache.Reset)
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return []v1.Pod{pod}, nil })
	t.Cleanup(patchLive.Reset)
	mockNpus := mockGetNPUs()
	t.Cleanup(mockNpus.Reset)
	mockSlow := mockSetSlowNodeNoticeEnv()
	t.Cleanup(mockSlow.Reset)

	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(&kubeclient.ClientK8s{})
	ps := NewPluginServer(api.Ascend910, devices, []string{common.HiAIManagerDevice}, manager)
	ps.klt2RealDevMap = make(map[string]string)
	request := &v1beta1.AllocateRequest{ContainerRequests: []*v1beta1.ContainerAllocateRequest{{
		DevicesIDs: []string{api.Ascend910 + "-1"},
	}}}
	resp, err := ps.Allocate(context.Background(), request)
	if err != nil {
		t.Fatalf("allocate failed: %v", err)
	}
	if len(resp.ContainerResponses) != 1 {
		t.Fatalf("unexpected responses: %v", resp.ContainerResponses)
	}
	for _, key := range writtenKeys {
		if key != common.PodPredicateTime {
			t.Fatalf("allocate rewrote pod device annotation %q: %v", key, writtenKeys)
		}
	}
}
