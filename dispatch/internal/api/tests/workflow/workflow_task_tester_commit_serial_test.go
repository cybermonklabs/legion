//go:build testhooks

package workflow_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func TestTaskTesterOpenPassTakesTheNewerFailureOnce(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	implementer := f.Worker(t, "session-implementer")
	work := f.Take(t, "work", f.Team)
	original := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	proof := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	passSerial := issueCheckSerial(t, f)

	facts := report.Facts{Summary: "Tested the change", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	key := uuid.NewString()
	submit := func(key string) report.Receipt {
		t.Helper()
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the tester's report",
			f.Serve(f.ReportRequest(t, test, tester, report.Submission{Launch: 1, BindingID: binding, Facts: facts}, key)), http.StatusOK))
	}
	first := submit(key)
	if first.ID == "" || first.Status != report.Accepted {
		t.Fatalf("tester receipt = %+v, want an accepted receipt", first)
	}
	requireTesterDecision(t, f, first.ID, "pass", passSerial)
	if view := f.Workflow(t); !apitest.TaskSlotIn(t, view, "next").Ready || !apitest.TaskAttemptIn(t, view, test).PassStands {
		t.Fatalf("the check pass did not stand for the dependent: %+v", view)
	}

	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "no", "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	failSerial := issueCheckSerial(t, f)
	if failSerial <= passSerial {
		t.Fatalf("the failure was published at serial %d, want one after the pass's serial %d", failSerial, passSerial)
	}
	requireTesterDecision(t, f, first.ID, "fail", failSerial)
	held := f.Workflow(t)
	if apitest.TaskSlotIn(t, held, "work").Attempt != work || apitest.TaskSlotIn(t, held, "next").Ready ||
		len(held.Attempts) != 2 || len(held.FailureRounds) != 1 {
		t.Fatalf("the later failure must hold one round before Return: %+v", held)
	}
	returned := f.TaskWorkflowRig.TakeReturned(t, "work", "", original, []string{first.ID})
	failed := f.Workflow(t)
	if apitest.TaskSlotIn(t, failed, "work").Attempt != returned || apitest.TaskAttemptIn(t, failed, returned).Previous != work || len(failed.Attempts) != 3 {
		t.Fatalf("the failure did not return %s once: %+v", work, failed)
	}
	requireOneReturn := func(label string) {
		t.Helper()
		view := f.Workflow(t)
		if apitest.TaskSlotIn(t, view, "next").Ready || !reflect.DeepEqual(view.Attempts, failed.Attempts) {
			t.Fatalf("%s changed the failed test: before %+v, after %+v", label, failed, view)
		}
		var rounds, receipts int
		if err := f.Database.Pool.QueryRow(t.Context(), `select
			(select count(*) from workflow_task_failure_rounds where issue_key = $1),
			(select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2)`, f.Issue.Key, test).Scan(&rounds, &receipts); err != nil ||
			rounds != 1 || receipts != 1 {
			t.Fatalf("%s left %d failure rounds and %d receipts of %s, want one of each: %v", label, rounds, receipts, test, err)
		}
		read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reload the original receipt",
			f.Call(t, http.MethodGet, "/runs/"+test+"/reports/"+first.ID, tester, nil), http.StatusOK))
		if !reflect.DeepEqual(read, first) {
			t.Fatalf("%s changed the original receipt: %+v, want %+v", label, read, first)
		}
	}
	requireOneReturn("the newer failure")

	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "yes", ""
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	if republished := issueCheckSerial(t, f); republished <= failSerial {
		t.Fatalf("the pass's states were republished at serial %d, want one after the failure's serial %d", republished, failSerial)
	}
	requireTesterDecision(t, f, first.ID, "fail", failSerial)
	requireOneReturn("republishing the pass's states")

	for _, replayKey := range []string{key, uuid.NewString()} {
		if replay := submit(replayKey); !reflect.DeepEqual(replay, first) {
			t.Fatalf("a replay of the original submission answered %+v, want %+v", replay, first)
		}
		requireTesterDecision(t, f, first.ID, "fail", failSerial)
		requireOneReturn("a replay of the original submission")
	}

	repaired := f.ReportFor(t, returned, f.ConfirmAt(t, returned, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Reran the change at the same commit", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	retest := f.Take(t, "test", f.Team)
	retester := f.Worker(t, "session-retester")
	second := f.ReportFor(t, retest, f.ConfirmAt(t, retest, retester, apitest.TaskWorkflowHead), retester, facts)
	if retest == test || second.ID == first.ID {
		t.Fatalf("the new attempt %s took receipt %s, want its own beside %s's %s", retest, second.ID, test, first.ID)
	}
	requireTesterDecision(t, f, second.ID, "pass", issueCheckSerial(t, f))
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "no", "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	requireTesterDecision(t, f, second.ID, "fail", issueCheckSerial(t, f))
	requireTesterDecision(t, f, first.ID, "fail", failSerial)
	if view := f.Workflow(t); apitest.TaskSlotIn(t, view, "work").Attempt != returned ||
		apitest.TaskSlotIn(t, view, "next").Ready || len(view.Attempts) != 4 {
		t.Fatalf("the new attempt's failure changed the work before Return: %+v", view)
	}
	replacement := f.TaskWorkflowRig.TakeReturned(t, "work", "", repaired, []string{second.ID})
	if view := f.Workflow(t); apitest.TaskSlotIn(t, view, "next").Ready ||
		apitest.TaskSlotIn(t, view, "work").Attempt != replacement || apitest.TaskAttemptIn(t, view, replacement).Previous != returned || len(view.Attempts) != 5 {
		t.Fatalf("the new attempt's failure did not return %s: %+v", returned, view)
	}
}

func TestCurrentTesterWithoutATestedRevisionTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-headless-tester")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the issue workspace with no pull request or revision", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon,
		map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "readiness_revision": f.LaunchRevision(t, attempt)}), http.StatusOK)
	confirmed := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if launch := confirmed.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.Revision != "" || launch.Placement.PullRequest != 0 {
		t.Fatalf("the tester's launch names a pull request or revision: %+v", launch)
	}
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
		*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})))

	facts := report.Facts{Summary: "Tested without naming a revision", Verdict: "pass", Body: "{}"}
	key := uuid.NewString()
	submit := func(key string) report.Receipt {
		t.Helper()
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the tester's report",
			f.Serve(f.ReportRequest(t, attempt, worker, report.Submission{Launch: 1, BindingID: binding, Facts: facts}, key)), http.StatusOK))
	}
	first := submit(key)
	if first.ID == "" || first.Status != report.Accepted || first.Commit != "" {
		t.Fatalf("tester receipt = %+v, want an accepted current receipt with no commit", first)
	}
	requireInTesting := func(label string) {
		t.Helper()
		view := f.Workflow(t)
		a := apitest.TaskAttemptIn(t, view, attempt)
		if !a.Current || a.Decision != report.TaskWaiting || a.PassStands || a.Report == nil || a.Report.ID != first.ID ||
			apitest.TaskSlotIn(t, view, "next").Ready || len(view.FailureRounds) != 0 || len(view.Attempts) != 1 {
			t.Fatalf("%s moved the task out of testing: %+v", label, view)
		}
		notices := taskNoticeDeliveries(t, f)
		if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
			t.Fatalf("%s left owner notices %+v, want one to %s naming receipt %s", label, notices, owner.Token, first.ID)
		}
		var keyed int
		if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from delivery_intents where dedupe_id = $1`,
			"task-tester-wait:"+first.ID).Scan(&keyed); err != nil || keyed != 1 {
			t.Fatalf("%s left %d notice intents keyed to receipt %s, want one: %v", label, keyed, first.ID, err)
		}
	}
	requireInTesting("the report")
	for _, replayKey := range []string{key, uuid.NewString()} {
		if replay := submit(replayKey); !reflect.DeepEqual(replay, first) {
			t.Fatalf("a replay of the report answered %+v, want %+v", replay, first)
		}
		requireInTesting("a replay of the report")
	}
	before := issueCheckSerial(t, f)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull,
		*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	if after := issueCheckSerial(t, f); after <= before {
		t.Fatalf("the failure was published at serial %d, want one after %d", after, before)
	}
	requireInTesting("a failure at a head the report did not name")
}

func issueCheckSerial(t *testing.T, f testserver.TaskSettlementFixture) int64 {
	t.Helper()
	var serial int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select serial from check_state_serials where issue_key = $1`, f.Issue.Key).Scan(&serial); err != nil {
		t.Fatal(err)
	}
	return serial
}

func requireTesterDecision(t *testing.T, f testserver.TaskSettlementFixture, receipt, decision string, serial int64) {
	t.Helper()
	var stored string
	var storedSerial int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select task_decision, coalesce(check_serial, 0) from workflow_run_reports
		where issue_key = $1 and id = $2`, f.Issue.Key, receipt).Scan(&stored, &storedSerial); err != nil ||
		stored != decision || storedSerial != serial {
		t.Fatalf("receipt %s holds decision %q at serial %d, want %q at serial %d: %v", receipt, stored, storedSerial, decision, serial, err)
	}
}
