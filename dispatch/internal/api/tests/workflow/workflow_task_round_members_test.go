//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// TestAFailedRoundTakesNoLateCheckerAndUnrelatedChecksDoNotHoldIt fails producer a's work while
// owed, a confirmed check of a, still runs, late, a check of a that was taken but not confirmed,
// waits, and aside, a confirmed check of the unrelated producer b, runs. The round holds failing
// and owed alone. Late cannot launch into it, while after, a check of b taken once the failure is
// recorded, still launches. Owed's report then returns a, with aside and after still running, and
// b keeps its attempt.
func TestAFailedRoundTakesNoLateCheckerAndUnrelatedChecksDoNotHoldIt(t *testing.T) {
	t.Parallel()
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t), Team: uuid.NewString()}
	check := func(id, target string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{target}, "attests": []string{target}}
	}
	f.SetPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		check("failing", "a"), check("owed", "a"), check("late", "a"), check("aside", "b"), check("after", "b"))
	run := func(task string) (attempt, binding string, worker testserver.TourCaller) {
		t.Helper()
		attempt = f.Take(t, task, f.Team)
		worker = f.Worker(t, "session-round-"+task)
		return attempt, f.Confirm(t, attempt, f.Team, worker), worker
	}
	for _, producer := range []string{"a", "b"} {
		attempt, binding, worker := run(producer)
		f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + producer, Commit: apitest.TaskWorkflowHead, Body: "{}"})
	}
	a, b := apitest.TaskSlotIn(t, f.Workflow(t), "a").Attempt, apitest.TaskSlotIn(t, f.Workflow(t), "b").Attempt
	failing, failingBinding, failingWorker := run("failing")
	owed, owedBinding, owedWorker := run("owed")
	aside, _, _ := run("aside")
	late := f.Take(t, "late", f.Team)
	failure := f.ReportFor(t, failing, failingBinding, failingWorker,
		report.Facts{Summary: "The work of a fails", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	requireMembers := func(stage string) {
		t.Helper()
		rounds := f.Workflow(t).FailureRounds
		if len(rounds) != 1 || !sameIDs(rounds[0].Members, failing, owed) {
			t.Fatalf("%s: rounds %+v, want one that holds failing %s and owed %s alone; not late %s or aside %s",
				stage, rounds, failing, owed, late, aside)
		}
	}
	requireMembers("after the failure")
	lateWorker := f.Worker(t, "session-round-late")
	apitest.WantStatus(t, "the check taken but not confirmed when a failed cannot launch into the round", f.Call(t, http.MethodPut,
		"/runs/"+late+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": lateWorker.Token, "binding_id": uuid.NewString(), "readiness_revision": f.LaunchRevision(t, late),
		}), http.StatusConflict)
	after, _, _ := run("after")
	requireMembers("after late was refused and after launched")

	passed := f.ReportFor(t, owed, owedBinding, owedWorker, report.Facts{Summary: "The work of a passes", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	produced := apitest.TaskAttemptIn(t, f.Workflow(t), a).Report
	f.TaskWorkflowRig.TakeReturned(t, "a", "", *produced, []string{failure.ID})
	settled := f.Workflow(t)
	if len(settled.FailureRounds) != 0 {
		t.Fatalf("the round still waits after its last member reported, with aside %s and after %s running: %+v", aside, after, settled.FailureRounds)
	}
	for _, running := range []string{aside, after} {
		if attempt := apitest.TaskAttemptIn(t, settled, running); attempt.Report != nil || attempt.LatestLaunch() == nil {
			t.Fatalf("unrelated check %s is not still running: %+v", running, attempt)
		}
	}
	next := apitest.TaskSlotIn(t, settled, "a").Attempt
	if next == "" || next == a {
		t.Fatalf("a did not return once its round settled: slot attempt %q, failed attempt %s", next, a)
	}
	if findings := apitest.TaskAttemptIn(t, settled, next).Findings; !sameIDs(findings, failure.ID, passed.ID) {
		t.Fatalf("a's return got findings %v, want the reports of failing %s and owed %s alone", findings, failure.ID, passed.ID)
	}
	if kept := apitest.TaskSlotIn(t, settled, "b").Attempt; kept != b {
		t.Fatalf("b's attempt moved from %s to %s, though no check failed it", b, kept)
	}
}

// TestARoundMemberRestartsOnlyAfterItsLaunchEndsAndItsOldLaunchCannotPass captures owed, a
// confirmed review of join, in the round that failing's report opens. In exit, owed's launch 1
// ends without a report: launch 2 is refused while launch 1 is active and confirmed once it
// ended, launch 1's late pass is history and settles nothing, and launch 2's report settles the
// round. In release, owed is released after its launch ended and taken again on its pinned input:
// launch 1's late pass is history, the replacement still owes its report, and that report settles
// the round.
func TestARoundMemberRestartsOnlyAfterItsLaunchEndsAndItsOldLaunchCannotPass(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"exit", "release"} {
		t.Run(path, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("failing"), apitest.ReviewOfJoin("owed"))
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			failing, owed := f.Take(t, "failing", f.Team), f.Take(t, "owed", f.Team)
			reviewer := f.Worker(t, "session-owed-reviewer")
			owedBinding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
			tester := f.Worker(t, "session-failing-reviewer")
			failure := f.ReportReview(t, failing, f.ConfirmAt(t, failing, tester, apitest.TaskWorkflowHead), tester, "fail")
			requireOpen := func(stage string, current string) {
				t.Helper()
				w := f.Workflow(t)
				if len(w.FailureRounds) != 1 || !slices.Contains(w.FailureRounds[0].Members, owed) {
					t.Fatalf("%s: rounds %+v, want the one round that holds owed %s", stage, w.FailureRounds, owed)
				}
				if slot := apitest.TaskSlotIn(t, w, "join"); slot.Attempt != join {
					t.Fatalf("%s: join moved to %s before owed reported", stage, slot.Attempt)
				}
				if a := apitest.TaskAttemptIn(t, w, current); a.Report != nil || a.PassStands || !a.Current {
					t.Fatalf("%s: owed's current attempt %+v holds a result", stage, a)
				}
			}
			requireOpen("after the failure", owed)
			launch := func(attempt string, number int, worker testserver.TourCaller, binding string) *httptest.ResponseRecorder {
				return f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+strconv.Itoa(number)+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
					"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead,
					"readiness_revision": f.LaunchRevision(t, attempt),
				})
			}
			pass := report.Facts{Summary: "Review pass", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			var current, binding string
			var worker testserver.TourCaller
			switch path {
			case "exit":
				restarted := f.Worker(t, "session-owed-restarted")
				binding = uuid.NewString()
				apitest.WantStatus(t, "refuse owed's launch 2 while its launch 1 is active", launch(owed, 2, restarted, binding), http.StatusConflict)
				apitest.WantStatus(t, "owed's launch 1 ends without a report", f.Call(t, http.MethodDelete,
					"/runs/"+owed+"/launches/1", f.Daemon, nil), http.StatusOK)
				requireOpen("after launch 1 ended", owed)
				apitest.WantStatus(t, "confirm owed's launch 2 once launch 1 ended", launch(owed, 2, restarted, binding), http.StatusOK)
				current, worker = owed, restarted
			case "release":
				closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close owed", f.Call(t, http.MethodPost,
					"/tasks/owed/release/close", f.Daemon, map[string]string{"team_run": f.Team, "attempt": owed}), http.StatusOK))
				apitest.WantStatus(t, "release owed after its launch ended", f.Call(t, http.MethodPost, "/tasks/owed/release/open", f.Daemon,
					map[string]any{"team_run": f.Team, "release_id": closed.ReleaseID,
						"ended": []workflowstore.LaunchEnd{{Attempt: owed, Number: 1, BindingID: owedBinding}}}), http.StatusOK)
				current = f.Take(t, "owed", f.Team)
				if current == owed {
					t.Fatalf("the retake reused released attempt %s", owed)
				}
				worker, binding = reviewer, f.ConfirmAt(t, current, reviewer, apitest.TaskWorkflowHead)
			}
			old := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the old launch's late pass",
				f.Submit(t, owed, owedBinding, reviewer, pass), http.StatusOK))
			if old.Status != report.Historical || old.Run != owed || old.Launch != 1 {
				t.Fatalf("the old launch's late pass is %+v, want history of launch 1 of %s", old, owed)
			}
			requireOpen("after the old launch's late pass", current)

			number := uint64(1)
			if path == "exit" {
				number = 2
			}
			counted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the current launch reports", f.Serve(f.ReportRequest(t, current, worker,
				report.Submission{Launch: number, BindingID: binding, Facts: pass}, uuid.NewString())), http.StatusOK))
			if counted.Status != report.Accepted || counted.Run != current || counted.Launch != number {
				t.Fatalf("the current launch's pass is %+v, want accepted on launch %d of %s", counted, number, current)
			}
			produced := apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
			f.TaskWorkflowRig.TakeReturned(t, "join", "", *produced, []string{failure.ID})
			settled := f.Workflow(t)
			next := apitest.TaskSlotIn(t, settled, "join").Attempt
			if len(settled.FailureRounds) != 0 || next == "" || next == join {
				t.Fatalf("the current launch's report did not settle the round: join %q, rounds %+v", next, settled.FailureRounds)
			}
			if findings := apitest.TaskAttemptIn(t, settled, next).Findings; !sameIDs(findings, failure.ID, counted.ID) {
				t.Fatalf("join's return got findings %v, want failing's %s and the current launch's %s, not the old launch's %s",
					findings, failure.ID, counted.ID, old.ID)
			}
		})
	}
}

