package sandboxmove

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func inPlaceCluster(t *testing.T) (Kubernetes, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(), map[schema.GroupVersionResource]string{sandboxGVR: "SandboxList"})
	return Kubernetes{Project: "infra", Namespace: "legion", Config: &rest.Config{}, Core: fake.NewSimpleClientset().CoreV1(), Dynamic: dyn, InPlace: true}, dyn
}

// The release under the Sandbox runtime moves in place: it needs no copy image, since it tars each
// disk in its running pod, but an image it names must be pinned. The control is the same cluster
// out of place, which refuses the missing image.
func TestTheInPlaceMoveNeedsNoCopyImageAndRefusesAnUnpinnedOne(t *testing.T) {
	t.Parallel()
	k, _ := inPlaceCluster(t)
	if err := k.Check(); err != nil {
		t.Fatalf("Check in place with no image = %v", err)
	}
	k.Image = "example.com/copy:latest"
	if err := k.Check(); err == nil {
		t.Fatal("Check in place passed an image pinned by no digest")
	}
	k.Image, k.InPlace = "", false
	if err := k.Check(); err == nil {
		t.Fatal("Check out of place passed with no copy image")
	}
}

// In place, the fence suspends nothing, since the release stopped the pod's claims; a Sandbox with
// no running pod and no kept disk has no disk to save; and a kept disk with no pod needs the copy
// image the release did not name.
func TestTheInPlaceMoveSuspendsNothingAndSavesNoDiskThatWentWithItsPod(t *testing.T) {
	t.Parallel()
	k, dyn := inPlaceCluster(t)
	ephemeral := Sandbox{Name: "legion-infra-12", UID: "uid-12", Kind: KindIssue, Issue: "INFRA-12"}
	if err := k.Fence(context.Background(), ephemeral); err != nil {
		t.Fatalf("Fence in place = %v", err)
	}
	if actions := dyn.Actions(); len(actions) != 0 {
		t.Fatalf("Fence in place acted on the Sandbox: %v", actions)
	}
	var out bytes.Buffer
	if err := k.Copy(context.Background(), ephemeral, "legion-move-uid-12", IssuePaths, &out); !errors.Is(err, ErrNoDisk) {
		t.Fatalf("Copy in place of a Sandbox with no pod and no kept disk = %v, want ErrNoDisk", err)
	}
	kept := ephemeral
	kept.Claim = "issue-legion-infra-12"
	if err := k.Copy(context.Background(), kept, "legion-move-uid-12", IssuePaths, &out); err == nil || !strings.Contains(err.Error(), "no copy image") {
		t.Fatalf("Copy in place of a kept disk with no pod = %v, want the missing copy image", err)
	}
}
