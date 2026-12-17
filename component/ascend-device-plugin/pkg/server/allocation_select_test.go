package server

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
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
	return selectPodWithDevices(name, podDevice, predicateTime, 1, 1)
}

func selectPodWithDevices(name, podDevice, predicateTime string, deviceCount, containerCount int) v1.Pod {
	containers := make([]v1.Container, 0, containerCount)
	perContainer := deviceCount / containerCount
	if perContainer < 1 {
		perContainer = 1
	}
	for i := 0; i < containerCount; i++ {
		containers = append(containers, v1.Container{Resources: v1.ResourceRequirements{
			Limits: v1.ResourceList{
				v1.ResourceName(api.HuaweiAscend910): resource.MustParse(strconv.Itoa(perContainer)),
			},
		}})
	}
	return v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "argo", UID: types.UID("uid-" + name),
			Annotations: map[string]string{
				common.PodPredicateTime: predicateTime,
				api.HuaweiAscend910:     podDevice,
			},
		},
		Spec: v1.PodSpec{Containers: containers},
	}
}

func setStrictPodResources(t *testing.T, resources map[string]PodDevice, err error) {
	t.Helper()
	original := getStrictPodResources
	getStrictPodResources = func(map[string]struct{}) (map[string]PodDevice, error) {
		return resources, err
	}
	t.Cleanup(func() { getStrictPodResources = original })
}

func selectServer(t *testing.T, pods []v1.Pod) *PluginServer {
	t.Helper()
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return pods, nil })
	t.Cleanup(patchLive.Reset)
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, _ map[string]string) error { return nil })
	t.Cleanup(patchUpdate.Reset)
	setStrictPodResources(t, map[string]PodDevice{}, nil)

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
	fresh := freshDeviceHolders
	retries := volcanoSelectRetries
	interval := volcanoSelectRetryInterval
	guardRetries := guardWaitRetries
	guardInterval := guardWaitInterval
	podUIDs := activePodUIDs
	t.Cleanup(func() {
		common.ParamOption = option
		deviceHolders = holders
		freshDeviceHolders = fresh
		volcanoSelectRetries = retries
		volcanoSelectRetryInterval = interval
		guardWaitRetries = guardRetries
		guardWaitInterval = guardInterval
		activePodUIDs = podUIDs
	})
	common.ParamOption.PresetVDevice = true
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.UseAscendDocker = false
	common.ParamOption.RealCardType = api.Ascend910A
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	freshDeviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	activePodUIDs = func(*PluginServer, bool) ([]types.UID, bool) { return nil, true }
	volcanoSelectRetries = 2
	volcanoSelectRetryInterval = 0
	guardWaitRetries = 1
	guardWaitInterval = 0
}

