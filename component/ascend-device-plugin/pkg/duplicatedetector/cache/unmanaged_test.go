package cache

import (
	"reflect"
	"testing"

	"Ascend-device-plugin/pkg/duplicatedetector/types"
)

func TestUnmanagedDeviceIDs(t *testing.T) {
	cache := NewContainerCache()
	cache.StoreAllAndFindDuplicates(map[string]*types.ContainerNPUInfo{
		"external":               {ID: "external", Devices: []int{0}},
		"kubernetes":             {ID: "kubernetes", Devices: []int{1}, PodName: "pod-a", PodNS: "test"},
		"orphan":                 {ID: "orphan", Devices: []int{2}, PodName: "pod-gone", PodNS: "test"},
		"stopped-without-device": {ID: "stopped-without-device"},
	})
	podActive := func(podNS, podName string) bool {
		return podNS == "test" && podName == "pod-a"
	}
	if got := cache.UnmanagedDeviceIDs(podActive); !reflect.DeepEqual(got, []int{0, 2}) {
		t.Fatalf("unexpected unmanaged devices: %v", got)
	}
}
