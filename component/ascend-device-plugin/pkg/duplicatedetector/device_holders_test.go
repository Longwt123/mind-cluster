package duplicatedetector

import (
	"context"
	"errors"
	"testing"
	"time"

	"Ascend-device-plugin/pkg/duplicatedetector/cache"
	"Ascend-device-plugin/pkg/duplicatedetector/types"
)

type snapshotClient struct {
	containers map[string]*types.ContainerNPUInfo
	err        error
	calls      int
}

func (c *snapshotClient) ParseAllContainers(context.Context) (map[string]*types.ContainerNPUInfo, error) {
	c.calls++
	return c.containers, c.err
}

func (c *snapshotClient) ParseSingleContainer(context.Context, string) (*types.ContainerNPUInfo, error) {
	return nil, nil
}

func (c *snapshotClient) WatchContainerEvents(context.Context, types.EventHandler) {}

func TestDeviceHoldersReadiness(t *testing.T) {
	managerLock.Lock()
	original := manager
	manager = nil
	managerLock.Unlock()
	t.Cleanup(func() {
		managerLock.Lock()
		manager = original
		managerLock.Unlock()
	})

	if _, ready := DeviceHolders([]int{0}); ready {
		t.Fatal("nil manager must not be ready")
	}
	client := &snapshotClient{err: errors.New("CRI unavailable")}
	managerLock.Lock()
	manager = &Manager{client: client, cache: cache.NewContainerCache()}
	managerLock.Unlock()
	if _, ready := DeviceHolders([]int{0}); ready {
		t.Fatal("failed runtime scan must not be ready")
	}

	client.err = nil
	client.containers = map[string]*types.ContainerNPUInfo{
		"container-a": {ID: "container-a", Devices: []int{0}},
	}
	holders, ready := DeviceHolders([]int{0, 1})
	if !ready || len(holders[0]) != 1 || holders[0][0] != "container-a" || len(holders[1]) != 0 {
		t.Fatalf("unexpected holders=%v ready=%v", holders, ready)
	}
	if client.calls != 2 {
		t.Fatalf("expect one scan for the first successful query, got %d total calls", client.calls)
	}

	// queries inside the throttle window reuse the snapshot instead of rescanning the runtime
	client.containers = nil
	holders, ready = DeviceHolders([]int{0})
	if !ready || len(holders[0]) != 1 || client.calls != 2 {
		t.Fatalf("throttled query must reuse the snapshot: holders=%v ready=%v calls=%d", holders, ready, client.calls)
	}

	managerLock.Lock()
	manager.lastRefresh = time.Time{}
	managerLock.Unlock()
	holders, ready = DeviceHolders([]int{0})
	if !ready || len(holders[0]) != 0 || client.calls != 3 {
		t.Fatalf("expired snapshot must be rescanned: holders=%v ready=%v calls=%d", holders, ready, client.calls)
	}
}

func TestDeviceHoldersFreshAlwaysRescans(t *testing.T) {
	managerLock.Lock()
	original := manager
	manager = nil
	managerLock.Unlock()
	t.Cleanup(func() {
		managerLock.Lock()
		manager = original
		managerLock.Unlock()
	})

	client := &snapshotClient{containers: map[string]*types.ContainerNPUInfo{
		"container-a": {ID: "container-a", Devices: []int{0}},
	}}
	managerLock.Lock()
	manager = &Manager{client: client, cache: cache.NewContainerCache()}
	managerLock.Unlock()
	if holders, ready := DeviceHolders([]int{0}); !ready || len(holders[0]) != 1 || client.calls != 1 {
		t.Fatalf("initial scan failed: holders=%v ready=%v calls=%d", holders, ready, client.calls)
	}

	client.containers = map[string]*types.ContainerNPUInfo{
		"container-b": {ID: "container-b", Devices: []int{0}},
	}
	holders, ready := DeviceHoldersFresh([]int{0})
	if !ready || len(holders[0]) != 1 || holders[0][0] != "container-b" || client.calls != 2 {
		t.Fatalf("fresh query must rescan runtime: holders=%v ready=%v calls=%d", holders, ready, client.calls)
	}

	client.containers = map[string]*types.ContainerNPUInfo{}
	holders, ready = DeviceHoldersFresh([]int{0})
	if !ready || len(holders[0]) != 0 || client.calls != 3 {
		t.Fatalf("fresh query must not reuse stale holders: holders=%v ready=%v calls=%d", holders, ready, client.calls)
	}
}
