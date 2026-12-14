package customname

import (
	"testing"

	"Ascend-device-plugin/pkg/common"
	"ascend-common/api"
)

func TestResolvePublicDeviceType(t *testing.T) {
	original := devNameMap
	t.Cleanup(func() { devNameMap = original })
	devNameMap = map[string]DevName{
		api.Ascend910: setDefaultName(DevName{
			ResourceType:     api.Ascend910,
			DevicePublicType: api.ResourceNamePrefix + "ascend-1980",
		}),
	}

	if got := resolvePublicDeviceType(api.Ascend910); got != "ascend-1980" {
		t.Fatalf("expect customized public type, got %q", got)
	}
}

func TestCheckNameAllowsHyphenatedPublicType(t *testing.T) {
	devices := []DevName{{
		ResourceType:         api.Ascend910,
		DevicePublicType:     "huawei.com/ascend-1980",
		DevicePublicNamePre:  "Ascend1980-",
		PodConfigurationName: "ascend-1980",
	}}
	if !checkName(devices) {
		t.Fatal("hyphenated public device type must be accepted")
	}
}

func TestResolvePublicDeviceTypeWithoutCustomName(t *testing.T) {
	original := devNameMap
	originalOption := common.ParamOption
	t.Cleanup(func() {
		devNameMap = original
		common.ParamOption = originalOption
	})
	devNameMap = map[string]DevName{}
	common.ParamOption.RealCardType = api.Ascend910B

	if got := resolvePublicDeviceType(api.Ascend910); got != api.Ascend910 {
		t.Fatalf("expect original device type, got %q", got)
	}
}
