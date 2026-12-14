package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// approvalSpec is the primary document of stepRoot's issue in these tests.
const approvalSpec = "spec-208"

// specRead is the approval seed's read of stepRoot's spec from Dispatch, approved at approved, 0
// for a read that found no person's approval.
func specRead(root record.Issue, approved int) intake.ApprovalRead {
	return intake.ApprovalRead{Root: root.Key, Generation: root.Generation, Documents: []intake.ApprovalDocument{{
		Step: record.DesignStepSpec, ArtifactID: approvalSpec, ApprovedVersion: approved,
		Mark: record.EventMark{Seq: int64(10 + approved)}, Actor: approvalReviewer}}}
}

// pastThePlanner is a root whose one task x is `planner implementer`, after its planner has run
// and passed under engine. The planner starts before any approval, and its start queues no read of
// Dispatch's approval.
func pastThePlanner(t *testing.T, engine *Engine) (*pgxpool.Pool, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation, keyedTask{id: "x", steps: []string{"planner", "implementer"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	if starts := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(starts) != 1 {
		t.Fatalf("the planner's starts = %+v, want one: a planner runs before any approval", starts)
	}
	if seeds := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindApprovalSeed)); len(seeds) != 0 {
		t.Fatalf("the planner's start queued %d approval seeds, want none: only an implementation step waits", len(seeds))
	}
	taskMoves(t, pool, engine, root.Key, "x", TriggerPlannerCompleted, "")
	return pool, root
}

// Where the project requires approval of the spec, the implementer's step waits for approval and
// queues the approval seed, which reads Dispatch. The record's cache of Dispatch's approval starts
// nothing: a cached approval, and a live approval event, leave the step waiting for the seed's own
// read. A read that finds no person's approval leaves it waiting; a read that finds one starts it.
// Where the project requires no approval, the implementer starts as the planner passes, and nothing
// reads Dispatch (the control).
func TestAnImplementationStepWaitsForDispatchsApprovalAlone(t *testing.T) {
	t.Parallel()
	t.Run("approval required", func(t *testing.T) {
		t.Parallel()
		engine := approvalEngine([]record.DesignStep{record.DesignStepSpec})
		pool, root := pastThePlanner(t, engine)
		waits := func(when string) {
			t.Helper()
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(2), record.StepWaitApproval)
			assertNothingStarted(t, pool, root.Key, "x", stepPlace(2))
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
				t.Fatalf("%s the implementer's starts = %+v, want none", when, starts)
			}
		}
		waits("before any read")
		if seeds := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindApprovalSeed)); len(seeds) != 1 {
			t.Fatalf("the implementation step queued %d approval seeds, want one", len(seeds))
		}

		seedApproval(t, pool, root.Key, record.DesignStepSpec, approvalSpec, 3)
		applyMirrored(t, pool, engine, "spec-approved-3", intake.DispatchArtifact{Key: root.Key, ArtifactID: approvalSpec,
			Kind: intake.DispatchArtifactApproved, Version: 3, Mark: record.EventMark{Seq: 13}, Actor: approvalReviewer})
		waits("with the approval cached and a live approval applied,")

		applyMirrored(t, pool, engine, "seed-read-none", specRead(root, 0))
		waits("after a read that found no approval,")

		applyMirrored(t, pool, engine, "seed-read-3", specRead(root, 3))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "x", stepPlace(2), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "x")
	})
	t.Run("approval not required", func(t *testing.T) {
		t.Parallel()
		engine := approvalEngine(nil)
		pool, root := pastThePlanner(t, engine)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(2), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "x")
		if seeds := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindApprovalSeed)); len(seeds) != 0 {
			t.Fatalf("a project that requires no approval queued %d approval seeds, want none", len(seeds))
		}
	})
}

// The approval seed's read is an obligation with one absolute deadline: when Dispatch has not
// answered it by then, the daemon applies intake.ApprovalUnread, and the root's architect is told,
// in one notice, which task waits, on which document, and since when it could not be read. The
// task keeps waiting: an unread approval starts nothing.
func TestAnUnreadApprovalTellsTheArchitectByItsDeadline(t *testing.T) {
	t.Parallel()
	engine := approvalEngine([]record.DesignStep{record.DesignStepSpec})
	pool, root := pastThePlanner(t, engine)
	deadline := time.Date(2026, 9, 23, 0, 30, 0, 0, time.UTC)

	applyMirrored(t, pool, engine, "seed-unread", intake.ApprovalUnread{Root: root.Key, Generation: root.Generation,
		Deadline: deadline, Reason: "dispatch: context deadline exceeded"})

	notices := noticesOf(t, pool, root.Key, "approval-unread")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("the approval-unread notices = %+v, want one, to the root's architect", notices)
	}
	for _, want := range []string{"x", "spec", deadline.Format(time.RFC3339), "context deadline exceeded"} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Fatalf("the notice says %q, want it to name %q", notices[0].Reason, want)
		}
	}
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(2), record.StepWaitApproval)
	assertNothingStarted(t, pool, root.Key, "x", stepPlace(2))
}
