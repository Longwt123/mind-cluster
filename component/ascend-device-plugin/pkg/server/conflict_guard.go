package server

import (
	"fmt"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/duplicatedetector"
	"ascend-common/common-utils/hwlog"
)

const deviceReservationTTL = 15 * time.Minute

var deviceHolders = duplicatedetector.DeviceHolders
var unmanagedDevices = duplicatedetector.UnmanagedDevices

var activePodUIDs = func(ps *PluginServer, live bool) ([]types.UID, bool) {
	if ps.manager == nil || ps.manager.GetKubeClient() == nil {
		return nil, false
	}
	client := ps.manager.GetKubeClient()
	var pods []v1.Pod
	if live {
		var err error
		pods, err = client.GetActivePodList()
		if err != nil {
			return nil, false
		}
	} else {
		pods = client.GetActivePodListCache()
	}
	uids := make([]types.UID, 0, len(pods))
	for _, pod := range pods {
		if pod.DeletionTimestamp == nil && pod.Status.Phase != v1.PodSucceeded && pod.Status.Phase != v1.PodFailed {
			uids = append(uids, pod.UID)
		}
	}
	return uids, true
}

func hasPodUID(uids []types.UID, podUID types.UID) bool {
	for _, uid := range uids {
		if uid == podUID {
			return true
		}
	}
	return false
}

func (ps *PluginServer) reservationActive(reservation deviceReservation) bool {
	if reservation.podUID == "" {
		return time.Now().Before(reservation.expiresAt)
	}
	uids, known := activePodUIDs(ps, false)
	if known && hasPodUID(uids, reservation.podUID) {
		return true
	}
	uids, known = activePodUIDs(ps, true)
	if known {
		return hasPodUID(uids, reservation.podUID)
	}
	return time.Now().Before(reservation.expiresAt)
}

// guardDeviceAllocation rejects occupied devices and reserves free devices atomically.
func (ps *PluginServer) guardDeviceAllocation(deviceIDs []int, podUID types.UID) error {
	if len(deviceIDs) == 0 || !common.ParamOption.UseVolcanoType || !common.ParamOption.PresetVDevice ||
		common.IsSupportSoftShareDevice() || common.IsVirtualDev(ps.deviceType) {
		return nil
	}
	ps.reservationLock.Lock()
	defer ps.reservationLock.Unlock()

	holdersByDevice, ready := deviceHolders(deviceIDs)
	if !ready {
		return fmt.Errorf("cannot verify device occupancy: container runtime snapshot is unavailable")
	}
	for _, id := range deviceIDs {
		if holders := holdersByDevice[id]; len(holders) > 0 {
			return fmt.Errorf("device /dev/davinci%d is already mounted by containers %v", id, holders)
		}
		if reservation, ok := ps.reservations[id]; ok {
			if podUID != "" && reservation.podUID == podUID {
				continue
			}
			if ps.reservationActive(reservation) {
				return fmt.Errorf("device /dev/davinci%d is reserved by pod %s", id, reservation.podUID)
			}
			delete(ps.reservations, id)
		}
	}
	// Whole-node allocations carry no pod identity, so a reservation would outlive the pod.
	if podUID == "" {
		return nil
	}
	if ps.reservations == nil {
		ps.reservations = make(map[int]deviceReservation)
	}
	expiresAt := time.Now().Add(deviceReservationTTL)
	for _, id := range deviceIDs {
		ps.reservations[id] = deviceReservation{podUID: podUID, expiresAt: expiresAt}
	}
	return nil
}

func (ps *PluginServer) rollbackVolcanoAllocation(pod *v1.Pod) {
	if pod == nil || ps.manager == nil || ps.manager.GetKubeClient() == nil {
		return
	}
	annotation := map[string]string{common.PodPredicateTime: pod.Annotations[common.PodPredicateTime]}
	if err := ps.manager.GetKubeClient().TryUpdatePodCacheAnnotation(pod, annotation); err != nil {
		hwlog.RunLog.Errorf("failed to restore predicate time for pod %s/%s: %v", pod.Namespace, pod.Name, err)
	}
}
