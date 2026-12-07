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
// and the retro goes on there: the merge leaves the run's run_retros row open and drops nothing of
// the retro, so the start of the retro the sign-off queued for the implementer is still queued
// after the merge, with the same task. The retro's report is then taken while the issue verifies:
// it ends the row passed by the report, and the issue stays in verifying. That such a start still
// reaches the implementer while the issue verifies is the daemon's to show, where the outbox's
// fence of the start runs (internal/daemon's
// TestARetroStartReachesTheImplementerWhileTheIssueVerifies).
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

// The close from verifying keeps the open retro beside the merge, as a close from merging does
// (TestACloseAfterAMergersReturnOwesNoSecondRetroAndACloseFromMergingKeepsItsOpenRetro). The issue
// walks into merging, where the sign-off starts the merger and the retro beside it; its pull
// request merges while the retro is open, so it stands in verifying with the retro open; then the
// terms of its close are met, a read of its checks and the pass of its production check, and it
// closes from verifying to done (closeOnChecks). The close owes no second retro, since the run's
// retro started at the sign-off (retroAtClose), and it spares the retro's agent: a root's close
// spares the agent of every open retro of its tree from the linger's suspension (beginLinger), and
// a child's close spares the agent of its own open retro (spareRetroAgent, in leave). So after the
// close the run's run_retros row is still open, with no end and no outcome, nothing stops the
// implementer's claim, which keeps its session, and no IssueSuspend takes the pod it works in. The
// retro's later report is then taken: it ends the row passed by the report and rates the plan on
// the retro's step record, and that end, not the close, retires the implementer
// (finishRetroAfterClose). Its control: the close from verifying ending the open retro
// (EndOpenRetro in closeOnChecks), under which the row is no longer open after the close and the
// report is refused RETRO_NOT_OPEN.
func TestTheCloseFromVerifyingKeepsTheOpenRetroBesideTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		key   string
		run   uint64
		seed  func(t *testing.T, r *retroRig)
		merge intake.PullRequestMerged
	}{
		{name: "a root, whose close lingers its tree", key: "LEGION-208", run: 1,
			seed:  func(t *testing.T, r *retroRig) { r.root(t, phase.Admitted) },
			merge: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}},
		{name: "a child, whose close leaves its tree running", key: "LEGION-209", run: 3,
			seed: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			},
			merge: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			tc.seed(t, r)
			r.runTo(t, tc.key, phase.Merging)
			agent := treeRoleToken(t, tc.key, claim.RoleImplementer)
			seedRunClaim(t, r.pool, tc.key, claim.RoleImplementer, tc.run, "working", "", "ses-implementer-"+tc.key)
			if row, found := runRetroOf(t, r.pool, tc.key, tc.run); !found || !row.open() || row.agent != agent {
				t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open, run by %s", tc.key, row, found, agent)
			}

			r.apply("merged-"+tc.key, tc.merge)
			issueStandsIn(t, r.pool, tc.key, phase.Verifying)
			if row, _ := runRetroOf(t, r.pool, tc.key, tc.run); !row.open() {
				t.Fatalf("the run_retros row of %s after its merge = %+v, want the retro beside the merge still open", tc.key, row)
			}

			closed := lastOutboxID(t, r.pool)
			r.closeOnChecks(t, tc.key, tc.run)
			if row, _ := runRetroOf(t, r.pool, tc.key, tc.run); !row.open() || row.ended != nil || row.outcome != "" || row.endedBy != "" {
				t.Fatalf("the run_retros row of %s after its close from verifying = %+v, want the retro beside the merge still open, with no end and no outcome",
					tc.key, row)
			}
			assertNoRetroQueued(t, r.pool, tc.key, closed)
			if _, ends, _ := retroStepsSince(t, r.pool, tc.key, closed); len(ends) != 0 {
				t.Fatalf("ends of the retro's step row at the close of %s = %+v, want none: the retro goes on", tc.key, ends)
			}
			assertSpared(t, r.pool, tc.key, closed, claim.RoleImplementer)

			reported := lastOutboxID(t, r.pool)
			if result := r.report(t, tc.key, tc.run); result.Refusal != nil {
				t.Fatalf("the retro's report after the close of %s from verifying was refused: %+v", tc.key, result.Refusal)
			}
			if row, _ := runRetroOf(t, r.pool, tc.key, tc.run); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
				t.Fatalf("the run_retros row of %s after the report = %+v, want it ended passed by the report", tc.key, row)
			}
			_, ends, rated := retroStepsSince(t, r.pool, tc.key, reported)
			if len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || len(rated) != 1 || rated[0].PlanRating.Rating != 4 {
				t.Fatalf("the retro's step records of %s after the report: ends %+v, ratings %+v; want one end, passed, and the plan rated 4", tc.key, ends, rated)
			}
			if stops := stopsOf(supervisesSince(t, r.pool, tc.key, reported), claim.RoleImplementer); len(stops) != 1 || stops[0].Op != "issue_close" {
				t.Fatalf("stops of %s's implementer at the retro's report = %+v, want the one issue_close the retro's end writes", tc.key, stops)
			}
		})
	}
}

// A next change started while run 1's retro beside the merge is open ends that retro stopped by
// its own cause, the next change's start (EndOpenRetro with record.RetroEndNextChange), as a
// todo that takes the issue into a new run ends one: the change is new work of generation 2, whose
// issue takes no task of run 1's retro, so the retro does not stay open beside it until its bound.
// LEGION-208 walks into merging, which opens the retro of run 1, merges into verifying with the
// retro still open, and a check that fails after the merge starts the next change at the read an
// hour after the merge (changeDue). Generation 2 then holds no open retro of run 1, or of any run,
// and a late report of run 1's retro is refused naming its end in the cause's words. Its control:
// StartNextChange without its call of EndOpenRetro, under which run 1's retro is still open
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
