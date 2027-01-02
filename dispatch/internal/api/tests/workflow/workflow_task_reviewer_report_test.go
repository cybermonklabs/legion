//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func TestTaskReviewerReportDecidesAtBoundHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict, externalReview string
		decision                report.TaskDecision
		passStands              bool
	}{
		{verdict: "pass", externalReview: "changes_requested", decision: report.TaskPass, passStands: true},
		{verdict: "fail", externalReview: "approved", decision: report.TaskFail},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			join := f.Take(t, "join", f.Team)
			joiner := f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			attempt := f.Take(t, "review", f.Team)
			f.RequireLaunchReady(t, attempt, true)
			reviewer := f.Worker(t, "session-reviewer")
			binding := f.ConfirmAt(t, attempt, reviewer, apitest.TaskWorkflowHead)

			requireUndecided := func(after string) {
				t.Helper()
				workflow := f.Workflow(t)
				review := apitest.TaskAttemptIn(t, workflow, attempt)
				if !review.Current || review.Decision != "" || review.Report != nil || review.PassStands || len(workflow.FailureRounds) != 0 ||
					apitest.TaskSlotIn(t, workflow, "join").Attempt != join {
					t.Fatalf("%s settled the reviewer or returned its input: %+v", after, workflow)
				}
			}
			for _, github := range []struct {
				state, author string
				written       bool
			}{
				{state: "commented", author: "review-app[bot]"},
				{state: tc.externalReview, author: "another-reviewer", written: true},
			} {
				payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","review_id":"1","state":%q,"author":%q,"commit_id":%q,"head_sha":%q,"submitted_at":%q}`,
					apitest.SettlementRepo, apitest.SettlementPull, github.state, github.author, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead, time.Now().UTC().Format(time.RFC3339Nano))
				if wrote, err := delivery.RecordWindowEnvelope(t.Context(), f.Database.Pool, []string{apitest.SettlementRepo}, payload); err != nil || wrote != github.written {
					t.Fatalf("GitHub %s recorded = %t, want %t: %v", github.state, wrote, github.written, err)
				}
				requireUndecided("GitHub " + github.state)
			}

			factsAt := func(head string) report.Facts {
				return report.Facts{Summary: "Review complete", Verdict: tc.verdict, Commit: head,
					Body: fmt.Sprintf(`{"head":%q,"note":"Reviewed the joined work."}`, head)}
			}
			apitest.RequireRefused(t, f.Submit(t, attempt, binding, reviewer, factsAt(apitest.LifecycleNextHead)),
				http.StatusBadRequest, "RUN_REPORT_INPUT")
			facts := factsAt(apitest.TaskWorkflowHead)
			withoutCommit := facts
			withoutCommit.Commit = ""
			apitest.WantStatus(t, "refuse a new reviewer verdict without its reviewed commit",
				f.Submit(t, attempt, binding, reviewer, withoutCommit), http.StatusBadRequest)
			apitest.WantStatus(t, "refuse the joiner's report for the reviewer's launch", f.Submit(t, attempt, binding, joiner, facts), http.StatusForbidden)
			for _, verdict := range []string{"", "pending"} {
				bad := facts
				bad.Verdict = verdict
				apitest.WantStatus(t, fmt.Sprintf("refuse reviewer verdict %q", verdict), f.Submit(t, attempt, binding, reviewer, bad), http.StatusBadRequest)
			}
			requireUndecided("refused reports")

			receipt := f.ReportFor(t, attempt, binding, reviewer, facts)
			if !receipt.ForLaunch(f.Issue.Key, attempt, 1, reviewer.Token) || receipt.HandoffID == "" {
				t.Fatalf("receipt = %+v, want a review handoff for the bound reviewer launch", receipt)
			}
			if tc.decision == report.TaskFail {
				produced := apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
				f.TaskWorkflowRig.TakeReturned(t, "join", "", *produced, []string{receipt.ID})
			}
			workflow := f.Workflow(t)
			review := apitest.TaskAttemptIn(t, workflow, attempt)
			if review.Definition.Role != "reviewer" || review.Decision != tc.decision || review.PassStands != tc.passStands || review.Report == nil ||
				review.Report.ID != receipt.ID || review.Report.Commit != apitest.TaskWorkflowHead || review.Report.Verdict != tc.verdict {
				t.Fatalf("review = %+v, want the bound %s decision at %s from receipt %s", review, tc.verdict, apitest.TaskWorkflowHead, receipt.ID)
			}
			input := apitest.TaskSlotIn(t, workflow, "join").Attempt
			if tc.passStands {
				if input != join {
					t.Fatalf("a pass replaced the input %s with %s", join, input)
				}
			} else if input == join || !slices.Equal(apitest.TaskAttemptIn(t, workflow, input).Findings, []string{receipt.ID}) {
				t.Fatalf("a fail did not return the input with its review receipt %s: %+v", receipt.ID, workflow)
			}

			path := "/api/v1/issues/" + f.Issue.Key + "/handoffs/review/latest"
			handoff := apitest.DecodeBody[model.Handoff](t, apitest.WantStatus(t, "read the authored reviewer handoff",
				apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
			if handoff.ID != receipt.HandoffID || handoff.Phase != "review" || handoff.Author.Kind != "session" || handoff.Author.ID != reviewer.Token || handoff.Body != facts.Body {
				t.Fatalf("handoff = %+v, want the original note from %s on receipt %s", handoff, reviewer.Token, receipt.ID)
			}
		})
	}
}

