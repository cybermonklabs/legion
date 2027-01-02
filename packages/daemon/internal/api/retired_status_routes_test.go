package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The three retired routes do NOT answer as an unknown route does. INFRA-3570's owner ruled that
// they take the 410 ROUTE_REMOVED shape the daemon already uses for children/park and phase/retry,
// because a released plugin shows this body to its operator whole and a bare 404 tells that
// operator nothing. R52: a refusal gives the reason.
func TestTheRetiredRoutesAnswerGoneAndNameWhatToDoInstead(t *testing.T) {
	t.Parallel()
	h, _, statuses := newArchitectHarness(t, nil, nil)
	controller := controllerGrant(t, h)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect).grant(t)
	// The control: an unknown route still answers 404 with no guidance, so a 410 below cannot be
	// an artefact of every path answering the same way.
	unknown := h.request(http.MethodPost, "/legion/v1/not-a-route", map[string]any{}, nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d: %s", unknown.Code, unknown.Body)
	}
	if strings.Contains(unknown.Body.String(), "ROUTE_REMOVED") {
		t.Fatalf("the unknown route already names ROUTE_REMOVED, so this test cannot tell the two apart: %s", unknown.Body)
	}
	// The resume a managing architect may make itself: Dispatch moves a child its own proven session
	// parked back to todo, so the child routes' answers must name it beside what else to do.
	const ownResume = "A child you parked in backlog yourself can go back to todo from the same proven session"
	for _, retired := range []struct {
		path  string
		body  map[string]any
		names []string
	}{
		// Each body is one the route took before its retirement: a live grant of the role the route
		// asked for, on an issue of this project, so a route still served would write.
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		{"/legion/v1/issues/status", map[string]any{"grantId": controller.GrantID, "issue": "LEGION-209", "status": "todo", "expectedSequence": 4}, []string{"dispatch issue-update"}},
		{"/legion/v1/waves/release", map[string]any{"grantId": architect, "issues": []string{"LEGION-209"}}, []string{"dispatch issue-update --issue <child> --labels-add legion --status todo", ownResume, "escalate"}},
		{"/legion/v1/children/rerun", map[string]any{"grantId": architect, "issue": "LEGION-209"}, []string{ownResume, "escalate"}},
=======
		{"/legion/v1/issues/status", map[string]any{"grantId": controller.GrantID, "issue": "LEGION-209", "status": "todo", "expectedSequence": 4}, "dispatch issue-update"},
		{"/legion/v1/waves/release", map[string]any{"grantId": architect, "issues": []string{"LEGION-209"}}, "dispatch issue-update --issue <child> --status todo"},
		{"/legion/v1/children/rerun", map[string]any{"grantId": architect, "issue": "LEGION-209"}, "Open a Dispatch ask"},
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	} {
		t.Run(retired.path, func(t *testing.T) {
			response := h.request(http.MethodPost, retired.path, retired.body, nil)
			if response.Code != http.StatusGone {
				t.Errorf("POST %s = %d %s; want %d, the removed-route answer", retired.path, response.Code, response.Body, http.StatusGone)
			}
			// Decode before matching. Go's JSON encoder escapes < and > on the wire as \u003c and
			// \u003e, and the released client parses the body before showing it, so the operator
			// reads the decoded text. Matching the raw bytes would test the wire and not the screen.
			var failure struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
				t.Fatalf("POST %s answered a body that is not a failure: %v: %s", retired.path, err, response.Body)
			}
			if failure.Code != "ROUTE_REMOVED" {
				t.Errorf("POST %s answered code %q, want ROUTE_REMOVED: %s", retired.path, failure.Code, response.Body)
			}
			// The reason, not just the code: a released operator reads this sentence and must
			// learn where the operation went.
			for _, names := range retired.names {
				if !strings.Contains(failure.Error, names) {
					t.Errorf("POST %s does not name %q, so its operator is told nothing to do instead: %s", retired.path, names, failure.Error)
				}
			}
			if len(statuses.writes) != 0 {
				t.Errorf("POST %s wrote Dispatch %+v, want no write", retired.path, statuses.writes)
			}
		})
	}
}

