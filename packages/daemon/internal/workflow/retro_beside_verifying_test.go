package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merge moves the issue from merging into verifying while the retro beside the merge is open,
// and the retro goes on there: it holds neither the merge nor the close. The task of the retro is
// given again as the daemon gives a held task again, at the send of a released claim's pending
// task (the daemon's retroAfterCloseHolds) and at the outbox's start of the retro (retroHolds):
// each asks record.RetroTaskHolds of the issue as the store holds it, and the issue in verifying at
// the retro's run takes the task, so it still reaches the implementer. The start the sign-off
// queued is still queued after the merge, and the retro's report is taken while the issue verifies
// and moves nothing. Its control: RetroTaskHolds without verifying, under which the issue in
// verifying takes no retro task and the task is dropped rather than sent.
func TestARetroBesideTheMergeKeepsItsTaskWhileTheIssueVerifies(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)
	starts := retroStartsOf(supervisesSince(t, r.pool, key, 0))
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].RetroRun != 1 {
		t.Fatalf("starts of the retro at the sign-off = %+v, want the implementer's one of run 1", starts)
	}

	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	verifying := issueRecord(t, r.pool, key)
	if verifying.Phase != phase.Verifying {
		t.Fatalf("%s after its merge stands in %s, want verifying: the merge moves it there while the retro runs", key, verifying.Phase)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row after the merge = %+v, want the retro beside the merge still open", row)
	}
	if !record.RetroTaskHolds(*verifying, starts[0].RetroRun) {
		t.Fatalf("the retro's task given again while %s verifies is dropped (record.RetroTaskHolds of %s, %s at generation %d is false); "+
			"want it delivered: the retro beside the merge goes on through verifying", key, verifying.Phase, verifying.Status, verifying.Generation)
	}
	if again := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(again) != 1 || again[0].Task != starts[0].Task {
		t.Fatalf("starts of the retro after the merge = %+v, want the sign-off's one, still queued", again)
	}

	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro's report while %s verifies was refused: %+v", key, result.Refusal)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row after the report = %+v, want it ended passed by the report", row)
	}
	issueStandsIn(t, r.pool, key, phase.Verifying)
}

// A next change started while run 1's retro beside the merge is open ends that retro stopped by
// its own cause, the next change's start (endRetroAtNextChange, record.RetroEndNextChange), as a
// todo that takes the issue into a new run ends one: the change is new work of generation 2, whose
// issue takes no task of run 1's retro, so the retro does not stay open beside it until its bound.
// LEGION-208 walks into merging, which opens the retro of run 1, merges into verifying with the
// retro still open, and a check that fails after the merge starts the next change at the read an
// hour after the merge (changeDue). Generation 2 then holds no open retro of run 1, or of any run,
// and a late report of run 1's retro is refused naming its end in the cause's words. Its control:
// StartNextChange without its call of endRetroAtNextChange, under which run 1's retro is still open
// in generation 2.
func TestANextChangeEndsTheOpenRetroBesideTheMergeOfTheRunBefore(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	// The merge's base branch is what a read's basis is held to (record.CloseFacts).
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + key, Base: "main", HeadSHA: "head", Failing: []string{}})
	r.runTo(t, key, phase.Merging)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "head", MergedAt: retroOpened})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row of run 1 in verifying = %+v, want the retro beside the merge open", row)
	}

	r.at(time.Hour + time.Minute)
	r.readChecks("read-the-fail:"+key, key, 1, failing("c-after", "merge-42"))
	if changed := issueRecord(t, r.pool, key); changed.Generation != 2 || changed.NextChange != 2 {
		t.Fatalf("%s after the read of the failed check = generation %d, next change %d; want the next change, generation 2", key,
			changed.Generation, changed.NextChange)
	}
	row, found := runRetroOf(t, r.pool, key, 1)
	if !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndNextChange {
		t.Fatalf("the run_retros row of run 1 after the next change = %+v (found %t), want its retro ended stopped by %q", row, found, record.RetroEndNextChange)
	}
	for _, run := range runRetrosOf(t, r.pool, key) {
		if run.open() {
			t.Fatalf("the run_retros rows of %s in generation 2 = %+v, want no open retro", key, runRetrosOf(t, r.pool, key))
		}
	}
	const words = "when a next change of the issue started"
	if result := r.report(t, key, 1); refusalCode(result) != "RETRO_NOT_OPEN" || !strings.Contains(result.Refusal.Message, words) {
		t.Fatalf("a late report of run 1's retro after the next change = %+v, want RETRO_NOT_OPEN naming its end %q", result.Refusal, words)
	}
}

// A task of one run stopped by its owner at its merge while the retro beside the merge is open,
// and started again at its first step by a later version of the plan (startAtFirstStep), leaves
// merging for its steps as a move back out of merging does: the retro beside the merge ends
// stopped, as a return (endRetroAtReturn), and nothing of it stays queued. LEGION-208 walks
// version 1 (`implementer reviewer`) on the line of the retro beside the merge into merging, which
// starts the merger and opens the retro; the owner's stop holds it from merging with its task
// stopped at its merge and the retro still open; version 2 (`implementer tester`) starts task a
// again in implementing. Its control: startAtFirstStep without its call of endRetroAtReturn, under
// which the retro stays open after the restart.
func TestALaterVersionRestartingATaskStoppedInMergingEndsItsRetroAsAReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	issueStandsIn(t, pool, key, phase.Merging)
	if row, found := runRetroOf(t, pool, key, gen); !found || !row.open() {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open", key, row, found)
	}

	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop of task a at its merge was refused: %+v", result.Refusal)
	}
	if stopped := issueRecord(t, pool, key); stopped.Phase != phase.Held || stopped.Hold == nil || stopped.Hold.From != phase.Merging {
		t.Fatalf("%s after the stop stands in %s with hold %+v, want held from merging", key, stopped.Phase, stopped.Hold)
	}
	if row, _ := runRetroOf(t, pool, key, gen); !row.open() {
		t.Fatalf("the run_retros row after the stop = %+v, want the retro still open: a stop at the merge moves no work back", row)
	}

	mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "tester"))))
	issueStandsIn(t, pool, key, phase.Implementing)
	if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("task a after version 2 = %+v, want it running at step 1", task)
	}
	row, found := runRetroOf(t, pool, key, gen)
	if !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
		t.Fatalf("the run_retros row after the restart = %+v (found %t), want the retro beside the merge ended stopped by %q",
			row, found, record.RetroEndReturn)
	}
	if starts := retroStartsOf(supervisesSince(t, pool, key, 0)); len(starts) != 0 {
		t.Fatalf("starts of the retro queued after the restart = %+v, want none", starts)
	}
}
