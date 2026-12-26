package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

			rejection := intake.PullRequestReview{Repo: waitRepo, Number: 45, ID: 1, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review."}
			finishRetainedTaskReview(t, rig.pool, rig.engine, waitRoot, "r", rejection, "a")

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

func TestARestartedReviewerWhileATaskVerifiesReturnsNoInput(t *testing.T) {
	t.Parallel()
	rig, _ := walkedReviewerBesideA(t, true)
	mustTake(t, "the architect's stop of r", rig.fact(ownersStop(t, rig.issue(waitRoot), "r")))
	if issue := rig.issue(waitRoot); issue.Phase != phase.Held || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the stop of r the issue stands in %s with own state %q, want held with own state verifying: m's merge still verifies",
			issue.Phase, issue.OwnState)
	}
	issue := rig.issue(waitRoot)
	todoAsTheReleaseBefore(t, rig, intake.DispatchIssue{Key: waitRoot, ResolvedRepo: "sjawhar/legion", Seq: issue.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "todo", Title: issue.Title, Rank: issue.Rank})
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the todo the issue stands in %s with own state %q, want own state verifying: a person's restart of r ends no verifying",
			issue.Phase, issue.OwnState)
	}
	tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
	r := tasks["r"]
	if r.State != record.TaskRunning || r.StepWait != record.StepWaitNone || r.Place != stepPlace(1) {
		t.Fatalf("after the todo r = %s at %+v waiting for %q, want running again at its review step", r.State, r.Place, r.StepWait)
	}
	if r.JoinAttempt != 1 || r.JoinedHead != "" || r.JoinedInputs["a"] != "head-a" {
		t.Fatalf("restarted reviewer = %+v, want attempt 1 with A pinned and no proved head", r)
	}
	if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("after the todo a = %s, pass %d; want it passed: the restart of r returns nothing", a.State, a.Counts.Pass)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(t.Context(), tx, waitRoot, r.Generation, "r", "head-r", map[string]string{"a": "head-a"})
	})
	deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
	run := taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer)
	startsBefore := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
	rejection := intake.PullRequestReview{Repo: waitRepo, Number: 45, ID: 1, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
		Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review."}
	finishRetainedTaskReview(t, rig.pool, rig.engine, waitRoot, "r", rejection, "a")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		evidence, err := record.NewStore().Attestations(t.Context(), tx, waitRoot, r.Generation)
		if err != nil {
			return err
		}
		failed, ok := evidenceOf(evidence, "a", "r", 1)
		if !ok || failed.Verdict != "fail" || failed.Attempt != r.JoinAttempt || failed.Entry != run.Entry.Entry ||
			failed.SourceHead != "head-a" || failed.ReadHead != "head-r" {
			t.Fatalf("the rejection did not record a failure at the current reviewer entry and attempt: %+v", evidence)
		}
		return nil
	})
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
			releaseIntoNextChange(t, rig, gen, "r")
		})
	}
}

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
			report := restartedAttesterReport(t, rig, gen, claim.RoleReviewer, "rev-r", "", "r-reviewed")
			mustTake(t, "r's review of head-r", apply("r-reviewed", report))
			row := taskRoleRow(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer)
			if row.HandoffRecord != report.HandoffRecord || row.HandoffCommit != report.Commit || row.Decision != nil {
				t.Fatalf("the pending restarted review did not retain its report before approval: %+v", row)
			}
			review := intake.PullRequestReview{
				Repo: waitRepo, Number: 45, ID: 1, State: "approved", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true,
			}
			observeTaskReview(t, rig.pool, rig.engine, waitRoot, "r", review)
			decision := record.ReviewDecision{State: review.State, Head: review.CommitID, ReviewID: review.ID, Person: true}
			seedRetainedTaskReview(t, rig.pool, rig.engine, waitRoot, "r", decision)
			onTask(t, rig.pool, rig.engine, waitRoot, "r", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, err := rig.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				pull, err := rig.engine.scopePullRequestRow(ctx, tx, s)
				if err != nil {
					return err
				}
				if got := rig.engine.pullRound(s.roundAt(), row, pull, true); got.outcome != roundApproved {
					t.Fatalf("the retained person approval did not match the existing report at %s: %+v", report.Commit, got)
				}
				oldReport := row
				oldReport.HandoffCommit = "head-before-restart"
				if got := rig.engine.pullRound(s.roundAt(), oldReport, pull, true); got.outcome != roundStuck || got.cause != stuckApprovedOtherCode {
					t.Fatalf("a retained person approval stood for a different reviewed revision: %+v", got)
				}
				return rig.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pull, "")
			})
			kept := taskRoleRow(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer)
			if kept.HandoffRecord != row.HandoffRecord || kept.HandoffCommit != row.HandoffCommit || kept.HandoffVersion != row.HandoffVersion ||
				kept.Summary != row.Summary || !kept.CompletedAt.Equal(row.CompletedAt) {
				t.Fatalf("settling the retained person approval replaced the original report: before %+v, after %+v", row, kept)
			}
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