func TestDoWithVolcanoScheduleBindsOnlyUniqueKubeletPod(t *testing.T) {
	prepareSelection(t)
	pods := []v1.Pod{
		selectPod("batch-0", api.Ascend910+"-0", "18446744073709551615"),
		selectPod("batch-1", api.Ascend910+"-1", "18446744073709551615"),
		selectPod("batch-2", api.Ascend910+"-2", "100"),
	}
	ps := selectServer(t, pods)

	allocated, _, chosen, err := ps.doWithVolcanoSchedule([]string{"Ascend1980-7"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "batch-2" {
		t.Fatalf("expected the only unallocated pod, got %v", chosen)
	}
	if len(allocated) != 1 || allocated[0] != api.Ascend910+"-2" {
		t.Fatalf("unexpected allocated devices: %v", allocated)
	}
}

func TestDoWithVolcanoScheduleSkipsMountedCandidate(t *testing.T) {
	prepareSelection(t)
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

func TestDoWithVolcanoScheduleBindsOnlyMountedCandidateForRetry(t *testing.T) {
	prepareSelection(t)
	deviceHolders = func(ids []int) (map[int][]string, bool) {
		holders := make(map[int][]string, len(ids))
		for _, id := range ids {
			holders[id] = []string{"ctr-old"}
		}
		return holders, true
	}
	ps := selectServer(t, []v1.Pod{selectPod("mounted", api.Ascend910+"-0", "100")})

	allocated, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err != nil {
		t.Fatalf("mounted candidate must stay bindable for Allocate retry: %v", err)
	}
	if chosen == nil || chosen.Name != "mounted" || len(allocated) != 1 || allocated[0] != api.Ascend910+"-0" {
		t.Fatalf("unexpected result: chosen=%v allocated=%v", chosen, allocated)
	}
	if !ps.podConsumed(chosen.UID) {
		t.Fatal("bound mounted candidate must be marked consumed")
	}
}

func TestDoWithVolcanoScheduleRejectsAmbiguousMountedCandidates(t *testing.T) {
	prepareSelection(t)
	deviceHolders = func(ids []int) (map[int][]string, bool) {
		holders := make(map[int][]string, len(ids))
		for _, id := range ids {
			holders[id] = []string{"ctr-old"}
		}
		return holders, true
	}
	pods := []v1.Pod{
		selectPod("mounted-0", api.Ascend910+"-0", "100"),
		selectPod("mounted-1", api.Ascend910+"-1", "100"),
	}
	ps := selectServer(t, pods)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err == nil || chosen != nil || !strings.Contains(err.Error(), "ambiguous pod candidates") {
		t.Fatalf("expected ambiguity error, got chosen=%v err=%v", chosen, err)
	}
}

func TestDoWithVolcanoScheduleSkipsReservedCandidate(t *testing.T) {
	prepareSelection(t)
	activePodUIDs = func(*PluginServer, bool) ([]types.UID, bool) { return []types.UID{"uid-other"}, true }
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

func TestDoWithVolcanoScheduleRejectsAmbiguousCandidates(t *testing.T) {
	prepareSelection(t)
	pods := []v1.Pod{
		selectPod("pending-0", api.Ascend910+"-0", "100"),
		selectPod("pending-1", api.Ascend910+"-1", "100"),
	}
	ps := selectServer(t, pods)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err == nil || chosen != nil || !strings.Contains(err.Error(), "ambiguous pod candidates") {
		t.Fatalf("expected ambiguity error, got chosen=%v err=%v", chosen, err)
	}
}

func TestDoWithVolcanoScheduleExcludesPodAllocatedByPodResources(t *testing.T) {
	prepareSelection(t)
	pods := []v1.Pod{
		selectPod("allocated", api.Ascend910+"-0", "100"),
		selectPod("pending", api.Ascend910+"-1", "100"),
	}
	ps := selectServer(t, pods)
	setStrictPodResources(t, map[string]PodDevice{
		"argo_allocated": {
			ResourceName:   ps.registeredResourceName(),
			DeviceIds:      []string{api.Ascend910 + "-0"},
			ContainerCount: 1,
		},
	}, nil)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "pending" {
		t.Fatalf("pod already recorded by kubelet must be skipped, got %v", chosen)
	}
}

func TestDoWithVolcanoScheduleAllowsLaterContainerOfSamePod(t *testing.T) {
	prepareSelection(t)
	pod := selectPodWithDevices("multi", api.Ascend910+"-0,"+api.Ascend910+"-1",
		"18446744073709551615", 2, 2)
	ps := selectServer(t, []v1.Pod{pod})
	ps.markPodConsumed(pod.UID)
	setStrictPodResources(t, map[string]PodDevice{
		"argo_multi": {
			ResourceName:   ps.registeredResourceName(),
			DeviceIds:      []string{api.Ascend910 + "-0"},
			ContainerCount: 1,
		},
	}, nil)

	allocated, _, chosen, err := ps.doWithVolcanoSchedule([]string{"Ascend1980-7"})
	if err != nil {
		t.Fatalf("later container of same pod must stay eligible: %v", err)
	}
	if chosen == nil || chosen.Name != "multi" || len(allocated) != 2 {
		t.Fatalf("unexpected result: chosen=%v allocated=%v", chosen, allocated)
	}
}

func TestDoWithVolcanoScheduleExcludesCompletedMultiContainerPod(t *testing.T) {
	prepareSelection(t)
	pod := selectPodWithDevices("multi", api.Ascend910+"-0,"+api.Ascend910+"-1",
		"18446744073709551615", 2, 2)
	ps := selectServer(t, []v1.Pod{pod})
	setStrictPodResources(t, map[string]PodDevice{
		"argo_multi": {
			ResourceName:   ps.registeredResourceName(),
			DeviceIds:      []string{api.Ascend910 + "-0", api.Ascend910 + "-1"},
			ContainerCount: 2,
		},
	}, nil)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{"Ascend1980-7"})
	if err == nil || chosen != nil || !strings.Contains(err.Error(), "no pending pod candidate") {
		t.Fatalf("completed multi-container pod must not be a candidate, got chosen=%v err=%v", chosen, err)
	}
}

func TestDoWithVolcanoScheduleUsesOnlyKubeletSnapshot(t *testing.T) {
	prepareSelection(t)
	candidate := selectPod("live", api.Ascend910+"-0", "100")
	stale := selectPod("stale", api.Ascend910+"-1", "100")
	ps := selectServer(t, []v1.Pod{candidate})
	patchCache := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetActivePodListCache",
		func(_ *kubeclient.ClientK8s) []v1.Pod { return []v1.Pod{stale, candidate} })
	t.Cleanup(patchCache.Reset)
	patchApiserver := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return []v1.Pod{stale, candidate}, nil })
	t.Cleanup(patchApiserver.Reset)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-0"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen == nil || chosen.Name != "live" {
		t.Fatalf("selection must use the kubelet /pods snapshot, got %v", chosen)
	}
}

