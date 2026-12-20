package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tree the tests here drive: a root whose architect has written its spec, and the children
// it filed under that root before the gate opened.
const (
	cfRoot   = "LEGION-1"
	cfFirst  = "LEGION-2"
	cfSecond = "LEGION-3"
)

// seedMirrorChild writes what Dispatch says of a child — its status, its parent and, in order,
// the keys it waits on — as a listing of the project writes it (blockers.Observed). Its sequence
// is 1, as seedMirror's is, so a later event of the same key wins the row's fence.
func seedMirrorChild(t *testing.T, pool *pgxpool.Pool, key, status, parent string, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed the mirror of %s: %v", key, err)
		}
	})
}

// cfTree seeds cfRoot as a running tree whose architect holds the slot at admitted, its design
// gate registered at version 1 and not yet approved, and returns the admission of this cap.
func cfTree(t *testing.T, pool *pgxpool.Pool, cap int) *Admission {
	t.Helper()
	seedSlotted(t, pool, cfRoot, "A")
	seedMirror(t, pool, cfRoot, "in_progress")
	seedGate(t, pool, record.DesignGate{Issue: cfRoot, ArtifactID: "artifact-1", LatestVersion: 1})
	return quiet(t, cap)
}

// openGate applies a person's approval of the root's spec, the fact that opens its design gate.
func openGate(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	applyFact(t, pool, admission, id, intake.DispatchArtifact{Key: cfRoot, ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: reviewedAt}, Actor: alice})
}

// releaseChild applies the todo event the architect's release_children makes for a child of
// parent, which is how a child enters its tree.
func releaseChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent string, seq int64) {
	t.Helper()
	applyMirrored(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: "todo", Title: key, Parent: parent, Rank: key}, admission.engine)
}

// moveChild applies a person's or an architect's move of key to status.
func moveChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent, status string, seq int64) {
	t.Helper()
	applyMirrored(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: key}, admission.engine)
}

// blockedNow is what the daemon reports under admission.blocked, read exactly as a controller
// tick notice carries it.
func blockedNow(t *testing.T, pool *pgxpool.Pool, admission *Admission) []record.BlockedIssue {
	t.Helper()
	var blocked []record.BlockedIssue
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read what is blocked: %v", err)
		}
		blocked = read.blocked
	})
	return blocked
}

// A root whose gate opens with a Dispatch child it filed and has not released starts its own
// first phase at the gate's opening: an open child holds no start of its parent, and only the
// parent's close waits for its children. No children-first notice is told.
func TestARootWithAnOpenChildStartsPlanningAtItsGatesOpening(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)

	openGate(t, pool, admission, "gate-approved")

	if root := issue(t, pool, cfRoot); root.Phase != phase.Planning {
		t.Fatalf("the root at its gate's opening with an open child = %s, want planning", root.Phase)
	}
	if told := gateNotices(t, pool, cfRoot, record.NoticeKind("children-first")); len(told) != 0 {
		t.Fatalf("children-first notices = %+v, want none", told)
	}
	if blocked := blockedNow(t, pool, admission); len(blocked) != 0 {
		t.Fatalf("blocked = %+v, want nothing: an open child blocks no parent", blocked)
	}
}

// A root with no Dispatch children at all starts planning at its gate's opening, on the slot it
// holds: the control for the open child above.
func TestARootWithNoChildrenStartsPlanningAtItsGatesOpening(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)

	openGate(t, pool, admission, "gate-approved")

	if got := issue(t, pool, cfRoot); got.Phase != phase.Planning {
		t.Fatalf("a childless root at its gate's opening = %#v, want it planning", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
}