func TestStatusWritesAreNotInTheServingContract(t *testing.T) {
	requests := pluginRequests()
	for _, route := range []string{
		"POST /legion/v1/issues/status",
		"POST /legion/v1/waves/release",
		"POST /legion/v1/children/rerun",
	} {
		if _, ok := requests[route]; ok {
			t.Errorf("the current contract still accepts a request at %s", route)
		}
		if _, removed := RemovedRoutes()[route]; !removed {
			t.Errorf("RemovedRoutes holds no %s", route)
		}
	}
}

func TestStatusRouteRemovalKeepsEarlierContractRecords(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten")
	}
	composed := buildRecords(t)
	number := entryNumber(retiredStatusRoutesContract)
	at := slices.IndexFunc(composed, func(record contractRecords) bool { return record.Contract == number })
	if at < 1 {
		t.Fatalf("contract %d and its preceding entry are not in the fixture records", number)
	}
	before, after := composed[at-1], composed[at]
	for _, route := range []string{"POST /legion/v1/issues/status", "POST /legion/v1/waves/release", "POST /legion/v1/children/rerun"} {
		hasRequest := func(request requestShape) bool { return request.Route == route }
		if !slices.ContainsFunc(before.Requests, hasRequest) {
			t.Errorf("contract %d lost the historical request for %s", before.Contract, route)
		}
		if slices.ContainsFunc(after.Requests, hasRequest) {
			t.Errorf("contract %d still lists a request for %s", after.Contract, route)
		}
	}
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
func TestTaskStopRemovalKeepsEarlierContractRequests(t *testing.T) {
	const route = "POST /legion/v1/tasks/stop"
	if _, exists := pluginRequests()[route]; exists {
		t.Errorf("the current contract still accepts a request at %s", route)
	}
	number := entryNumber(retiredTaskStopContract)
	if got := RemovedRoutes()[route]; got != number {
		t.Errorf("RemovedRoutes[%q] = %d, want %d", route, got, number)
	}
	if rewritingFixtures() {
		return
	}
	composed := buildRecords(t)
	at := slices.IndexFunc(composed, func(record contractRecords) bool { return record.Contract == number })
	if at < 1 {
		t.Fatalf("contract %d and its preceding entry are not in the fixture records", number)
	}
	before, after := composed[at-1], composed[at]
	matches := func(request requestShape) bool { return request.Route == route }
	previous := slices.IndexFunc(before.Requests, matches)
	if previous < 0 || !slices.Equal(before.Requests[previous].FieldPaths, []string{"grantId", "issue", "task"}) {
		t.Errorf("contract %d does not preserve the original request shape for %s", before.Contract, route)
	}
	if slices.ContainsFunc(after.Requests, matches) {
		t.Errorf("contract %d still lists a request for %s", after.Contract, route)
	}
}

func TestRetiredTaskStopRefusesWithoutReadingTheBody(t *testing.T) {
	t.Parallel()
	handler := NewServer("127.0.0.1", 0, Options{}).Handler
	body := strings.NewReader("{malformed")
	req := httptest.NewRequest(http.MethodPost, "/legion/v1/tasks/stop", body)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if read := len("{malformed") - body.Len(); read != 0 {
		t.Errorf("task stop read %d request bytes, want none", read)
	}
	refused(t, response, http.StatusGone, "ROUTE_REMOVED")
}

