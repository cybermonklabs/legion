//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	fixtureplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const composedRecordModel = "records"

type composedAuthoredRecord struct {
	start              composedWorkerStart
	receipt            report.Receipt
	role, kind, model  string
	result             string
	ordinal            int
	startedAt, endedAt time.Time
	replayed           bool
}

type composedRecordsIssue struct {
	key, title, planID, artifact string
	tasks                        []string
	attempts                     []composedAuthoredRecord
	deliveries                   []composedFinalization
	closeEvent                   string
	closedAt                     time.Time
}

type composedRecordsDelivery struct {
	pull     composedPull
	workID   string
	checkID  string
	check    claim.Role
	rating   *int
	reason   *string
}

func composedRecords(t *testing.T) {
	f := newComposedOutside(t, "records")
	project := f.home.cfg.Projects[f.home.cfg.Project]
	project.DefaultSteps = []fixtureplan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "reviewer"}}
	f.home.cfg.Projects[f.home.cfg.Project] = project
	listener := f.deliveryListener()
	open := f.issue(f.home, "Opened without a completed attempt", "backlog", "")
	var dataset []composedRecordsIssue
	f.home.boot()
	for _, tc := range []struct {
		title       string
		checks      []claim.Role
		ratings     []*int
		reasons     []*string
		owner       bool
		testerScore bool
	}{
		{title: "Owner plan with an unrated retro", checks: []claim.Role{claim.RoleReviewer}, owner: true},
		{title: "Owner plan with tester and retro ratings", checks: []claim.Role{claim.RoleTester}, ratings: []*int{new(5)}, reasons: []*string{new("The plan was the work, step for step.")}, owner: true, testerScore: true},
		{title: "Default plan with a failed review", checks: []claim.Role{claim.RoleReviewer}, ratings: []*int{new(3)}, reasons: []*string{new("The review found one missing case.")}},
		{title: "Owner plan with two separate deliveries", checks: []claim.Role{claim.RoleTester, claim.RoleReviewer}, ratings: []*int{new(4), nil}, reasons: []*string{new("The first part fit the plan."), nil}, owner: true},
	} {
		issue := f.issue(f.home, tc.title, "backlog", "")
		row := composedRecordsIssue{key: issue.Key, title: tc.title}
		var deliveries []composedRecordsDelivery
		if tc.owner {
			var definitions []map[string]any
			for index, check := range tc.checks {
				workID, checkID := fmt.Sprintf("work-%d", index+1), fmt.Sprintf("check-%d", index+1)
				branch := claim.IssueBranch(issue.Key)
				if index > 0 {
					branch += "-second"
				}
				pull := f.openDeliveryPull(listener, issue.Key, branch, "main")
				work := composedOutsideTask(workID)
				work["merges"], work["repository"], work["pull_request"] = true, composedSourceRepo, pull.number
				checker := composedTaskAs(checkID, string(check), workID)
				checker["attests"] = []string{workID}
				if index > 0 {
					work["needs"] = []string{deliveries[index-1].workID}
				}
				definitions = append(definitions, work, checker)
				row.tasks = append(row.tasks, workID, checkID)
				delivery := composedRecordsDelivery{pull: pull, workID: workID, checkID: checkID, check: check}
				if len(tc.ratings) != 0 {
					delivery.rating, delivery.reason = tc.ratings[index], tc.reasons[index]
				}
				deliveries = append(deliveries, delivery)
			}
			row.artifact = f.document(issue.Key, row.tasks...)
			row.planID = f.ownerPlan("select-"+issue.Key, issue.Key, row.artifact, 1, definitions...)
		} else {
			row.planID = workflow.PlanID(issue.Key, 1)
			row.tasks = []string{"planner", "implementer", "reviewer"}
			deliveries = []composedRecordsDelivery{{workID: "implementer", checkID: "reviewer", check: claim.RoleReviewer, rating: tc.ratings[0], reason: tc.reasons[0]}}
			if f.workflow("before-default-"+issue.Key, issue.Key).Plan != nil {
				t.Fatalf("%s already has a plan before its admission", issue.Key)
			}
		}
		f.admitWithApprovedSpec(f.home, issue)
		if !tc.owner {
			planner := f.recordWorker(issue.Key, claim.RolePlanner, "planner")
			row.record(f, planner, "planner", "step", "passed", 1, report.Facts{Summary: "Plan the exact work", Body: `{}`}, false, false)
		}
		for _, delivery := range deliveries {
			f.walkRecordDelivery(&row, listener, delivery, !tc.owner, tc.testerScore)
		}
		row.closeEvent = f.waitRecordedClose(row)
		dataset = append(dataset, row)
	}
	requireCombinedRecordCoverage(t, dataset)
	f.checkRecordsDataset(dataset, open.Key, true)
}

func composedRecordsNonRetro(t *testing.T) {
	f := newComposedOutside(t, "records-non-retro")
	const title = "Tester sends a well-formed rating with its result"
	issue := f.issue(f.home, title, "backlog", "")
	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	row := composedRecordsIssue{key: issue.Key, title: title, tasks: []string{"work", "check"}}
	row.artifact = f.document(issue.Key, row.tasks...)
	row.planID = f.ownerPlan("select-owner-plan", issue.Key, row.artifact, 1, composedDeliveryTasks(pull, "work", "check")...)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	f.walkRecordDelivery(&row, listener, composedRecordsDelivery{pull: pull, workID: "work", checkID: "check", check: claim.RoleTester,
		rating: new(5), reason: new("The retro found that the task brief matched the work.")}, false, true)
	row.closeEvent = f.waitRecordedClose(row)
	f.checkRecordsDataset([]composedRecordsIssue{row}, "", false)
}

