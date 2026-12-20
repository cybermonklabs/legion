package podperson_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

// TestPersonOfPodHoldsItsSnapshotToThePodItVerifies: a decision passes down the reading it took,
// so the reading must be the one for this pod's account and owner. A snapshot of another account
// is ErrSnapshotMismatch, and one taken for another person is ErrOwnerChanged beside the owner the
// label now names, which the caller refuses as an operator mismatch. The control: the snapshot the
// decision would take admits the pod.
func TestPersonOfPodHoldsItsSnapshotToThePodItVerifies(t *testing.T) {
	t.Parallel()
	r := newRig()
	own := r.persons.Snapshot(cluster, session, "ada@example.com")
	if person, err := r.persons.PersonOfPodWithSnapshot(t.Context(), adaToken, adaPod(), own); err != nil || person != "ada@example.com" {
		t.Fatalf("PersonOfPodWithSnapshot(ada's own reading) = %q, %v; want ada@example.com", person, err)
	}
	other := r.persons.Snapshot(cluster, "system:serviceaccount:research:agent-session", "ada@example.com")
	if person, err := r.persons.PersonOfPodWithSnapshot(t.Context(), adaToken, adaPod(), other); !errors.Is(err, podperson.ErrSnapshotMismatch) || person != "" {
		t.Fatalf("PersonOfPodWithSnapshot(another account's reading) = %q, %v; want ErrSnapshotMismatch", person, err)
	}
	grace := r.persons.Snapshot(cluster, session, "grace@example.com")
	person, err := r.persons.PersonOfPodWithSnapshot(t.Context(), adaToken, adaPod(), grace)
	if !errors.Is(err, podperson.ErrOwnerChanged) || person != "ada@example.com" {
		t.Fatalf("PersonOfPodWithSnapshot(another person's reading) = %q, %v; want ada@example.com and ErrOwnerChanged", person, err)
	}
}