func restartAttester(t *testing.T, rig *waitRig, merged bool) {
	t.Helper()
	apply := applyFactsRaw(t, rig.pool, rig.engine)
	if !merged {
		mustTake(t, "the owner's stop of m", apply("stop-m", ownersStop(t, rig.issue(waitRoot), "m")))
	}
	mustTake(t, "the owner's stop of r", apply("stop-r", ownersStop(t, rig.issue(waitRoot), "r")))
	stopped := rig.issue(waitRoot)
	if stopped.Phase != phase.Held {
		t.Fatalf("before the todo the issue stands in %s, want held", stopped.Phase)
	}
	todo := personsTodo(waitRoot)
	todo.Seq = stopped.LastDispatchSeq + 1
	if merged {
		todoAsTheReleaseBefore(t, rig, todo)
	} else {
		mustTake(t, "a person's todo on the stopped root", apply("todo", todo))
	}
}

func restartedAttesterReport(t *testing.T, rig *waitRig, gen uint64, role claim.Role, agent claim.Agent, verdict, report string) intake.HandoffComplete {
	t.Helper()
	r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]
	if r.State != record.TaskRunning || r.Place != stepPlace(1) || r.StepWait != record.StepWaitNone ||
		r.JoinAttempt != 1 || r.JoinedHead != "" || r.JoinedInputs["a"] != "head-a" {
		t.Fatalf("restarted attester = %+v, want running at the first step of attempt 1 with A pinned and no proved head", r)
	}
	done := completedBy(t, waitRoot, role, agent, "r", verdict)
	done.Generation, done.Commit, done.HandoffRecord = gen, "head-r", report
	done.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", role).Entry.Entry
	done.AttestationRead = &intake.AttestationRead{Task: "r", Position: 1, Entry: done.Entry, Attempt: r.JoinAttempt,
		Head: "head-r", Inputs: map[string]string{"a": "head-a"}}
	return done
}

func todoAsTheReleaseBefore(t *testing.T, rig *waitRig, todo intake.DispatchIssue) {
	t.Helper()
	events := rig.engine.coreEvents
	rig.engine.coreEvents = noTaskVerifies{events}
	defer func() { rig.engine.coreEvents = events }()
	mustTake(t, "a person's todo on the stopped root, as a build without #11316 took it", applyFactsRaw(t, rig.pool, rig.engine)("todo", todo))
}

type noTaskVerifies struct{ CoreEvents }

