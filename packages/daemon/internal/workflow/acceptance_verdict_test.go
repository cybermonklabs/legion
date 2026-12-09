package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// freshAgentAccepting is the root LEGION-208 on implementer reviewer acceptance, with its open
// pull request #42, moved by the review's approval into accepting, step 3, which the fresh agent
// of acceptance does: the move started that agent's claim.
func freshAgentAccepting(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Reviewing)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, nil, "implementer", "reviewer", "acceptance")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.markRunStarted(ctx, tx, root)
	})
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleAcceptance); len(starts) != 1 {
		t.Fatalf("the move into accepting wrote %d starts of the fresh agent of acceptance, want one", len(starts))
	}
	return root
}

// acceptanceVerdict is the fresh agent of acceptance's completion of its step of key with verdict,
// under the claim and at the entry its stored run's start wrote, reading stepHead, as the route
// hands it to the engine: no handoff record, since accepting has none.
func acceptanceVerdict(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, verdict string) intake.HandoffComplete {
	t.Helper()
	run := roleEntryOf(t, pool, engine, key, claim.RoleAcceptance)
	return intake.HandoffComplete{Issue: key, Task: run.Ref.Task().String(), Role: claim.RoleAcceptance,
		Claim: run.Claim, Generation: run.Ref.Generation(), Entry: run.Entry.Entry,
		Summary: "The rollback path is not in the change.", Commit: stepHead, Verdict: verdict}
}

// The fresh agent of acceptance ends its step by its verdict: its fail returns the work to the
// task's step of the type implementation before it, whose agent is told the report, its summary in
// its task, and its pass is the step's sign-off, which starts the retro beside the merge on B7's
// line. The control is an accepting case where no completion moves an issue at accepting: the
// issue stays at accepting whatever the verdict; and a task of the returned step that names no
// summary of the report handed to it fails the first row. The pass is the sign-off in its checks
// too: while an issue beneath is in the workflow it is refused SIGNOFF_CHILD_IN_WORKFLOW naming
// that issue, the issue stays at accepting, and the refusal leaves the report unspent, so the same
// report, applied once the issue beneath has left, starts the merge beside the retro. A fail at X
// followed by a push to Y gives the acceptance's next run a task that names the commit its run
// before read, ` Last reviewed commit: X.`; the reviewed commit cleared between runs fails that
// row. The existing no-PR fail/pass sequence and refusal of an owner's sign-off of a fresh
// acceptance stay as another row.
func TestAFreshAgentOfAcceptanceEndsByItsVerdict(t *testing.T) {
	t.Parallel()
	t.Run("the fail returns the work to step 1", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := freshAgentAccepting(t, pool, engine)
		mustTake(t, "the fresh agent's fail", applyFacts(t, pool, engine)("fail", acceptanceVerdict(t, pool, engine, root.Key, "fail")))
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
		start := lastStartOf(t, pool, root.Key, claim.RoleImplementer)
		if start.Phase != phase.Implementing {
			t.Fatalf("the implementer's start after the fail = %+v, want one in implementing", start)
		}
		if summary := "The rollback path is not in the change."; !strings.Contains(start.Task, summary) {
			t.Fatalf("the implementer's task after the fail is %q, want it to hold the report %q", start.Task, summary)
		}
	})
	t.Run("the fail at X, then a push to Y: the next run names X", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := freshAgentAccepting(t, pool, engine)
		fail := acceptanceVerdict(t, pool, engine, root.Key, "fail")
		fail.Commit = reportedCommit
		mustTake(t, "the fresh agent's fail", applyFacts(t, pool, engine)("fail", fail))
		ownerStepAgain(t, pool, engine, root.Key, "head-2")
		move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))
		if line := reviewround.CommitLabel + ": " + reportedCommit + "."; !strings.Contains(lastStartOf(t, pool, root.Key, claim.RoleAcceptance).Task, line) {
			t.Fatalf("the acceptance's next run's task = %q, want it to hold %q", lastStartOf(t, pool, root.Key, claim.RoleAcceptance).Task, line)
		}
	})
	t.Run("the pass starts the retro beside the merge", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := freshAgentAccepting(t, pool, engine)
		mustTake(t, "the fresh agent's pass", applyFacts(t, pool, engine)("pass", acceptanceVerdict(t, pool, engine, root.Key, "pass")))
		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
		if start := lastStartOf(t, pool, root.Key, claim.RoleImplementer); start.Phase != "" || start.RetroRun != root.Generation {
			t.Fatalf("the implementer's last start = %+v, want the no-phase retro of run %d", start, root.Generation)
		}
	})
	t.Run("the pass while an issue beneath is in the workflow is refused", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := freshAgentAccepting(t, pool, engine)
		seedBeneath(t, pool, "LEGION-209", root.Key, root.Key, phase.Implementing, "in_progress")
		pass := acceptanceVerdict(t, pool, engine, root.Key, "pass")
		result := applyFacts(t, pool, engine)("pass", pass)
		if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" ||
			!strings.Contains(result.Refusal.Message, "LEGION-209") || !result.Unspent {
			t.Fatalf("the fresh agent's pass with LEGION-209 beneath = %+v, want 409 SIGNOFF_CHILD_IN_WORKFLOW naming LEGION-209, unspent", result)
		}
		if processed(t, pool, "pass") {
			t.Fatal("the refused pass is marked processed, want its key left unspent")
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))
		leave(t, pool, "LEGION-209", phase.Done, "done")
		mustTake(t, "the same pass once LEGION-209 left", applyFacts(t, pool, engine)("pass", pass))
		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	})
	t.Run("no pull request: owner cannot sign off, fresh fail and pass", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := featureNoPRTask(t, "implementer", "acceptance")
		mustTake(t, "implementation", featureReport(t, pool, engine, "implemented", root.Key, "a", claim.RoleImplementer, 1, "", stepHead))
		owner, err := record.OwnerClaim(root)
		if err != nil {
			t.Fatal(err)
		}
		run := featureRun(t, pool, engine, root.Key, "a", 2)
		result := applyFacts(t, pool, engine)("wrong-sign-off", intake.SignOff{Issue: root.Key, Task: "a", By: owner, Generation: root.Generation, Commit: stepHead,
			Entry: record.StepEntry{Place: run.Ref.Place(), Starts: run.Ref.Starts()}})
		if result.Refusal == nil || result.Refusal.Code != "SIGNOFF_NOT_THE_OWNERS" {
			t.Fatalf("owner sign-off of fresh acceptance = %+v", result)
		}
		mustTake(t, "fresh fail", featureReport(t, pool, engine, "fresh-fail", root.Key, "a", claim.RoleAcceptance, 2, "fail", stepHead))
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
		mustTake(t, "new implementation", featureReport(t, pool, engine, "implemented-again", root.Key, "a", claim.RoleImplementer, 1, "", stepHead))
		// The outbox keeps one queued start of a phase worker per wait (record.Store.EnqueueStart
		// takes the undelivered one out), so the fresh agent's next run is the newest start: its
		// entry 2, naming the commit the failed run reviewed.
		starts := roleStartsOf(t, pool, root.Key, claim.RoleAcceptance)
		if len(starts) == 0 || starts[len(starts)-1].Entry != 2 || !strings.Contains(starts[len(starts)-1].Task, "Last reviewed commit: "+stepHead+".") {
			t.Fatalf("fresh acceptance next task = %+v", starts)
		}
		mustTake(t, "fresh pass", featureReport(t, pool, engine, "fresh-pass", root.Key, "a", claim.RoleAcceptance, 2, "pass", stepHead))
		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.ReportedPlace(0))
	})
}
