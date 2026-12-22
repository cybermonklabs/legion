package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A request for changes on a reviewer's round returns its failed input through the engine's own
// returnAttested (settleReview, rejectedAttestation, transition, engine_transition.go's
// attesting branch), not the core's. While the issue's merging task m verifies, that return must
// hold the input as the core's does: nothing returns an input while a task verifies. The reviewer
// r of a runs unheld at its review step, the record main's unguarded rejoin left; its round reads
// one input, a, passed at head-a, with a's pull request open, and r's join holds a at head-a. The
// request for changes at r's head fails a: r's fail attestation of a is written at r's run and
// join attempt, and a stays passed, waiting for the verifying, with no implementer start owed, and
// the issue stands in verifying. The control is the same walk with m's pull request still open:
// nothing verifies, and a goes back to its implementation step.
func TestARejectedReviewWhileATaskVerifiesReturnsNoInput(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "m verifies"
		if !merged {
			name = "control: m's pull request still open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := reviewerBesideA(t, merged)
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			if r := tasks["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitNone || r.Place != stepPlace(1) {
				t.Fatalf("before the review r = %s at %+v waiting for %q, want running unheld at its review step", r.State, r.Place, r.StepWait)
			}
			if issue := rig.issue(waitRoot); issue.Phase != phase.Reviewing {
				t.Fatalf("before the review the issue stands in %s, want reviewing: r's round is open only at its review step", issue.Phase)
			}
			if a := tasks["a"]; a.State != record.TaskPassed || a.PassedHead != "head-a" {
				t.Fatalf("before the review a = %s at passed head %q, want passed at head-a", a.State, a.PassedHead)
			}
			startsBefore := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))

			rejection := intake.PullRequestReview{Repo: waitRepo, Number: 45, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review."}
			mustTake(t, "the request for changes on r's round", applyFactsRaw(t, rig.pool, rig.engine)("r-rejects-a", rejection))

			run := taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer)
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			var failed bool
			applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				evidence, err := rig.engine.store.Attestations(ctx, tx, waitRoot, tasks["r"].Generation)
				if err != nil {
					return err
				}
				for _, a := range evidence {
					if a.Task == "a" && a.Attester == "r" && a.Verdict == "fail" && a.Entry == run.Entry.Entry && a.Attempt == tasks["r"].JoinAttempt {
						failed = true
					}
				}
				return nil
			})
			if !failed {
				t.Fatalf("the request for changes wrote no fail attestation of a by r at r's entry %d and join attempt %d: the round failed nothing",
					run.Entry.Entry, tasks["r"].JoinAttempt)
			}
			starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			a := tasks["a"]
			if !merged {
				if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || starts != startsBefore+1 {
					t.Fatalf("with nothing verifying, a = %s at %+v, pass %d, with %d implementer starts after %d; want it returned to its step 1",
						a.State, a.Place, a.Counts.Pass, starts, startsBefore)
				}
				return
			}
			if a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying || a.Counts.Pass != 0 || starts != startsBefore {
				t.Fatalf("while m verifies, a = %s at %+v waiting for %q, pass %d, with %d implementer starts after %d; want it held passed, "+
					"waiting for the verifying, with no start owed", a.State, a.Place, a.StepWait, a.Counts.Pass, starts, startsBefore)
			}
			if r := tasks["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitVerifying {
				t.Fatalf("after the request for changes r = %s waiting for %q, want running, waiting for the verifying that holds its input", r.State, r.StepWait)
			}
			if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
				t.Fatalf("after the request for changes the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
			}
		})
	}
}

