package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type observedTaskWorkflow struct {
	Issue    string                   `json:"issue"`
	Plan     *model.PlanRecord        `json:"plan"`
	Tasks    []workflowstore.TaskSlot `json:"tasks"`
	Attempts []struct {
		workflowstore.TaskAttempt
		Reports []struct {
			report.Receipt
			RecordedAt *time.Time `json:"recorded_at"`
		} `json:"reports"`
	} `json:"attempts"`
	Checks []workflowstore.TaskCheckSet `json:"checks"`
}

func TestIssueStepsShowsCurrentAndHistoricalTaskWork(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), map[string]any{"id": "other", "role": "implementer"})
	older := f.take(t, "join", f.team)
	author := f.worker(t, "session-ready-author")
	attribution := &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull}
	stood := f.reportFor(t, older, f.confirmAt(t, older, author, taskWorkflowHead), author, report.Facts{
		Summary: "Earlier accepted work", Verdict: "pass", Commit: lifecycleNextHead, PullRequest: attribution,
	})
	var acceptedAt time.Time
	if err := f.database.Pool.QueryRow(t.Context(), `
		select created_at from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3`,
		f.issue.Key, report.Event, stood.ID).Scan(&acceptedAt); err != nil || acceptedAt.IsZero() {
		t.Fatalf("bare accepted report %s has no accepted-event time: %s, %v", stood.ID, acceptedAt, err)
	}
	if result, err := f.database.Pool.Exec(t.Context(), `
		update workflow_run_reports set recorded_at = null where issue_key = $1 and id = $2 and handoff_id is null`,
		f.issue.Key, stood.ID); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("seed bare receipt %s as it was stored before the timestamp column: %v", stood.ID, err)
	}

	previous := f.take(t, "other", f.team)
	stopped := f.worker(t, "session-stopped-author")
	oldBinding := f.confirmAt(t, previous, stopped, taskWorkflowHead)
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the confirmed task", f.call(t, http.MethodPost, "/tasks/other/release/close", f.daemon,
		map[string]string{"team_run": f.team, "attempt": previous}), http.StatusOK))
	late := report.Facts{Summary: "Late original report", Commit: taskWorkflowHead, Body: `{"evidence":"original checkout"}`}
	history := decodeBody[report.Receipt](t, wantStatus(t, "record the bound late report", f.submit(t, previous, oldBinding, stopped, late), http.StatusOK))
	if history.Status != report.Historical || history.ID == "" {
		t.Fatalf("the late writer returned %+v, want a historical receipt", history)
	}
	var recordedAt time.Time
	if err := f.database.Pool.QueryRow(t.Context(), `select recorded_at from workflow_run_reports where issue_key = $1 and id = $2`, f.issue.Key, history.ID).Scan(&recordedAt); err != nil || recordedAt.IsZero() {
		t.Fatalf("receipt %s has no stored recording time: %s, %v", history.ID, recordedAt, err)
	}
	replayedHistory := decodeBody[report.Receipt](t, wantStatus(t, "replay the identical late report", f.submit(t, previous, oldBinding, stopped, late), http.StatusOK))
	if replayedHistory.ID != history.ID || replayedHistory.Status != report.Historical {
		t.Fatalf("late retry returned %+v, want the original receipt %s", replayedHistory, history.ID)
	}
	wantStatus(t, "open after proving exactly which launch ended", f.call(t, http.MethodPost, "/tasks/other/release/open", f.daemon, map[string]any{
		"team_run": f.team, "release_id": closed.ReleaseID,
		"ended": []workflowstore.LaunchEnd{{Attempt: previous, Number: 1, BindingID: oldBinding}},
	}), http.StatusOK)

	nextTeam, requestID := uuid.NewString(), uuid.NewString()
	revision := f.revision(t, "other")
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the replacement attempt", f.call(t, http.MethodPost, "/tasks/other/take", f.daemon,
		takeTaskBody(nextTeam, requestID, revision)), http.StatusOK))
	if grant.Attempt == "" || grant.Attempt == previous {
		t.Fatalf("take returned %+v, want a new attempt after %s", grant, previous)
	}
	worker := f.worker(t, "session-current-author")
	wantStatus(t, "confirm the replacement for its own team", f.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", f.daemon, map[string]any{
		"team_run": nextTeam, "session": worker.Token, "agent_key": "replacement-agent", "binding_id": uuid.NewString(),
		"readiness_revision": f.launchRevision(t, grant.Attempt), "revision": taskWorkflowHead,
	}), http.StatusOK)

	reportPath := "/runs/" + previous + "/report"
	refusalKey := uuid.NewString()
	send := func(binding string, facts report.Facts) *httptest.ResponseRecorder {
		request := f.requestFor(t, http.MethodPut, reportPath, stopped, report.Submission{Launch: 1, BindingID: binding, Facts: facts})
		request.Header.Set(contracts.IdempotencyKeyHeader, refusalKey)
		return f.serve(request)
	}
	wrongBinding := uuid.NewString()
	refused := wantStatus(t, "refuse the old report with a different binding", send(wrongBinding, late), http.StatusConflict)
	refusalCode, reason := refusalOf(t, refused)
	if refusalCode == "" || reason == "" {
		t.Fatalf("the refused report did not name its cause: %s", refused.Body)
	}
	repeated := wantStatus(t, "replay the refused request", send(wrongBinding, late), http.StatusConflict)
	if !replayed(repeated) || !bytes.Equal(refused.Body.Bytes(), repeated.Body.Bytes()) {
		t.Fatalf("the refused request did not return its saved answer: %s vs %s", refused.Body, repeated.Body)
	}
	reused := wantStatus(t, "refuse a different payload under the same key", send(oldBinding, late), http.StatusUnprocessableEntity)
	if code, _ := refusalOf(t, reused); code != contracts.IdempotencyKeyReused {
		t.Fatalf("the changed retry did not name the reused key: %s", reused.Body)
	}
	historicalPath := "/runs/" + previous + "/reports/" + history.ID
	wantStatus(t, "an issue reader cannot fetch the raw historical receipt",
		f.call(t, http.MethodGet, historicalPath, tourPerson("alice"), nil), http.StatusForbidden)
	wantStatus(t, "a different launch session cannot fetch the raw historical receipt",
		f.call(t, http.MethodGet, historicalPath, worker, nil), http.StatusForbidden)
	for _, reader := range []tourCaller{stopped, f.daemon} {
		receipt := decodeBody[report.Receipt](t, wantStatus(t, "an authorized reader can fetch the exact historical receipt",
			f.call(t, http.MethodGet, historicalPath, reader, nil), http.StatusOK))
		if receipt.ID != history.ID || !receipt.ForLaunch(f.issue.Key, previous, 1, stopped.Token) ||
			receipt.Status != report.Historical || !receipt.Facts.SameAs(late) {
			t.Fatal("the authorized receipt read did not return the recorded historical report")
		}
	}

	response := readIssueStepsFixture(t, f.taskWorkflowRig)
	if bytes.Contains(response.Body.Bytes(), []byte("original checkout")) {
		t.Error("Steps exposed the raw historical report body to a person denied by the receipt reader")
	}

	answer := decodeBody[struct {
		Workflow *observedTaskWorkflow `json:"task_workflow"`
	}](t, response)
	if answer.Workflow == nil {
		t.Fatal("v1 Steps omitted the selected task workflow")
	}
	got := *answer.Workflow
	if got.Issue != f.issue.Key || got.Plan == nil || got.Plan.Source != "default" || len(got.Tasks) != 2 || len(got.Attempts) != 3 {
		t.Fatalf("issue workflow = %+v, want the selected plan, two slots and three actual attempts", got)
	}
	var sawReplacement bool
	for _, slot := range got.Tasks {
		if slot.ID != "other" {
			continue
		}
		sawReplacement = true
		if slot.Attempt != grant.Attempt || slot.TeamRun != nextTeam || slot.ReadinessRevision <= 0 {
			t.Errorf("replacement custody = %+v, want team %s and attempt %s", slot, nextTeam, grant.Attempt)
		}
	}
	if !sawReplacement {
		t.Fatal("Steps omitted the replacement task slot")
	}
	remaining := map[string]bool{older: true, previous: true, grant.Attempt: true}
	for _, attempt := range got.Attempts {
		if !remaining[attempt.ID] {
			t.Errorf("read a duplicate or unexpected attempt: %s", attempt.ID)
			continue
		}
		delete(remaining, attempt.ID)
		switch attempt.ID {
		case older:
			if !attempt.PassStands || attempt.Delivered || attempt.Report == nil || attempt.Report.ID != stood.ID || len(attempt.Reports) != 1 {
				t.Errorf("earlier result = %+v, want the standing accepted report without protected delivery", attempt)
				continue
			}
			if timestamp := attempt.Reports[0].RecordedAt; timestamp == nil || !timestamp.Equal(acceptedAt) {
				t.Errorf("bare receipt %s recording time = %v, want its accepted event at %s", stood.ID, timestamp, acceptedAt)
			}
			if !reflect.DeepEqual(attempt.Report.PullRequest, attribution) || attempt.Report.Commit != lifecycleNextHead || attempt.Report.Session != author.Token ||
				attempt.Definition.Role != "joiner" || attempt.StartedAt == nil || attempt.StartedAt.After(time.Now()) ||
				len(attempt.Launches) != 1 || attempt.Launches[0].Placement == nil || attempt.Launches[0].Placement.Revision != taskWorkflowHead {
				t.Errorf("earlier report omitted authored pull request, head or launch evidence: %+v", attempt)
			}
		case previous:
			if attempt.Current || attempt.PassStands || attempt.Report != nil || len(attempt.Launches) != 1 || !attempt.Launches[0].Retired ||
				len(attempt.Reports) != 1 || attempt.Reports[0].ID != history.ID || attempt.Reports[0].Status != report.Historical ||
				!attempt.Reports[0].ForLaunch(f.issue.Key, previous, 1, stopped.Token) ||
				attempt.Reports[0].Summary != late.Summary || attempt.Reports[0].Commit != late.Commit ||
				attempt.Reports[0].RecordedAt == nil || !attempt.Reports[0].RecordedAt.Equal(recordedAt) {
				t.Errorf("original attempt = %+v, want one retired launch and its authored historical report only", attempt)
			}
		case grant.Attempt:
			if !attempt.Current || attempt.Previous != previous || attempt.PassStands || attempt.Report != nil || len(attempt.Reports) != 0 ||
				len(attempt.Launches) != 1 || attempt.Launches[0].Session != worker.Token || attempt.Launches[0].Agent != "replacement-agent" {
				t.Errorf("replacement = %+v, want its own author and no current result", attempt)
			}
		}
	}
	if len(remaining) != 0 {
		t.Errorf("Steps omitted recorded attempts: %v", remaining)
	}
}

