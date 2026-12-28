package admit

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	acHeldTask   = "Continue LEGION-300. Issue: LEGION-300. Phase: implementing."
	acHeldReason = "a review asked for changes, while these Dispatch children of LEGION-300 were open: LEGION-301 (backlog)"
)

func TestTheTickNamesAWaitingParentBlockedByItsOpenChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	spWaiting(t, pool, spParent, phase.Implementing, acHeldTask, acHeldReason, nil)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)
	seedMirrorChild(t, pool, "LEGION-302", "done", spParent)

	var held []record.HeldIssue
	var blocked []record.BlockedIssue
	inTx(t, pool, func(tx pgx.Tx) {
		reading, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read the tick's rows: %v", err)
		}
		held, blocked = reading.held, reading.blocked
	})
	if want := []record.BlockedIssue{{Issue: spParent, BlockedBy: []string{spChild}}}; !reflect.DeepEqual(blocked, want) {
		t.Fatalf("the tick's blocked list = %+v, want %+v: the waiting parent with its one open child", blocked, want)
	}
	want := record.HeldIssue{Issue: spParent, Reason: record.HeldAwaitingChildren, HeldBy: []string{spChild}}
	if !slices.ContainsFunc(held, func(row record.HeldIssue) bool { return reflect.DeepEqual(row, want) }) {
		t.Fatalf("the tick's held list = %+v, want %+v beside it", held, want)
	}
}

func awaitingRun(t *testing.T) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(deploymentBound(t, ""))
	registerController(t, pool)
	spWaiting(t, pool, "LEGION-950", phase.Implementing, "Continue LEGION-950. Issue: LEGION-950. Phase: implementing.",
		"a review asked for changes, while these Dispatch children of LEGION-950 were open: LEGION-951", nil)
	seedMirror(t, pool, "LEGION-950", "in_progress")
	seedClaim(t, claimStore(t, pool), "LEGION-950", "LEGION-950", claim.RoleArchitect, supervise.StateIdle)
	return pool, admission
}

func TestTheMeasureReadsAWaitingParentAsAFirstPhaseChildrenWait(t *testing.T) {
	t.Parallel()
	const (
		root  = "LEGION-950"
		child = "LEGION-951"
		other = "OTHER-9"
	)

	t.Run("a child nobody released, the line stopped", func(t *testing.T) {
		pool, admission := awaitingRun(t)
		seedMirrorChild(t, pool, child, "backlog", root)
		for pass, roots := range waitPasses(t, pool, admission, nil, root) {
			if want := []string{root}; !reflect.DeepEqual(roots, want) {
				t.Fatalf("after pass %d the controller was told of %v, want %v: a wait on a child nobody released is the tree's own work", pass+1, roots, want)
			}
		}
	})

	t.Run("a child the daemon released, the line stopped", func(t *testing.T) {
		pool, admission := awaitingRun(t)
		seedQuietChild(t, pool, root, child, "A1", phase.Implementing, "in_progress")
		takeSlot(t, pool, child)
		seedMirrorChild(t, pool, child, "in_progress", root, other)
		seedMirrorIn(t, pool, "OTHER", other, "in_progress")
		seedClaim(t, claimStore(t, pool), root, child, claim.RoleImplementer, supervise.StateIdle)
		for pass, roots := range waitPasses(t, pool, admission, []string{child}, root, child) {
			if roots != nil {
				t.Fatalf("pass %d told the controller of %v, want nothing: %s waits on a child the daemon released, and that child waits on %s",
					pass+1, roots, root, other)
			}
		}
		if got := issue(t, pool, root); got.Phase != phase.AwaitingChildren {
			t.Fatalf("%s after the passes = %s, want it waiting still on its released child", root, got.Phase)
		}
	})
}

func TestARestartBetweenTheMoveAndTheReturnChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	given := "Continue LEGION-300. Issue: LEGION-300. Phase: implementing. Reason: a review asked for changes."
	spSeedParent(t, pool, spParent, phase.Implementing, true, nil)
	seedPullRequest(t, pool, spParent, 42, record.PullRequestOpen)
	seedStandingEntry(t, pool, record.PhaseRow{Issue: spParent, Role: claim.RoleImplementer, Claim: "implementer"}, 3, given, fixedNow.Add(-time.Hour))
	seedMirrorChild(t, pool, spChild, "backlog", spParent)

	spPass(t, pool, quiet(t, 2))
	moved := issue(t, pool, spParent)
	if moved.Phase != phase.AwaitingChildren || moved.ChildrenWait == nil || moved.ChildrenWait.Task != given {
		t.Fatalf("the parent after the move = phase %s, held start %+v; want awaiting_children holding implementing on %q", moved.Phase, moved.ChildrenWait, given)
	}

	restarted := quiet(t, 2)
	spPass(t, pool, restarted)
	if again := issue(t, pool, spParent); again.Phase != phase.AwaitingChildren || !sameHeldStart(again.ChildrenWait, moved.ChildrenWait) ||
		again.ChildrenWaitedAt == nil || !again.ChildrenWaitedAt.Equal(*moved.ChildrenWaitedAt) {
		t.Fatalf("the parent after the restarted daemon's first pass = %+v, want it waiting still as the move wrote it, %+v", again, moved)
	}

	spMirror(t, pool, spChild, "done", spParent, 2)
	spPass(t, pool, restarted)
	back := issue(t, pool, spParent)
	if back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("the parent after its child is done = phase %s, held start %+v; want implementing with nothing held", back.Phase, back.ChildrenWait)
	}
	starts := startsOf(t, pool, spParent)
	if len(starts) != 1 || starts[0].role != claim.RoleImplementer || !strings.HasPrefix(starts[0].task, given) {
		t.Fatalf("starts of %s = %+v, want the implementer's on the task it held", spParent, starts)
	}
}

func sameHeldStart(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}