// The second route to an unheld reviewer while m verifies is the rows a build with #11141 and
// without #11316 left: it took the owner's stop of r, passed, while m verified, and a person's todo
// then restarted r at its first step (releaseHeldRoot, startAtFirstStep) with the issue's own state
// still verifying, which no build before #11141 kept. This build refuses that stop 409
// MERGED_WORK_VERIFIES (TestAStopWhileATaskVerifiesIsRefused; refusedStopTakenAsBefore asserts it
// here) and keeps such a stop on a todo (TestATodoOnARootStoppedWhileATaskVerifiesStartsNothing), so
// the stop and the todo are taken as that build took them (stopAsTheReleaseBefore,
// todoAsTheReleaseBefore). The restart was the person's, so r runs its review again and returns
// nothing by itself; but its request for changes at r's head must still return no input while m
// verifies: a stays passed, waiting for the verifying, and the issue stands in verifying.
func TestARestartedReviewerWhileATaskVerifiesReturnsNoInput(t *testing.T) {
	t.Parallel()
	rig, _ := walkedReviewerBesideA(t, true)
	refusedStopTakenAsBefore(t, rig, "r")
	if issue := rig.issue(waitRoot); issue.Phase != phase.Held || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the stop of r the issue stands in %s with own state %q, want held with own state verifying: m's merge still verifies",
			issue.Phase, issue.OwnState)
	}
	issue := rig.issue(waitRoot)
	todoAsTheReleaseBefore(t, rig, intake.DispatchIssue{Key: waitRoot, ResolvedRepo: "sjawhar/legion", Seq: issue.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "todo", Title: issue.Title, Rank: issue.Rank}, "r")
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the todo the issue stands in %s with own state %q, want own state verifying: a person's restart of r ends no verifying",
			issue.Phase, issue.OwnState)
	}
	tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
	r := tasks["r"]
	if r.State != record.TaskRunning || r.StepWait != record.StepWaitJoin || r.Place != stepPlace(1) {
		t.Fatalf("after the todo r = %s at %+v waiting for %q, want running again at its review step, waiting for its join", r.State, r.Place, r.StepWait)
	}
	if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("after the todo a = %s, pass %d; want it passed: the restart of r returns nothing", a.State, a.Counts.Pass)
	}
	// r's join reads a at head-a again and r's own head at head-r.
	joined := intake.TaskJoined{Issue: waitRoot, Generation: r.Generation, Task: "r", Branch: r.BranchOf(waitRoot), Needs: r.Needs,
		Attempt: r.JoinAttempt, Head: "head-r", SourceHeads: map[string]string{"a": "head-a"}, Inputs: map[string]string{"a": "head-a"}}
	mustTake(t, "r's join after the restart", applyFactsRaw(t, rig.pool, rig.engine)("r-rejoined", joined))
	if r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitNone {
		t.Fatalf("after r's join r = %s waiting for %q, want running at its review step with no wait", r.State, r.StepWait)
	}
	deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
	startsBefore := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
	rejection := intake.PullRequestReview{Repo: waitRepo, Number: 45, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
		Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review."}
	mustTake(t, "the request for changes on r's round", applyFactsRaw(t, rig.pool, rig.engine)("r-rejects-a", rejection))
	a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]
	starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
	if a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying || a.Counts.Pass != 0 || starts != startsBefore {
		t.Fatalf("while m verifies, a = %s at %+v waiting for %q, pass %d, with %d implementer starts after %d; want it held passed, "+
			"waiting for the verifying, with no start owed", a.State, a.Place, a.StepWait, a.Counts.Pass, starts, startsBefore)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the request for changes the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}
}

// A person's todo restarts a but cannot start r before a passes again. Keeping r at no act
// must not end the verifying, whether r stopped before or after its first step, and neither must
// a's pass again, the move of a task that does not merge. While m verifies, the stops and the
// restart are the rows a build with #11141 and without #11316 left, the one build that restarted
// stopped tasks while keeping the issue's own state verifying: this build refuses the owner's stop
// 409 MERGED_WORK_VERIFIES while a task verifies (TestAStopWhileATaskVerifiesIsRefused;
// refusedStopTakenAsBefore asserts it for each stop here) and keeps a stop on a todo
// (TestATodoOnARootStoppedWhileATaskVerifiesStartsNothing), so the verifying cases take the stops
// and the todo as that build took them (stopAsTheReleaseBefore, todoAsTheReleaseBefore). a's pass
// then starts no r while m verifies, since no task starts while a task of the issue verifies
// (the core's readyHeld, TestNoTaskStartsWhileATaskVerifies): r keeps waiting at no act with no
// start of it queued. In the control nothing verifies, the owner's stops and the todo are taken,
// and a's pass starts r.
func TestARestartWaitingForItsNeedDoesNotEndVerifying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		want       record.IssueState
		beforeStep bool
	}{
		{name: "m verifies", want: record.IssueVerifying},
		{name: "m verifies and r stopped before its first step", want: record.IssueVerifying, beforeStep: true},
		{name: "control: nothing verifies", want: record.IssueStateNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verifies := tc.want == record.IssueVerifying
			rig, gen := walkedReviewerBesideA(t, verifies)
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			stop := func(task string) {
				t.Helper()
				if verifies {
					refusedStopTakenAsBefore(t, rig, task)
					return
				}
				mustTake(t, "the owner's stop of "+task, apply("stop-"+task, ownersStop(t, rig.issue(waitRoot), task)))
			}
			stop("a")
			rPlace := stepPlace(1)
			if tc.beforeStep {
				r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]
				rPlace = record.TaskPlace{}
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().MoveTask(t.Context(), tx, r.ID, rPlace, record.TaskWaiting)
				})
			}
			stop("r")
			if !verifies {
				// With its pull request open, m still runs and must stop for the root to be held.
				stop("m")
			}
			stopped := rig.issue(waitRoot)
			if stopped.Phase != phase.Held || stopped.OwnState != tc.want {
				t.Fatalf("before the todo the issue stands in %s with own state %q, want held with own state %q",
					stopped.Phase, stopped.OwnState, tc.want)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskStopped, rPlace)

			todo := personsTodo(waitRoot)
			todo.Seq = stopped.LastDispatchSeq + 1
			if verifies {
				todoAsTheReleaseBefore(t, rig, todo)
			} else {
				mustTake(t, "a person's todo on the stopped root", apply("todo", todo))
			}
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})
			if issue := rig.issue(waitRoot); issue.OwnState != tc.want {
				t.Errorf("after the todo, with r waiting at no act, the issue's own state = %q, want %q", issue.OwnState, tc.want)
			}

			joinsEnd(t, rig.pool, rig.engine, waitRoot)
			deliverStart(t, rig.pool, waitRoot, "a", claim.RoleImplementer)
			rStarts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleReviewer, "r"))
			again := completedBy(t, waitRoot, claim.RoleImplementer, "impl-a", "a", "")
			again.Generation, again.Commit, again.HandoffRecord = gen, "head-a", "a-again"
			again.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "a's implementation again at head-a", apply("a-again", again))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskPassed, stepPlace(1))
			if verifies {
				assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})
				if starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleReviewer, "r")); starts != rStarts {
					t.Errorf("a's pass while m verifies queued %d starts of r after %d, want none: no task starts while a task verifies", starts, rStarts)
				}
			} else {
				assertTask(t, tasks, "r", record.TaskRunning, stepPlace(1))
			}
			if issue := rig.issue(waitRoot); issue.OwnState != tc.want {
				t.Errorf("after a passed, the issue's own state = %q, want %q", issue.OwnState, tc.want)
			}
			if !verifies {
				return
			}
			// The release: the issue's next change opens, the verifying ends, and the change starts r at
			// its first step once a, sent back to its work there, passes again (releaseIntoNextChange). So
			// r's no act above is a wait for m's verifying, not a stall.
			releaseIntoNextChange(t, rig, gen, "r")
		})
	}
}