func TestIssueStepsKeepsPendingCheckSeparateFromTheAuthoredReport(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-verification-author")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1})
	receipt := f.reportFor(t, attempt, binding, tester, report.Facts{Summary: "Verification report", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")

	read := f.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/issues/" + f.issue.Key + "/steps"}}, tourRequest{As: tourPerson("alice")}, "")
	answer := decodeBody[struct {
		Workflow *observedTaskWorkflow `json:"task_workflow"`
	}](t, wantStatus(t, "read the waiting verification attempt", f.serve(read), http.StatusOK))
	if answer.Workflow == nil || len(answer.Workflow.Attempts) != 1 || len(answer.Workflow.Checks) != 1 {
		t.Fatalf("wanted one task attempt and its exact check set, read %+v", answer.Workflow)
	}
	row := answer.Workflow.Attempts[0]
	if row.ID != attempt || !row.Current || row.Delivered || row.PassStands || row.Decision != "waiting" || row.Report == nil || row.Report.ID != receipt.ID {
		t.Errorf("the attempt does not identify the accepted report with pending verification: %+v", row)
	}
	checks := answer.Workflow.Checks[0]
	if checks.Head != taskWorkflowHead || len(checks.Checks) != 1 || checks.Checks[0].ID != "proof" || checks.Checks[0].Reason != "no_result" {
		t.Errorf("verification evidence = %+v, want the missing proof at %s", checks, taskWorkflowHead)
	}
}

func TestIssueStepsKeepsTaskWorkBehindIssueSight(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "only-in-the-private-issue", "role": "implementer"})
	rig.take(t, "only-in-the-private-issue", uuid.NewString())
	project := legionProjectOf(rig.issue.Key)
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, rig.served.deps.Events, project, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	for _, suffix := range []string{"/api/v1/issues/%s/steps", "/api/v2/issues/%s/steps", "/api/v2/issues/%s/step-tasks"} {
		read := func(issue, login string) *http.Request {
			path := strings.Replace(suffix, "%s", issue, 1)
			return rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{As: tourPerson(login)}, "")
		}
		visible := wantStatus(t, "read as the owner of the private project", rig.serve(read(rig.issue.Key, "alice")), http.StatusOK)
		answer := decodeBody[struct {
			Workflow *observedTaskWorkflow `json:"task_workflow"`
		}](t, visible)
		if strings.HasPrefix(suffix, "/api/v1/") {
			if answer.Workflow == nil || len(answer.Workflow.Attempts) != 1 || answer.Workflow.Attempts[0].Task != "only-in-the-private-issue" {
				t.Errorf("%s did not show the owner the seeded task attempt: %s", suffix, visible.Body.String())
			}
		} else if answer.Workflow != nil {
			t.Errorf("%s expanded the task workflow in a legacy page", suffix)
		}
		hidden := wantStatus(t, "read as an unrelated person", rig.serve(read(rig.issue.Key, "bob")), http.StatusNotFound)
		absent := wantStatus(t, "read an absent issue as that same person", rig.serve(read("NONE-1", "bob")), http.StatusNotFound)
		if !bytes.Equal(hidden.Body.Bytes(), absent.Body.Bytes()) {
			t.Errorf("%s discloses that a hidden issue exists: %s vs %s", suffix, hidden.Body, absent.Body)
		}
	}
}