func (noTaskVerifies) TaskVerifies(context.Context, pgx.Tx, string) (bool, error) { return false, nil }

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
			test := restartedAttesterReport(t, rig, gen, claim.RoleTester, "test-r", "pass", "r-tested")
			mustTake(t, "r's passing test at its first step", apply("r-tested", test))
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "r", record.TaskRunning, stepPlace(2))
			assertTask(t, tasks, "a", record.TaskPassed, stepPlace(1))
			if tc.merged && rig.issue(waitRoot).OwnState != record.IssueVerifying {
				t.Error("the move from r's testing to its review ended m's verifying")
			}
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
			before := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			finishRetainedTaskReview(t, rig.pool, rig.engine, waitRoot, "r", intake.PullRequestReview{
				Repo: waitRepo, Number: 45, ID: 1, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review.",
			}, "a")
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
			if got := noticesOfKind(t, rig.pool, waitRoot, "child-closed"); len(got) != 0 {
				t.Errorf("before Dispatch acknowledged the close the parent was told %+v", got)
			}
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
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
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
			review := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 1,
				State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
			observeTaskReview(t, f.pool, f.engine, f.issue.Key, "c", review)
			seedRetainedTaskReview(t, f.pool, f.engine, f.issue.Key, "c",
				record.ReviewDecision{State: review.State, Head: review.CommitID, Body: review.Body, ReviewID: review.ID, Person: true})
			onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				if !row.CompletedAt.Equal(seeded.CompletedAt) || row.Verdict != seeded.Verdict || row.HandoffCommit != "" || row.HandoffRecord != "" {
					t.Fatalf("the old completed-without-report reviewer changed before the rejection: %+v", row)
				}
				run, err := f.engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				if err := f.engine.store.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation,
					Task: "a", Attester: "c", Position: row.StepPlace, Entry: run.Entry.Entry, Attempt: before["c"].JoinAttempt,
					SourceHead: before["a"].PassedHead, ReadHead: review.CommitID, Verdict: "fail"}); err != nil {
					return err
				}
				return f.engine.transition(ctx, tx, s, TriggerReviewRejected, record.TaskPlace{}, row, &pr, review.Body)
			})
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

func walkedReviewerBesideA(t *testing.T, merged bool) (*waitRig, uint64) {
	return walkedAttesterBesideA(t, merged, []string{"reviewer"}, []claim.Agent{"rev-r"})
}

func walkedAttesterBesideA(t *testing.T, merged bool, steps []string, agents []claim.Agent) (*waitRig, uint64) {
	t.Helper()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		{id: "r", steps: steps, agents: agents, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(len(steps))},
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

func finishRetainedTaskReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue, task string, review intake.PullRequestReview, failed ...string) {
	t.Helper()
	observeTaskReview(t, pool, engine, issue, task, review)
	seedRetainedTaskReview(t, pool, engine, issue, task, record.ReviewDecision{
		State: review.State, Head: review.CommitID, Body: review.Body, ReviewID: review.ID,
	})
	run := taskRoleRun(t, pool, engine, issue, task, claim.RoleReviewer)
	result := intake.HandoffComplete{
		Issue: issue, Task: task, Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: claim.RoleReviewer, Claim: run.Claim,
		Commit: review.CommitID, Summary: review.Body, HandoffRecord: "accepted-review-" + task, HandoffVersion: 1, FailedTasks: failed,
	}
	mustTake(t, "the retained review report", completeRaw(t, pool, engine, result.HandoffRecord, result))
}

func observeTaskReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue, task string, review intake.PullRequestReview) {
	t.Helper()
	prior := taskRoleRow(t, pool, engine, issue, task, claim.RoleReviewer)
	tasks := tasksOf(t, pool, engine, issue)
	mustTake(t, "the GitHub observation", applyFactsRaw(t, pool, engine)("observe-"+task+"-review", review))
	if pr := storedPullRequest(t, pool, review.Repo, review.Number); pr == nil || pr.ReviewSeen.ID != review.ID {
		t.Fatalf("the review observation %d was not recorded on %s#%d: %+v", review.ID, review.Repo, review.Number, pr)
	}
	if row := taskRoleRow(t, pool, engine, issue, task, claim.RoleReviewer); !reflect.DeepEqual(row, prior) {
		t.Fatalf("the observation changed the reviewer row before its accepted report: %+v", row)
	}
	if after := tasksOf(t, pool, engine, issue); !reflect.DeepEqual(tasks, after) {
		t.Fatalf("the observation changed task state before an accepted report: before %+v, after %+v", tasks, after)
	}
}

func seedRetainedTaskReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue, task string, decision record.ReviewDecision) {
	t.Helper()
	row := taskRoleRow(t, pool, engine, issue, task, claim.RoleReviewer)
	row.Decision = &decision
	seedPhase(t, pool, row)
}
