package boot

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
)

var WithoutKind = withoutKind

func withoutKind(t *testing.T, kind string) {
	t.Helper()
	whole := slices.Clone(entries)
	left := make([]entry, 0, len(whole))
	for _, e := range whole {
		if string(e.kind) != kind {
			left = append(left, e)
		}
	}
	if len(left) == len(whole) {
		t.Fatalf("this build holds no %s provider to leave out; it holds %v", kind, Kinds())
	}
	entries = left
	t.Cleanup(func() { entries = whole })
}

func TestOnlyThePodProvidersKindIsAPodsKind(t *testing.T) {
	others := []identity.Kind{"", "google", "github"}
	if !IsPodKind("kubernetes") {
		t.Fatal("IsPodKind(kubernetes) is false in the whole build, want true")
	}
	for _, kind := range others {
		if IsPodKind(kind) {
			t.Errorf("IsPodKind(%q) is true in the whole build, want true for kubernetes alone", kind)
		}
	}
	withoutKind(t, "kubernetes")
	for _, kind := range append(others, "kubernetes") {
		if IsPodKind(kind) {
			t.Errorf("IsPodKind(%q) is true without the kubernetes provider, want false for every kind", kind)
		}
	}
}
