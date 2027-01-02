//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// v-testing-all-applicable: two attested unmerged inputs share a pull whose two applicable checks
// fail, so either input is a valid failed_tasks choice. From equivalent states, naming only the first
// returns only the first, and naming only the second returns only the second; the other input stays
// in place, the failure round fails exactly the named attempt, and the failure names both checks. A
// task that the test needs but does not attest, on another pull at the same commit, cannot be named.
// Control: discard failed_tasks (both inputs return), replace it with the other input (the wrong one
// returns), or accept the unattested task (its refusal is missing).
func TestTaskTesterNamedFailedTaskChoosesWhichInputReturns(t *testing.T) {
	t.Parallel()
	for _, named := range []string{"left", "right"} {
		t.Run(named, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t)
			const outsidePull = apitest.SettlementPull + 1
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, outsidePull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, outsidePull)
			// The test attests both inputs on their shared pull request, so it names that pull.
			f.SetPlan(t,
				map[string]any{"id": "left", "role": "implementer", "merges": false},
				map[string]any{"id": "right", "role": "implementer", "merges": false},
				map[string]any{"id": "outside", "role": "implementer", "merges": false},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"outside"},
					"pull_request": apitest.SettlementPull})
			producer := f.Worker(t, "session-implementer")
			inputs := map[string]report.Receipt{}
			for _, task := range []string{"left", "right", "outside"} {
				input := f.Take(t, task, f.Team)
				pull := apitest.SettlementPull
				if task == "outside" {
					pull = outsidePull
				}
				binding := uuid.NewString()
				apitest.WantStatus(t, "confirm the "+task+" input", f.Call(t, http.MethodPut, "/runs/"+input+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": producer.Token, "binding_id": binding, "agent_key": producer.Token,
					"repository": apitest.SettlementRepo, "pull_request": pull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, input),
				}), http.StatusOK)
				inputs[task] = f.ReportFor(t, input, binding, producer, report.Facts{Summary: "Produced the " + task + " work", Commit: apitest.TaskWorkflowHead, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}})
			}
			test := f.Take(t, "test", f.Team)
			tester := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
			f.PublishAt(t, apitest.TaskWorkflowHead, nil,
				*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "a-proof", State: "no", Reason: "fail", Version: 1}),
				*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "b-proof", State: "no", Reason: "fail", Version: 1}))

			for _, outside := range [][]string{{"outside"}, {named, "outside"}} {
				apitest.RequireRefused(t,
					f.Submit(t, test, binding, tester, report.Facts{Summary: "Names an unattested task", FailedTasks: outside, Body: "{}"}),
					http.StatusBadRequest, "RUN_REPORT_INPUT", "failed_tasks")
			}
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), test); got.Report != nil {
				t.Fatalf("a refused report left receipt %+v", got.Report)
			}

			receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Both inputs fail; " + named + " is named", FailedTasks: []string{named}, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "fail")
			before := f.Workflow(t)
			if len(before.FailureRounds) != 1 || !slices.Equal(before.FailureRounds[0].Failed, []string{inputs[named].Run}) {
				t.Fatalf("the report must open one round failing only %s: %+v", named, before.FailureRounds)
			}
			if len(before.Attempts) != 4 || apitest.TaskSlotIn(t, before, named).Attempt != inputs[named].Run {
				t.Fatalf("the report returned %s before the holder requested it: %+v", named, before)
			}
			next := f.TaskWorkflowRig.TakeReturned(t, named, "", inputs[named], []string{receipt.ID})
			after := f.Workflow(t)
			kept := map[string]string{"left": "right", "right": "left"}[named]
			returned := apitest.TaskAttemptIn(t, after, next)
			if apitest.TaskSlotIn(t, after, named).Attempt != next || returned.Previous != inputs[named].Run ||
				!slices.Equal(returned.Findings, []string{receipt.ID}) || len(after.Attempts) != 5 {
				t.Fatalf("naming %s did not return its attempt %s with the report as findings: %+v", named, inputs[named].Run, returned)
			}
			for _, task := range []string{kept, "outside"} {
				if slot := apitest.TaskSlotIn(t, after, task); slot.Attempt != inputs[task].Run || !apitest.TaskAttemptIn(t, after, inputs[task].Run).Current {
					t.Fatalf("naming %s moved the %s input %s: %+v", named, task, inputs[task].Run, slot)
				}
			}
			if got := testerAttemptView(t, f, test).ChecksNotPassed; !slices.Equal(got, []string{"a-proof", "b-proof"}) {
				t.Fatalf("the failure names checks %v, want a-proof and b-proof", got)
			}
			var rounds int
			var failed []string
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) over (), failed::text[]
				from workflow_task_failure_rounds where issue_key = $1`, f.Issue.Key).Scan(&rounds, &failed); err != nil ||
				rounds != 1 || !slices.Equal(failed, []string{inputs[named].Run}) {
				t.Fatalf("the issue holds %d failure rounds, the first failing %v; want one round failing exactly %s (%v)", rounds, failed, inputs[named].Run, err)
			}
			if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
				t.Fatalf("the named failure owed notices %+v, want none: no input has a running dependent", notices)
			}
		})
	}
}

// v-testing-no-single-verdict: a contrary verdict decides nothing while the checks are delayed. The
// report waits, releases nothing and returns nothing, and its answer tells the tester that Dispatch
// did not use the verdict; when the states arrive, they decide. Control: obey a submitted fail, or
// pass a waiting receipt, and the dependent or the return follows the verdict instead of the checks.
func TestTaskTesterContraryVerdictWaitsForDelayedChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verdict, state, reason, want string
	}{
		{name: "fail before checks that pass", verdict: "fail", state: "yes", want: "pass"},
		{name: "pass before checks that fail", verdict: "pass", state: "no", reason: "fail", want: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
				map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
			attempt := f.Take(t, "test", f.Team)
			worker := f.Worker(t, "session-tester")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			proof := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
			answer := apitest.WantStatus(t, "record the tester's report", f.Submit(t, attempt, binding, worker,
				report.Facts{Summary: "Ran the checks", Verdict: tc.verdict, Body: "{}"}), http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, answer)
			if got, _ := apitest.DecodeBody[map[string]any](t, answer)["notice"].(string); got != testerVerdictNotice {
				t.Fatalf("the answer %s tells the tester %q, want %q", answer.Body, got, testerVerdictNotice)
			}
			f.RequireStoredDecision(t, receipt.ID, "waiting")
			if before := f.Workflow(t); apitest.TaskSlotIn(t, before, "next").Ready || apitest.TaskSlotIn(t, before, "test").Attempt != attempt ||
				len(before.FailureRounds) != 0 || apitest.TaskAttemptIn(t, before, attempt).PassStands {
				t.Fatalf("the %s verdict acted before the checks decided: %+v", tc.verdict, before)
			}

			(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = tc.state, tc.reason
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
			f.RequireStoredDecision(t, receipt.ID, tc.want)
			after := f.Workflow(t)
			if ready := apitest.TaskSlotIn(t, after, "next").Ready; ready != (tc.want == "pass") {
				t.Fatalf("the dependent is ready=%t after the checks decided %s: %+v", ready, tc.want, after.Tasks)
			}
			if apitest.TaskSlotIn(t, after, "test").Attempt != attempt {
				t.Fatalf("the checks decided %s and replaced the tester before a Return: %+v", tc.want, after.Tasks)
			}
			if tc.want == "fail" {
				next := f.TaskWorkflowRig.TakeReturned(t, "test", "", receipt, []string{receipt.ID})
				after = f.Workflow(t)
				replacement := apitest.TaskAttemptIn(t, after, next)
				if apitest.TaskSlotIn(t, after, "test").Attempt != next || replacement.Previous != attempt ||
					apitest.TaskSlotIn(t, after, "next").Ready || len(after.Attempts) != 2 {
					t.Fatalf("the signed Return did not replace the standalone tester once while its dependent waited: %+v", after)
				}
			}
			read := apitest.WantStatus(t, "read the receipt", f.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+receipt.ID, worker, nil), http.StatusOK)
			if got, _ := apitest.DecodeBody[map[string]any](t, read)["notice"].(string); got != testerVerdictNotice {
				t.Fatalf("the receipt read %s tells the tester %q, want %q", read.Body, got, testerVerdictNotice)
			}
		})
	}
}

const testerVerdictNotice = "Dispatch did not use your verdict; the recorded checks decide."

// v-testing-no-single-verdict: an invalid binding, a wrong reporter, a wrong target (another commit
// or another attempt's run) and a stale attempt change nothing, before and after checks that would
// pass the report are published. The stale attempt's report is kept as history; only the current
// attempt's own report decides. Control: let check evidence bypass a refusal, or let the stale
// report write the current attempt, and a receipt, decision or dependent start appears.
func TestTaskTesterRefusedAndStaleReportsChangeNothingWithPassingChecks(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	stale := f.Take(t, "test", f.Team)
	staleWorker := f.Worker(t, "session-stale-tester")
	staleBinding := f.ConfirmAt(t, stale, staleWorker, apitest.TaskWorkflowHead)
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the first attempt's task", f.Call(t, http.MethodPost,
		"/tasks/test/release/close", f.Daemon, report.TaskCloseInput{TeamRun: f.Team, Attempt: stale}), http.StatusOK))
	apitest.WantStatus(t, "release the first attempt", f.Call(t, http.MethodPost, "/tasks/test/release/open", f.Daemon, report.TaskOpenInput{
		TeamRun: f.Team, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{{Attempt: stale, Number: 1, BindingID: staleBinding}},
	}), http.StatusOK)
	current := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-current-tester")
	binding := f.ConfirmAt(t, current, worker, apitest.TaskWorkflowHead)
	intruder := f.Worker(t, "session-wrong-reporter")
	facts := report.Facts{Summary: "Ran the checks", Verdict: "pass", Body: "{}"}
	unchanged := func(stage string) {
		t.Helper()
		after := f.Workflow(t)
		got := apitest.TaskAttemptIn(t, after, current)
		if got.Report != nil || got.Decision != "" || got.PassStands || apitest.TaskSlotIn(t, after, "test").Attempt != current ||
			apitest.TaskSlotIn(t, after, "next").Ready || len(after.FailureRounds) != 0 || len(after.Defects) != 0 {
			t.Fatalf("%s changed the current attempt %s or released its dependent: %+v", stage, current, after)
		}
	}
	var history report.Receipt
	attempts := func(evidence string) {
		t.Helper()
		for _, tc := range []struct {
			name         string
			run, binding string
			caller       testserver.TourCaller
			commit       string
			status       int
			code         string
			names        []string
		}{
			{name: "invalid binding", run: current, binding: uuid.NewString(), caller: worker, status: http.StatusConflict, code: "RUN_REPORT_CONFLICT"},
			{name: "wrong reporter", run: current, binding: binding, caller: intruder, status: http.StatusForbidden, code: "RUN_REPORT_FORBIDDEN"},
			{name: "wrong commit", run: current, binding: binding, caller: worker, commit: apitest.LifecycleNextHead, status: http.StatusConflict, code: "RUN_REPORT_CONFLICT",
				names: []string{apitest.LifecycleNextHead, apitest.TaskWorkflowHead}},
			{name: "another attempt's run", run: stale, binding: binding, caller: worker, status: http.StatusForbidden, code: "RUN_REPORT_FORBIDDEN"},
		} {
			sent := facts
			sent.Commit = tc.commit
			apitest.RequireRefused(t, f.Submit(t, tc.run, tc.binding, tc.caller, sent), tc.status, tc.code, tc.names...)
			unchanged(tc.name + " " + evidence)
		}
		kept := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the stale attempt's report "+evidence,
			f.Submit(t, stale, staleBinding, staleWorker, facts), http.StatusOK))
		if kept.ID == "" || kept.Status != report.Historical || kept.Run != stale || history.ID != "" && kept.ID != history.ID {
			t.Fatalf("the stale attempt's report %s answered %+v, want its one historical receipt", evidence, kept)
		}
		history = kept
		unchanged("the stale attempt's report " + evidence)
	}
	attempts("without check evidence")
	pass := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull+1, apitest.LifecycleNextHead, "open", f.Issue.Key)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, pass),
		taskTesterHead(apitest.LifecycleNextHead, apitest.SettlementPull+1, pass))
	attempts("with passing check evidence")

	applied := f.ReportFor(t, current, binding, worker, report.Facts{Summary: "Ran the checks", Body: "{}"})
	f.RequireStoredDecision(t, applied.ID, "pass")
	if after := f.Workflow(t); !apitest.TaskSlotIn(t, after, "next").Ready || !apitest.TaskAttemptIn(t, after, current).PassStands {
		t.Fatalf("the current attempt's own report did not decide: %+v", after)
	}
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reread the stale attempt's receipt",
		f.Call(t, http.MethodGet, "/runs/"+stale+"/reports/"+history.ID, staleWorker, nil), http.StatusOK))
	if read.Status != report.Historical || read.ID == applied.ID {
		t.Fatalf("the stale receipt reads %+v beside the applied %s, want it kept as history", read, applied.ID)
	}
}

// v-testing-all-applicable: a check declared by a test reaches a testing report as a CI row, because
// its CI job runs that test. Its test_not_run, test_fail and test_unknown results neither hold nor
// fail the tester, alone or beside a genuine applicable failure, which alone is named and returns the
// unmerged input. test_fail keeps its separate fix: the producer's CI fix, which leaves the tester's
// pass on the replaced input stale. Control: let the tester read CI rows, and a test-declared result
// holds or fails the report, or is named.
func TestTaskTesterTestDeclaredResultsKeepTheirSeparateFix(t *testing.T) {
	t.Parallel()
	for _, declared := range []struct {
		name, state, reason, ci string
		fix                     bool
	}{
		{name: "test_not_run", state: "no", reason: "no_result", ci: "not_started"},
		{name: "test_fail", state: "no", reason: "fail", ci: "job_recorded", fix: true},
		{name: "test_unknown", state: "no", reason: "no_result", ci: "read_failed"},
	} {
		for _, genuine := range []bool{false, true} {
			name := declared.name + " alone"
			if genuine {
				name = declared.name + " beside a genuine failure"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := testserver.NewTaskSettlementFixture(t,
					map[string]any{"id": "work", "role": "implementer", "merges": false},
					map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
				producer := f.Worker(t, "session-implementer")
				work := f.Take(t, "work", f.Team)
				original := f.ReportFor(t, work, f.ConfirmAt(t, work, producer, apitest.TaskWorkflowHead), producer, report.Facts{
					Summary: "Produced the work", Commit: apitest.TaskWorkflowHead, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
				test := f.Take(t, "test", f.Team)
				tester := f.Worker(t, "session-tester")
				binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
				receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Ran the checks", Body: "{}"})
				manual := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "manual-proof", State: "yes", Version: 1})
				if genuine {
					manual = *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "manual-proof", State: "no", Reason: "fail", Version: 1})
				}
				f.PublishAt(t, apitest.TaskWorkflowHead, nil, manual, *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{
					Check: "test-declared-proof", State: declared.state, Reason: declared.reason, CiCase: declared.ci, Version: 1}))
				want, notPassed := "pass", []string(nil)
				if genuine {
					want, notPassed = "fail", []string{"manual-proof"}
				}
				f.RequireStoredDecision(t, receipt.ID, want)
				if got := testerAttemptView(t, f, test).ChecksNotPassed; !slices.Equal(got, notPassed) {
					t.Fatalf("the report names checks %v, want %v", got, notPassed)
				}
				held := f.Workflow(t)
				if apitest.TaskSlotIn(t, held, "work").Attempt != work || apitest.TaskSlotIn(t, held, "test").Attempt != test || len(held.Attempts) != 2 {
					t.Fatalf("check publication replaced work before the holder requested a Return: %+v", held)
				}
				var fixes, findings []string
				if genuine {
					findings = []string{receipt.ID}
				}
				for _, failure := range held.CIFailures {
					if failure.Source == work {
						if failure.Fix != "" {
							t.Fatalf("check publication assigned a CI fix before Return: %+v", failure)
						}
						fixes = append(fixes, failure.Check)
					}
				}
				if declared.fix != slices.Equal(fixes, []string{"test-declared-proof"}) || !declared.fix && len(fixes) != 0 {
					t.Fatalf("the work's CI failures name %v; a %s result starts a fix: %t", fixes, declared.name, declared.fix)
				}
				next := work
				wantAttempts := len(held.Attempts)
				if genuine || declared.fix {
					next = f.TaskWorkflowRig.TakeReturned(t, "work", "", original, findings, fixes...)
					wantAttempts++
				}
				after := f.Workflow(t)
				f.RequireStoredDecision(t, receipt.ID, want)
				if !genuine && apitest.TaskAttemptIn(t, after, test).PassStands == declared.fix {
					t.Fatalf("after a %s result alone the tester's pass stands=%t: %+v", declared.name, !declared.fix, after)
				}
				returned := apitest.TaskAttemptIn(t, after, next)
				if apitest.TaskSlotIn(t, after, "work").Attempt != next || next != work && returned.Previous != work ||
					apitest.TaskSlotIn(t, after, "test").Attempt != test || len(after.Attempts) != wantAttempts {
					t.Fatalf("a %s result (beside a genuine failure: %t) moved the unmerged work %s wrongly, or the tester: %+v", declared.name, genuine, work, after)
				}
				if declared.fix && (returned.FixCheck != "test-declared-proof" || len(after.CIFailures) != 1 ||
					after.CIFailures[0].Source != work || after.CIFailures[0].Fix != next) {
					t.Fatalf("the work's fix %s did not retain the exact CI failure: attempt=%+v failures=%+v", next, returned, after.CIFailures)
				}
			})
		}
	}
}
