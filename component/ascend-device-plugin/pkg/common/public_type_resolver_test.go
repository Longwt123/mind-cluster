package common

import (
	"testing"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestResolvePublicDeviceTypeDefaultsToIdentity(t *testing.T) {
	original := publicTypeResolver
	t.Cleanup(func() { publicTypeResolver = original })
	publicTypeResolver = nil

	if got := ResolvePublicDeviceType("Ascend910"); got != "Ascend910" {
		t.Fatalf("expect identity, got %q", got)
	}
}

func TestPublicTypeResolverAppliesToPodAllocation(t *testing.T) {
	original := publicTypeResolver
	t.Cleanup(func() { publicTypeResolver = original })
	SetPublicTypeResolver(func(string) string { return "ascend-1980" })

	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
			"huawei.com/ascend-1980": "Ascend1980-3",
		}},
		Spec: v1.PodSpec{Containers: []v1.Container{{
			Resources: v1.ResourceRequirements{Limits: v1.ResourceList{
				"huawei.com/ascend-1980": resource.MustParse("1"),
			}},
		}}},
	}

	annotation, err := GetPodAnnotationByDeviceType(pod, "Ascend910")
	if err != nil || annotation != "Ascend1980-3" {
		t.Fatalf("unexpected annotation %q, err=%v", annotation, err)
	}
	if !isAscendAssignedPod(pod, "Ascend910") {
		t.Fatal("customized device annotation was not recognized")
	}
	if got := getNPUResourceNumOfPod(pod, "Ascend910"); got != 1 {
		t.Fatalf("expect one NPU, got %d", got)
	}
}