// A next change carries a task that waits at no act on a need that passed and did not merge, and
// the change starts that task. m verifies beside a, passed at head-a with its own pull request open,
// and r, its reviewer, waits at no act, as a version written while m verifies leaves a task it adds
// where the issue's tree is not live (versionChange's KeepRequest). The issue's next change opens
// and its gate opens (releaseIntoNextChange): the change carries the plan with its run state and the
// completion rules of m's run, which attests (record.Store.CarryRunRules), so the change's plan
// attests before its run has a row; under those rules a's carried pass, with no run of a at the
// change, sends a back to its own work, as the workflow core's settle does (returnLacking), and r
// starts at its first step once a passes again. The run's row takes the carried rules at its start.
//
// The fault it catches is a carry of the plan without its run's rules: the change's run has no row
// until a task starts, so its plan reads as one that does not attest; a stays passed, its pass does
// not count for r (the core's NeedsDone), and nothing runs or starts at the gate, so nothing ever
// does (its control: carryVersion writing no rules, under which a stays passed and r waits after
// the gate).
func TestANextChangeStartsACarriedTaskThatWaitsOnAPassedNeed(t *testing.T) {
	t.Parallel()
	rig, gen := walkedReviewerBesideA(t, true)
	r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().MoveTask(t.Context(), tx, r.ID, record.TaskPlace{}, record.TaskWaiting)
	})
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
		t.Fatalf("setup: with r waiting at no act the issue's own state = %q, want verifying", issue.OwnState)
	}
	changed := releaseIntoNextChange(t, rig, gen, "r")
	var run *record.RunRetro
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		run, err = record.NewStore().RunRetro(t.Context(), tx, waitRoot, changed.Generation)
		return err
	})
	if run == nil || !run.TaskAttestations {
		t.Fatalf("the change's run after its gate = %+v, want a row that attests, the rules carried from m's run", run)
	}
}

// releaseIntoNextChange opens the next change of the rig's root, which m's verifying holds at gen,
// and runs it until task starts: with the merger's completion in (merger_completion_owed false, as
// its completion writes it; this rig's engine clock does not pass the fallback bound), a reported
// defect and the next read of the checks open the change (startChangeIfDue, changeDue), whose plan
// carries task still waiting at no act and the rules of the run it came from (pendingVersion,
// carryVersion), so it attests before its run has a row. Under those rules a's carried pass, with no
// run of a at the change, sends a back to its own work (the workflow core's returnLacking: a task
// that implements and cannot be read), which ends its ended-unmerged mark; so after the gate
// (firstStepRaw) a runs at its step, task waits for it, and a's pass starts task at its first step.
// It answers the issue at the change.
func releaseIntoNextChange(t *testing.T, rig *waitRig, gen uint64, task string) record.Issue {
	t.Helper()
	execSQL(t, rig.pool, "update issues set merger_completion_owed = false where key = $1", waitRoot)
	rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.ranOut(waitRoot, "close_read")
	rig.readAt(waitRoot, gen, record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: waitRoot}})
	changed := rig.issue(waitRoot)
	if changed.Generation == gen || changed.NextChange != changed.Generation || changed.OwnState == record.IssueVerifying {
		t.Fatalf("the read with a reported defect left %s in %s at generation %d with change %d and own state %q; want its next change open past %d",
			waitRoot, changed.Phase, changed.Generation, changed.NextChange, changed.OwnState, gen)
	}
	carried := planOf(t, rig, waitRoot, changed.Generation)
	a, _ := carried.TaskOf("a")
	waiting, _ := carried.TaskOf(task)
	t.Logf("the change's plan at generation %d: attests %t; a %s at %+v (ended unmerged %t); %s %s at %+v", changed.Generation,
		carried.TaskAttestations, a.State, a.Place, a.EndedUnmerged, task, waiting.State, waiting.Place)
	if !carried.TaskAttestations || waiting.State != record.TaskWaiting || waiting.Place.Started() {
		// Errorf, not Fatalf: the gate below still runs, so a carry without the rules shows its stall.
		t.Errorf("the change's plan at generation %d attests %t with %s %s at %+v; want it attesting, %s waiting at no act",
			changed.Generation, carried.TaskAttestations, task, waiting.State, waiting.Place, task)
	}
	firstStepRaw(t, rig.pool, rig.engine, waitRoot)
	tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
	if a = tasks["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) {
		t.Fatalf("after the next change's gate a = %s at %+v and %s = %s at %+v: nothing runs that %s waits for, and nothing starts, a stall",
			a.State, a.Place, task, tasks[task].State, tasks[task].Place, task)
	}
	assertTask(t, tasks, task, record.TaskWaiting, record.TaskPlace{})
	joinsEnd(t, rig.pool, rig.engine, waitRoot)
	deliverStart(t, rig.pool, waitRoot, "a", claim.RoleImplementer)
	again := completedBy(t, waitRoot, claim.RoleImplementer, "impl-a", "a", "")
	again.Generation, again.Commit, again.HandoffRecord = changed.Generation, "head-a2", "a-in-the-change"
	again.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "a's implementation in the change", applyFactsRaw(t, rig.pool, rig.engine)("a-in-the-change", again))
	if got := tasksOf(t, rig.pool, rig.engine, waitRoot)[task]; got.State != record.TaskRunning || got.Place != stepPlace(1) {
		t.Fatalf("after a passed in the change %s = %s at %+v waiting for %q, want it started at its first step once no task verifies",
			task, got.State, got.Place, got.StepWait)
	}
	return changed
}