func TestIssueStepsReadsOnlyCanonicalChildBinding(t *testing.T) {
	child := newTaskSettlementFixture(t, joinedTask(), map[string]any{"id": "test", "role": "tester"})
	parent := child.routeTour.issue(t)
	parentRig := taskWorkflowRig{child.routeTour, parent, outageByItsDaemon(t, child.routeTour, legionProjectOf(parent.Key), nil).As}
	unbound := child.routeTour.issue(t)
	unboundRig := taskWorkflowRig{child.routeTour, unbound, outageByItsDaemon(t, child.routeTour, legionProjectOf(unbound.Key), nil).As}
	unboundRig.setPlan(t, map[string]any{"id": "unbound", "role": "implementer"})
	for _, rig := range []taskWorkflowRig{child.taskWorkflowRig, unboundRig} {
		wantStatus(t, "attach a child to the issue tree", rig.call(t, http.MethodPatch, "", tourPerson("alice"),
			map[string]string{"parent": parent.Key}), http.StatusOK)
	}

	childRef := "dispatch://" + child.issue.Key
	text := ":::plan_task{#delegate issue=\"" + childRef + "\"}\nDelegate to the existing child.\n:::\n"
	task := map[string]any{"id": "delegate", "role": "implementer", "merges": false}
	tasks := []map[string]any{task}
	_, hasBindingWriter := reflect.TypeFor[workflowstore.PlanTask]().FieldByName("ChildIssue")
	if hasBindingWriter {
		task["child_issue"] = child.issue.Key
	}
	_, hasQualifiedNeeds := reflect.TypeFor[workflowstore.PlanTask]().FieldByName("QualifiedNeeds")
	if hasQualifiedNeeds {
		text += "\n:::plan_task{#dependent}\nUse the result of the existing child.\n:::\n"
		tasks = append(tasks, map[string]any{"id": "dependent", "role": "implementer", "needs": []string{childRef}})
	}
	doc := createIssueDocument(t, child.handler, parent.Key, "plan.md", text)
	awaitSettled(t, child.database, doc.ID)
	planID := uuid.NewString()
	wantStatus(t, "select the owner plan", parentRig.call(t, http.MethodPut, "/plans/"+planID, parentRig.daemon, map[string]any{
		"source": "owner", "artifact_id": doc.ID, "version": 1, "generation": 1, "tasks": tasks,
	}), http.StatusOK)
	if !hasBindingWriter {
		t.Log("reader control: this checkpoint has no typed child_issue writer")
		result, err := child.database.Pool.Exec(t.Context(), `
			update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,0,child_issue}', to_jsonb($2::text))
			where id = $1 and kind = 'plan' and attributes->'tasks'->0->>'id' = 'delegate'`, planID, child.issue.Key)
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("seed the selected plan's canonical child_issue field: %v", err)
		}
	}
	var bound, taskKey string
	if err := child.database.Pool.QueryRow(t.Context(), `
		select attributes->'tasks'->0->>'child_issue', attributes->'tasks'->0->>'block_id'
		from workflow_nodes where id = $1`, planID).Scan(&bound, &taskKey); err != nil || bound != child.issue.Key || taskKey == "" {
		t.Fatalf("selected plan stored binding %q at task %q, want %s at a document block: %v", bound, taskKey, child.issue.Key, err)
	}

	work := child.take(t, "join", child.team)
	worker := child.worker(t, "session-bound-child-work")
	receipt := child.reportFor(t, work, child.confirmAt(t, work, worker, taskWorkflowHead), worker, report.Facts{
		Summary: "Standing result on the child", Verdict: "pass", Commit: lifecycleNextHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	test := child.take(t, "test", child.team)
	tester := child.worker(t, "session-bound-child-test")
	binding := child.confirmAt(t, test, tester, taskWorkflowHead)
	child.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1})
	pending := child.reportFor(t, test, binding, tester, report.Facts{Summary: "Pending proof on the child", Commit: taskWorkflowHead, Body: "{}"})
	child.requireStoredDecision(t, pending.ID, "waiting")

	type planView struct {
		Tasks []struct {
			ChildIssue string `json:"child_issue"`
		} `json:"tasks"`
	}
	type bindingView struct {
		Issue   string `json:"issue"`
		TaskKey string `json:"task_key"`
	}
	type snapshot struct {
		observedTaskWorkflow
		Plan   planView     `json:"plan"`
		Parent *bindingView `json:"parent"`
		Tasks  []struct {
			ID               string `json:"id"`
			Key              string `json:"key"`
			WorkReady        *bool  `json:"work_ready"`
			AwaitingDelivery *bool  `json:"awaiting_delivery"`
			Child            *struct {
				Issue  string `json:"issue"`
				Status string `json:"status"`
				Open   bool   `json:"open"`
			} `json:"child"`
		} `json:"tasks"`
		Children []struct {
			bindingView
			Status   string          `json:"status"`
			Open     bool            `json:"open"`
			Labeled  *bool           `json:"labeled"`
			Workflow json.RawMessage `json:"workflow"`
		} `json:"children"`
	}
	type stepRead struct {
		Workflow json.RawMessage `json:"task_workflow"`
	}
	read := func(rig taskWorkflowRig, endpoint, person string) *httptest.ResponseRecorder {
		t.Helper()
		path := strings.Replace(endpoint, "%s", rig.issue.Key, 1)
		request := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{As: tourPerson(person)}, "")
		return wantStatus(t, "read "+path+" as "+person, rig.serve(request), http.StatusOK)
	}
	decode := func(raw json.RawMessage) snapshot {
		t.Helper()
		var result snapshot
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	endpoints := []string{"/api/v1/issues/%s/steps", "/api/v2/issues/%s/steps?limit=1", "/api/v2/issues/%s/step-tasks?limit=1"}
	workflowEndpoints := endpoints[:1]
	checkBoth := func(person string, delivered bool) {
		t.Helper()
		for _, endpoint := range workflowEndpoints {
			direct := decodeBody[stepRead](t, read(child.taskWorkflowRig, endpoint, person)).Workflow
			parentRead := decodeBody[stepRead](t, read(parentRig, endpoint, person)).Workflow
			nested := decode(parentRead)
			if len(nested.Children) != 1 {
				t.Errorf("%s returned %d child bindings, want just the task-bound child", endpoint, len(nested.Children))
				continue
			}
			link := nested.Children[0]
			if link.Issue != child.issue.Key || link.TaskKey != taskKey || link.Status == "" ||
				!link.Open || link.Labeled == nil || *link.Labeled || !bytes.Equal(link.Workflow, direct) {
				t.Errorf("%s returned a different child binding or workflow: %s, direct child %s", endpoint, link.Workflow, direct)
			}
			if len(nested.Tasks) != len(tasks) || nested.Tasks[0].Key != taskKey || nested.Tasks[0].Child == nil ||
				nested.Tasks[0].Child.Issue != child.issue.Key || nested.Tasks[0].Child.Status != link.Status || !nested.Tasks[0].Child.Open {
				t.Errorf("%s selected task and child list disagree: %+v vs %+v", endpoint, nested.Tasks, link)
			}
			original := decode(direct)
			if original.Parent == nil || *original.Parent != (bindingView{Issue: parent.Key, TaskKey: taskKey}) {
				t.Errorf("%s child parent = %+v, want %s/%s", endpoint, original.Parent, parent.Key, taskKey)
			}
			if len(original.Attempts) != 2 || len(original.Checks) != 1 {
				t.Fatalf("%s child needs two original attempts and one published check set: %s", endpoint, direct)
			}
			checkSet := original.Checks[0]
			if checkSet.Repository != settlementRepo || checkSet.Head != taskWorkflowHead ||
				len(checkSet.Checks) != 1 || checkSet.Checks[0].ID != "proof" ||
				checkSet.Checks[0].State != "no" || checkSet.Checks[0].Reason != "no_result" {
				t.Errorf("%s did not project the original pending proof check: %+v", endpoint, checkSet)
			}
			slots := make(map[string]int, len(original.Tasks))
			for i, slot := range original.Tasks {
				slots[slot.ID] = i
			}
			joinIndex, hasJoin := slots["join"]
			testIndex, hasTest := slots["test"]
			if !hasJoin || !hasTest {
				t.Fatalf("%s child needs both the join and test slots: %s", endpoint, direct)
			}
			joinSlot, testSlot := original.Tasks[joinIndex], original.Tasks[testIndex]
			if joinSlot.WorkReady == nil || !*joinSlot.WorkReady || joinSlot.AwaitingDelivery == nil || *joinSlot.AwaitingDelivery == delivered {
				t.Errorf("%s separated work readiness and delivery incorrectly for delivered=%t: %+v", endpoint, delivered, joinSlot)
			}
			if testSlot.WorkReady == nil || *testSlot.WorkReady || testSlot.AwaitingDelivery == nil || *testSlot.AwaitingDelivery {
				t.Errorf("%s presented the pending verifier as work ready: %+v", endpoint, testSlot)
			}
			var sawWork, sawTest bool
			for _, row := range original.Attempts {
				switch row.ID {
				case work:
					sawWork = true
					if !row.PassStands || row.Delivered != delivered || row.Report == nil || row.Report.ID != receipt.ID {
						t.Errorf("child work did not preserve standing and delivered=%t: %+v", delivered, row)
					}
				case test:
					sawTest = true
					if row.PassStands || row.Delivered || row.Decision != "waiting" || row.Report == nil || row.Report.ID != pending.ID {
						t.Errorf("child test did not preserve pending verification: %+v", row)
					}
				default:
					t.Errorf("unexpected child attempt %s", row.ID)
				}
			}
			if !sawWork || !sawTest {
				t.Errorf("%s child needs the original work %s and verifier %s attempts: %s", endpoint, work, test, direct)
			}
			if len(nested.Plan.Tasks) != len(tasks) || nested.Plan.Tasks[0].ChildIssue != child.issue.Key {
				t.Errorf("%s selected plan did not name its visible canonical child: %+v", endpoint, nested.Plan)
			}
			if hasQualifiedNeeds && !bytes.Contains(parentRead, []byte(childRef)) {
				t.Errorf("%s removed a visible qualified reference from the owner plan", endpoint)
			}
			withoutBinding := decode(decodeBody[stepRead](t, read(unboundRig, endpoint, person)).Workflow)
			if withoutBinding.Issue != unbound.Key || withoutBinding.Parent != nil {
				t.Errorf("%s projected an issue-tree parent without the selected plan binding: %+v", endpoint, withoutBinding.Parent)
			}
		}
	}
	setVisibility := func(key, visibility string) {
		t.Helper()
		ctx := t.Context()
		tx, err := child.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		project := legionProjectOf(key)
		actor := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, child.served.deps.Events, project, actor.ID, actor); err != nil {
			t.Fatal(err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, child.served.deps.Events, project, visibility, actor); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	checkBoth("bob", false)
	if _, err := child.database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, settlementRepo, taskWorkflowHead); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), child.database.Pool, nil, delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: lifecycleNextHead, HeadRef: "legion/work", BaseRef: "main",
		VerifiedHeadRepository: settlementRepo,
		State:                  "merged", IssueKey: &child.issue.Key, AttributionSource: "title", AttributionComplete: true,
		EventAt: &now, CheckedAt: &now, MergedAt: &now, MergeCommitSHA: baseMergeCommit,
	}); err != nil {
		t.Fatalf("record the child's protected merge: %v", err)
	}
	checkBoth("bob", true)
	setVisibility(child.issue.Key, model.ProjectPrivate)
	for _, endpoint := range endpoints {
		response := read(parentRig, endpoint, "bob")
		if strings.Contains(response.Body.String(), child.issue.Key) || strings.Contains(response.Body.String(), work) {
			t.Errorf("%s leaked the hidden child key or attempt in the public parent: %s", endpoint, response.Body)
		}
	}
	checkBoth("alice", true)
	setVisibility(child.issue.Key, model.ProjectPublic)
	setVisibility(parent.Key, model.ProjectPrivate)
	for _, endpoint := range endpoints {
		response := read(child.taskWorkflowRig, endpoint, "bob")
		if strings.Contains(response.Body.String(), parent.Key) || strings.HasPrefix(endpoint, "/api/v1/") && !strings.Contains(response.Body.String(), work) {
			t.Errorf("%s exposed the hidden parent or withheld the public child's own work: %s", endpoint, response.Body)
		}
	}
	checkBoth("alice", true)

	replacementDoc := createIssueDocument(t, child.handler, parent.Key, "replacement-plan.md",
		":::plan_task{#work}\nDo the remaining work in the parent.\n:::\n")
	awaitSettled(t, child.database, replacementDoc.ID)
	wantStatus(t, "select a newer plan with no binding", parentRig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), parentRig.daemon, map[string]any{
		"source": "owner", "artifact_id": replacementDoc.ID, "version": 1, "generation": 2,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
	}), http.StatusOK)
	for _, endpoint := range workflowEndpoints {
		childView := decode(decodeBody[stepRead](t, read(child.taskWorkflowRig, endpoint, "alice")).Workflow)
		parentView := decode(decodeBody[stepRead](t, read(parentRig, endpoint, "alice")).Workflow)
		if childView.Issue != child.issue.Key || childView.Parent != nil || parentView.Issue != parent.Key || len(parentView.Children) != 0 {
			t.Errorf("%s carried the old binding into the new plan: child parent = %+v, parent children = %+v", endpoint, childView.Parent, parentView.Children)
		}
	}
}

