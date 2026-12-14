package device

import (
	"testing"

	"Ascend-device-plugin/pkg/common"
	"ascend-common/api"
)

func TestExternalOccupiedExcludedFromVolcanoAvailable(t *testing.T) {
	original := common.ParamOption
	t.Cleanup(func() { common.ParamOption = original })
	common.ParamOption.PresetVDevice = true
	common.ParamOption.RealCardType = api.Ascend910B
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""
	manager := NewHwAscend910Manager()
	devices := map[string][]*common.NpuDevice{api.Ascend910: {
		{DeviceName: api.Ascend910 + "-0", Health: "Healthy", PodUsed: true, ExternalOccupied: true},
		{DeviceName: api.Ascend910 + "-1", Health: "Healthy"},
	}}
	status := manager.getDevStatesDevSet(devices, 0)
	if status.FreeHealthyDevice[api.Ascend910].Has(api.Ascend910 + "-0") {
		t.Fatal("externally occupied device remains in Volcano free set")
	}
	if status.UnHealthyDevice.Has(api.Ascend910 + "-0") {
		t.Fatal("external occupancy must not be reported as an unhealthy device")
	}
	if !status.FreeHealthyDevice[api.Ascend910].Has(api.Ascend910 + "-1") {
		t.Fatal("unoccupied device was incorrectly suppressed")
	}
}