func (f *composedOutside) recordWorker(issue string, role claim.Role, task string) composedWorker {
	f.t.Helper()
	var slot composedOutsideSlot
	testwait.Eventually(f.t, "the selected task "+issue+"/"+task, func() bool {
		view := f.workflow("slot-"+issue, issue)
		for _, selected := range view.Tasks {
			if selected.ID == task && selected.Key != "" {
				slot = selected
				return true
			}
		}
		return false
	})
	worker := f.workerForTask(f.home, issue, role, slot.Key)
	f.assertStart(worker, issue, f.workflow("start-"+worker.start.Attempt, issue).slot(f.t, task))
	return worker
}

func (f *composedOutside) walkRecordDelivery(row *composedRecordsIssue, listener *statesListener, delivery composedRecordsDelivery, retry, testerRating bool) {
	t := f.t
	t.Helper()
	work := f.recordWorker(row.key, claim.RoleImplementer, delivery.workID)
	pull := delivery.pull
	if pull.number == 0 {
		pull = f.openDeliveryPull(listener, row.key, claim.IssueBranch(row.key), "main")
	}
	implementation := func(summary string) report.Facts {
		return report.Facts{Summary: summary, Commit: pull.head, Body: `{}`, PullRequest: pull.result()}
	}
	row.record(f, work, "implementer", "step", "passed", 1, implementation("Propose the recorded revision"), retry, false)
	checker := f.recordWorker(row.key, delivery.check, delivery.checkID)
	ordinal := 1
	if retry {
		row.record(f, checker, "reviewer", "step", "failed", 1, report.Facts{Summary: "The first revision omits a case", Commit: pull.head,
			Verdict: "fail", Body: `{}`, FailedTasks: []string{delivery.workID}}, true, false)
		work = f.nextRecordsDelivery(work, row.attempts[len(row.attempts)-1].receipt)
		f.assertStart(work, row.key, f.workflow("returned-"+row.key, row.key).slot(t, delivery.workID))
		before := pull.head
		pull.head = f.gitHome.Commit(t, pull.branch, map[string]string{"case.txt": "corrected case\n"}, "Correct the failed review")
		if pull.head == before {
			t.Fatal("the retry must report a different Git revision")
		}
		pull.object = maps.Clone(pull.object)
		head := maps.Clone(pull.object["head"].(map[string]any))
		head["sha"] = pull.head
		pull.object["head"], pull.object["updated_at"] = head, time.Now().UTC().Format(time.RFC3339Nano)
		f.deliveryObservation(listener, "synchronize", pull, pull.object)
		testwait.Eventually(t, "record the revised pull head", func() bool {
			return slices.ContainsFunc(f.workflow("retry-head-"+row.key, row.key).PullRequests, func(p composedOutsidePull) bool {
				return p.Repository == composedSourceRepo && p.Number == pull.number && p.Head == pull.head
			})
		})
		row.record(f, work, "implementer", "step", "passed", 2, implementation("Correct the missing case"), false, false)
		checker = f.nextRecordsDelivery(checker, row.attempts[len(row.attempts)-1].receipt)
		f.assertStart(checker, row.key, f.workflow("second-review-"+row.key, row.key).slot(t, delivery.checkID))
		ordinal = 2
	}
	checked := report.Facts{Summary: "Checked the exact head", Commit: pull.head, Verdict: "pass", Body: `{}`}
	if testerRating {
		checked.Rating, checked.RatingReason = new(2), new("A tester rating must not enter the records.")
	}
	row.record(f, checker, string(delivery.check), "step", "passed", ordinal, checked, false, testerRating)

	workSlot := f.workflow("producer-"+work.start.Attempt, row.key).slot(t, delivery.workID)
	merger := f.recordWorker(row.key, claim.RoleMerger, "generated/merger/1/"+workSlot.Key)
	retro := f.recordWorker(row.key, claim.RoleRetro, "generated/retro/1/"+workSlot.Key)
	if held := f.readClose("before-merge-"+work.start.Attempt, row.key); held.State != "open" {
		t.Fatalf("%s closed before the protected merge of %s: %+v", row.key, delivery.workID, held)
	}
	retroReport := report.Facts{Summary: "Considered the selected plan", Commit: pull.head, Rating: delivery.rating, RatingReason: delivery.reason}
	if delivery.rating != nil {
		row.record(f, retro, "retro", "retro", "passed", 1, retroReport, false, false)
	} else {
		// The merge can retire the retro's claim. The merger report still precedes the retro report.
		retro.observedModel = fmt.Sprintf("retro-%d", len(row.attempts)+2)
		if err := retro.input.Encode(composedWorkerReportInput{ObserveModelOnly: retro.observedModel}); err != nil {
			t.Fatal(err)
		}
		f.waitForRecordedModel(retro.start, retro.observedModel, "before-merge")
	}
	landed := f.landDeliveryPull(listener, "protected-"+work.start.Attempt, pull, true)
	row.deliveries = append(row.deliveries, landed)
	mergePull := pull.result()
	mergePull.MergeCommit = landed.Merge
	row.record(f, merger, "merger", "merge", "passed", 1, report.Facts{Summary: "Merged the exact protected head", Commit: pull.head, PullRequest: mergePull}, false, false)
	if delivery.rating == nil {
		f.waitRecordedClose(*row)
		row.record(f, retro, "retro", "retro", "passed", 1, retroReport, false, false)
	}
}

func (f *composedOutside) nextRecordsDelivery(worker composedWorker, trigger report.Receipt) (next composedWorker) {
	f.t.Helper()
	defer func() {
		if next.start.Attempt == "" {
			f.logRecordsRetry(worker.start, trigger)
		}
	}()
	return f.nextWorkerDelivery(worker)
}