func TestRetiredTaskStopLeavesFallbackAttemptRunning(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-208", "build"
	board := &taskStopDispatch{issue: issue, task: task}
	h, _, facts := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories}, func(options *Options) {
		options.Dispatch = dispatch.New("http://dispatch.test", DaemonAPIVersion(), board)
		options.DispatchProject = testDispatchProject
	})
	seedIssueAt(t, h, issue, phase.Admitted)
	seedTaskPlan(t, h, issue, taskStanding{task: task, state: record.TaskRunning, place: 1})
	setIssue(t, h, issue, func(row *record.Issue) { row.Phase = phase.Implementing })
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	worker := newLiveClaim(t, h, issue, claim.RoleImplementer)
	launch := startFallbackTaskStopRun(t, h, worker, task)
	board.reportPath = fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", issue, launch.Run, launch.Launch)

	tasks, runs, workerPhase := planTasksOf(t, h, issue), entryRunsOf(t, h, issue), phaseRowOf(t, h, issue, claim.RoleImplementer)
	if tasks[task].State != record.TaskRunning || workerPhase == nil || workerPhase.Claim != worker.token {
		t.Fatalf("fallback task is not running under its worker: task=%+v phase=%+v", tasks[task], workerPhase)
	}
	reportLaunch := func() record.ReportLaunch {
		t.Helper()
		var current record.ReportLaunch
		err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var found bool
			var err error
			current, found, err = record.ReadReportLaunch(ctx, tx, launch.Run, launch.Launch)
			if err == nil && !found {
				return fmt.Errorf("report launch %s/%d is missing", launch.Run, launch.Launch)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	beforeLaunch := reportLaunch()
	if beforeLaunch.Retired || beforeLaunch.BindingID != launch.BindingID {
		t.Fatalf("fallback report launch does not hold its active binding: %+v", beforeLaunch)
	}

	checkRetiredTaskStop(t, h, architect, worker, task, facts, func() {
		assertTaskStopUnchanged(t, "local task", tasks, planTasksOf(t, h, issue))
		assertTaskStopUnchanged(t, "task run log", runs, entryRunsOf(t, h, issue))
		assertTaskStopUnchanged(t, "worker phase custody", workerPhase, phaseRowOf(t, h, issue, claim.RoleImplementer))
		assertTaskStopUnchanged(t, "report launch", beforeLaunch, reportLaunch())
		assertTaskStopUnchanged(t, "Dispatch writes", []string(nil), board.writes)
	})
}

func startFallbackTaskStopRun(t *testing.T, h *harness, worker liveClaim, task string) record.ReportLaunch {
	t.Helper()
	records := record.NewStore()
	started := time.Now().UTC()
	var run record.Run
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, worker.issue, 1, task),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
				Claim: worker.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Implement the change."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(worker.issue, ref.Generation(), ref.Place(), ref.Starts()),
						Task: task, Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleImplementer),
						Type: "implementation", Agent: string(worker.token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
		if err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: worker.issue, Role: claim.RoleImplementer,
			Claim: worker.token, Entry: run.Entry.Entry, StepTask: task, StepPlace: 1})
	}); err != nil {
		t.Fatalf("start the fallback task: %v", err)
	}
	worker.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task,
		Phase: phase.Implementing, Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: task})
	return giveLegacyHandoffLaunch(t, h, worker, run)
}

