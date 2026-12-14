package duplicatedetector

import (
	"context"
	"errors"
	"testing"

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
		t.Fatalf("expect one scan per query, got %d total calls", client.calls)
	}

	client.containers = nil
	holders, ready = DeviceHolders([]int{0})
	if !ready || len(holders[0]) != 0 {
		t.Fatalf("stale holder survived refresh: holders=%v ready=%v", holders, ready)
	}
}