func (f *composedOutside) logRecordsRetry(start composedWorkerStart, trigger report.Receipt) {
	t := f.t
	t.Helper()
	ticks, running, err := startTicks(start.PID)
	t.Logf("records retry of %s/%s after receipt %s for attempt %s verdict %q, previous attempt %s launch %d claim %s session %s generation %d, PID %d running %t start ticks %d (original %d), process read error %v",
		start.Issue, start.Task, trigger.ID, trigger.Run, trigger.Verdict, start.Attempt, start.Launch, start.Claim, start.Session, start.Generation,
		start.PID, running, ticks, start.StartTicks, err)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var state string
	err = f.home.pool.QueryRow(ctx, `select jsonb_build_object(
		'claim', (select jsonb_build_object('state', c.state, 'generation', c.generation, 'session', c.session,
			'delivery', d.delivery_id, 'delivery_launch', d.task_launch, 'confirmed_at', d.confirmed_at,
			'last_turn_start', c.last_turn_start, 'last_turn_end', c.last_turn_end)
			from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.token = $1),
		'takes', (select coalesce(jsonb_agg(jsonb_build_object('team_run', r.team_run, 'attempt', r.attempt,
			'readiness_revision', r.readiness_revision, 'refused', r.refused) order by r.readiness_revision, r.team_run), '[]'::jsonb)
			from task_take_requests r where r.issue = $2 and r.task_key = $3),
		'launches', (select coalesce(jsonb_agg(jsonb_build_object('attempt', l.attempt, 'launch', l.launch,
			'claim', l.claim_token, 'generation', l.process_generation, 'session', l.session, 'binding', l.binding_id,
			'ended_at', l.ended_at) order by l.attempt, l.launch), '[]'::jsonb)
			from task_agent_launches l where l.issue = $2 and l.task_key = $3))::text`, start.Claim, start.Issue, start.Task).Scan(&state)
	if err != nil {
		t.Logf("records retry daemon state UNKNOWN for %s/%s: %v", start.Issue, start.Task, err)
	} else {
		t.Logf("records retry daemon state for %s/%s: %s", start.Issue, start.Task, state)
	}

	readCtx, stopRead := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopRead()
	req, err := http.NewRequestWithContext(readCtx, http.MethodGet, f.origin+"/api/v2/issues/"+start.Issue+"/workflow", nil)
	if err != nil {
		t.Logf("records retry Dispatch request UNKNOWN for %s: %v", start.Issue, err)
		return
	}
	resp, err := f.clients[f.home].Do(req)
	if err != nil {
		t.Logf("records retry Dispatch response UNKNOWN for %s: %v", start.Issue, err)
		return
	}
	defer resp.Body.Close()
	var snapshot dispatch.WorkflowSnapshot
	if resp.StatusCode != http.StatusOK {
		t.Logf("records retry Dispatch state UNKNOWN for %s, HTTP %d", start.Issue, resp.StatusCode)
		return
	}
	if err := json.NewDecoder(resp.Body).Decode(&snapshot); err != nil || snapshot.Issue != start.Issue || len(snapshot.Tasks) == 0 {
		t.Logf("records retry Dispatch state UNKNOWN for %s, got issue %q, %d tasks and decode error %v", start.Issue, snapshot.Issue, len(snapshot.Tasks), err)
		return
	}
	t.Logf("records retry Dispatch workflow %s revision %d, open %t, failure rounds %+v", snapshot.Issue, snapshot.Revision, snapshot.Open, snapshot.FailureRounds)
	slot := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == start.Task })
	if slot < 0 {
		t.Logf("records retry Dispatch slot UNKNOWN for %s at revision %d", start.Task, snapshot.Revision)
	} else {
		task := snapshot.Tasks[slot]
		t.Logf("records retry Dispatch slot %s, attempt %s, readiness %d, ready %t, launch ready %t, release required %t",
			task.Key, task.Attempt, task.ReadinessRevision, task.Ready, task.LaunchReady, task.ReleaseRequired)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey == start.Task || attempt.ID == trigger.Run {
			t.Logf("records retry Dispatch attempt %s task %s, previous %s, current %t, decision %s, findings %v, launches %+v",
				attempt.ID, attempt.TaskKey, attempt.Previous, attempt.Current, attempt.Decision, attempt.Findings, attempt.Launches)
		}
	}
}

