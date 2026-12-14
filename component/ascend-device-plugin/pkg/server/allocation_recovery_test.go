package server

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/device"
	"Ascend-device-plugin/pkg/kubeclient"
	"ascend-common/api"
)

func setupRecoveryTest(t *testing.T) {
	t.Helper()
	originalOption := common.ParamOption
	originalInner := replaceInnerDeviceNames
	originalPublic := replacePublicDeviceType
	t.Cleanup(func() {
		common.ParamOption = originalOption
		replaceInnerDeviceNames = originalInner
		replacePublicDeviceType = originalPublic
		common.SetPublicTypeResolver(nil)
	})
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.PresetVDevice = true
	common.ParamOption.RealCardType = api.Ascend910B
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""
	common.ParamOption.GetPodFromKubelet = false
	common.SetPublicTypeResolver(nil)
}

func newRecoveryServer(ids ...int) *PluginServer {
	devices := make([]*common.NpuDevice, 0, len(ids))
	for _, id := range ids {
		devices = append(devices, &common.NpuDevice{DeviceName: api.Ascend910 + "-" + strconv.Itoa(id)})
	}
	return NewPluginServer(api.Ascend910, devices, nil, nil)
}

func recoveryPod(name, realDevice string, phase v1.PodPhase, predicate string) *v1.Pod {
	annotations := map[string]string{}
	if realDevice != "" {
		annotations[api.HuaweiAscend910] = realDevice
		annotations[api.PodAnnotationAscendReal] = realDevice
	}
	if predicate != "" {
		annotations[common.PodPredicateTime] = predicate
	}
	return &v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test", Annotations: annotations},
		Spec: v1.PodSpec{NodeName: "node-a"}, Status: v1.PodStatus{Phase: phase}}
}

func TestRecoveryAllowsEmptyAndPendingPods(t *testing.T) {
	setupRecoveryTest(t)
	ps := newRecoveryServer(0, 1)
	pods := []v1.Pod{*recoveryPod("pending", api.Ascend910+"-1", v1.PodPending, "5")}
	recovered, err := ps.buildRecoveredAllocationMap(pods, nil)
	if err != nil || len(recovered) != 0 {
		t.Fatalf("pending pod without allocation must be allowed: map=%v err=%v", recovered, err)
	}
}

func TestRecoveryRestoresExistingMappings(t *testing.T) {
	setupRecoveryTest(t)
	ps := newRecoveryServer(0, 1, 2, 3)
	podA := recoveryPod("pod-a", api.Ascend910+"-2", v1.PodRunning, "1")
	podB := recoveryPod("pod-b", api.Ascend910+"-0", v1.PodRunning, "2")
	resources := map[string]PodDevice{
		"test_pod-a": {ResourceName: api.HuaweiAscend910, DeviceIds: []string{api.Ascend910 + "-0"}},
		"test_pod-b": {ResourceName: api.HuaweiAscend910, DeviceIds: []string{api.Ascend910 + "-1"}},
	}
	recovered, err := ps.buildRecoveredAllocationMap([]v1.Pod{*podA, *podB}, resources)
	if err != nil {
		t.Fatal(err)
	}
	if recovered[api.Ascend910+"-0"] != api.Ascend910+"-2" ||
		recovered[api.Ascend910+"-1"] != api.Ascend910+"-0" {
		t.Fatalf("old mappings were not restored: %v", recovered)
	}
	ps.klt2RealDevMap = recovered
	generated := ps.generateAllDeviceMap()
	if generated[api.Ascend910+"-2"] != api.Ascend910+"-0" ||
		generated[api.Ascend910+"-0"] != api.Ascend910+"-1" {
		t.Fatalf("published map does not preserve old allocations: %v", generated)
	}
}

func TestRecoveryNormalizesMultiCardOrder(t *testing.T) {
	setupRecoveryTest(t)
	ps := newRecoveryServer(0, 1, 2, 3, 4)
	pod := recoveryPod("pod-a", api.Ascend910+"-4,"+api.Ascend910+"-3", v1.PodRunning, "1")
	resources := map[string]PodDevice{"test_pod-a": {
		ResourceName:   api.HuaweiAscend910,
		DeviceIds:      []string{api.Ascend910 + "-3", api.Ascend910 + "-2"},
		ContainerCount: 1,
	}}
	first, err := ps.buildRecoveredAllocationMap([]v1.Pod{*pod}, resources)
	if err != nil {
		t.Fatal(err)
	}
	pod.Annotations[api.HuaweiAscend910] = api.Ascend910 + "-3," + api.Ascend910 + "-4"
	pod.Annotations[api.PodAnnotationAscendReal] = api.Ascend910 + "-3," + api.Ascend910 + "-4"
	resources["test_pod-a"] = PodDevice{ResourceName: api.HuaweiAscend910,
		DeviceIds: []string{api.Ascend910 + "-2", api.Ascend910 + "-3"}, ContainerCount: 1}
	second, err := ps.buildRecoveredAllocationMap([]v1.Pod{*pod}, resources)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("same device set produced unstable maps: first=%v second=%v err=%v", first, second, err)
	}
	if first[api.Ascend910+"-2"] != api.Ascend910+"-3" || first[api.Ascend910+"-3"] != api.Ascend910+"-4" {
		t.Fatalf("unexpected normalized map: %v", first)
	}
}