// Approval ends the restarted review, not the verification of m's merge. Only the check's
// pass and the next read can close the merged issue. While m verifies, r's stop and restart are
// the rows a build with #11141 and without #11316 left, since this build refuses the owner's stop
// 409 MERGED_WORK_VERIFIES (TestAStopWhileATaskVerifiesIsRefused) and keeps a stop on a todo
// (restartAttester, refusedStopTakenAsBefore).
func TestAnApprovedRestartedReviewerDoesNotCloseTheVerifying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "m verifies", merged: true},
		{name: "control: m's pull request still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gen := walkedReviewerBesideA(t, tc.merged)
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			if tc.merged {
				mustTake(t, "the read of m's checks", apply("read-checks", passingRead(waitRoot, gen)))
				if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
					t.Fatalf("production check before restarting r = %+v, want open", check)
				}
			}
			restartAttester(t, rig, tc.merged)
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
			report := completedBy(t, waitRoot, claim.RoleReviewer, "rev-r", "r", "")
			report.Generation, report.Commit, report.HandoffRecord = gen, "head-r", "r-reviewed"
			report.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer).Entry.Entry
			mustTake(t, "r's review of head-r", apply("r-reviewed", report))
			mustTake(t, "the approval of r's round", apply("r-approved", intake.PullRequestReview{
				Repo: waitRepo, Number: 45, State: "approved", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true,
			}))
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "r", record.TaskPassed, stepPlace(1))
			issue := rig.issue(waitRoot)
			if !tc.merged {
				if issue.OwnState != record.IssueStateNone || issue.ClosedOnChecksAt != nil {
					t.Fatalf("the approval without a merge left own state %q and closed on checks at %v; want neither",
						issue.OwnState, issue.ClosedOnChecksAt)
				}
				return
			}
			if issue.OwnState != record.IssueVerifying || issue.Phase != phase.Verifying || issue.ClosedOnChecksAt != nil {
				t.Fatalf("the approval left the issue in %s with own state %q and closed on checks at %v; want verifying with its checks pending",
					issue.Phase, issue.OwnState, issue.ClosedOnChecksAt)
			}
			closeFromVerifying(t, rig, gen)
		})
	}
}

// restartAttester stands r stopped and restarted at its first step by a person's todo, and takes
// the answer to its new join. Where m verifies, those are the rows a build with #11141 and without
// #11316 left, the one build that restarted a stopped task while keeping the issue's own state
// verifying: this build refuses the owner's stop 409 MERGED_WORK_VERIFIES while a task verifies
// (TestAStopWhileATaskVerifiesIsRefused; refusedStopTakenAsBefore asserts it here) and keeps a stop
// on a todo (TestATodoOnARootStoppedWhileATaskVerifiesStartsNothing), so the stop and the todo are
// taken as that build took them (stopAsTheReleaseBefore, todoAsTheReleaseBefore). Where m's pull
// request is still open, the owner's stops and the todo are taken.
func restartAttester(t *testing.T, rig *waitRig, merged bool) {
	t.Helper()
	apply := applyFactsRaw(t, rig.pool, rig.engine)
	if merged {
		refusedStopTakenAsBefore(t, rig, "r")
	} else {
		// The open merging task would otherwise keep the root out of held.
		mustTake(t, "the owner's stop of m", apply("stop-m", ownersStop(t, rig.issue(waitRoot), "m")))
		mustTake(t, "the owner's stop of r", apply("stop-r", ownersStop(t, rig.issue(waitRoot), "r")))
	}
	stopped := rig.issue(waitRoot)
	if stopped.Phase != phase.Held {
		t.Fatalf("before the todo the issue stands in %s, want held", stopped.Phase)
	}
	todo := personsTodo(waitRoot)
	todo.Seq = stopped.LastDispatchSeq + 1
	if merged {
		todoAsTheReleaseBefore(t, rig, todo, "r")
	} else {
		mustTake(t, "a person's todo on the stopped root", apply("todo", todo))
	}
	joinEnds(t, rig.pool, rig.engine, waitRoot, "r")
}