func (row *composedRecordsIssue) record(f *composedOutside, worker composedWorker, role, kind, result string, ordinal int, facts report.Facts, awaitNext, replay bool) {
	t := f.t
	t.Helper()
	model := fmt.Sprintf("%s-%d", role, len(row.attempts)+1)
	path := "/api/v2/issues/" + row.key + "/runs/" + worker.start.Attempt + "/reports"
	mark := f.proxy.count()
	input := composedWorkerReportInput{Facts: facts, Replay: replay, AwaitNextTask: awaitNext, ObservedModel: model, ObserveReportRefusal: true}
	if awaitNext {
		input.NextTaskWait = time.Minute
	}
	if worker.observedModel != "" {
		if worker.observedModel != model {
			t.Fatalf("%s/%s: observed model %q for this launch, want %q", row.key, worker.start.Attempt, worker.observedModel, model)
		}
		input.ObservedModel = ""
	}
	if role == "reviewer" && result == "failed" {
		other := f.registerRole(f.home, worker.start.Session+"-wrong", worker.start.Generation)
		input.OtherSession, input.OtherSubject, input.OtherKeyDir = other.session, other.subject, other.keyDir
	}
	if err := worker.input.Encode(input); err != nil {
		t.Fatal(err)
	}
	message := worker.read(t)
	if message.Receipt == nil && message.Refusal != nil {
		t.Fatalf("%s/%s signed %s report refused with HTTP %d %s: %s", row.key, worker.start.Attempt,
			role, message.Refusal.Status, message.Refusal.Code, message.ReportError)
	}
	if input.OtherSession != "" && (message.Refusal == nil || message.Refusal.Status != http.StatusForbidden ||
		message.Refusal.Code != "RUN_REPORT_FORBIDDEN" || message.Refusal.Session != input.OtherSession) {
		t.Fatalf("wrong worker did not receive an exact refusal for %s/%s: %+v", row.key, worker.start.Attempt, message.Refusal)
	}
	if !slices.ContainsFunc(f.proxy.landedSince(mark), func(call proxyRecord) bool {
		return call.Method == http.MethodPut && call.Route == path && call.Status == http.StatusOK && call.Scheme == "DPoP"
	}) {
		t.Fatalf("%s: Dispatch received no signed current report for %s/%d", row.key, worker.start.Attempt, worker.start.Launch)
	}
	receipt := message.Receipt
	if receipt == nil || receipt.ID == "" || receipt.Status != report.Accepted || !receipt.ForLaunch(row.key, worker.start.Attempt, worker.start.Launch, worker.start.Session) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("%s/%s did not accept the exact signed report: %+v", row.key, worker.start.Attempt, message)
	}
	if replay {
		again := message.ReplayReceipt
		if again == nil || again.ID != receipt.ID || again.Status != report.Accepted || message.ReportKey == "" ||
			!again.ForLaunch(row.key, worker.start.Attempt, worker.start.Launch, worker.start.Session) ||
			!again.Facts.SameAs(facts) {
			t.Fatalf("%s/%s did not replay the exact signed report: %+v", row.key, worker.start.Attempt, again)
		}
		composedCapture(t, f.name+"-report-replay-"+receipt.ID+".json", again)
	}
	f.assertSingleWorkerReport("records-"+receipt.ID, *receipt)
	f.waitForRecordedModel(worker.start, model, "after-report")
	row.attempts = append(row.attempts, composedAuthoredRecord{
		start: worker.start, receipt: *receipt, role: role, kind: kind, model: composedRecordModel + "/" + model,
		result: result, ordinal: ordinal, replayed: replay,
	})
}

func (f *composedOutside) waitForRecordedModel(start composedWorkerStart, model, stage string) {
	t := f.t
	t.Helper()
	want := composedRecordModel + "/" + model
	var launches []report.AttemptLaunch
	found := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		launches = nil
		for _, raw := range f.workflow("model-"+stage+"-"+start.Attempt, start.Issue).Attempts {
			var attempt report.TaskAttempt
			if err := json.Unmarshal(raw, &attempt); err != nil {
				t.Fatal(err)
			}
			if attempt.ID == start.Attempt {
				launches = attempt.Launches
				break
			}
		}
		return slices.ContainsFunc(launches, func(launch report.AttemptLaunch) bool {
			return uint64(launch.Number) == start.Launch && launch.Session == start.Session &&
				launch.ExecutionModel != nil && *launch.ExecutionModel == want
		})
	})
	if !found {
		observed, err := json.Marshal(launches)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("%s %s/%s launch %d session %s did not record model %q. Observed launches %s",
			stage, start.Issue, start.Attempt, start.Launch, start.Session, want, observed)
	}
}

func (f *composedOutside) waitRecordedClose(row composedRecordsIssue) string {
	t := f.t
	t.Helper()
	var closed composedCloseState
	reached := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		closed = f.readClose("verified-"+row.key, row.key)
		return closed.State == "closed"
	})
	state, err := json.Marshal(closed)
	if err != nil {
		t.Fatal(err)
	}
	if !reached || closed.Disposition == nil || *closed.Disposition != "verified" ||
		closed.CloseRequestID == nil || *closed.CloseRequestID == "" || closed.Request == nil {
		t.Fatalf("%s: expected verified close state with a committed request ID and a recorded request, got %s", row.key, state)
	}

	requestID := *closed.CloseRequestID
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	path := "/api/v2/issues/" + row.key + "/close"
	calls := slices.DeleteFunc(f.proxy.since(t, 0), func(call proxyRecord) bool {
		return !strings.Contains(call.Route, "/"+row.key+"/close")
	})
	for i := range calls {
		calls[i].Token = ""
	}
	composedCapture(t, f.name+"-close-proxy-"+row.key+".json", calls)
	index := slices.IndexFunc(calls, func(call proxyRecord) bool {
		return call.Method == http.MethodPost && call.Route == path && call.Status == http.StatusOK &&
			call.Scheme == "DPoP" && call.CloseReceipt != nil && call.CloseReceipt.RequestID == requestID
	})
	if index < 0 {
		observed, err := json.Marshal(calls)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("%s: expected DPoP POST %s with HTTP 200 for committed request %s, got %s. Close state: %s", row.key, path, requestID, observed, state)
	}
	receipt := calls[index].CloseReceipt
	if receipt.Issue != row.key || receipt.Actor != actor || receipt.Outcome != "closed" || receipt.Code != nil ||
		receipt.ExpectedRevision == nil || receipt.Revision == nil || *receipt.Revision > *closed.Revision || receipt.AnsweredAt.IsZero() {
		observed, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("%s: expected the original successful close receipt for request %s by %+v, got %s. Close state: %s", row.key, requestID, actor, observed, state)
	}
	return f.verifiedCloseEvent(row.key, requestID, actor)
}

func composedRecordRead[T any](f *composedOutside, label, path string) T {
	f.t.Helper()
	status, body := dispatchAnswerAs(f.t, f.board.base, http.MethodGet, path, nil, asPerson)
	var answer T
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil {
		f.t.Fatalf("%s: GET %s returned HTTP %d %s", label, path, status, body)
	}
	composedCapture(f.t, f.name+"-"+label+".json", json.RawMessage(body))
	return answer
}

