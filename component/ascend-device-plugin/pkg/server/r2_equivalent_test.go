package server

import (
	"sync"
	"testing"

	"Ascend-device-plugin/pkg/common"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

func resetDriverMounts(t *testing.T) {
	t.Helper()
	originalPaths := driverMountPaths
	driverMountOnce = sync.Once{}
	t.Cleanup(func() {
		driverMountPaths = originalPaths
		driverMountOnce = sync.Once{}
	})
}

func TestMountDriverToolsDefaults(t *testing.T) {
	resetDriverMounts(t)
	t.Setenv("DP_DRIVER_MOUNT_PATHS", "")
	resp := &v1beta1.ContainerAllocateResponse{}

	mountDriverTools(resp)

	if len(resp.Mounts) != 4 {
		t.Fatalf("expect four mounts, got %d", len(resp.Mounts))
	}
	for i, expected := range []string{
		"/usr/local/Ascend/driver",
		"/usr/local/dcmi",
		"/usr/local/bin/npu-smi",
		"/usr/local/sbin/npu-smi",
	} {
		mount := resp.Mounts[i]
		if mount.HostPath != expected || mount.ContainerPath != expected || !mount.ReadOnly {
			t.Fatalf("unexpected mount %d: %+v", i, mount)
		}
	}
}

func TestMountDriverToolsEnvironmentOverride(t *testing.T) {
	resetDriverMounts(t)
	t.Setenv("DP_DRIVER_MOUNT_PATHS", " /custom/driver, ,/custom/dcmi ")
	resp := &v1beta1.ContainerAllocateResponse{}

	mountDriverTools(resp)

	if len(resp.Mounts) != 2 || resp.Mounts[0].HostPath != "/custom/driver" ||
		resp.Mounts[1].HostPath != "/custom/dcmi" {
		t.Fatalf("unexpected mounts: %+v", resp.Mounts)
	}
}

func TestOriginMountIncludesDevicesRuntimeEnvAndDriverMounts(t *testing.T) {
	resetDriverMounts(t)
	t.Setenv("DP_DRIVER_MOUNT_PATHS", "")
	originalOption := common.ParamOption
	t.Cleanup(func() { common.ParamOption = originalOption })
	common.ParamOption.UseAscendDocker = false
	common.ParamOption.PresetVDevice = true
	ps := &PluginServer{}
	resp := &v1beta1.ContainerAllocateResponse{}

	ps.setNPUDeviceMount(resp, []int{3})

	if resp.Envs[common.AscendVisibleDevicesEnv] != "3" {
		t.Fatalf("unexpected runtime env: %+v", resp.Envs)
	}
	if len(resp.Devices) != 1 || resp.Devices[0].HostPath != "/dev/davinci3" {
		t.Fatalf("unexpected devices: %+v", resp.Devices)
	}
	if len(resp.Mounts) != 4 {
		t.Fatalf("expect four driver mounts, got %d", len(resp.Mounts))
	}
}

func TestRealDevicesFromEnvUsesPublicTypeResolver(t *testing.T) {
	common.SetPublicTypeResolver(func(string) string { return "ascend-1980" })
	t.Cleanup(func() { common.SetPublicTypeResolver(nil) })
	ps := &PluginServer{deviceType: "Ascend910"}
	pod := v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			"huawei.com/ascend-1980": "Ascend1980-3",
		}},
		Spec: v1.PodSpec{Containers: []v1.Container{{
			Env: []v1.EnvVar{{
				Name: common.AscendVisibleDevicesEnv,
				ValueFrom: &v1.EnvVarSource{FieldRef: &v1.ObjectFieldSelector{
					FieldPath: "metadata.annotations['huawei.com/ascend-1980']",
				}},
			}},
		}}},
	}

	got := ps.GetRealAllocateDevicesFromEnv(pod)
	if len(got) != 1 || got[0] != "Ascend1980-3" {
		t.Fatalf("unexpected devices: %v", got)
	}
}
