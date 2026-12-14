package server

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/next/devicefactory/customname"
	"ascend-common/api"
	"ascend-common/common-utils/hwlog"
)

const allocationRecoveryRetryInterval = 5 * time.Second

var replaceInnerDeviceNames = customname.ReplaceDeviceInnerName
var replacePublicDeviceType = customname.ReplaceDevicePublicType

func (ps *PluginServer) registeredResourceName() string {
	return replacePublicDeviceType(ps.deviceType, api.ResourceNamePrefix+ps.deviceType)
}

func (ps *PluginServer) validDeviceNames() map[string]struct{} {
	ps.cachedLock.RLock()
	defer ps.cachedLock.RUnlock()
	valid := make(map[string]struct{}, len(ps.cachedDevices))
	for _, dev := range ps.cachedDevices {
		valid[dev.DeviceName] = struct{}{}
	}
	return valid
}

func normalizeInnerDevices(ps *PluginServer, devices []string) []string {
	inner := append([]string(nil), replaceInnerDeviceNames(ps.deviceType, devices)...)
	for i, device := range inner {
		if !strings.Contains(device, "-") {
			inner[i] = ps.deviceType + "-" + device
		}
	}
	return inner
}

func recoveredRealDevices(ps *PluginServer, pod *v1.Pod) ([]string, error) {
	scheduled, scheduleErr := common.GetDeviceFromPodAnnotation(pod, ps.deviceType)
	realAnnotation, hasReal := pod.Annotations[api.PodAnnotationAscendReal]
	var recorded []string
	if hasReal && realAnnotation != "" {
		recorded = strings.Split(realAnnotation, common.CommaSepDev)
	}
	if scheduleErr != nil && len(recorded) == 0 {
		return nil, fmt.Errorf("pod %s/%s has no recoverable real device annotation", pod.Namespace, pod.Name)
	}
	if scheduleErr == nil && len(recorded) > 0 && !sets.NewString(scheduled...).Equal(sets.NewString(recorded...)) {
		return nil, fmt.Errorf("pod %s/%s has conflicting real device annotations", pod.Namespace, pod.Name)
	}
	if scheduleErr == nil {
		return normalizeInnerDevices(ps, scheduled), nil
	}
	return normalizeInnerDevices(ps, recorded), nil
}

func validateRecoveredDevices(ps *PluginServer, pod *v1.Pod, kltDevices, realDevices []string,
	validDevices map[string]struct{}, recovered map[string]string, realOwners map[string]string) error {
	if len(kltDevices) == 0 || len(kltDevices) != len(realDevices) {
		return fmt.Errorf("pod %s/%s device count mismatch: kubelet=%d real=%d",
			pod.Namespace, pod.Name, len(kltDevices), len(realDevices))
	}
	podKey := pod.Namespace + "/" + pod.Name
	// Index pairing after sorting is a heuristic: the annotations carry device sets, not per-container pairs.
	for i, kltDevice := range kltDevices {
		realDevice := realDevices[i]
		if _, ok := validDevices[kltDevice]; !ok {
			return fmt.Errorf("pod %s has unknown kubelet device %s", podKey, kltDevice)
		}
		if _, ok := validDevices[realDevice]; !ok {
			return fmt.Errorf("pod %s has unknown real device %s", podKey, realDevice)
		}
		if _, exists := recovered[kltDevice]; exists {
			return fmt.Errorf("duplicate kubelet device %s in recovered allocations", kltDevice)
		}
		if owner, exists := realOwners[realDevice]; exists {
			return fmt.Errorf("real device %s is shared by pods %s and %s", realDevice, owner, podKey)
		}
		recovered[kltDevice] = realDevice
		realOwners[realDevice] = podKey
	}
	return nil
}