func TestIssueStepsRetainsCIFailureIdentityAndNullLogURL(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	source := f.take(t, "join", f.team)
	worker := f.worker(t, "session-failed-child-check")
	f.reportFor(t, source, f.confirmAt(t, source, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1})
	workflow := f.workflow(t)
	if len(workflow.CIFailures) != 1 || workflow.CIFailures[0].Source != source || workflow.CIFailures[0].Fix == "" ||
		workflow.CIFailures[0].Check != "build" || workflow.CIFailures[0].Head != taskWorkflowHead {
		t.Fatalf("the CI writer did not record one fix for the failed check and head: %+v", workflow.CIFailures)
	}
	got := readStepsCIFailure(t, f)
	logURL := string(got.LogURL)
	_, typedLogURL := reflect.TypeFor[workflowstore.TaskCIFailure]().FieldByName("LogURL")
	if logURL != "null" && (typedLogURL || logURL != "") {
		t.Errorf("Steps log_url = %s, want no link because the selected CI check supplied none", got.LogURL)
	}
	if got.Source != source || got.Fix != workflow.CIFailures[0].Fix || got.Round != workflow.CIFailures[0].Round ||
		got.Check != "build" || got.Head != taskWorkflowHead || got.Repository != settlementRepo ||
		got.Serial != workflow.CIFailures[0].Serial {
		t.Errorf("Steps CI failure = %+v, want the recorded fix/check/head", got.TaskCIFailure)
	}
}