func TestDoWithVolcanoScheduleRetriesPodListError(t *testing.T) {
	prepareSelection(t)
	volcanoSelectRetries = 2
	ps := selectServer(t, nil)
	calls := 0
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) {
			calls++
			return nil, errors.New("kubelet unavailable")
		})
	t.Cleanup(patchLive.Reset)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-0"})
	if err == nil || chosen != nil || !strings.Contains(err.Error(), "get kubelet active pod list failed") {
		t.Fatalf("expected pod list error, got chosen=%v err=%v", chosen, err)
	}
	if calls != 2 {
		t.Fatalf("expected bounded retry, got %d calls", calls)
	}
}

func TestDoWithVolcanoScheduleFailsOnPodResourcesError(t *testing.T) {
	prepareSelection(t)
	ps := selectServer(t, []v1.Pod{selectPod("pending", api.Ascend910+"-0", "100")})
	setStrictPodResources(t, nil, errors.New("pod resources unavailable"))

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-0"})
	if err == nil || chosen != nil || !strings.Contains(err.Error(), "get strict pod resources failed") {
		t.Fatalf("expected pod resources error, got chosen=%v err=%v", chosen, err)
	}
}

func TestDoWithVolcanoScheduleRollsBackFailedBinding(t *testing.T) {
	prepareSelection(t)
	ps := selectServer(t, []v1.Pod{selectPod("pending", api.Ascend910+"-0", "100")})
	patchUpdate := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "TryUpdatePodCacheAnnotation",
		func(_ *kubeclient.ClientK8s, _ *v1.Pod, _ map[string]string) error {
			return errors.New("patch failed")
		})
	t.Cleanup(patchUpdate.Reset)

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{api.Ascend910 + "-0"})
	if err == nil || chosen != nil || !strings.Contains(err.Error(), "update predicate time") {
		t.Fatalf("expected predicate update error, got chosen=%v err=%v", chosen, err)
	}
	if ps.podConsumed("uid-pending") {
		t.Fatal("failed binding must unmark the consumed pod")
	}
}

func TestDoWithVolcanoScheduleReportsUnannotatedPod(t *testing.T) {
	prepareSelection(t)
	pod := selectPod("default-sched", api.Ascend910+"-3", "100")
	delete(pod.Annotations, api.HuaweiAscend910)
	pod.Namespace = "default"
	pod.Spec.SchedulerName = "default-scheduler"
	ps := selectServer(t, []v1.Pod{pod})

	_, _, chosen, err := ps.doWithVolcanoSchedule([]string{"Ascend1980-3"})
	if err == nil || chosen != nil {
		t.Fatalf("expected unannotated pod error, got chosen=%v err=%v", chosen, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "no annotated pod candidate") || !strings.Contains(msg, "default/default-sched") ||
		!strings.Contains(msg, "default-scheduler") {
		t.Fatalf("error must report the unannotated pod and scheduler, got: %s", msg)
	}
}

func TestAllocateKeepsPodDeviceAnnotation(t *testing.T) {
	prepareSelection(t)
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
	patchLive := gomonkey.ApplyMethod(reflect.TypeOf(new(kubeclient.ClientK8s)), "GetKubeletActivePodList",
		func(_ *kubeclient.ClientK8s) ([]v1.Pod, error) { return []v1.Pod{pod}, nil })
	t.Cleanup(patchLive.Reset)
	setStrictPodResources(t, map[string]PodDevice{}, nil)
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
