package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func lateRelease(t *testing.T) (*Admission, map[string]heldSummary) {
	t.Helper()
	pool := migratedPool(t)
	admission := New(record.NewStore(), nil, 1, testProject, nil)
	admission.holdDeferred(map[string]intake.DispatchIssue{
		"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5},
		"LEGION-2": {Key: "LEGION-2", Status: "todo", Seq: 5},
	}, 10)
	position := givenUpSnapshotPosition(t, pool, admission)
	var releasing map[string]heldSummary
	inTx(t, pool, func(tx pgx.Tx) {
		var replay []intake.DispatchIssue
		var err error
		releasing, replay, err = admission.prepareHoldRelease(t.Context(), tx, position)
		if err != nil || len(replay) != 2 {
			t.Fatalf("confirmed release will apply %d snapshots, error %v, want both", len(replay), err)
		}
	})
	if len(releasing) != 2 {
		t.Fatalf("the release at the target takes %d holds, want both", len(releasing))
	}
	return admission, releasing
}

func stillHeld(admission *Admission) map[string]intake.DispatchIssue {
	admission.mu.Lock()
	defer admission.mu.Unlock()
	held := make(map[string]intake.DispatchIssue, len(admission.pending))
	for key, hold := range admission.pending {
		held[key] = hold.summary
	}
	return held
}

func TestAReleaseClearsOnlyTheHoldsItApplied(t *testing.T) {
	t.Parallel()
	admission, releasing := lateRelease(t)
	admission.refreshHeldSummary(intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7})

	admission.clearReleased(releasing)
	held := stillHeld(admission)
	if got, ok := held["LEGION-1"]; !ok || got.Seq != 7 || got.Status != "backlog" {
		t.Errorf("LEGION-1 held %t at seq %d, status %q; want it held at its refreshed summary, seq 7: the release applied seq 5", ok, got.Seq, got.Status)
	}
	if got, ok := held["LEGION-2"]; ok {
		t.Errorf("LEGION-2 held = %+v, want it cleared: the release applied its summary", got)
	}
}

func TestAReholdSinceTheReleaseStaysHeld(t *testing.T) {
	t.Parallel()
	admission, releasing := lateRelease(t)
	admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5}}, 20)

	admission.clearReleased(releasing)
	held := stillHeld(admission)
	if _, ok := held["LEGION-1"]; !ok {
		t.Errorf("LEGION-1 is not held, want it held: a Reconcile held it again after the release took its snapshot")
	}
	if got, ok := held["LEGION-2"]; ok {
		t.Errorf("LEGION-2 held = %+v, want it cleared: the release applied its summary", got)
	}
}