type composedIssueRecords struct {
	Issue string `json:"issue"`
	Tasks []struct {
		Task  string              `json:"task"`
		Steps []report.StepRecord `json:"steps"`
	} `json:"tasks"`
}

func (read composedIssueRecords) attempts() []report.StepRecord {
	var records []report.StepRecord
	for _, task := range read.Tasks {
		records = append(records, task.Steps...)
	}
	return records
}

func checkComposedAttemptIDs(issue string, want []composedAuthoredRecord, got []report.StepRecord) error {
	for _, attempt := range want {
		if !slices.ContainsFunc(got, func(row report.StepRecord) bool { return row.ID == attempt.start.Attempt }) {
			return fmt.Errorf("%s: missing authored %s attempt %s", issue, attempt.role, attempt.start.Attempt)
		}
	}
	if len(want) != len(got) {
		return fmt.Errorf("%s: %d public attempts, want %d distinct authored attempts", issue, len(got), len(want))
	}
	return nil
}

func requireCombinedRecordCoverage(t *testing.T, dataset []composedRecordsIssue) {
	t.Helper()
	wantMerges := []int{1, 1, 1, 2}
	if len(dataset) != len(wantMerges) {
		t.Fatalf("records exercised %d issues, want three one-merge issues and one two-merge issue", len(dataset))
	}
	for i, row := range dataset {
		seen := make(map[int]bool)
		for _, delivery := range row.deliveries {
			if !delivery.Protected || delivery.Evidence == "" || seen[delivery.Number] {
				t.Fatalf("%s has repeated or unverified delivery evidence: %+v", row.key, delivery)
			}
			seen[delivery.Number] = true
		}
		var reports []int
		var retros []int
		var failedReview, retryReview *composedAuthoredRecord
		replays := 0
		for j := range row.attempts {
			attempt := &row.attempts[j]
			if attempt.role == "reviewer" {
				switch {
				case attempt.result == "failed":
					failedReview = attempt
				case attempt.ordinal == 2:
					retryReview = attempt
				}
			}
			if attempt.replayed {
				replays++
			}
			if attempt.kind == "retro" {
				rating := 0
				if attempt.receipt.Rating != nil {
					rating = *attempt.receipt.Rating
				}
				retros = append(retros, rating)
			} else if attempt.receipt.Rating != nil {
				reports = append(reports, *attempt.receipt.Rating)
				if attempt.role != "tester" || !attempt.replayed {
					t.Fatalf("%s: expected the signed tester's replay, got %+v", row.key, attempt)
				}
			}
		}
		if len(seen) != wantMerges[i] || len(retros) != wantMerges[i] {
			t.Fatalf("%s observed %d distinct protected merges and %d retros, want %d of each", row.key, len(seen), len(retros), wantMerges[i])
		}
		wantRetros := [][]int{{0}, {5}, {3}, {4, 0}}[i]
		var wantReports []int
		wantReplays := 0
		if i == 1 {
			wantReports, wantReplays = []int{2}, 1
		}
		if !slices.Equal(retros, wantRetros) || !slices.Equal(reports, wantReports) || replays != wantReplays {
			t.Fatalf("%s: retro ratings %v, non-retro ratings %v, replays %d, want %v, %v, %d",
				row.key, retros, reports, replays, wantRetros, wantReports, wantReplays)
		}
		if i == 2 && (failedReview == nil || retryReview == nil || failedReview.start.Task != retryReview.start.Task ||
			failedReview.start.Attempt == retryReview.start.Attempt || failedReview.receipt.Verdict != "fail" ||
			retryReview.receipt.Verdict != "pass" || failedReview.receipt.Commit == retryReview.receipt.Commit) {
			t.Fatalf("%s: default review must fail and retry on a distinct revision with the same task, got %+v and %+v",
				row.key, failedReview, retryReview)
		}
		composedCapture(t, "records-deliveries-"+row.key+".json", row.deliveries)
	}
}

func (f *composedOutside) readRecordClocks(dataset []composedRecordsIssue) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	for i := range dataset {
		row := &dataset[i]
		if err := conn.QueryRow(ctx, `select i.closed_at
			from issues i join events e on e.issue_key = i.key
			where i.key = $1 and i.status = 'done' and e.type = 'issue.closed' and e.id::text = $2`,
			row.key, row.closeEvent).Scan(&row.closedAt); err != nil || row.closedAt.IsZero() {
			t.Fatalf("%s: read the time of verified close event %s: %v, %v", row.key, row.closeEvent, row.closedAt, err)
		}
		if i > 0 && !row.closedAt.After(dataset[i-1].closedAt) {
			t.Fatalf("%s closed at %s, want it after %s closed at %s", row.key, row.closedAt, dataset[i-1].key, dataset[i-1].closedAt)
		}
		var clocks []map[string]any
		for j := range row.attempts {
			attempt := &row.attempts[j]
			if err := conn.QueryRow(ctx, `select a.started_at,
				(select e.created_at from events e where e.issue_key = a.issue_key and e.type = $3
					and e.payload->>'run' = a.id::text and e.payload->>'receipt' = $4)
				from workflow_task_attempts a where a.issue_key = $1 and a.id = $2::uuid`,
				row.key, attempt.start.Attempt, report.Event, attempt.receipt.ID).Scan(&attempt.startedAt, &attempt.endedAt); err != nil ||
				attempt.startedAt.IsZero() || attempt.endedAt.IsZero() || attempt.endedAt.Before(attempt.startedAt) {
				t.Fatalf("%s: read clocks of authored attempt %s and receipt %s: %v .. %v (%v)",
					row.key, attempt.start.Attempt, attempt.receipt.ID, attempt.startedAt, attempt.endedAt, err)
			}
			if attempt.kind == "retro" && attempt.receipt.Rating == nil && attempt.endedAt.Before(row.closedAt) {
				t.Fatalf("%s: unrated retro %s completed at %s before its verified close at %s",
					row.key, attempt.start.Attempt, attempt.endedAt, row.closedAt)
			}
			clocks = append(clocks, map[string]any{"attempt": attempt.start.Attempt, "receipt": attempt.receipt.ID,
				"started_at": attempt.startedAt, "accepted_at": attempt.endedAt})
		}
		composedCapture(t, f.name+"-record-clocks-"+row.key+".json", map[string]any{
			"issue": row.key, "close_event": row.closeEvent, "closed_at": row.closedAt, "attempts": clocks,
		})
	}
}