// refusedStopTakenAsBefore takes the owner's stop of task of the rig's root while m verifies. This
// build refuses it through the owner's door 409 MERGED_WORK_VERIFIES and leaves task where it
// stood (stopWhileVerifyingRefusal, TestAStopWhileATaskVerifiesIsRefused); the stop then stands as
// a build with #11141 and without #11316 took it (stopAsTheReleaseBefore), as the rows that build
// left for this one.
func refusedStopTakenAsBefore(t *testing.T, rig *waitRig, task string) {
	t.Helper()
	before := tasksOf(t, rig.pool, rig.engine, waitRoot)[task]
	result := applyFactsRaw(t, rig.pool, rig.engine)("refused-stop-"+task, ownersStop(t, rig.issue(waitRoot), task))
	want := intake.TaskWhileWorkVerifies(waitRoot, task)
	if result.Refusal == nil || result.Refusal.Status != want.Status || result.Refusal.Code != want.Code || result.Refusal.Message != want.Message {
		t.Fatalf("the owner's stop of %s while m verifies = %+v (refusal %+v), want refused %d %s: %s", task, result, result.Refusal,
			want.Status, want.Code, want.Message)
	}
	if after := tasksOf(t, rig.pool, rig.engine, waitRoot)[task]; after.State != before.State || after.Place != before.Place {
		t.Fatalf("the refused stop moved %s from %s at %+v to %s at %+v, want it where it stood", task, before.State, before.Place, after.State, after.Place)
	}
	stopAsTheReleaseBefore(t, rig, task)
}

// todoAsTheReleaseBefore applies todo, a person's todo on the rig's root held for tasks stopped
// while m verifies (refusedStopTakenAsBefore), as a build with #11141 and without #11316 took it:
// the whole fact, with the engine's read of a task that verifies answering none (noTaskVerifies).
// Each read of CoreEvents.TaskVerifies is #11316's, and the one in releaseHeldRoot is that
// function's one change by it: it keeps the stop on the todo. That build, which read none,
// restarted each stopped task there in task id order, at its first step where its work ran
// (startAtFirstStep) and into the wait for that step where it stopped before it (waitForFirstStep),
// and its moves kept the issue's own state verifying (#11141's moveTask), as no build before
// #11141 did.
//
// That build also started at its first step a restarted task whose needs it read as done. This
// build's restart of a task that needs a task leaves it waiting at no act for the core's selection
// (coreworkflow.RestartWaits), which starts no task while a task verifies (readyHeld) and reads
// that from the tasks it loads, not from TaskVerifies. So each task of started, one this build's
// todo left waiting at no act and whose needs that build read as done, then takes the start that
// build wrote (restartAsTheReleaseBefore).
func todoAsTheReleaseBefore(t *testing.T, rig *waitRig, todo intake.DispatchIssue, started ...string) {
	t.Helper()
	events := rig.engine.coreEvents
	rig.engine.coreEvents = noTaskVerifies{events}
	defer func() { rig.engine.coreEvents = events }()
	mustTake(t, "a person's todo on the stopped root, as a build without #11316 took it", applyFactsRaw(t, rig.pool, rig.engine)("todo", todo))
	for _, task := range started {
		restartAsTheReleaseBefore(t, rig, todo, task)
	}
}

// restartAsTheReleaseBefore writes the start a build with #11141 and without #11316 wrote for task
// at todo's restart of it (todoAsTheReleaseBefore), where this build's todo left task waiting at
// no act, its pass already raised by that restart (startAtFirstStep): task takes its branch
// (startTaskCopy) and runs at step 1, waiting for the first join of its needs, its step's role
// started for the restart's reason with todo's re-admission (writeRestart, the writer of a
// restart's start in this build).
func restartAsTheReleaseBefore(t *testing.T, rig *waitRig, todo intake.DispatchIssue, task string) {
	t.Helper()
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		ctx = withReadmission(ctx, record.Readmission{Issue: todo.Key, Seq: todo.Seq})
		s, err := rig.engine.scopeOf(ctx, tx, issue, task)
		if err != nil {
			return err
		}
		if s.walk.State != record.TaskWaiting || s.walk.Place.Started() || len(s.walk.Needs) == 0 {
			return fmt.Errorf("task %s stands %s at %+v with needs %v; want it waiting at no act for its needs, as this build's todo leaves "+
				"a restarted task that needs a task", task, s.walk.State, s.walk.Place, s.walk.Needs)
		}
		if err := rig.engine.startTaskCopy(ctx, tx, &s); err != nil {
			return err
		}
		return rig.engine.writeRestart(ctx, tx, s, coreworkflow.ReadyOp{Act: coreworkflow.ReadyStart, Task: task, Origin: coreworkflow.ReadyFromRestart,
			Source: coreworkflow.ReadyRestart, Cause: restartReason, Join: true})
	})
}