func (ps *PluginServer) buildRecoveredAllocationMap(pods []v1.Pod,
	podResources map[string]PodDevice) (map[string]string, error) {
	podByKey := make(map[string]*v1.Pod, len(pods))
	for i := range pods {
		pod := &pods[i]
		podByKey[pod.Namespace+common.UnderLine+pod.Name] = pod
	}
	validDevices := ps.validDeviceNames()
	recovered := make(map[string]string)
	realOwners := make(map[string]string)
	for key, resource := range podResources {
		if resource.ResourceName != ps.registeredResourceName() {
			continue
		}
		pod, ok := podByKey[key]
		if !ok {
			return nil, fmt.Errorf("kubelet device record %s has no active pod", key)
		}
		realDevices, err := recoveredRealDevices(ps, pod)
		if err != nil {
			return nil, err
		}
		kltDevices := normalizeInnerDevices(ps, resource.DeviceIds)
		if resource.ContainerCount > 1 {
			return nil, fmt.Errorf("pod %s has %d allocated containers; recovery order is ambiguous", key, resource.ContainerCount)
		}
		sort.Strings(kltDevices)
		sort.Strings(realDevices)
		if err := validateRecoveredDevices(ps, pod, kltDevices, realDevices, validDevices, recovered, realOwners); err != nil {
			return nil, err
		}
	}
	maxUint := strconv.FormatUint(math.MaxUint64, common.BaseDec)
	for key, pod := range podByKey {
		_, annotationErr := common.GetDeviceFromPodAnnotation(pod, ps.deviceType)
		_, hasReal := pod.Annotations[api.PodAnnotationAscendReal]
		if annotationErr != nil && !hasReal {
			continue
		}
		resource, hasResource := podResources[key]
		hasTargetResource := hasResource && resource.ResourceName == ps.registeredResourceName()
		if !hasTargetResource && (pod.Status.Phase == v1.PodRunning || pod.Annotations[common.PodPredicateTime] == maxUint) {
			return nil, fmt.Errorf("allocated pod %s has no kubelet device record for %s", key, ps.registeredResourceName())
		}
	}
	return recovered, nil
}

func (hdm *HwDevManager) allocationRecoveryTargets() []*PluginServer {
	if !common.ParamOption.UseVolcanoType || !common.ParamOption.PresetVDevice || common.IsSupportSoftShareDevice() {
		return nil
	}
	targets := make([]*PluginServer, 0, len(hdm.ServerMap))
	for _, server := range hdm.ServerMap {
		ps, ok := server.(*PluginServer)
		if ok && !common.IsVirtualDev(ps.deviceType) {
			targets = append(targets, ps)
		}
	}
	return targets
}

func (hdm *HwDevManager) recoverAllocationMaps() error {
	targets := hdm.allocationRecoveryTargets()
	if len(targets) == 0 {
		return nil
	}
	client := hdm.manager.GetKubeClient()
	if client == nil {
		return fmt.Errorf("kube client is nil")
	}
	pods, err := client.GetActivePodList()
	if err != nil {
		return fmt.Errorf("get live pod snapshot: %w", err)
	}
	validResources := make(map[string]struct{}, len(targets))
	for _, ps := range targets {
		validResources[ps.registeredResourceName()] = struct{}{}
	}
	podResources, err := NewPodResource().GetPodResourceStrict(validResources)
	if err != nil {
		return fmt.Errorf("get strict pod resources: %w", err)
	}
	recovered := make(map[*PluginServer]map[string]string, len(targets))
	for _, ps := range targets {
		recovered[ps], err = ps.buildRecoveredAllocationMap(pods, podResources)
		if err != nil {
			return fmt.Errorf("recover %s allocation map: %w", ps.deviceType, err)
		}
	}
	for _, ps := range targets {
		ps.allocMapLock.Lock()
		ps.klt2RealDevMap = recovered[ps]
		ps.allocMapLock.Unlock()
	}
	return nil
}

func (hdm *HwDevManager) waitForAllocationMapRecovery(ctx context.Context) error {
	for {
		if err := hdm.recoverAllocationMaps(); err == nil {
			return nil
		} else {
			hwlog.RunLog.Errorf("allocation recovery failed, device plugin registration is delayed: %v", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(allocationRecoveryRetryInterval):
		}
	}
}
