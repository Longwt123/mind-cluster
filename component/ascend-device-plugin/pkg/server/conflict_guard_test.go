package server

import (
	"strings"
	"sync"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"Ascend-device-plugin/pkg/common"
)

var guardActivePods []types.UID

func setGuardActivePods(uids ...types.UID) {
	guardActivePods = uids
}

func setupGuardTest(t *testing.T) *PluginServer {
	t.Helper()
	originalHolders := deviceHolders
	originalFresh := freshDeviceHolders
	originalActive := activePodUIDs
	originalOption := common.ParamOption
	originalGuardRetries := guardWaitRetries
	originalGuardInterval := guardWaitInterval
	t.Cleanup(func() {
		deviceHolders = originalHolders
		freshDeviceHolders = originalFresh
		activePodUIDs = originalActive
		common.ParamOption = originalOption
		guardWaitRetries = originalGuardRetries
		guardWaitInterval = originalGuardInterval
	})
	common.ParamOption.UseVolcanoType = true
	common.ParamOption.PresetVDevice = true
	common.ParamOption.ShareCount = 0
	common.ParamOption.SoftShareDevConfigDir = ""
	deviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	freshDeviceHolders = func([]int) (map[int][]string, bool) { return nil, true }
	guardWaitRetries = 1
	guardWaitInterval = 0
	setGuardActivePods()
	activePodUIDs = func(*PluginServer, bool) ([]types.UID, bool) { return guardActivePods, true }
	return &PluginServer{deviceType: "Ascend910", reservations: make(map[int]deviceReservation)}
}

func TestGuardDeviceAllocationReservesFreeDevice(t *testing.T) {
	ps := setupGuardTest(t)
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err != nil {
		t.Fatalf("free device rejected: %v", err)
	}
	setGuardActivePods("pod-a")
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", ""); err == nil ||
		!strings.Contains(err.Error(), "reserved") {
		t.Fatalf("expect reservation conflict, got %v", err)
	}
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err != nil {
		t.Fatalf("same pod retry rejected while device is free: %v", err)
	}
}

func TestGuardDeviceAllocationRejectsOccupiedDevice(t *testing.T) {
	ps := setupGuardTest(t)
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		return map[int][]string{0: {"moby-a"}}, true
	}
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err == nil ||
		!strings.Contains(err.Error(), "already mounted") {
		t.Fatalf("expect occupied conflict, got %v", err)
	}
	if len(ps.reservations) != 0 {
		t.Fatal("rejected allocation must not create a reservation")
	}
}

func TestGuardDeviceAllocationWaitsForHolderRelease(t *testing.T) {
	ps := setupGuardTest(t)
	guardWaitRetries = 3
	guardWaitInterval = 0
	scans := 0
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		scans++
		if scans < 3 {
			return map[int][]string{0: {"ctr-old"}}, true
		}
		return nil, true
	}
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err != nil {
		t.Fatalf("device released within the wait window was rejected: %v", err)
	}
	if scans != 3 {
		t.Fatalf("expected three holder scans, got %d", scans)
	}
	if ps.reservations[0].podUID != "pod-a" {
		t.Fatalf("device was not reserved after holder release: %+v", ps.reservations)
	}
}

func TestGuardDeviceAllocationTimesOutOnHolder(t *testing.T) {
	ps := setupGuardTest(t)
	guardWaitRetries = 3
	guardWaitInterval = 0
	scans := 0
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		scans++
		return map[int][]string{0: {"ctr-old"}}, true
	}
	err := ps.guardDeviceAllocation([]int{0}, "pod-a", "")
	if err == nil || !strings.Contains(err.Error(), "already mounted") {
		t.Fatalf("expected occupied device error after bounded wait, got %v", err)
	}
	if scans != 3 {
		t.Fatalf("expected bounded holder scans, got %d", scans)
	}
	if len(ps.reservations) != 0 {
		t.Fatalf("timed out allocation must not create a reservation: %+v", ps.reservations)
	}
}

func TestGuardDeviceAllocationDoesNotWaitForReservation(t *testing.T) {
	ps := setupGuardTest(t)
	guardWaitRetries = 4
	guardWaitInterval = 0
	setGuardActivePods("pod-b")
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", "1"); err != nil {
		t.Fatalf("free device rejected: %v", err)
	}
	scans := 0
	freshDeviceHolders = func([]int) (map[int][]string, bool) {
		scans++
		return nil, true
	}
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", "1"); err == nil ||
		!strings.Contains(err.Error(), "reserved") {
		t.Fatalf("expected reservation conflict, got %v", err)
	}
	if scans != 1 {
		t.Fatalf("reservation conflict must not retry holder scans, got %d", scans)
	}
}

func TestGuardDeviceAllocationRejectsUnknownOccupancy(t *testing.T) {
	ps := setupGuardTest(t)
	freshDeviceHolders = func([]int) (map[int][]string, bool) { return nil, false }
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err == nil ||
		!strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("expect readiness error, got %v", err)
	}
}