func TestTaskPlanReviewReportRequiresItsBoundCommit(t *testing.T) {
	t.Parallel()
	for _, roleType := range []string{"review", "reviewing"} {
		t.Run(roleType, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "audit", "role": "auditor", "type": roleType})
			attempt := f.Take(t, "audit", f.Team)
			f.RequireLaunchReady(t, attempt, true)
			worker := f.Worker(t, "session-auditor")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)

			facts := report.Facts{Summary: "Audited the checked revision", Verdict: "pass"}
			apitest.WantStatus(t, "refuse a configured reviewer's report without the reviewed commit",
				f.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
			facts.Commit = apitest.LifecycleNextHead
			// A current checker that names another commit is an input error (taskReportDecision).
			apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
			facts.Commit = apitest.TaskWorkflowHead
			receipt := f.ReportFor(t, attempt, binding, worker, facts)
			audit := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if audit.Definition.Role != "auditor" || audit.Definition.Type != roleType || audit.Decision != "pass" ||
				audit.Report == nil || audit.Report.ID != receipt.ID || audit.Report.Commit != apitest.TaskWorkflowHead {
				t.Fatalf("audit = %+v, want the configured reviewer's pass at %s from receipt %s", audit, apitest.TaskWorkflowHead, receipt.ID)
			}
		})
	}
}

func TestOrdinaryReviewerStillRequiresItsCommitWithACustomType(t *testing.T) {
	t.Parallel()
	attempt := &workflowstore.TaskAttempt{
		TaskKey:    "audit",
		Definition: report.AttemptPlanTask{Role: "reviewer", Type: "production"},
	}
	placement := &report.Placement{Revision: apitest.TaskWorkflowHead}
	workflow := &workflowstore.TaskWorkflow{}
	_, err := legionkit.TaskReportDecisionForTest(workflow, attempt, workflow.TaskForAttempt(attempt), placement, report.Facts{Verdict: "pass"}, true, true)
	if err == nil || !strings.Contains(err.Error(), "a check task requires the commit it checked") {
		t.Fatalf("ordinary reviewer report without its commit: %v", err)
	}
}

func TestTaskReviewerReportReplaysImportedReceiptWithoutCommit(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	worker := rig.Worker(t, "session-imported-reviewer")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "Previously accepted review", Verdict: "pass"}
	old := report.Receipt{ID: uuid.NewString(), Issue: rig.Issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "review", "role": "reviewer"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "review", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/review", Revision: apitest.TaskWorkflowHead}}}}},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	requireImportedTaskReportReplay(t, rig, binding, worker, old)
	workflow := rig.Snapshot(t)
	if len(workflow.Attempts) != 1 || workflow.Attempts[0].Decision != "pass" || workflow.Attempts[0].Report == nil ||
		workflow.Attempts[0].Report.ID != old.ID {
		t.Fatalf("attempts = %+v, want the imported pass from receipt %s", workflow.Attempts, old.ID)
	}
}

