package server

import (
	"fmt"
	"sort"
	"strings"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"Ascend-device-plugin/pkg/common"
	"Ascend-device-plugin/pkg/duplicatedetector"
	"ascend-common/common-utils/hwlog"
)

const (
	deviceReservationTTL = 15 * time.Minute
	consumedPodTTL       = 30 * time.Minute
)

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
func (ps *PluginServer) guardDeviceAllocation(deviceIDs []int, podUID types.UID, requestKey string) error {
	if len(deviceIDs) == 0 || !common.ParamOption.UseVolcanoType || !common.ParamOption.PresetVDevice ||
		common.IsSupportSoftShareDevice() || common.IsVirtualDev(ps.deviceType) {
		return nil
	}
	// Check the runtime snapshot before taking the lock so a slow scan does not serialise Allocate calls.
	holdersByDevice, ready := deviceHolders(deviceIDs)
	if !ready {
		return fmt.Errorf("cannot verify device occupancy: container runtime snapshot is unavailable")
	}
	ps.reservationLock.Lock()
	defer ps.reservationLock.Unlock()

	for _, id := range deviceIDs {
		if holders := holdersByDevice[id]; len(holders) > 0 {
			return fmt.Errorf("device /dev/davinci%d is already mounted by containers %v", id, holders)
		}
		if reservation, ok := ps.reservations[id]; ok {
			if podUID != "" && reservation.podUID == podUID {
				if reservation.requestKey == requestKey {
					continue
				}
				return fmt.Errorf("device /dev/davinci%d is already reserved for another container of pod %s",
					id, podUID)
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
		ps.reservations[id] = deviceReservation{podUID: podUID, requestKey: requestKey, expiresAt: expiresAt}
	}
	return nil
}

// requestSignature canonicalises a kubelet request so that a retry of the same container matches.
func requestSignature(deviceIDs []string) string {
	ids := append([]string(nil), deviceIDs...)
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// markPodConsumed remembers the pod picked by a successful useVolcano call.
func (ps *PluginServer) markPodConsumed(podUID types.UID) {
	if podUID == "" {
		return
	}
	ps.consumedLock.Lock()
	defer ps.consumedLock.Unlock()
	if ps.consumedPods == nil {
		ps.consumedPods = make(map[types.UID]time.Time)
	}
	ps.consumedPods[podUID] = time.Now()
}

func (ps *PluginServer) unmarkPodConsumed(podUID types.UID) {
	if podUID == "" {
		return
	}
	ps.consumedLock.Lock()
	defer ps.consumedLock.Unlock()
	delete(ps.consumedPods, podUID)
}

func (ps *PluginServer) podConsumed(podUID types.UID) bool {
	if podUID == "" {
		return false
	}
	ps.consumedLock.Lock()
	defer ps.consumedLock.Unlock()
	consumedAt, ok := ps.consumedPods[podUID]
	if !ok {
		return false
	}
	if time.Since(consumedAt) > consumedPodTTL {
		delete(ps.consumedPods, podUID)
		return false
	}
	return true
}

// dropConsumedPods keeps the pods that no earlier Allocate call has taken; the pod annotation marker
// alone is not enough because the pod cache can miss the update and hand the same pod out twice.
func (ps *PluginServer) dropConsumedPods(pods []v1.Pod) []v1.Pod {
	kept := make([]v1.Pod, 0, len(pods))
	for i := range pods {
		if ps.podConsumed(pods[i].UID) {
			continue
		}
		kept = append(kept, pods[i])
	}
	return kept
}

func (ps *PluginServer) rollbackVolcanoAllocation(pod *v1.Pod) {
	if pod == nil || ps.manager == nil || ps.manager.GetKubeClient() == nil {
		return
	}
	ps.unmarkPodConsumed(pod.UID)
	annotation := map[string]string{common.PodPredicateTime: pod.Annotations[common.PodPredicateTime]}
	if err := ps.manager.GetKubeClient().TryUpdatePodCacheAnnotation(pod, annotation); err != nil {
		hwlog.RunLog.Errorf("failed to restore predicate time for pod %s/%s: %v", pod.Namespace, pod.Name, err)
	}
}