func (f *composedOutside) checkRecordsDataset(dataset []composedRecordsIssue, open string, controls bool) {
	t := f.t
	t.Helper()
	f.readRecordClocks(dataset)
	project := f.home.cfg.Project
	plansPath := "/api/v1/projects/" + project + "/plans"
	var starts []composedWorkerStart
	var receipts []report.Receipt
	var failed composedAuthoredRecord
	for _, row := range dataset {
		path := "/api/v1/issues/" + row.key + "/steps"
		read := composedRecordRead[composedIssueRecords](f, "steps-"+row.key, path)
		if read.Issue != row.key {
			t.Fatalf("requested %s but read issue %s", row.key, read.Issue)
		}
		seenTasks := make(map[string]bool, len(read.Tasks))
		for _, task := range read.Tasks {
			if seenTasks[task.Task] {
				t.Errorf("%s: public issue read repeated task %s", row.key, task.Task)
			}
			seenTasks[task.Task] = true
			if len(task.Steps) == 0 && !slices.Contains(row.tasks, task.Task) {
				t.Errorf("%s: public issue read listed unexpected empty task %s", row.key, task.Task)
			}
			for _, step := range task.Steps {
				if step.Task != task.Task {
					t.Errorf("%s: public issue read placed attempt %s of task %s under %s", row.key, step.ID, step.Task, task.Task)
				}
			}
		}
		for _, want := range row.tasks {
			if !seenTasks[want] {
				t.Errorf("%s: public issue read omitted planned task %s", row.key, want)
			}
		}
		got := read.attempts()
		if controls {
			for _, attempt := range row.attempts {
				if attempt.receipt.Rating == nil && attempt.result != "failed" {
					continue
				}
				missing := slices.DeleteFunc(slices.Clone(got), func(step report.StepRecord) bool { return step.ID == attempt.start.Attempt })
				if len(missing) == len(got) {
					t.Fatalf("before injecting an omission: %v", checkComposedAttemptIDs(row.key, row.attempts, got))
				}
				err := checkComposedAttemptIDs(row.key, row.attempts, missing)
				if len(missing) != len(got)-1 || err == nil || !strings.Contains(err.Error(), "missing authored "+attempt.role+" attempt "+attempt.start.Attempt) {
					t.Fatalf("omission of %s/%s did not fail the same public issue assertion: %v", row.key, attempt.start.Attempt, err)
				}
			}
		}
		if err := checkComposedAttemptIDs(row.key, row.attempts, got); err != nil {
			t.Fatal(err)
		}
		snapshot := composedRecordRead[struct {
			Attempts []report.TaskAttempt `json:"attempts"`
		}](f, "workflow-"+row.key, "/api/v2/issues/"+row.key+"/workflow")
		for _, want := range row.attempts {
			starts, receipts = append(starts, want.start), append(receipts, want.receipt)
			if want.result == "failed" {
				failed = want
			}
			index := slices.IndexFunc(got, func(step report.StepRecord) bool { return step.ID == want.start.Attempt })
			actual := got[index]
			at := slices.IndexFunc(snapshot.Attempts, func(attempt report.TaskAttempt) bool { return attempt.ID == actual.ID })
			if at < 0 {
				t.Fatalf("%s: native workflow lacks authored attempt %s", row.key, actual.ID)
			}
			f.checkRecordIdentity(row, want, actual, snapshot.Attempts[at])
		}
	}
	plans := composedRecordRead[projectPlansRead](f, "project-before-omission", plansPath)
	if err := f.checkRecordPlans(plans, dataset); err != nil {
		t.Error(err)
	}
	if controls {
		f.checkRecordsCLI(dataset, open, failed.start.Issue)
		f.checkFailedRecordOmission(plansPath, dataset, failed)
	}
	if !t.Failed() {
		f.finish(starts, receipts)
	}
}