// noTaskVerifies is the workflow core's events with no task of an issue read as verifying, as a
// build without #11316, which made no such read, took a fact (todoAsTheReleaseBefore).
type noTaskVerifies struct{ CoreEvents }

// TaskVerifies answers that no task of the issue verifies.
func (noTaskVerifies) TaskVerifies(context.Context, pgx.Tx, string) (bool, error) { return false, nil }

// The tester's pass enters the restarted attester's second step without ending m's verifying.
// A request for changes at that step must still hold the passed input instead of returning it.
// While m verifies, r's stop and restart are the rows a build with #11141 and without #11316 left,
// since this build refuses the owner's stop 409 MERGED_WORK_VERIFIES
// (TestAStopWhileATaskVerifiesIsRefused) and keeps a stop on a todo (restartAttester,
// refusedStopTakenAsBefore).
func TestARejectionAfterARestartedAttesterAdvancesStillHoldsItsInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "m verifies", merged: true},
		{name: "control: m's pull request still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gen := walkedAttesterBesideA(t, tc.merged, []string{"tester", "reviewer"}, []claim.Agent{"test-r", "rev-r"})
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			if tc.merged {
				mustTake(t, "the read of m's checks", apply("read-checks", passingRead(waitRoot, gen)))
				if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
					t.Fatalf("production check before restarting r = %+v, want open", check)
				}
			}
			restartAttester(t, rig, tc.merged)
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleTester)
			test := completedBy(t, waitRoot, claim.RoleTester, "test-r", "r", "pass")
			test.Generation, test.Commit, test.HandoffRecord = gen, "head-r", "r-tested"
			test.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleTester).Entry.Entry
			mustTake(t, "r's passing test at its first step", apply("r-tested", test))
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "r", record.TaskRunning, stepPlace(2))
			assertTask(t, tasks, "a", record.TaskPassed, stepPlace(1))
			if tc.merged && rig.issue(waitRoot).OwnState != record.IssueVerifying {
				t.Error("the move from r's testing to its review ended m's verifying")
			}
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
			before := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			mustTake(t, "the request for changes at r's second step", apply("r-rejected", intake.PullRequestReview{
				Repo: waitRepo, Number: 45, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review.",
			}))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			a := tasks["a"]
			starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			if !tc.merged {
				if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || starts != before+1 {
					t.Fatalf("with nothing verifying, a is %s at %+v, pass %d, with %d starts after %d; want it returned to step 1",
						a.State, a.Place, a.Counts.Pass, starts, before)
				}
				return
			}
			if a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying || a.Counts.Pass != 0 || starts != before {
				t.Fatalf("while m verifies, a is %s waiting for %q, pass %d, with %d starts after %d; want it held passed with no new start",
					a.State, a.StepWait, a.Counts.Pass, starts, before)
			}
		})
	}
}