func TestRecoveryRejectsAmbiguousMultiContainerPod(t *testing.T) {
	setupRecoveryTest(t)
	ps := newRecoveryServer(0, 1)
	pod := recoveryPod("pod-a", api.Ascend910+"-0,"+api.Ascend910+"-1", v1.PodRunning, "1")
	resources := map[string]PodDevice{"test_pod-a": {ResourceName: api.HuaweiAscend910,
		DeviceIds: []string{api.Ascend910 + "-0", api.Ascend910 + "-1"}, ContainerCount: 2}}
	if _, err := ps.buildRecoveredAllocationMap([]v1.Pod{*pod}, resources); err == nil {
		t.Fatal("ambiguous multi-container recovery must fail")
	}
}

func TestRecoveryRejectsIncompleteSnapshots(t *testing.T) {
	setupRecoveryTest(t)
	running := recoveryPod("pod-a", api.Ascend910+"-0", v1.PodRunning, "1")
	withoutAnnotations := recoveryPod("pod-a", "", v1.PodRunning, "1")
	other := recoveryPod("pod-b", api.Ascend910+"-0", v1.PodRunning, "2")
	realOnly := recoveryPod("pod-a", api.Ascend910+"-0", v1.PodRunning, "1")
	delete(realOnly.Annotations, api.HuaweiAscend910)
	resource := PodDevice{ResourceName: api.HuaweiAscend910, DeviceIds: []string{api.Ascend910 + "-0"}}
	tests := []struct {
		name      string
		pods      []v1.Pod
		resources map[string]PodDevice
	}{
		{name: "orphan pod resource", resources: map[string]PodDevice{"test_pod-a": resource}},
		{name: "missing annotation", pods: []v1.Pod{*withoutAnnotations},
			resources: map[string]PodDevice{"test_pod-a": resource}},
		{name: "running pod without resource", pods: []v1.Pod{*running}},
		{name: "running pod with only real annotation", pods: []v1.Pod{*realOnly}},
		{name: "running pod with another resource", pods: []v1.Pod{*running}, resources: map[string]PodDevice{
			"test_pod-a": {ResourceName: "huawei.com/other", DeviceIds: []string{"other-0"}},
		}},
		{name: "duplicate real device", pods: []v1.Pod{*running, *other}, resources: map[string]PodDevice{
			"test_pod-a": resource,
			"test_pod-b": {ResourceName: api.HuaweiAscend910, DeviceIds: []string{api.Ascend910 + "-1"}},
		}},
		{name: "count mismatch", pods: []v1.Pod{*recoveryPod("pod-a", api.Ascend910+"-0,"+api.Ascend910+"-1",
			v1.PodRunning, "1")}, resources: map[string]PodDevice{"test_pod-a": resource}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := newRecoveryServer(0, 1)
			original := map[string]string{api.Ascend910 + "-1": api.Ascend910 + "-1"}
			ps.klt2RealDevMap = map[string]string{api.Ascend910 + "-1": api.Ascend910 + "-1"}
			recovered, err := ps.buildRecoveredAllocationMap(tt.pods, tt.resources)
			if err == nil {
				t.Fatalf("expected incomplete snapshot error, got %v", recovered)
			}
			if !reflect.DeepEqual(ps.klt2RealDevMap, original) {
				t.Fatalf("shared map changed during failed recovery: %v", ps.klt2RealDevMap)
			}
		})
	}
}