// TestTheChecksAfterACIRepairRoundRunOnTheRepairedRevision is case 4 on an explicit graph with no
// acceptance task. A failed build starts work's fix while test and review run. Test's failure of
// work goes to that fix and starts no second return; the fix reports a new revision while review
// still owes its report, so the round stays open; review's report settles it with no further
// return. The next test and review take the fix as their input and launch at its revision alone.
func TestTheChecksAfterACIRepairRoundRunOnTheRepairedRevision(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-repair-implementer")
	produced := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test, review := f.Take(t, "test", f.Team), f.Take(t, "review", f.Team)
	tester, reviewer := f.Worker(t, "session-repair-tester"), f.Worker(t, "session-repair-reviewer")
	testBinding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	reviewBinding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	f.TaskWorkflowRig.TakeReturned(t, "work", "", produced, nil, "build")
	repairing := f.Workflow(t)
	if len(repairing.CIFailures) != 1 || repairing.CIFailures[0].Source != work || len(repairing.FailureRounds) != 1 {
		t.Fatalf("the failed build started no fix of %s: %+v, rounds %+v", work, repairing.CIFailures, repairing.FailureRounds)
	}
	fix := repairing.CIFailures[0].Fix
	attempts := func(w workflowstore.TaskWorkflow) []string {
		var ids []string
		for _, a := range w.Attempts {
			if a.Task == "work" {
				ids = append(ids, a.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{work, fix}
	slices.Sort(both)
	requireOneRepair := func(stage string, rounds int) workflowstore.TaskWorkflow {
		t.Helper()
		w := f.Workflow(t)
		if got := attempts(w); !slices.Equal(got, both) || apitest.TaskSlotIn(t, w, "work").Attempt != fix || len(w.FailureRounds) != rounds {
			t.Fatalf("%s: work has attempts %v and slot %s with rounds %+v; want %v, the fix %s and %d rounds",
				stage, got, apitest.TaskSlotIn(t, w, "work").Attempt, w.FailureRounds, both, fix, rounds)
		}
		return w
	}
	fixer := f.Worker(t, "session-repair-fixer")
	fixBinding := f.ConfirmAt(t, fix, fixer, apitest.TaskWorkflowHead)
	f.ReportFor(t, test, testBinding, tester, report.Facts{Summary: "Test finds a failing case", Verdict: "fail",
		FailedTasks: []string{"work"}, Commit: apitest.TaskWorkflowHead, Body: `{"finding":"a failing case"}`})
	requireOneRepair("after test failed work during the repair", 1)

	f.ReportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Repaired the build", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})
	requireOneRepair("after the fix reported its new revision while review owes its report", 1)
	f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Review passes", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	requireOneRepair("after review reported", 0)

	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	for _, task := range []string{"test", "review"} {
		next := f.Take(t, task, f.Team)
		if inputs := apitest.TaskAttemptIn(t, f.Workflow(t), next).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: fix, Attests: true}}) {
			t.Fatalf("the next %s %s uses inputs %+v, want the fix %s", task, next, inputs, fix)
		}
		worker := f.Worker(t, "session-repair-next-"+task)
		old, _ := f.LaunchAt(t, next, worker, apitest.TaskWorkflowHead)
		apitest.WantStatus(t, "refuse the next "+task+" at the revision before the repair", old, http.StatusConflict)
		f.ConfirmAt(t, next, worker, apitest.LifecycleNextHead)
	}
	requireOneRepair("after the next checks launched", 0)
}

// sameIDs reports whether got holds exactly the ids of want, in any order.
func sameIDs(got []string, want ...string) bool {
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}