func TestRetiredTaskStopLeavesNativeAttemptRunning(t *testing.T) {
	t.Parallel()
	rig := newNativeWaitWorker(t)
	h, worker := rig.h.harness, rig.worker
	issue, task := rig.launch.Issue, rig.launch.Task
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, Role: "tester", TeamRun: rig.proof.TeamRun,
		Attempt: rig.launch.Attempt, LaunchReady: true}
	originalLaunch := dispatch.WorkflowLaunch{Number: rig.launch.Launch, Session: worker.session, BindingID: rig.proof.BindingID}
	definition := dispatch.WorkflowTask{ID: task, Role: slot.Role}
	attempt := nativeWaitAttemptOf(rig.launch.Attempt, rig.proof.TeamRun, true, originalLaunch)
	attempt.Definition = definition
	board := &taskStopDispatch{issue: issue, task: task, snapshot: &dispatch.WorkflowSnapshot{
		Issue: issue, Project: testDispatchProject, Open: true, Labeled: true, Status: "in_progress",
		Plan:  &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{definition}},
		Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{attempt},
	}}
	client := dispatch.New("http://dispatch.test", DaemonAPIVersion(), board)
	opts := rig.h.pauseOptions(rig.h.svc)
	facts := &factRecorder{}
	opts.Dispatch = client
	opts.Handlers = []intake.Handler{facts}
	h.serveWith(opts)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)

	custody := func() []store.SavedTaskLaunch {
		t.Helper()
		launches, err := h.store.TaskLaunches(t.Context(), issue, task)
		if err != nil {
			t.Fatal(err)
		}
		return launches
	}
	beforeCustody := custody()
	if len(beforeCustody) != 1 || beforeCustody[0].BindingID != rig.proof.BindingID ||
		beforeCustody[0].Session != worker.session || beforeCustody[0].ProcessGeneration != rig.generation || beforeCustody[0].EndedAt != nil {
		t.Fatalf("native worker does not hold the active launch: %+v", beforeCustody)
	}
	snapshot := func() dispatch.WorkflowSnapshot {
		t.Helper()
		s, err := client.WorkflowSnapshot(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()
	if len(before.Tasks) != 1 || !reflect.DeepEqual(before.Tasks[0], slot) || len(before.Attempts) != 1 ||
		!before.Attempts[0].Current || !reflect.DeepEqual(before.Attempts[0].Launches, []dispatch.WorkflowLaunch{originalLaunch}) {
		t.Fatalf("Dispatch does not show the current attempt and its original launch: %+v", before)
	}

	checkRetiredTaskStop(t, h, architect, worker, task, facts, func() {
		after := snapshot()
		assertTaskStopUnchanged(t, "Dispatch task and release state", before.Tasks, after.Tasks)
		assertTaskStopUnchanged(t, "Dispatch task attempts and report launches", before.Attempts, after.Attempts)
		assertTaskStopUnchanged(t, "local task launch custody", beforeCustody, custody())
		assertTaskStopUnchanged(t, "Dispatch writes", []string(nil), board.writes)
	})
}

func checkRetiredTaskStop(t *testing.T, h *harness, architect, worker liveClaim, task string, facts *factRecorder, checkTask func()) {
	t.Helper()
	grant := architect.grant(t)
	machine := machineOf(t, worker)
	beforeWorker := machine.Claim()
	if beforeWorker.State != supervise.StateWorking || beforeWorker.Session != worker.session {
		t.Fatalf("worker is not running its original turn: %+v", beforeWorker)
	}
	beforeClaim := h.stored(worker.token)
	beforeArchitect := h.stored(architect.token)
	beforeIssue := readIssue(t, h, worker.issue)
	beforeOutbox := outboxRows(t, h, worker.issue)
	header := http.Header{
		"Content-Type":       {"application/json"},
		pluginContractHeader: {strconv.Itoa(entryNumber(retiredStatusRoutesContract))},
	}
	request := func() *httptest.ResponseRecorder {
		return h.requestUnsettled(http.MethodPost, "/legion/v1/tasks/stop",
			map[string]string{"grantId": grant, "issue": worker.issue, "task": task}, header)
	}
	checkState := func() {
		t.Helper()
		checkTask()
		assertTaskStopUnchanged(t, "live worker", beforeWorker, machine.Claim())
		assertTaskStopUnchanged(t, "worker claim", beforeClaim, h.stored(worker.token))
		assertTaskStopUnchanged(t, "architect claim", beforeArchitect, h.stored(architect.token))
		assertTaskStopUnchanged(t, "local issue", beforeIssue, readIssue(t, h, worker.issue))
		assertTaskStopUnchanged(t, "issue outbox", beforeOutbox, outboxRows(t, h, worker.issue))
		assertTaskStopUnchanged(t, "intake facts", []intake.Fact(nil), facts.recorded())
		var spent int
		if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from processed_events
			where source = 'api' and event_id like 'api:tasks/stop:%'`).Scan(&spent); err != nil {
			t.Fatal(err)
		}
		if spent != 0 {
			t.Errorf("task stop committed %d intake events, want 0", spent)
		}
	}
	_ = request()
	checkState()
	response := request()
	checkState()
	message := refused(t, response, http.StatusGone, "ROUTE_REMOVED")
	for _, guidance := range []string{"cancel a task in a task-form plan", "remove it from the next plan version", "at least one authored task", "register the new version with the removed task's ID and the reason as a cancellation", "plan with ordered steps takes no cancellations", "authorized person", "Backlog in Dispatch", "the tasks stay in the plan"} {
		if !strings.Contains(strings.ToLower(message), strings.ToLower(guidance)) {
			t.Errorf("task stop refusal does not say %q: %s", guidance, message)
		}
	}
}

func assertTaskStopUnchanged(t *testing.T, subject string, before, after any) {
	t.Helper()
	if !reflect.DeepEqual(before, after) {
		t.Errorf("task stop changed %s from %+v to %+v", subject, before, after)
	}
}

type taskStopDispatch struct {
	issue, task string
	reportPath  string
	snapshot    *dispatch.WorkflowSnapshot
	writes      []string
}

func (d *taskStopDispatch) RoundTrip(r *http.Request) (*http.Response, error) {
	prefix := "/api/v2/issues/" + d.issue
	response := httptest.NewRecorder()
	response.Header().Set("Content-Type", "application/json")
	var answer any
	switch {
	case r.Method == http.MethodGet && r.URL.Path == prefix+"/workflow":
		if d.snapshot == nil {
			response.WriteHeader(http.StatusNotFound)
			answer = Failure{Code: "NO_ROUTE", Error: "no route for GET " + r.URL.Path}
		} else {
			answer = d.snapshot
		}
	case r.Method == http.MethodPost && r.URL.Path == prefix+"/tasks/"+d.task+"/release/close" && d.snapshot != nil:
		defer r.Body.Close()
		d.writes = append(d.writes, r.Method+" "+r.URL.RequestURI())
		var close dispatch.TaskReleaseClose
		if err := json.NewDecoder(r.Body).Decode(&close); err != nil {
			return nil, err
		}
		slot := &d.snapshot.Tasks[0]
		if close.TeamRun != slot.TeamRun || close.Attempt != slot.Attempt {
			return nil, fmt.Errorf("Dispatch release has custody %+v, want team %s and attempt %s", close, slot.TeamRun, slot.Attempt)
		}
		slot.ClosedAt = new(time.Now().UTC())
		slot.ReleaseID = "99e6cacb-b13a-4f12-acf5-91609ba3ec18"
		slot.LaunchReady = false
		answer = dispatch.TaskRelease{Task: d.task, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt,
			Launches: []dispatch.TaskLaunchEnd{{Attempt: slot.Attempt, Number: 1}}}
	case r.Method == http.MethodDelete && r.URL.Path == d.reportPath && r.URL.Query().Get("cancel") == "true":
		d.writes = append(d.writes, r.Method+" "+r.URL.RequestURI())
		response.WriteHeader(http.StatusNoContent)
		return response.Result(), nil
	default:
		if r.Method != http.MethodGet {
			d.writes = append(d.writes, r.Method+" "+r.URL.RequestURI())
		}
		return nil, fmt.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.RequestURI())
	}
	if err := json.NewEncoder(response).Encode(answer); err != nil {
		return nil, err
	}
	return response.Result(), nil
}
=======
func TestArchitectRouteRemovalKeepsEarlierContractRecords(t *testing.T) {
	t.Parallel()
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten")
	}
	composed := buildRecords(t)
	version := entryNumber(escalationAndStallRoutesRemovedContract)
	at := slices.IndexFunc(composed, func(record contractRecords) bool { return record.Contract == version })
	if at < 1 {
		t.Fatalf("contract %d and its preceding entry are not in the fixture records", version)
	}
	before, after := composed[at-1], composed[at]
	for _, route := range []string{"POST /legion/v1/escalations", "POST /legion/v1/stall/stopped"} {
		matches := func(request requestShape) bool { return request.Route == route }
		if !slices.ContainsFunc(before.Requests, matches) {
			t.Errorf("contract %d lost the historical request for %s", before.Contract, route)
		}
		if slices.ContainsFunc(after.Requests, matches) {
			t.Errorf("contract %d still lists a request for %s", after.Contract, route)
		}
	}
}
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
