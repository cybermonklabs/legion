package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge forward asked of the owner that a move withdraws is an ask that ended: on
// `implementer:owner acceptance:owner`, the ask made at the owner's implementation step
// (record.MergeForward.Own) is owed by nobody once the owner's report of step 1 moves the task to
// its acceptance, where the merge comes next, so the move tells the owner that the merge is no
// longer its work and marks the ask withdrawn (withdrawUnowed). From that write on the record
// holds no merge forward asked of the owner (record.OwnerActsForMerge), so the owner's slot holds
// its own App again, the review App its acceptance acts as, and the owner-step of that acceptance,
// which the same move queued, is told. The move queues exactly one write of the slot back to the
// owner's own App: the end of step 1's (restoreEndedOwner), which acted as the implement App. The
// withdrawal queues none of its own, since the ask it ends was already owed by nobody where the
// task then stands (ownerMergeWritten reads record.MergeForwardOwedAt there); the one write still
// lands on the owner's own App, as the record answers it no open ask. The catch-up of a launch that
// was not told the ask names no ask.
//
// The control: a withdrawn ask read as open (record.PullRequest.MergeForwardOpen reading no
// Withdrawn) leaves the predicate true and has the catch-up name the withdrawn ask as still open.
func TestAWithdrawnMergeForwardAskedOfTheOwnerIsAnEndOfIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "acceptance:owner")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
	pr := recordedPR(t, pool, root.Key)
	pr.MergeForward = &record.MergeForward{Head: pr.HeadSHA, Base: "main", Role: claim.RoleImplementer, Phase: phase.Implementing, Own: true,
		Agent: owner, Why: record.ConflictCheckNotGreen, AskedAt: stepClock}
	seedPR(t, pool, pr)
	if asked := issueOf(t, pool, engine, root.Key); !record.OwnerActsForMerge(asked, &pr, owner) {
		t.Fatalf("%s in %s with the pull request's %+v holds no open ask of its owner: this test proves nothing", root.Key, asked.Phase, pr.MergeForward)
	}
	before := superviseRowsOf(t, pool, root.Key, "slot_credential")

	ownerReportsStep1(t, pool, engine, root.Key)
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))
	after, afterPR := issueOf(t, pool, engine, root.Key), recordedPR(t, pool, root.Key)
	if afterPR.MergeForward == nil || !afterPR.MergeForward.Withdrawn || afterPR.MergeForward.Agent != owner {
		t.Fatalf("the move into the acceptance left the ask %+v, want the owner's ask marked withdrawn: this test proves nothing", afterPR.MergeForward)
	}
	if afterPR.MergeForwardOpen() || record.OwnerActsForMerge(after, &afterPR, owner) {
		t.Fatalf("the withdrawn ask %+v reads as open (%t) and as the owner's open merge forward (%t), want neither",
			afterPR.MergeForward, afterPR.MergeForwardOpen(), record.OwnerActsForMerge(after, &afterPR, owner))
	}
	rows := superviseRowsOf(t, pool, root.Key, "slot_credential")
	if len(rows) != len(before)+1 {
		t.Fatalf("the move queued the slot_credential rows %+v over %+v, want one more: the end of step 1's", rows, before)
	}
	assertOwnersSlotCredentials(t, rows[len(before):], after)
	if told := ownerSteps(t, pool, root.Key); len(told) == 0 || told[len(told)-1].Phase != phase.Accepting {
		t.Fatalf("the owner-steps of %s = %+v, want the last one to tell the acceptance", root.Key, told)
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		untold, err := untoldMergeForward(ctx, tx, engine.store, after, 1)
		if err != nil {
			return err
		}
		if untold != nil {
			t.Errorf("the catch-up of a launch not told the ask names the withdrawn ask %+v as open, want none", untold.MergeForward)
		}
		return nil
	})
}