func (f *composedOutside) checkRecordIdentity(row composedRecordsIssue, want composedAuthoredRecord, got report.StepRecord, attempt report.TaskAttempt) {
	t := f.t
	t.Helper()
	index := slices.IndexFunc(attempt.Launches, func(launch report.AttemptLaunch) bool { return uint64(launch.Number) == want.start.Launch })
	if index < 0 || attempt.Report == nil || attempt.Report.ID != want.receipt.ID || !attempt.Report.ForLaunch(row.key, want.start.Attempt, want.start.Launch, want.start.Session) {
		t.Fatalf("%s: the workflow does not link attempt %s to its authored launch and receipt", row.key, want.start.Attempt)
	}
	launch := attempt.Launches[index]
	agent, named := want.start.Claim.Slot()
	if launch.Session != want.start.Session || !named || launch.Agent != string(agent) || launch.Placement == nil {
		t.Fatalf("%s: incomplete identity for launch %s/%d: %+v", row.key, attempt.ID, want.start.Launch, launch)
	}
	var document *report.StepPlanDocument
	if row.artifact != "" {
		document = &report.StepPlanDocument{ArtifactID: row.artifact, Version: 1}
	}
	roleType := map[string]string{"planner": "planning", "implementer": "implementation", "tester": "testing", "reviewer": "review", "retro": "review"}[want.role]
	if got.Issue != row.key || got.Task != attempt.Task || attempt.TaskKey != want.start.Task ||
		got.Kind != want.kind || got.Attempt != want.ordinal || got.Role != want.role ||
		got.Type != roleType || got.Agent != launch.Agent || got.Session != want.start.Session || got.Model != want.model || got.Result != want.result ||
		got.Generation != 1 || attempt.PlanID != row.planID || !reflect.DeepEqual(got.PlanDocument, document) ||
		document != nil && attempt.PlanVersion != document.Version || document == nil && attempt.PlanVersion != 0 ||
		got.StartedAt == nil || got.EndedAt == nil || !got.StartedAt.Equal(want.startedAt) || !got.EndedAt.Equal(want.endedAt) {
		t.Errorf("%s: incomplete role, execution identity, plan or timing in the public record of %s/%d: %+v; want %+v, type %q, plan %s document %+v",
			row.key, attempt.ID, want.start.Launch, got, want, roleType, row.planID, document)
	}
	facts := want.receipt.Facts
	wantRating, wantReason := facts.Rating, facts.RatingReason
	if want.kind != "retro" {
		wantRating, wantReason = nil, nil
	}
	if !composedRecordText(got.StartCommit, launch.Placement.Revision) || !composedRecordText(got.EndCommit, facts.Commit) || !composedRecordText(got.Report, facts.Summary) ||
		!reflect.DeepEqual(got.Rating, wantRating) || !reflect.DeepEqual(got.RatingReason, wantReason) {
		t.Errorf("%s: public attempt %s lost its revisions, report or rating: %+v; start %q, report %+v", row.key, attempt.ID, got, launch.Placement.Revision, facts)
	}
	repo, number := launch.Placement.Repository, launch.Placement.PullRequest
	if facts.PullRequest != nil {
		repo, number = facts.PullRequest.Repository, facts.PullRequest.Number
	}
	if number == 0 && (got.Repo != nil || got.PullRequest != nil) || number > 0 && (!composedRecordText(got.Repo, repo) || got.PullRequest == nil || *got.PullRequest != number) {
		observed, err := json.Marshal(map[string]any{"repository": got.Repo, "pull_request": got.PullRequest})
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s: public attempt %s reports pull association %s, want %s#%d from Dispatch",
			row.key, attempt.ID, observed, repo, number)
	}
	if want.role == "tester" || want.role == "reviewer" {
		attests := slices.ContainsFunc(attempt.Inputs, func(input report.AttemptInput) bool {
			return input.Attests && slices.ContainsFunc(row.attempts, func(source composedAuthoredRecord) bool {
				return source.role == "implementer" && source.start.Attempt == input.Attempt && source.receipt.Commit == want.receipt.Commit
			})
		})
		if !attests {
			t.Errorf("%s: %s did not attest its exact implementation revision %s: %+v", row.key, attempt.ID, want.receipt.Commit, attempt.Inputs)
		}
	}
}

func composedRecordText(got *string, want string) bool {
	return got == nil && want == "" || got != nil && *got == want
}

func (f *composedOutside) checkRecordPlans(plans projectPlansRead, dataset []composedRecordsIssue) error {
	if plans.Project != f.home.cfg.Project || len(plans.Issues) != len(dataset) {
		return fmt.Errorf("project plans = %s with %d finished issues, want %s with %d", plans.Project, len(plans.Issues), f.home.cfg.Project, len(dataset))
	}
	for i, got := range plans.Issues {
		row := dataset[len(dataset)-1-i]
		if got.Issue != row.key || got.Title != row.title || !got.ClosedAt.Equal(row.closedAt) {
			return fmt.Errorf("project read entry %d = %+v, want the verified close of %s %q at %s in descending close order", i, got, row.key, row.title, row.closedAt)
		}
		plan := got.Plan
		if plan == nil || plan.ID != row.planID || plan.Issue != row.key || plan.Generation != 1 || len(plan.Tasks) != len(row.tasks) {
			return fmt.Errorf("%s: missing selected plan %s in project read: %+v", row.key, row.planID, plan)
		}
		if row.artifact == "" && (plan.Source != "default" || plan.ArtifactID != nil || plan.Version != nil) ||
			row.artifact != "" && (plan.Source != "owner" || !composedRecordText(plan.ArtifactID, row.artifact) || plan.Version == nil || *plan.Version != 1) {
			return fmt.Errorf("%s: wrong source or version for project plan %+v", row.key, plan)
		}
		for _, task := range row.tasks {
			if !slices.ContainsFunc(plan.Tasks, func(candidate struct {
				ID    string   `json:"id"`
				Steps []string `json:"steps"`
			}) bool { return candidate.ID == task }) {
				return fmt.Errorf("%s: project plan omitted %s", row.key, task)
			}
		}
		failed := 0
		var rated []composedAuthoredRecord
		for _, attempt := range row.attempts {
			if attempt.result == "failed" {
				failed++
			}
			if attempt.kind == "retro" && attempt.receipt.Rating != nil {
				rated = append(rated, attempt)
			}
		}
		if err := checkComposedFailureCount(got, failed); err != nil {
			return err
		}
		if len(got.Ratings) != len(rated) {
			return fmt.Errorf("%s: project lists %d ratings, want %d", row.key, len(got.Ratings), len(rated))
		}
		var start, end time.Time
		for _, attempt := range row.attempts {
			if start.IsZero() || attempt.startedAt.Before(start) {
				start = attempt.startedAt
			}
			if attempt.endedAt.After(end) {
				end = attempt.endedAt
			}
		}
		for r, rating := range got.Ratings {
			want := rated[r]
			if rating.Rating != *want.receipt.Rating || rating.Reason != *want.receipt.RatingReason || rating.StepID != want.start.Attempt ||
				rating.EndedAt == nil || !rating.EndedAt.Equal(want.endedAt) {
				return fmt.Errorf("%s: project rating or end time differs from authored retro %s (%d %q ended %s): %+v", row.key,
					want.start.Attempt, *want.receipt.Rating, *want.receipt.RatingReason, want.endedAt, rating)
			}
		}
		seconds := int64(end.Sub(start) / time.Second)
		if start.IsZero() || end.IsZero() || got.StartedAt == nil || got.EndedAt == nil || got.DurationSeconds == nil ||
			!got.StartedAt.Equal(start) || !got.EndedAt.Equal(end) || *got.DurationSeconds != seconds {
			return fmt.Errorf("%s: project time %v .. %v, seconds %v, want %s .. %s (%d seconds) from the launch and acceptance trace",
				row.key, got.StartedAt, got.EndedAt, got.DurationSeconds, start, end, seconds)
		}
	}
	return nil
}