func TestIssueStepsPreservesTheSelectedCILogURL(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	verification := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("build", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server."))
	awaitSettled(t, f.database, verification.ID)
	source := f.take(t, "join", f.team)
	worker := f.worker(t, "session-exact-ci-log")
	f.reportFor(t, source, f.confirmAt(t, source, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Joined work awaiting CI", Verdict: "pass", Commit: taskWorkflowHead})

	const selected = "https://github.com/acme/widgets/actions/runs/710/job/901"
	const unrelated = "https://github.com/acme/widgets/actions/runs/710/job/902"
	ci := cieventstest.New(t, f.database.Pool)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	ci.Runs(
		cieventstest.Run{Repo: settlementRepo, SHA: taskWorkflowHead, Name: checkStatesJob, ID: 901, SuiteID: 501,
			Conclusion: "failure", URL: selected, StartedAt: start.Add(time.Minute), CompletedAt: start.Add(2 * time.Minute)},
		cieventstest.Run{Repo: settlementRepo, SHA: taskWorkflowHead, Name: "unrelated-build", ID: 902, SuiteID: 501,
			Conclusion: "failure", URL: unrelated, StartedAt: start.Add(time.Minute), CompletedAt: start.Add(2 * time.Minute)},
	)
	ci.Suite(cieventstest.Suite{Repo: settlementRepo, SHA: taskWorkflowHead, ID: 501, Count: 2, RunID: 710, StartedAt: start})
	check := checkOf(t, readResultsAt(t, f.handler, f.issue.Key, taskWorkflowHead), "build")
	if check.CI == nil || check.CI.URL != selected || check.CI.State != "fail" || check.CI.Commit != taskWorkflowHead {
		t.Fatalf("the actual CI selection did not bind the failed check to %s at %s: %+v", selected, taskWorkflowHead, check.CI)
	}
	computed, err := f.settler.compute(t.Context(), f.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	canonical := f.workflow(t)
	if len(canonical.CIFailures) != 1 || canonical.CIFailures[0].Source != source || canonical.CIFailures[0].Fix == "" {
		t.Fatalf("the selected failed job did not open a fix for source %s: %+v", source, canonical.CIFailures)
	}
	got := readStepsCIFailure(t, f)
	if got.Source != source || got.Fix != canonical.CIFailures[0].Fix || got.Check != "build" ||
		got.Head != taskWorkflowHead || got.Repository != settlementRepo {
		t.Fatalf("Steps selected a different fix/check/head: %+v", got.TaskCIFailure)
	}
	if _, composed := reflect.TypeFor[workflowstore.TaskCIFailure]().FieldByName("LogURL"); composed {
		var link string
		if err := json.Unmarshal(got.LogURL, &link); err != nil || link != selected {
			t.Errorf("Steps log_url = %s, want the selected failed job %q: %v", got.LogURL, selected, err)
		}
	} else if string(got.LogURL) != "" && string(got.LogURL) != "null" {
		t.Errorf("Steps invented a log URL on the old attempts producer: %s", got.LogURL)
	}
}

type observedStepsCIFailure struct {
	workflowstore.TaskCIFailure
	LogURL json.RawMessage `json:"log_url"`
}

func readIssueStepsFixture(t *testing.T, rig taskWorkflowRig) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v1/issues/" + rig.issue.Key + "/steps"
	request := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{As: tourPerson("alice")}, "")
	return wantStatus(t, "read "+path, rig.serve(request), http.StatusOK)
}

func readStepsCIFailure(t *testing.T, f taskSettlementFixture) observedStepsCIFailure {
	t.Helper()
	result := decodeBody[struct {
		Workflow struct {
			CIFailures []observedStepsCIFailure `json:"ci_failures"`
		} `json:"task_workflow"`
	}](t, readIssueStepsFixture(t, f.taskWorkflowRig))
	if len(result.Workflow.CIFailures) != 1 {
		t.Fatalf("Steps returned %d CI failures, want one", len(result.Workflow.CIFailures))
	}
	return result.Workflow.CIFailures[0]
}

func TestIssueStepsShowsStoredCancellationReason(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	keep := map[string]any{"id": "keep", "role": "implementer"}
	rig.setPlan(t, keep, map[string]any{"id": "removed", "role": "implementer"})
	const reason = "The owner withdrew this work."
	plan := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{keep}}
	want := ""
	if _, supported := reflect.TypeFor[workflowstore.TaskSlot]().FieldByName("CancelReason"); supported {
		plan["cancellations"] = []map[string]string{{"task": "removed", "reason": reason}}
		want = `"` + reason + `"`
	}
	wantStatus(t, "replace the plan and cancel the removed task", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, plan), http.StatusOK)
	result := decodeBody[struct {
		Workflow struct {
			Tasks []struct {
				ID           string          `json:"id"`
				Cancelled    bool            `json:"cancelled"`
				CancelReason json.RawMessage `json:"cancel_reason"`
			} `json:"tasks"`
		} `json:"task_workflow"`
	}](t, readIssueStepsFixture(t, rig))
	if len(result.Workflow.Tasks) != 2 || result.Workflow.Tasks[0].ID != "keep" || result.Workflow.Tasks[1].ID != "removed" ||
		!result.Workflow.Tasks[1].Cancelled || string(result.Workflow.Tasks[1].CancelReason) != want {
		t.Errorf("Steps slots = %+v, want the kept and cancelled tasks with recorded cancellation reason %q", result.Workflow.Tasks, want)
	}
}