func TestGuardDeviceAllocationConcurrent(t *testing.T) {
	ps := setupGuardTest(t)
	setGuardActivePods("pod-a", "pod-b")
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, uid := range []types.UID{"pod-a", "pod-b"} {
		wg.Add(1)
		go func(uid types.UID) {
			defer wg.Done()
			results <- ps.guardDeviceAllocation([]int{0}, uid, "")
		}(uid)
	}
	wg.Wait()
	close(results)
	succeeded := 0
	rejected := 0
	for err := range results {
		if err == nil {
			succeeded++
		} else {
			rejected++
		}
	}
	if succeeded != 1 || rejected != 1 {
		t.Fatalf("expect one success and one rejection, got %d/%d", succeeded, rejected)
	}
}

func TestGuardReservationLifecycle(t *testing.T) {
	ps := setupGuardTest(t)
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err != nil {
		t.Fatalf("free device rejected: %v", err)
	}
	reservation := ps.reservations[0]
	reservation.expiresAt = time.Now().Add(-time.Hour)
	ps.reservations[0] = reservation

	setGuardActivePods("pod-a")
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", ""); err == nil {
		t.Fatal("reservation for an active pod must not expire")
	}

	reservation.expiresAt = time.Now().Add(time.Minute)
	ps.reservations[0] = reservation
	activePodUIDs = func(*PluginServer, bool) ([]types.UID, bool) { return nil, false }
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", ""); err == nil {
		t.Fatal("unknown pod state must keep the reservation until TTL expires")
	}

	reservation = ps.reservations[0]
	reservation.expiresAt = time.Now().Add(-time.Hour)
	ps.reservations[0] = reservation
	setGuardActivePods()
	activePodUIDs = func(*PluginServer, bool) ([]types.UID, bool) { return guardActivePods, true }
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", ""); err != nil {
		t.Fatalf("expired reservation for a deleted pod was not reclaimed: %v", err)
	}
}

func TestGuardReservationReleasedWhenPodDeleted(t *testing.T) {
	ps := setupGuardTest(t)
	setGuardActivePods("pod-a")
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", ""); err != nil {
		t.Fatalf("free device rejected: %v", err)
	}
	if !ps.reservations[0].expiresAt.After(time.Now()) {
		t.Fatal("reservation should still be within TTL")
	}

	setGuardActivePods()
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", ""); err != nil {
		t.Fatalf("reservation of a deleted pod blocked device reuse: %v", err)
	}
	if current := ps.reservations[0]; current.podUID != "pod-b" {
		t.Fatalf("device was not reserved by the new pod: %+v", current)
	}
}

func TestGuardWholeNodeAllocationDoesNotReserve(t *testing.T) {
	ps := setupGuardTest(t)
	if err := ps.guardDeviceAllocation([]int{0, 1, 2, 3, 4, 5, 6, 7}, "", ""); err != nil {
		t.Fatalf("whole-node allocation rejected: %v", err)
	}
	if len(ps.reservations) != 0 {
		t.Fatalf("whole-node allocation must not leave reservations: %+v", ps.reservations)
	}
	setGuardActivePods("pod-a")
	if err := ps.guardDeviceAllocation([]int{0}, "pod-b", ""); err != nil {
		t.Fatalf("device blocked after whole-node allocation ended: %v", err)
	}
	if ps.reservations[0].podUID != "pod-b" {
		t.Fatalf("single-card pod did not reserve the device: %+v", ps.reservations)
	}
}

func TestGuardDistinguishesContainerFromRetry(t *testing.T) {
	ps := setupGuardTest(t)
	setGuardActivePods("pod-a")
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", "0"); err != nil {
		t.Fatalf("free device rejected: %v", err)
	}
	if err := ps.guardDeviceAllocation([]int{0}, "pod-a", "0"); err != nil {
		t.Fatalf("retry of the same container must pass: %v", err)
	}
	err := ps.guardDeviceAllocation([]int{0}, "pod-a", "0,1")
	if err == nil || !strings.Contains(err.Error(), "another container") {
		t.Fatalf("second container of the same pod must be rejected, got %v", err)
	}
}

func TestConsumedPodsAreDroppedFromCandidates(t *testing.T) {
	ps := setupGuardTest(t)
	pods := []v1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Name: "pod-a", UID: "uid-a"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "pod-b", UID: "uid-b"}},
	}
	ps.markPodConsumed("uid-a")
	kept := ps.dropConsumedPods(pods)
	if len(kept) != 1 || kept[0].Name != "pod-b" {
		t.Fatalf("consumed pod must not be handed out again: %+v", kept)
	}
	ps.unmarkPodConsumed("uid-a")
	if kept = ps.dropConsumedPods(pods); len(kept) != 2 {
		t.Fatalf("rolled back pod must become a candidate again: %+v", kept)
	}
}