func requireImportedTaskReportReplay(t *testing.T, rig testserver.TaskWorkflowRig, binding string, worker testserver.TourCaller, old report.Receipt) {
	t.Helper()
	key := uuid.NewString()
	submission := report.Submission{Launch: old.Launch, BindingID: binding, Facts: old.Facts}
	send := func() *httptest.ResponseRecorder {
		return rig.Serve(rig.ReportRequest(t, old.Run, worker, submission, key))
	}
	first := apitest.WantStatus(t, "acknowledge the imported report on its original launch", send(), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, first)
	if receipt.ID != old.ID || receipt.Status != report.Accepted || !receipt.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) ||
		!receipt.Facts.SameAs(old.Facts) {
		t.Fatalf("submission receipt = %+v, want acceptance of the imported report %+v", receipt, old)
	}
	replay := apitest.WantStatus(t, "retry the same keyed acknowledgement", send(), http.StatusOK)
	if !apitest.Replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay = %s, want the first acceptance %s", replay.Body, first.Body)
	}
	current := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the imported receipt's current disposition",
		rig.Call(t, http.MethodGet, "/runs/"+old.Run+"/reports/"+old.ID, worker, nil), http.StatusOK))
	if current.ID != old.ID || current.Status != old.Status || !current.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) ||
		!current.Facts.SameAs(old.Facts) {
		t.Fatalf("current receipt = %+v, want the imported receipt %+v", current, old)
	}
}

func TestImportedSideReviewFinishesWithoutDecidingEitherPull(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, sideHead = "acme/widgets", "2222222222222222222222222222222222222222"
	worker, sideWorker := rig.Worker(t, "session-retained-reviewer"), rig.Worker(t, "session-side-reviewer")
	importID, planID, attempt, binding, sideAttempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	placement := func(task string, pull int, head string) report.Placement {
		return report.Placement{Workspace: "issue", PlaceKey: "default/" + task, Repository: repo, PullRequest: pull, Revision: head}
	}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "review", "role": "reviewer"}, {"id": "side", "role": "reviewer"},
		}},
		"attempts": []map[string]any{
			{"id": attempt, "task": "review", "team_run": uuid.NewString(), "current": true, "legacy_task": "default", "legacy_place": 4,
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding, "placement": placement("review", 42, apitest.TaskWorkflowHead)}}},
			{"id": sideAttempt, "task": "side", "team_run": uuid.NewString(), "current": true,
				"launches": []map[string]any{{"number": 1, "session": sideWorker.Token, "binding_id": uuid.NewString(), "placement": placement("side", 77, sideHead)}}},
		},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body), importID, planID, 1)
	facts := report.Facts{Summary: "Reviewed the assigned pull.", Verdict: "pass", Commit: sideHead,
		Body:        `{"head":"2222222222222222222222222222222222222222","review":"Reviewed #77."}`,
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: 77}}
	apitest.WantStatus(t, "a worker cannot attach a side review to the original launch", rig.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
	submit := func(key string) *report.Receipt {
		response := rig.Serve(rig.ReportRequest(t, attempt, rig.Daemon,
			report.Submission{Launch: 1, BindingID: binding, Session: worker.Token, Facts: facts}, key))
		receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain the original review at its assigned pull", response, http.StatusOK))
		if !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) || receipt.Status != report.Historical || !receipt.Facts.SameAs(facts) {
			t.Fatalf("side review receipt = %+v, want the original launch and historical work on #77", receipt)
		}
		return &receipt
	}
	key := uuid.NewString()
	first := submit(key)
	for _, retryKey := range []string{key, uuid.NewString()} {
		if replay := submit(retryKey); first.ID != replay.ID {
			t.Fatalf("review report ids = %s and %s, want one original receipt", first.ID, replay.ID)
		}
	}
	var retired bool
	var reports int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select retired,
		(select count(*) from workflow_run_reports where issue_key=$1 and run_id=$2::uuid)
		from workflow_run_launches where issue_key=$1 and run_id=$2::uuid and launch=1`,
		rig.Issue.Key, attempt).Scan(&retired, &reports); err != nil || !retired || reports != 1 {
		t.Fatalf("original reviewer launch retired=%t, reports=%d, error=%v", retired, reports, err)
	}
	for _, row := range rig.Snapshot(t).Attempts {
		if (row.ID == attempt || row.ID == sideAttempt) && (row.Decision != "" || row.Report != nil) {
			t.Fatalf("the side report changed workflow decision for attempt %s: %+v", row.ID, row)
		}
	}
}