func TestRecoveryCustomPublicName(t *testing.T) {
	setupRecoveryTest(t)
	replacePublicDeviceType = func(_ string, _ string) string { return "huawei.com/ascend-1980" }
	replaceInnerDeviceNames = func(_ string, devices []string) []string {
		inner := make([]string, len(devices))
		for i, device := range devices {
			inner[i] = strings.ReplaceAll(device, "Ascend1980-", api.Ascend910+"-")
		}
		return inner
	}
	common.SetPublicTypeResolver(func(string) string { return "ascend-1980" })
	ps := newRecoveryServer(0)
	pod := recoveryPod("pod-a", "", v1.PodRunning, "1")
	pod.Annotations["huawei.com/ascend-1980"] = "Ascend1980-0"
	resources := map[string]PodDevice{"test_pod-a": {
		ResourceName: "huawei.com/ascend-1980", DeviceIds: []string{"Ascend1980-0"},
	}}
	recovered, err := ps.buildRecoveredAllocationMap([]v1.Pod{*pod}, resources)
	if err != nil || recovered[api.Ascend910+"-0"] != api.Ascend910+"-0" {
		t.Fatalf("custom public name recovery failed: map=%v err=%v", recovered, err)
	}
}

func TestRecoverAllocationMapsCommitsAfterAllTargetsPass(t *testing.T) {
	setupRecoveryTest(t)
	pod := recoveryPod("pod-a", api.Ascend910+"-0", v1.PodRunning, "1")
	client := &kubeclient.ClientK8s{Clientset: fake.NewSimpleClientset(pod), NodeName: "node-a"}
	manager := device.NewHwAscend910Manager()
	manager.SetKubeClient(client)
	good := newRecoveryServer(0, 1)
	bad := newRecoveryServer(1)
	original := map[string]string{api.Ascend910 + "-1": api.Ascend910 + "-1"}
	good.klt2RealDevMap = map[string]string{api.Ascend910 + "-1": api.Ascend910 + "-1"}
	bad.klt2RealDevMap = map[string]string{api.Ascend910 + "-1": api.Ascend910 + "-1"}
	hdm := &HwDevManager{manager: manager, ServerMap: map[string]InterfaceServer{"good": good, "bad": bad}}
	resources := map[string]PodDevice{"test_pod-a": {
		ResourceName: api.HuaweiAscend910, DeviceIds: []string{api.Ascend910 + "-0"},
	}}
	patch := gomonkey.ApplyMethodReturn(&PodResource{}, "GetPodResourceStrict", resources, nil)
	defer patch.Reset()

	if err := hdm.recoverAllocationMaps(); err == nil {
		t.Fatal("expected one invalid target to reject recovery")
	}
	if !reflect.DeepEqual(good.klt2RealDevMap, original) || !reflect.DeepEqual(bad.klt2RealDevMap, original) {
		t.Fatalf("failed recovery partially committed maps: good=%v bad=%v", good.klt2RealDevMap, bad.klt2RealDevMap)
	}

	bad.deepCopyDevice([]*common.NpuDevice{{DeviceName: api.Ascend910 + "-0"}, {DeviceName: api.Ascend910 + "-1"}})
	if err := hdm.recoverAllocationMaps(); err != nil {
		t.Fatalf("complete retry failed: %v", err)
	}
	if good.klt2RealDevMap[api.Ascend910+"-0"] != api.Ascend910+"-0" ||
		bad.klt2RealDevMap[api.Ascend910+"-0"] != api.Ascend910+"-0" {
		t.Fatalf("complete recovery was not committed: good=%v bad=%v", good.klt2RealDevMap, bad.klt2RealDevMap)
	}
}

func TestGenerateAllDeviceMapEmptyUsesIdentity(t *testing.T) {
	setupRecoveryTest(t)
	ps := newRecoveryServer(2, 0, 1)
	generated := ps.generateAllDeviceMap()
	for _, id := range []int{0, 1, 2} {
		name := api.Ascend910 + "-" + strconv.Itoa(id)
		if generated[name] != name {
			t.Fatalf("empty map is not identity: %v", generated)
		}
	}
}

func TestUpdatePresetAllocMapRemovesOldRealAlias(t *testing.T) {
	setupRecoveryTest(t)
	ps := newRecoveryServer(0, 1, 2, 3)
	ps.klt2RealDevMap = map[string]string{
		api.Ascend910 + "-0": api.Ascend910 + "-3",
		api.Ascend910 + "-1": api.Ascend910 + "-0",
	}
	ps.updateAllocMap([]string{api.Ascend910 + "-3"}, []string{api.Ascend910 + "-1"})
	expected := map[string]string{api.Ascend910 + "-1": api.Ascend910 + "-3"}
	if !reflect.DeepEqual(ps.klt2RealDevMap, expected) {
		t.Fatalf("stale real alias remains: %v", ps.klt2RealDevMap)
	}
}