// Closing a member on its checks ends the whole verification, whether its merging task
// sorts first or last in the plan's bulk close.
func TestALingeringMemberEndsVerificationInEitherTaskOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		other string
	}{
		{name: "m sorts first", other: "z"},
		{name: "m sorts last", other: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, retro, gen := walkedMergeBesideTasks(t, []planTask{
				{id: tc.other, steps: []string{"implementer"}, agents: []claim.Agent{"impl-side"}, state: record.TaskPassed, place: stepPlace(1)},
			}, []string{tc.other})
			mergeOwnPullRequest(rig)
			mustTake(t, "m's retro report", reportRetro(rig, retro, gen))
			member := rig.issue(waitRoot)
			if member.OwnState != record.IssueVerifying || member.Phase != phase.Verifying {
				t.Fatalf("before the checks read the issue stands in %s with own state %q, want verifying", member.Phase, member.OwnState)
			}

			tree := "LEGION-207"
			until := rig.now.Add(time.Hour)
			seedAt(t, rig.pool, record.Issue{Key: tree, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: tree,
				Project: member.Project, Title: "root", Generation: gen, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			member.Tree, member.Parent = tree, &tree
			seedIssue(t, rig.pool, member)
			rig.engine.cfg.ProductionCheckRole = ""
			mustTake(t, "the member's checks read", applyFactsRaw(t, rig.pool, rig.engine)("member-checks", passingRead(waitRoot, gen)))
			closedOnChecks(t, rig, waitRoot)
			if issue := rig.issue(waitRoot); issue.OwnState != record.IssueDone {
				t.Fatalf("after the checks close the member's own state = %q, want done", issue.OwnState)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "m", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
			assertTask(t, tasks, tc.other, record.TaskDone, stepPlace(1))
			if got := noticesOfKind(t, rig.pool, waitRoot, "child-closed"); len(got) != 1 {
				t.Fatalf("the close queued %d child-closed notices, want one from the lingering close", len(got))
			}
		})
	}
}

// The control of TestARestartedReviewerWhileATaskVerifiesReturnsNoInput: a person's todo on a root
// whose one task the owner stopped at testing (stoppedAtTesting), where nothing verifies. The
// restart leaves the own state the move writes, none, as it does today, and the issue stands at
// step 1's phase; a restart that kept or wrote a verifying where none was would fail here.
func TestARestartWhereNothingVerifiesWritesNoOwnState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stoppedAtTesting(t, pool, engine)
	if before := issueOf(t, pool, engine, root.Key); before.OwnState == record.IssueVerifying || before.Phase != phase.Held {
		t.Fatalf("before the todo %s stands in %s with own state %q, want held with no verifying", root.Key, before.Phase, before.OwnState)
	}
	mustTake(t, "a person's todo on the stopped root", applyFactsRaw(t, pool, engine)("todo", personsTodo(root.Key)))
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(1) {
		t.Fatalf("after the todo the task is %s at %+v, want running again at step 1", task.State, task.Place)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.OwnState != record.IssueStateNone || issue.Phase != phase.Implementing {
		t.Fatalf("after the todo %s stands in %s with own state %q, want implementing with no own state", root.Key, issue.Phase, issue.OwnState)
	}
}

// A person's review of the pull request of a reviewer held for the verifying decides nothing. After
// the request for changes of TestARejectedReviewWhileATaskVerifiesReturnsNoInput, r runs at its
// review step waiting for the verifying, and a stays passed waiting for it. A second request for
// changes at r's head stands where r stands, at reviewing, so before the guard it was taken as the
// round's decision and settled again: the engine's return wrote r's attestation wait over its
// verifying wait before the hold wrote it back. Now nothing re-attests while a task verifies: the
// review is no decision of r's round (its row keeps the first decision), and both waits stay. The
// control is the same two reviews with m's pull request still open: the second is the round's
// decision, which the probe reads on r's row.
func TestAPersonsReviewOfAReviewerHeldForTheVerifyingDecidesNothing(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "m verifies"
		if !merged {
			name = "control: m's pull request still open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := reviewerBesideA(t, merged)
			rig.engine.cfg.Clock = func() time.Time { return rig.now }
			review := func(id string, n int64, body string) {
				mustTake(t, "the request for changes "+id, applyFactsRaw(t, rig.pool, rig.engine)(id, intake.PullRequestReview{Repo: waitRepo,
					Number: 45, ID: n, SubmittedAt: stepClock.Add(time.Duration(n) * time.Second), State: "changes_requested",
					CommitID: "head-r", HeadSHA: "head-r", Author: "maintainer", AuthorCanWrite: true, Body: body}))
			}
			decided := func() string {
				var body string
				applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					phases, err := rig.engine.store.Phases(ctx, tx, waitRoot)
					if err != nil {
						return err
					}
					for _, row := range phases {
						if row.Role == claim.RoleReviewer && row.StepTask == "r" && row.StepPlace == 1 && row.Decision != nil {
							body = row.Decision.Body
						}
					}
					return nil
				})
				return body
			}
			review("r-rejects-a", 1, "A fails its review.")
			before := tasksOf(t, rig.pool, rig.engine, waitRoot)
			if merged && (before["r"].StepWait != record.StepWaitVerifying || before["a"].StepWait != record.StepWaitVerifying) {
				t.Fatalf("after the first request for changes r waits for %q and a for %q, want each held for the verifying",
					before["r"].StepWait, before["a"].StepWait)
			}
			if got := decided(); got != "A fails its review." {
				t.Fatalf("after the first request for changes r's row holds the decision %q, want the first review's", got)
			}

			rig.now = rig.now.Add(time.Second)
			review("r-rejects-a-again", 2, "A fails its review again.")
			after := tasksOf(t, rig.pool, rig.engine, waitRoot)
			got := decided()
			if !merged {
				if got != "A fails its review again." {
					t.Fatalf("with nothing verifying r's row holds the decision %q after the second review, want the second review's", got)
				}
				return
			}
			if got != "A fails its review." {
				t.Fatalf("while m verifies the second review was taken as r's round's decision (%q): a review of a reviewer held for the verifying decides nothing", got)
			}
			for _, id := range []string{"a", "r"} {
				b, a := before[id], after[id]
				sameSince := a.StepWaitSince != nil && b.StepWaitSince != nil && a.StepWaitSince.Equal(*b.StepWaitSince)
				if a.State != b.State || a.StepWait != record.StepWaitVerifying || !sameSince {
					t.Errorf("task %s after the second review is %s waiting for %q since %v, want it as it was: %s waiting for the verifying since %v",
						id, a.State, a.StepWait, a.StepWaitSince, b.State, b.StepWaitSince)
				}
			}
			if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
				t.Fatalf("after the second review the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
			}
		})
	}
}