func TestIssueStepsUsesCanonicalApprovalAndVisibleSlots(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	wantStatus(t, "publish the source's required spec approval", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.issue.Document, "holds": true}},
	}), http.StatusOK)
	check := func(ready bool) {
		t.Helper()
		canonical := readDependencyWorkflow(t, rig)
		if len(canonical.Tasks) != 1 || canonical.Tasks[0].ID != "work" || canonical.Tasks[0].Ready != ready {
			t.Fatalf("canonical workflow slots = %+v, want the work slot with ready=%t", canonical.Tasks, ready)
		}
		steps := decodeBody[struct {
			Workflow *observedTaskWorkflow `json:"task_workflow"`
		}](t, readIssueStepsFixture(t, rig)).Workflow
		if steps == nil || len(steps.Tasks) != 1 || steps.Tasks[0].Key != canonical.Tasks[0].Key || steps.Tasks[0].Ready != ready {
			t.Errorf("Steps exposed a different set of slots or readiness, want work with ready=%t: %+v", ready, steps)
		}
	}
	check(false)
	approveAdviceDocument(t, rig.handler, rig.issue.Document)
	check(true)
}

func TestIssueStepsCountsVerifiedDelegationWithoutLocalAttempt(t *testing.T) {
	child := newCloseRig(t, "STPC")
	parent := decodeBody[tourIssue](t, wantStatus(t, "create the delegating parent", dispatchRequest(t, child.handler, http.MethodPost,
		"/api/v1/issues", map[string]string{"project": child.project, "title": "A delegating parent", "spec": "# Parent\n"}, "alice"),
		http.StatusCreated))
	rig := taskWorkflowRig{routeTour: child.routeTour, issue: parent, daemon: child.daemon}
	wantStatus(t, "attach the child", dispatchRequest(t, child.handler, http.MethodPatch, "/api/v1/issues/"+child.issue,
		map[string]string{"parent": parent.Key}, "alice"), http.StatusOK)
	doc := createIssueDocument(t, child.handler, parent.Key, "plan.md",
		":::plan_task{#delegate issue=\"dispatch://"+child.issue+"\"}\nDelegate to the child.\n:::\n")
	awaitSettled(t, child.database, doc.ID)
	task := graphTask("delegate")
	task["child_issue"] = child.issue
	wantStatus(t, "select the child binding", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
		map[string]any{"source": "owner", "artifact_id": doc.ID, "generation": 1, "version": 1, "tasks": []map[string]any{task}}),
		http.StatusOK)
	child.approveVerification(t, closeDocumentCheck)

	check := func(verified bool) {
		t.Helper()
		canonical := readDependencyWorkflow(t, rig)
		if len(canonical.Tasks) != 1 || canonical.Tasks[0].Attempt != "" || (canonical.Tasks[0].DelegatedResult != nil) != verified {
			t.Fatalf("the canonical workflow did not distinguish child verification from a local attempt: %+v", canonical.Tasks)
		}
		steps := decodeBody[struct {
			Workflow *workflowstore.TaskView `json:"task_workflow"`
		}](t, readIssueStepsFixture(t, rig)).Workflow
		if steps == nil || len(steps.Attempts) != 0 || len(steps.Tasks) != 1 {
			t.Fatalf("Steps did not show the delegated source slot without a local attempt: %+v", steps)
		}
		slot := steps.Tasks[0]
		if slot.WorkReady == nil || *slot.WorkReady != verified || slot.AwaitingDelivery == nil || *slot.AwaitingDelivery ||
			!reflect.DeepEqual(slot.DelegatedResult, canonical.Tasks[0].DelegatedResult) {
			t.Errorf("Steps slot = %+v, want work_ready=%t and the original delegated result %+v", slot, verified, canonical.Tasks[0].DelegatedResult)
		}
		if verified && (slot.DelegatedResult == nil || slot.DelegatedResult.Issue != child.issue || slot.DelegatedResult.Evidence == "") {
			t.Errorf("Steps did not name the verified child close: %+v", slot.DelegatedResult)
		}
	}
	check(false)
	child.record(t, "d1", "pass", mergeCommit)
	child.passStands(t, "d1", model.PassStandsYes)
	wantClosed(t, child.close(t, child.daemon, uuid.NewString(), child.revision(t)), closeOutcomeClosed)
	check(true)
}

