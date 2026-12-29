package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func recordHistoricalDefectTestDelivery(t *testing.T, f taskSettlementFixture, head string) {
	t.Helper()
	seedExec(t, f.database, "the default branch of the delivered pull",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		 values ($1, 'main', $2, '{}', now()) on conflict (repo) do nothing`, settlementRepo, taskWorkflowHead)
	writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, head, f.issue.Key, "main", mergeCommit)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "the pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, settlementRepo, settlementPull)
}

func TestHistoricalUnattestedLaunchKeepsOnlyItsReceipt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask())
	attempt := f.take(t, "join", f.team)
	oldWorker := f.worker(t, "session-old-joiner")
	oldBinding := f.confirmAt(t, attempt, oldWorker, taskWorkflowHead)
	path := "/runs/" + attempt
	wantStatus(t, "retire the first launch without a report", f.call(t, http.MethodDelete,
		path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)

	newWorker := f.worker(t, "session-new-joiner")
	newBinding := uuid.NewString()
	wantStatus(t, "bind the second launch of the same attempt", f.call(t, http.MethodPut, path+"/launches/2"+durableReportBind, f.daemon, report.Binding{
		TeamRun: f.team, Session: newWorker.Token, AgentKey: newWorker.Token, BindingID: newBinding,
		Repository: settlementRepo, PullRequest: settlementPull, Revision: taskWorkflowHead, ReadinessRevision: f.launchRevision(t, attempt),
	}), http.StatusOK)
	newReport := decodeBody[report.Receipt](t, wantStatus(t, "accept the second launch's exact report",
		f.serve(f.reportRequest(t, attempt, newWorker, report.Submission{Launch: 2, BindingID: newBinding, Facts: report.Facts{
			Summary: "Joined the delivered work", Verdict: "pass", Commit: lifecycleNextHead,
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
		}}, uuid.NewString())), http.StatusOK))
	if newReport.ID == "" || newReport.Launch != 2 || newReport.Status != report.Accepted {
		t.Fatalf("second launch did not get an accepted receipt: %+v", newReport)
	}
	recordHistoricalDefectTestDelivery(t, f, lifecycleNextHead)
	before := f.workflow(t)
	joined := taskAttemptIn(t, before, attempt)
	if !joined.Delivered || joined.Report == nil || joined.Report.ID != newReport.ID || len(before.Defects) != 0 ||
		slices.ContainsFunc(joined.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attests }) {
		t.Fatalf("fixture needs a delivered second launch with no attestation or earlier defect: attempt=%+v defects=%+v", joined, before.Defects)
	}

	facts := report.Facts{Summary: "Failed while working on the earlier checkout", Verdict: "fail", Commit: taskWorkflowHead}
	oldReport := decodeBody[report.Receipt](t, wantStatus(t, "record failure using the retired launch's original credential and binding",
		f.submit(t, attempt, oldBinding, oldWorker, facts), http.StatusOK))
	if oldReport.ID == "" || oldReport.ID == newReport.ID || oldReport.Status != report.Historical || oldReport.Launch != 1 || oldReport.Session != oldWorker.Token {
		t.Fatalf("late report did not retain the first launch identity: %+v", oldReport)
	}
	read := decodeBody[report.Receipt](t, wantStatus(t, "read the exact historical receipt", f.call(t,
		http.MethodGet, path+"/reports/"+oldReport.ID, oldWorker, nil), http.StatusOK))
	if read.ID != oldReport.ID || read.Status != report.Historical || !read.Facts.SameAs(facts) {
		t.Fatalf("historical read returned %+v, want receipt %s with the exact old failure", read, oldReport.ID)
	}
	retry := decodeBody[report.Receipt](t, wantStatus(t, "replay the exact old failure", f.submit(t, attempt, oldBinding, oldWorker, facts), http.StatusOK))
	if retry.ID != oldReport.ID || retry.Status != report.Historical {
		t.Fatalf("replay returned %+v, want the original historical receipt %s", retry, oldReport.ID)
	}
	changed := facts
	changed.Summary = "A different failure explanation for the earlier checkout"
	wantStatus(t, "refuse a changed failure explanation", f.submit(t, attempt, oldBinding, oldWorker, changed), http.StatusConflict)
	after := f.workflow(t)
	if current := taskAttemptIn(t, after, attempt); !current.Delivered || current.Report == nil || current.Report.ID != newReport.ID {
		t.Fatalf("the late report replaced or undelivered the second launch's report: %+v", current)
	}
	if len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("unattested historical receipt %s affected delivered attempt %s: defects=%+v rounds=%+v", oldReport.ID, attempt, after.Defects, after.FailureRounds)
	}
}

// R34: a historical report of a cancelled attempt is history only, so a late failure records no
// defect on the delivered input it attests.
func TestRetiredAttestedReviewKeepsOnlyItsHistoricalReceipt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	producer := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	accepted := f.reportFor(t, producer, f.confirmAt(t, producer, joiner, taskWorkflowHead), joiner, report.Facts{
		Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-delivered-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	path := "/runs/" + review
	wantStatus(t, "retire the bound review before its report arrives", f.call(t, http.MethodDelete,
		path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	before := f.workflow(t)
	if !taskAttemptIn(t, before, producer).Delivered || len(before.Defects) != 0 ||
		!slices.Equal(taskAttemptIn(t, before, review).Inputs, []workflowstore.AttemptInput{{Attempt: producer, Attests: true}}) {
		t.Fatalf("fixture needs the review's exact attested delivered input and no earlier defect: %+v", before)
	}
	facts := report.Facts{Summary: "Review found a defect in the delivered work", Verdict: "fail", Commit: taskWorkflowHead,
		Body: "{}", FailedTasks: []string{"join"}}
	late := decodeBody[report.Receipt](t, wantStatus(t, "record the original bound review's late failure",
		f.submit(t, review, binding, reviewer, facts), http.StatusOK))
	if late.ID == "" || !late.ForLaunch(f.issue.Key, review, 1, reviewer.Token) || late.Status != report.Historical || !late.Facts.SameAs(facts) {
		t.Fatalf("late review did not retain the signed historical receipt: %+v", late)
	}
	replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the signed historical report",
		f.submit(t, review, binding, reviewer, facts), http.StatusOK))
	if replay.ID != late.ID || replay.Status != report.Historical || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay returned %+v, want the original historical receipt %s", replay, late.ID)
	}
	after := f.workflow(t)
	if len(after.Defects) != 0 {
		t.Fatalf("retired review receipt %s opened defects on delivered %s: %+v", late.ID, producer, after.Defects)
	}
	if kept := taskAttemptIn(t, after, producer); !kept.Delivered || kept.Report == nil || kept.Report.ID != accepted.ID ||
		taskAttemptIn(t, after, review).Report != nil || len(after.FailureRounds) != 0 {
		t.Fatalf("late review replaced standing work or opened a failure round: %+v", after)
	}
}

func TestHistoricalGeneratedProductionFailureUsesItsProtectedMerge(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	rig.holdSettlementRepository(t)
	wantStatus(t, "select a generated production check", f.call(t, http.MethodPut,
		"/plans/"+uuid.NewString(), f.daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": "tester",
			"tasks": []map[string]any{{"id": "source", "role": "implementer", "merges": true}},
		}), http.StatusOK)
	writeHead(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "the source pull's complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, settlementRepo, settlementPull)
	source := f.take(t, "source", f.team)
	producer := f.worker(t, "session-historical-production-source")
	f.reportFor(t, source, f.confirm(t, source, f.team, producer), producer, report.Facts{
		Summary: "Published work", Body: "{}", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	before := f.workflow(t)
	slotIndex := slices.IndexFunc(before.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "tester" && slot.Serves != nil
	})
	if slotIndex < 0 || !before.Tasks[slotIndex].Ready || !taskAttemptIn(t, before, source).Delivered {
		t.Fatalf("the source has no generated duty on its protected merge: %+v", before)
	}
	check := takeGeneratedRolesTask(t, f, before.Tasks[slotIndex])
	if inputs := taskAttemptIn(t, f.workflow(t), check).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: source}}) {
		t.Fatalf("generated production custody had inputs %+v, want its non-attesting delivered source", inputs)
	}
	tester := f.worker(t, "session-historical-production-tester")
	binding := uuid.NewString()
	path := "/runs/" + check + "/launches/1"
	wantStatus(t, "confirm the production launch on the recorded merge", f.call(t, http.MethodPut, path+durableReportBind, f.daemon, report.Binding{
		TeamRun: f.team, Session: tester.Token, AgentKey: tester.Token, BindingID: binding,
		Repository: settlementRepo, PullRequest: settlementPull, Revision: mergeCommit, ReadinessRevision: f.launchRevision(t, check),
	}), http.StatusOK)
	wantStatus(t, "retire the bound production launch", f.call(t, http.MethodDelete, path+"?cancel=true", f.daemon, nil), http.StatusOK)
	facts := report.Facts{Summary: "Production found a defect", Body: "{}", Verdict: "fail", Commit: taskWorkflowHead}
	wantStatus(t, "refuse a retired launch's failure at the unmerged head", f.submit(t, check, binding, tester, facts), http.StatusConflict)
	facts.Commit, facts.FailedTasks = mergeCommit, []string{"other"}
	wantStatus(t, "refuse a retired launch's failure for a different target", f.submit(t, check, binding, tester, facts), http.StatusBadRequest)
	if rejected := f.workflow(t); len(rejected.Defects) != 0 {
		t.Fatalf("refused submissions produced defects: %+v", rejected.Defects)
	}
	facts.FailedTasks = []string{"source"}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "retain the bound historical production failure",
		f.submit(t, check, binding, tester, facts), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Historical || !receipt.ForLaunch(f.issue.Key, check, 1, tester.Token) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("missing exact historical receipt for the checked merge: %+v", receipt)
	}
	replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the bound historical production failure",
		f.submit(t, check, binding, tester, facts), http.StatusOK))
	after := f.workflow(t)
	if replay.ID != receipt.ID || len(after.Defects) != 0 ||
		!taskAttemptIn(t, after, source).Delivered || len(after.FailureRounds) != 0 {
		t.Fatalf("historical production failure did not stay history only beside the delivered source: receipt=%+v replay=%+v defects=%+v rounds=%+v",
			receipt, replay, after.Defects, after.FailureRounds)
	}
}
