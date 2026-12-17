package server

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"k8s.io/kubelet/pkg/apis/podresources/v1alpha1"
)

type strictPodResourcesClient struct {
	resp *v1alpha1.ListPodResourcesResponse
	err  error
}

func (c *strictPodResourcesClient) List(context.Context, *v1alpha1.ListPodResourcesRequest,
	...grpc.CallOption) (*v1alpha1.ListPodResourcesResponse, error) {
	return c.resp, c.err
}

func TestStrictPodResourcesAcceptsExplicitResource(t *testing.T) {
	client := &strictPodResourcesClient{resp: &v1alpha1.ListPodResourcesResponse{
		PodResources: []*v1alpha1.PodResources{{
			Name: "pod-a", Namespace: "test", Containers: []*v1alpha1.ContainerResources{{
				Devices: []*v1alpha1.ContainerDevices{{ResourceName: "huawei.com/ascend-1980", DeviceIds: []string{"Ascend1980-0"}}},
			}},
		}},
	}}
	pr := &PodResource{conn: &grpc.ClientConn{}, client: client}
	resources, err := pr.assemblePodResourceForResources(map[string]struct{}{"huawei.com/ascend-1980": {}})
	if err != nil || resources["test_pod-a"].DeviceIds[0] != "Ascend1980-0" ||
		resources["test_pod-a"].ContainerCount != 1 {
		t.Fatalf("explicit public resource was not recovered: %v, %v", resources, err)
	}
}

func TestStrictPodResourcesCountsAllocatedContainers(t *testing.T) {
	client := &strictPodResourcesClient{resp: &v1alpha1.ListPodResourcesResponse{
		PodResources: []*v1alpha1.PodResources{{
			Name: "pod-a", Namespace: "test", Containers: []*v1alpha1.ContainerResources{
				{Devices: []*v1alpha1.ContainerDevices{{ResourceName: "huawei.com/ascend-1980", DeviceIds: []string{"Ascend1980-0"}}}},
				{Devices: []*v1alpha1.ContainerDevices{{ResourceName: "huawei.com/ascend-1980", DeviceIds: []string{"Ascend1980-1"}}}},
			},
		}},
	}}
	pr := &PodResource{conn: &grpc.ClientConn{}, client: client}
	resources, err := pr.assemblePodResourceForResources(map[string]struct{}{"huawei.com/ascend-1980": {}})
	if err != nil || resources["test_pod-a"].ContainerCount != 2 {
		t.Fatalf("wrong allocated container count: %v, %v", resources, err)
	}
}

func TestStrictPodResourcesRejectIncompleteEntries(t *testing.T) {
	validResources := map[string]struct{}{"huawei.com/ascend-1980": {}}
	tests := []struct {
		name string
		resp *v1alpha1.ListPodResourcesResponse
	}{
		{name: "nil pod", resp: &v1alpha1.ListPodResourcesResponse{PodResources: []*v1alpha1.PodResources{nil}}},
		{name: "invalid pod name", resp: &v1alpha1.ListPodResourcesResponse{PodResources: []*v1alpha1.PodResources{{
			Name: "INVALID", Namespace: "test",
		}}}},
		{name: "empty device list", resp: &v1alpha1.ListPodResourcesResponse{PodResources: []*v1alpha1.PodResources{{
			Name: "pod-a", Namespace: "test", Containers: []*v1alpha1.ContainerResources{{
				Devices: []*v1alpha1.ContainerDevices{{ResourceName: "huawei.com/ascend-1980"}},
			}},
		}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := &PodResource{conn: &grpc.ClientConn{}, client: &strictPodResourcesClient{resp: tt.resp}}
			if _, err := pr.assemblePodResourceForResources(validResources); err == nil {
				t.Fatal("strict recovery accepted an incomplete pod resources snapshot")
			}
		})
	}
}

func TestStrictPodResourcesReturnsListError(t *testing.T) {
	pr := &PodResource{conn: &grpc.ClientConn{}, client: &strictPodResourcesClient{err: errors.New("list failed")}}
	if _, err := pr.assemblePodResourceForResources(map[string]struct{}{"huawei.com/ascend-1980": {}}); err == nil {
		t.Fatal("strict recovery ignored a list error")
	}
}