func TestIssueStepsHidesQualifiedAndUnresolvedDependencyReferences(t *testing.T) {
	tour := newRouteTour(t)
	private := newDependencyPlanIssue(t, tour, "work")
	public := newDependencyPlanIssue(t, tour, "work")
	rig := newDependencyPlanIssue(t, tour, "work")
	needs := []string{private.need("work"), public.need("work")}
	planID := uuid.NewString()
	wantStatus(t, "select both qualified references while both sources are visible",
		tour.serve(rig.selection(t, planID, 2, graphTask("work", needs...))), http.StatusOK)

	team := uuid.NewString()
	var sources []string
	for _, source := range []dependencyPlanIssue{private, public} {
		key := selectedDependencyTaskPath(t, source, "work")
		take := decodeBody[taskTakeResult](t, wantStatus(t, "take the source", source.call(t, http.MethodPost,
			"/tasks/"+key+"/take", source.daemon, takeTaskBody(team, uuid.NewString(), source.revision(t, "work"))), http.StatusOK))
		sources = append(sources, take.Attempt)
		worker := source.worker(t, "session-dependency-"+source.issue.Key)
		binding := source.confirm(t, take.Attempt, team, worker)
		wantStatus(t, "report standing source work", source.submit(t, take.Attempt, binding, worker,
			report.Facts{Summary: "Finished source work", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	}
	canonical := readDependencyWorkflow(t, rig.taskWorkflowRig)
	if len(canonical.Tasks) != 1 || !canonical.Tasks[0].Ready || len(canonical.Tasks[0].DependencyInputs) != 2 ||
		canonical.Tasks[0].DependencyInputs[0].Attempt != sources[0] || canonical.Tasks[0].DependencyInputs[1].Attempt != sources[1] {
		t.Fatalf("the real waiter did not receive both source attempts: %+v", canonical.Tasks)
	}
	key := selectedDependencyTaskPath(t, rig, "work")
	response := rig.call(t, http.MethodPost, "/tasks/"+key+"/take", rig.daemon, map[string]any{
		"team_run": team, "request_id": uuid.NewString(), "readiness_revision": rig.revision(t, "work"),
		"dependency_inputs": canonical.Tasks[0].DependencyInputs,
	})
	attempt := decodeBody[taskTakeResult](t, wantStatus(t, "take work using the recorded dependency results", response, http.StatusOK)).Attempt
	if attempt == "" {
		t.Fatal("the real take returned no attempt")
	}
	wantStatus(t, "retire the original attempt", rig.call(t, http.MethodPost, "/tasks/"+key+"/release/close", rig.daemon,
		map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)

	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	project := legionProjectOf(private.issue.Key)
	if _, _, err := access.SetOwner(ctx, tx, rig.served.deps.Events, project, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	check := func(resolved bool) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + rig.issue.Key + "/steps",
			"/api/v2/issues/" + rig.issue.Key + "/steps", "/api/v2/issues/" + rig.issue.Key + "/step-tasks"} {
			for _, person := range []string{"alice", "bob"} {
				request := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{As: tourPerson(person)}, "")
				response := wantStatus(t, "read steps as "+person, rig.serve(request), http.StatusOK)
				want := needs
				if person == "bob" {
					want = needs[1:]
					if strings.Contains(response.Body.String(), private.issue.Key) || strings.Contains(response.Body.String(), sources[0]) {
						t.Errorf("%s disclosed a private source key or attempt with resolved=%t", path, resolved)
					}
				}
				if strings.HasPrefix(path, "/api/v2/") {
					page := decodeBody[struct {
						Workflow json.RawMessage  `json:"task_workflow"`
						Items    []model.StepTask `json:"items"`
					}](t, response)
					if len(page.Workflow) != 0 {
						t.Errorf("%s expanded task history in a legacy page", path)
					}
					if strings.HasSuffix(path, "/step-tasks") &&
						(len(page.Items) != 1 || page.Items[0].Needs == nil || !reflect.DeepEqual(*page.Items[0].Needs, want)) {
						t.Errorf("%s as %s did not keep the expected legacy needs %q", path, person, want)
					}
					continue
				}
				result := decodeBody[struct {
					Workflow *observedTaskWorkflow `json:"task_workflow"`
				}](t, response).Workflow
				if result == nil || result.Plan == nil || len(result.Plan.Tasks) != 1 || len(result.Tasks) != 1 || len(result.Attempts) != 1 {
					t.Fatalf("%s lost the selected plan, slot or historical attempt: %+v", path, result)
				}
				row := result.Attempts[0]
				planNeeds, attemptNeeds := result.Plan.Tasks[0].Needs, row.Definition.Needs
				if row.ID != attempt || row.Current || planNeeds == nil || attemptNeeds == nil ||
					!reflect.DeepEqual(*planNeeds, want) || !reflect.DeepEqual(*attemptNeeds, want) {
					t.Errorf("%s as %s did not keep the expected plan and historical needs %q", path, person, want)
				}
				if len(row.Definition.DependencyInputs) != len(want) ||
					resolved && person == "alice" && len(result.Tasks[0].DependencyInputs) != len(want) {
					t.Errorf("%s as %s did not preserve visible original dependency results", path, person)
				}
			}
		}
	}
	check(true)

	t.Log("Reader control: remove only the typed metadata from the raw references already written through the API.")
	planEdit, err := rig.database.Pool.Exec(ctx, `
		update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,0}', (attributes->'tasks'->0) - 'qualified_needs')
		where kind = 'plan' and id = $1 and (attributes->'tasks'->0) ? 'qualified_needs'`, planID)
	if err != nil || planEdit.RowsAffected() != 1 {
		t.Fatalf("remove the selected plan's typed metadata: %v", err)
	}
	attemptEdit, err := rig.database.Pool.Exec(ctx, `
		update workflow_task_attempts set task = task - 'qualified_needs'
		where id = $1 and issue_key = $2 and task ? 'qualified_needs'`, attempt, rig.issue.Key)
	if err != nil || attemptEdit.RowsAffected() != 1 {
		t.Fatalf("remove only the saved attempt's typed metadata: %v", err)
	}
	check(false)
}

func TestIssueStepsHidesPrivateOutsideCustodyIdentity(t *testing.T) {
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	taker, team := activeTaskTeam(t, source.routeTour)
	project := legionProjectOf(taker.issue.Key)

	ctx := t.Context()
	tx, err := source.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, source.served.deps.Events, project, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, source.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "Bob cannot read the executing issue", taker.call(t, http.MethodGet, "", tourPerson("bob"), nil), http.StatusNotFound)

	take := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")
	requestID := take["request_id"].(string)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take public source work for the already private team",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("outside take returned %+v, want the held public-source attempt", grant)
	}
	path := "/api/v1/issues/" + source.issue.Key + "/steps"
	for _, person := range []string{"alice", "bob"} {
		request := source.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{As: tourPerson(person)}, "")
		response := wantStatus(t, "read public source Steps as "+person, source.serve(request), http.StatusOK)
		view := decodeBody[struct {
			Workflow *workflowstore.TaskView `json:"task_workflow"`
		}](t, response).Workflow
		if view == nil || view.Issue != source.issue.Key || len(view.Tasks) != 1 || len(view.Attempts) != 1 || len(view.Grants) != 1 {
			t.Fatalf("%s cannot see the original source task, attempt and grant: %s", person, response.Body)
		}
		slot, attempt, receipt := view.Tasks[0], view.Attempts[0], view.Grants[0]
		if slot.ID != "work" || slot.Attempt != grant.Attempt || attempt.ID != grant.Attempt || !attempt.Current ||
			receipt.Task != slot.Key || receipt.Attempt != grant.Attempt || receipt.ReadinessRevision <= 0 {
			t.Fatalf("%s lost the source task's active custody: %s", person, response.Body)
		}
		if person == "alice" {
			if slot.TeamProject != project || slot.TeamRun != team ||
				attempt.TeamProject != project || attempt.TeamRun != team || attempt.TeamIssue != taker.issue.Key ||
				receipt.TeamProject != project || receipt.TeamRun != team || receipt.RequestID != requestID {
				t.Fatalf("%s cannot see the authorized execution identity: %s", person, response.Body)
			}
			continue
		}
		for field, value := range map[string]string{
			"executing project": project, "executing issue": taker.issue.Key,
			"executing team run": team, "take request ID": requestID,
		} {
			if strings.Contains(response.Body.String(), value) {
				t.Errorf("Steps exposed the private %s to %s", field, person)
			}
		}
	}
}

