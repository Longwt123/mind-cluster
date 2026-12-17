package server

import (
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/device"
	"Ascend-device-plugin/pkg/kubeclient"
	"ascend-common/api"
)

func setupRuntimeFreeSetTest(t *testing.T, podUsed sets.String) (*HwDevManager, map[string][]*common.NpuDevice) {
	t.Helper()
	originalOption := common.ParamOption
	originalHolders := deviceHolders
	originalUnmanaged := unmanagedDevices
	originalInner := replaceInnerDeviceNames
	t.Cleanup(func() {
		common.ParamOption = originalOption
		deviceHolders = originalHolders
		unmanagedDevices = originalUnmanaged
		replaceInnerDeviceNames = originalInner
	})
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.PresetVDevice = true
	common.ParamOption.RealCardType = api.Ascend910B
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""
	unmanagedDevices = func(func(podNS, podName string) bool) ([]int, bool) { return nil, true }
	manager := device.NewHwAscend910Manager()
	client := &kubeclient.ClientK8s{}
	manager.SetKubeClient(client)
	patch := gomonkey.ApplyMethodReturn(client, "GetPodsUsedNPUByKlt", podUsed)
	pods := gomonkey.ApplyMethodReturn(client, "GetActivePodListCache", []v1.Pod{})
	t.Cleanup(func() { patch.Reset(); pods.Reset() })
	groupDevice := map[string][]*common.NpuDevice{api.Ascend910: {
		{DeviceName: api.Ascend910 + "-0", Health: "Healthy"},
		{DeviceName: api.Ascend910 + "-1", Health: "Healthy"},
		{DeviceName: api.Ascend910 + "-2", Health: "Healthy"},
	}}
	return &HwDevManager{manager: manager}, groupDevice
}

func TestRuntimeOccupancySuppressesAndRestoresFreeDevices(t *testing.T) {
	hdm, groupDevice := setupRuntimeFreeSetTest(t, sets.String{})
	occupied := true
	deviceHolders = func([]int) (map[int][]string, bool) {
		if occupied {
			return map[int][]string{0: {"moby-a"}, 2: {"moby-b"}}, true
		}
		return nil, true
	}
	unmanagedDevices = func(func(podNS, podName string) bool) ([]int, bool) {
		if occupied {
			return []int{0, 2}, true
		}
		return nil, true
	}

	hdm.updateDeviceUsedInfo(groupDevice)
	if !groupDevice[api.Ascend910][0].PodUsed || groupDevice[api.Ascend910][1].PodUsed ||
		!groupDevice[api.Ascend910][2].PodUsed || !groupDevice[api.Ascend910][0].ExternalOccupied ||
		!groupDevice[api.Ascend910][2].ExternalOccupied || groupDevice[api.Ascend910][1].ExternalOccupied {
		t.Fatalf("runtime occupancy not merged: %+v", groupDevice[api.Ascend910])
	}
	occupied = false
	hdm.updateDeviceUsedInfo(groupDevice)
	for _, dev := range groupDevice[api.Ascend910] {
		if dev.PodUsed {
			t.Fatalf("released runtime device was not restored: %+v", dev)
		}
	}
}

func TestRuntimeOccupancyFailureSuppressesAllFreeDevices(t *testing.T) {
	hdm, groupDevice := setupRuntimeFreeSetTest(t, sets.String{})
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, false }
	hdm.updateDeviceUsedInfo(groupDevice)
	for _, dev := range groupDevice[api.Ascend910] {
		if !dev.PodUsed {
			t.Fatalf("unknown runtime occupancy exposed free device: %+v", dev)
		}
	}
}

func TestPublicPodUsedNamesAreNormalized(t *testing.T) {
	hdm, groupDevice := setupRuntimeFreeSetTest(t, sets.NewString("Ascend1980-1"))
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	replaceInnerDeviceNames = func(_ string, devices []string) []string {
		inner := make([]string, len(devices))
		for i, dev := range devices {
			inner[i] = strings.ReplaceAll(dev, "Ascend1980-", api.Ascend910+"-")
		}
		return inner
	}
	hdm.updateDeviceUsedInfo(groupDevice)
	if groupDevice[api.Ascend910][0].PodUsed || !groupDevice[api.Ascend910][1].PodUsed ||
		groupDevice[api.Ascend910][2].PodUsed {
		t.Fatalf("public pod-used name was not normalized: %+v", groupDevice[api.Ascend910])
	}
}