func checkComposedFailureCount(issue finishedIssueRead, want int) error {
	if issue.FailedSteps != want {
		return fmt.Errorf("%s: project lists %d failed attempts, want %d", issue.Issue, issue.FailedSteps, want)
	}
	return nil
}

func (f *composedOutside) checkFailedRecordOmission(path string, dataset []composedRecordsIssue, failed composedAuthoredRecord) {
	t := f.t
	t.Helper()
	if failed.start.Attempt == "" {
		t.Fatal("the exact dataset lacks the failed review needed for the omission control")
	}
	conn, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	tag, err := conn.Exec(t.Context(), `delete from workflow_run_launches where issue_key = $1 and run_id = $2::uuid and launch = $3 and session = $4`,
		failed.start.Issue, failed.start.Attempt, int64(failed.start.Launch), failed.start.Session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("omit the exact failed review launch %s/%d: %d rows (%v)", failed.start.Attempt, failed.start.Launch, tag.RowsAffected(), err)
	}
	read := composedRecordRead[composedIssueRecords](f, "issue-after-omission", "/api/v1/issues/"+failed.start.Issue+"/steps")
	row := dataset[slices.IndexFunc(dataset, func(row composedRecordsIssue) bool { return row.key == failed.start.Issue })]
	if err := checkComposedAttemptIDs(row.key, row.attempts, read.attempts()); err == nil || !strings.Contains(err.Error(), "missing authored reviewer attempt "+failed.start.Attempt) {
		t.Errorf("the public read after removing the failed launch must name the omitted review %s: %v", failed.start.Attempt, err)
	}
	plans := composedRecordRead[projectPlansRead](f, "project-after-omission", path)
	index := slices.IndexFunc(plans.Issues, func(row finishedIssueRead) bool { return row.Issue == failed.start.Issue })
	if index < 0 {
		t.Fatalf("project fault lost %s along with its failed review", failed.start.Issue)
	}
	if err := checkComposedFailureCount(plans.Issues[index], 1); err == nil ||
		err.Error() != fmt.Sprintf("%s: project lists 0 failed attempts, want 1", failed.start.Issue) {
		t.Errorf("the project count assertion after removing the old review returned %v", err)
	}
}

func (f *composedOutside) checkRecordsCLI(dataset []composedRecordsIssue, open, failed string) {
	t := f.t
	t.Helper()
	root, project := liveCLICheckout(t), f.home.cfg.Project
	shell := cliShell{t: t, dir: t.TempDir(), session: "records-person", base: f.board.base, token: f.home.mintPersonalToken("records-reader", "person")}
	out, code := shell.bun(nil, dispatchCLI(root), "plans", "--project", project)
	listed, err := parsePlans(project, string(out.stdout))
	if code != 0 || err != nil || len(listed) != len(dataset) {
		t.Fatalf("dispatch plans listed %d finished issues, want %d (exit %d, %v): %s%s", len(listed), len(dataset), code, err, out.stdout, out.stderr)
	}
	for i, line := range listed {
		want := dataset[len(dataset)-1-i]
		var ratings []printedRating
		for _, attempt := range want.attempts {
			if attempt.kind == "retro" && attempt.receipt.Rating != nil {
				ratings = append(ratings, printedRating{*attempt.receipt.Rating, *attempt.receipt.RatingReason})
			}
		}
		failures := 0
		if want.key == failed {
			failures = 1
		}
		if line.issue != want.key || line.time == "-" || line.failed != failures || !slices.Equal(line.ratings, ratings) {
			t.Errorf("dispatch plans: %s differs from the finished issue %s, ratings %v and %d failures", line.text, want.key, ratings, failures)
		}
	}
	cli := personsDispatchPATH(t, root, shell.dir)
	script := filepath.Join(root, "scripts", "e2e", "plan-ratings-read.sh")
	for _, issue := range []string{open, failed} {
		out, code := shell.run([]string{cli}, "bash", script, project, issue)
		wantCode, want := 0, "PASS: "+issue+":"
		if issue == open {
			wantCode, want = 1, fmt.Sprintf("FAIL: the read lists %d finished issues of %s and no line of %s", len(dataset), project, issue)
		}
		if code != wantCode || !strings.Contains(string(out.stdout), want) {
			t.Errorf("plan-ratings-read for %s = exit %d %s%s, want exit %d and %q", issue, code, out.stdout, out.stderr, wantCode, want)
		}
	}
	steps, status := shell.bun(nil, dispatchCLI(root), "steps", "--issue", failed)
	if status != 0 || !strings.Contains(string(steps.stdout), "failed") || !strings.Contains(string(steps.stdout), "reviewer") {
		t.Errorf("dispatch steps for %s did not print its review history: exit %d %s%s", failed, status, steps.stdout, steps.stderr)
	}
}