func TestIssueStepsShowsOriginalPlanningCustodyBeforeAndAfterSelection(t *testing.T) {
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	holder, team := activeTaskTeam(t, source.routeTour)
	readCanonical := func() issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read canonical planning custody",
			source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	open := readCanonical()
	if open.Plan != nil || open.PlanCustody == nil || !open.PlanCustody.Ready {
		t.Fatalf("expected the source's open planner slot before selecting any plan: %+v", open)
	}
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the source's planner task under a real foreign team",
		source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon,
			outsideTaskTakeBody(holder.issue.Key, team, open.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("the planner take did not grant the executing team a real attempt: %+v", grant)
	}

	parent := source.routeTour.issue(t)
	parentRig := taskWorkflowRig{routeTour: source.routeTour, issue: parent, daemon: outageByItsDaemon(t, source.routeTour, legionProjectOf(parent.Key), nil).As}
	wantStatus(t, "attach the unplanned child to the parent", source.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)
	doc := createIssueDocument(t, source.handler, parent.Key, "plan.md",
		":::plan_task{#delegate issue=\"dispatch://"+source.issue.Key+"\"}\nDelegate to the child.\n:::\n")
	awaitSettled(t, source.database, doc.ID)
	wantStatus(t, "select the parent's real binding to the unplanned child", parentRig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), parentRig.daemon,
		map[string]any{"source": "owner", "artifact_id": doc.ID, "generation": 1, "version": 1, "tasks": []map[string]any{
			{"id": "delegate", "role": "implementer", "child_issue": source.issue.Key, "merges": false},
		}}), http.StatusOK)

	project := legionProjectOf(holder.issue.Key)
	ctx := t.Context()
	tx, err := source.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, source.served.deps.Events, project, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, source.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "Bob cannot read the private planning team's issue", holder.call(t, http.MethodGet, "", tourPerson("bob"), nil), http.StatusNotFound)

	const task = "@plan"
	planID := uuid.NewString()
	check := func(selected, released bool) {
		t.Helper()
		canonical := readCanonical()
		if (canonical.Plan != nil) != selected || canonical.PlanCustody == nil || canonical.PlanCustody.Key != task ||
			canonical.PlanCustody.Ready != released || len(canonical.Attempts) != 1 || canonical.Attempts[0].ID != grant.Attempt ||
			canonical.Attempts[0].Current == released {
			t.Fatalf("the scheduler did not produce the expected planner lifecycle: selected=%t, released=%t, %+v", selected, released, canonical)
		}
		for _, person := range []string{"alice", "bob"} {
			readSteps := func(key string) *httptest.ResponseRecorder {
				t.Helper()
				request := source.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/issues/" + key + "/steps"}},
					tourRequest{As: tourPerson(person)}, "")
				return wantStatus(t, "read Steps of "+key+" as "+person, source.serve(request), http.StatusOK)
			}
			response := readSteps(source.issue.Key)
			answer := decodeBody[struct {
				Planning *IssuePlanningView    `json:"planning"`
				Workflow *observedTaskWorkflow `json:"task_workflow"`
			}](t, response)
			if (answer.Workflow != nil) != selected ||
				selected && (answer.Workflow.Plan == nil || answer.Workflow.Plan.ID != planID ||
					len(answer.Workflow.Tasks) != 1 || answer.Workflow.Tasks[0].Key == task) {
				t.Errorf("%s Steps mixed the planning slot with authored work: selected=%t, %s", person, selected, response.Body)
			}
			if answer.Planning == nil || len(answer.Planning.Attempts) != 1 {
				t.Errorf("%s Steps omitted the original planning custody: selected=%t, released=%t, %s", person, selected, released, response.Body)
				continue
			}
			parentResponse := readSteps(parent.Key)
			nested := decodeBody[struct {
				Workflow struct {
					Children []struct {
						Issue    string                `json:"issue"`
						Planning *IssuePlanningView    `json:"planning"`
						Workflow *observedTaskWorkflow `json:"workflow"`
					} `json:"children"`
				} `json:"task_workflow"`
			}](t, parentResponse).Workflow.Children
			if len(nested) != 1 || nested[0].Issue != source.issue.Key || (nested[0].Workflow != nil) != selected {
				t.Errorf("%s read a different child binding or selected state: %s", person, parentResponse.Body)
			} else if !reflect.DeepEqual(nested[0].Planning, answer.Planning) {
				t.Errorf("%s did not read the same planning custody on the bound and direct child: selected=%t, released=%t, %s",
					person, selected, released, parentResponse.Body)
			}
			got, attempt := answer.Planning.Slot, answer.Planning.Attempts[0]
			if got.Key != task || got.Attempt != canonical.PlanCustody.Attempt || got.Ready != canonical.PlanCustody.Ready ||
				got.ReadinessRevision != canonical.PlanCustody.ReadinessRevision || attempt.ID != grant.Attempt || attempt.TaskKey != task ||
				attempt.Current != canonical.Attempts[0].Current || attempt.Report != nil || attempt.PassStands || attempt.Delivered {
				t.Errorf("%s Steps changed the original planning slot, attempt or result: %+v, %+v", person, got, attempt)
			}
			if person == "alice" {
				if attempt.TeamIssue != holder.issue.Key || attempt.TeamProject != project || attempt.TeamRun != team ||
					!released && (got.TeamRun != team || got.TeamProject != project) {
					t.Errorf("authorized Steps lost the original planner: %+v, %+v", got, attempt)
				}
			} else if strings.Contains(response.Body.String(), holder.issue.Key) ||
				strings.Contains(response.Body.String(), project) || strings.Contains(response.Body.String(), team) {
				t.Errorf("public Steps exposed the hidden planning team: %s", response.Body)
			}
		}
	}
	check(false, false)
	wantStatus(t, "select the plan under the original planner grant", source.call(t, http.MethodPut, "/plans/"+planID, holder.daemon,
		map[string]any{"source": "default", "generation": 1, "plan_attempt": grant.Attempt, "architect_session": "session-architect",
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": false}}}), http.StatusOK)
	check(true, false)
	release := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the original planner's release",
		source.call(t, http.MethodPost, "/tasks/@plan/release/close", tourPerson("alice"),
			map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	if release.Launches == nil || len(release.Launches) != 0 {
		t.Fatalf("planner close returned %+v, want an empty confirmed launch list", release)
	}
	wantStatus(t, "open the planner slot after attesting the team stopped", source.call(t, http.MethodPost, "/tasks/@plan/release/open",
		tourPerson("alice"), map[string]any{
			"team_run": team, "release_id": release.ReleaseID, "ended": release.Launches, "verified_team_stop": true,
		}), http.StatusOK)
	check(true, true)
	for _, suffix := range []string{"/steps", "/step-tasks"} {
		response := wantStatus(t, "read the legacy v2 page", source.call(t, http.MethodGet, suffix, tourPerson("alice"), nil), http.StatusOK)
		if bytes.Contains(response.Body.Bytes(), []byte(`"planning"`)) {
			t.Errorf("legacy v2 %s included the planner view: %s", suffix, response.Body)
		}
	}
}

func TestIssueStepsDoesNotShowPlannerBeforeAnyCustodyWasTaken(t *testing.T) {
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	canonical := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read planning eligibility without a take",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if canonical.Plan != nil || canonical.PlanCustody == nil || !canonical.PlanCustody.Ready || len(canonical.Attempts) != 0 {
		t.Fatalf("expected planning eligibility with no recorded custody or plan: %+v", canonical)
	}
	path := "/api/v1/issues/" + source.issue.Key + "/steps"
	request := source.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}}, tourRequest{As: tourPerson("alice")}, "")
	response := wantStatus(t, "read Steps of an issue with no planning custody", source.serve(request), http.StatusOK)
	if bytes.Contains(response.Body.Bytes(), []byte(`"planning"`)) || bytes.Contains(response.Body.Bytes(), []byte(`"task_workflow"`)) {
		t.Fatalf("Steps displayed a planner when no planning custody had been taken: %s", response.Body)
	}
}