// Review 11141's deep probe P4, on the attestation fixture (TestARejectionOfAnAttesterWhoseOwnWorkIsOnMainReturnsNothing's,
// its own pull request open): a passed, c a reviewer of a running at its step with its reviewer's row completed with a
// pass, and m, which needs c and merges, done at its merge while the issue's own state is verifying, so m verifies. A
// maintainer's request for changes on c's own pull request at c's head drives the engine's return (returnAttested,
// past the skip of an input that is not passed): while m verifies, a is not returned, its pass is not counted, and the
// issue's own state stays verifying. The control is the same rejection with the own state not verifying: a returns.
// Before the hold (Job daemon-go-87hp2) the rejection returned a and cleared the own state.
func TestARejectionOnTheAttestationFixtureReturnsNoInputWhileATaskVerifies(t *testing.T) {
	t.Parallel()
	for _, verifying := range []bool{true, false} {
		name := "m verifies"
		if !verifying {
			name = "control: nothing verifies"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "m", steps: []string{"implementer"}, agents: []claim.Agent{"impl-m"}, needs: []string{"c"}, state: record.TaskDone,
					place: record.TaskPlace{Kind: record.PlaceMerge}})
			pr := f.pulls["c"]
			seeded := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			seeded.CompletedAt, seeded.Verdict = stepClock, "pass"
			seedPhase(t, f.pool, seeded)
			if verifying {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `update issues set issue_state = 'verifying' where key = $1`, f.issue.Key)
					return err
				})
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a, c, m := before["a"], before["c"], before["m"]; a.State != record.TaskPassed || c.State != record.TaskRunning || c.StepWait != record.StepWaitNone ||
				m.State != record.TaskDone {
				t.Fatalf("premise: a = %s, c = %s waiting %q, m = %s; want a passed, c running with no wait, m done", a.State, c.State, c.StepWait, m.State)
			}
			if verifying && issueRecord(t, f.pool, f.issue.Key).OwnState != record.IssueVerifying {
				t.Fatalf("premise: the issue's own state = %q, want verifying", issueRecord(t, f.pool, f.issue.Key).OwnState)
			}
			mustTake(t, "the rejection of A", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			a, c := tasks["a"], tasks["c"]
			issue := issueRecord(t, f.pool, f.issue.Key)
			returned := a.State == record.TaskRunning || a.Counts.Pass != before["a"].Counts.Pass
			if !verifying {
				if !returned {
					t.Fatalf("control: with nothing verifying, the rejection did not return a: a = %s at %+v, pass %d", a.State, a.Place, a.Counts.Pass)
				}
				return
			}
			if returned || a.StepWait != record.StepWaitVerifying {
				t.Fatalf("while m verifies, after the rejection a = %s at %+v, pass %d (was %d), waiting for %q; want it held passed, waiting for the verifying",
					a.State, a.Place, a.Counts.Pass, before["a"].Counts.Pass, a.StepWait)
			}
			if c.StepWait != record.StepWaitVerifying || issue.OwnState != record.IssueVerifying {
				t.Fatalf("while m verifies, after the rejection c waits for %q and the issue's own state is %q; want c waiting for the verifying and the own state verifying",
					c.StepWait, issue.OwnState)
			}
		})
	}
}

// walkedReviewerBesideA walks m into its merge beside a, passed at head-a with its pull request #44
// open, and r, a reviewer of a with its own pull request #45 open at head-r, passed with its join
// holding a at head-a and its pass of a at head-a (walkedMergeBesideTasks). Where merged, m's own
// pull request merges and its retro reports, so m verifies.
func walkedReviewerBesideA(t *testing.T, merged bool) (*waitRig, uint64) {
	return walkedAttesterBesideA(t, merged, []string{"reviewer"}, []claim.Agent{"rev-r"})
}

func walkedAttesterBesideA(t *testing.T, merged bool, steps []string, agents []claim.Agent) (*waitRig, uint64) {
	t.Helper()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		{id: "r", steps: steps, agents: agents, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskPassed, place: stepPlace(len(steps))},
	}, []string{"r"},
		record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
			Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}},
		record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 45,
			Branch: claim.IssueBranch(waitRoot) + ".r", Base: "main", HeadSHA: "head-r", Failing: []string{}})
	for pos := 2; pos <= len(steps); pos++ {
		seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: pos},
			agentClaim(t, waitRoot, agents[pos-1]), record.RunEntry{Entry: 1}, stepClock.Add(-time.Hour), false)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "r", "head-r", map[string]string{"a": "head-a"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "r",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-r", Verdict: "pass"})
	})
	if merged {
		mergeOwnPullRequest(rig)
		mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
		if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
			t.Fatalf("after m's merge and its retro the issue's own state is %q, want verifying", issue.OwnState)
		}
	}
	return rig, gen
}

// reviewerBesideA is walkedReviewerBesideA with the record main's unguarded rejoin of r seeded:
// r running again at its review step, its start taken, no wait.
func reviewerBesideA(t *testing.T, merged bool) *waitRig {
	t.Helper()
	rig, gen := walkedReviewerBesideA(t, merged)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'running', step_wait = '', step_wait_since = null
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "rev-r"), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)
	return rig
}
