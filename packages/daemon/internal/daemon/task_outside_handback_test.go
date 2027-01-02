package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// handbackDispatch is the source issue's Dispatch for one outside task that the team LEGION-209
// holds. It keeps the state a hand back and a close check, and serves each state it holds as the
// source's workflow. Every state a write leaves is also kept as served, as if the source's daemon
// read its workflow at that moment, so a test sees what the source could ever be told.
type handbackDispatch struct {
	t    *testing.T
	take store.SavedTaskTake

	mu sync.Mutex
	// attempt holds the slot, and launch and binding are the one launch Dispatch holds of it; launch
	// 0 is a launch Dispatch never received. session is set once a worker registered.
	attempt, binding, session string
	launch                    uint64
	notStarted                bool
	closedAt                  *time.Time
	release                   string
	given                     bool
	// race, when set, changes the held state as the hand back arrives.
	race func(*handbackDispatch)
	// refusal, when set, answers the hand back with that status and code.
	refusal *dispatch.Error
	// cancelled is a task the source's plan cancelled; the team still holds it.
	cancelled bool

	handbacks, closes, opens, executions []string
	served                               []dispatch.WorkflowSnapshot
}

const handbackRetake = "0d7c2f8e-6b1a-4e3d-9c5f-2a8b7e6d4c31"

func (d *handbackDispatch) snapshot() dispatch.WorkflowSnapshot {
	view := outsideBeforeReservationSnapshot(d.take, true)
	view.Status, view.Labeled = "in_progress", true
	slot, held := &view.Tasks[0], &view.Attempts[0]
	if d.launch > 0 {
		held.Launches = []dispatch.WorkflowLaunch{{Number: d.launch, Session: d.session, Retired: d.given}}
	}
	switch {
	case d.given:
		slot.Attempt, slot.TeamRun, slot.Ready, slot.LaunchReady, slot.ReleaseID = "", "", true, false, d.release
		held.Current = false
	case d.attempt != custodyTestAttempt:
		other := *held
		other.ID, other.Launches = d.attempt, nil
		held.Current = false
		slot.Attempt = d.attempt
		view.Attempts = append(view.Attempts, other)
	}
	if d.closedAt != nil {
		slot.ClosedAt, slot.ReleaseID, slot.LaunchReady = d.closedAt, d.release, false
		held.Current = false
	}
	if d.cancelled {
		slot.Cancelled, slot.Ready, slot.LaunchReady = true, false, false
	}
	return view
}

func (d *handbackDispatch) refuse(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"code":%q,"error":%q}`, code, message)
}

func (d *handbackDispatch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, take := d.t, d.take
	task := "/api/internal/issues/" + take.Issue + "/tasks/" + take.Task
	switch r.Method + " " + r.URL.Path {
	case "GET /api/internal/issues/" + take.Issue + "/workflow":
		view := d.snapshot()
		d.served = append(d.served, view)
		writeOutsideTaskTestJSON(t, w, view)
	case "PUT /api/internal/issues/" + take.Issue + "/runs/" + custodyTestAttempt + "/launches/1/execution":
		var input report.LaunchExecution
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.ScopeEnd == nil {
			t.Errorf("recorded another observation for the stopped launch: %+v, %v", input, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.executions = append(d.executions, input.BindingID)
		if d.launch == 0 || input.BindingID != d.binding || input.TeamRun != take.TeamRun {
			d.refuse(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the launch has another binding")
			return
		}
		d.notStarted = input.ScopeEnd.Kind == report.TaskScopeNotStarted
		writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: input.ScopeEnd})
	case "POST " + task + "/release":
		var input report.TaskReleaseInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.State != report.TaskClosed && input.State != report.TaskOpened {
			t.Errorf("the release %+v closes or opens no task: %v", input, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if input.State == report.TaskOpened {
			d.opens = append(d.opens, input.ReleaseID)
			d.open(w, input)
			return
		}
		d.closes = append(d.closes, input.Attempt)
		if d.cancelled {
			d.refuse(w, http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no task or attempt with that identity")
			return
		}
		if d.given || input.Attempt != d.attempt || input.TeamRun != take.TeamRun {
			d.refuse(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the task's saved authority is no longer current")
			return
		}
		if d.closedAt == nil {
			at := time.Now().UTC()
			d.closedAt, d.release = &at, input.ReleaseID
			d.served = append(d.served, d.snapshot())
		}
		var launches []dispatch.TaskLaunchEnd
		if d.launch > 0 {
			launches = append(launches, dispatch.TaskLaunchEnd{Attempt: d.attempt, Number: int64(d.launch)})
		}
		writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: take.Task, ReleaseID: d.release, ClosedAt: d.closedAt,
			Launches: append([]dispatch.TaskLaunchEnd{}, launches...), ScopeEndCensus: true})
	case "POST " + task + "/hand-back":
		var input report.TaskHandBackInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("decode the hand back: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.handBack(w, input)
	default:
		t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

// open opens the task only where it is closed under that release, as Dispatch does.
func (d *handbackDispatch) open(w http.ResponseWriter, input report.TaskReleaseInput) {
	if d.closedAt == nil || input.ReleaseID != d.release {
		d.refuse(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the task is not closed under that release")
		return
	}
	d.closedAt, d.given = nil, true
	d.served = append(d.served, d.snapshot())
	writeOutsideTaskTestJSON(d.t, w, dispatch.TaskRelease{Task: d.take.Task, ReleaseID: d.release, Launches: []dispatch.TaskLaunchEnd{}})
}

func (d *handbackDispatch) handBack(w http.ResponseWriter, input report.TaskHandBackInput) {
	t, take := d.t, d.take
	d.handbacks = append(d.handbacks, fmt.Sprintf("%s/%d/%s/%s", input.Attempt, input.Launch, input.BindingID, input.ReleaseID))
	if d.refusal != nil {
		d.refuse(w, d.refusal.Status, d.refusal.Code, "the hand back is refused")
		return
	}
	if d.race != nil {
		d.race(d)
	}
	if d.cancelled {
		d.refuse(w, http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no task or attempt with that identity")
		return
	}
	if d.given && d.release == input.ReleaseID {
		writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: take.Task, ReleaseID: d.release, Launches: []dispatch.TaskLaunchEnd{}})
		return
	}
	// Dispatch holds the attempt, and either holds its one launch unregistered with the same binding
	// and a recorded not-started end, or never received it.
	if input.TeamRun != take.TeamRun || d.closedAt != nil || d.given || input.Attempt != d.attempt ||
		d.launch != 0 && (uint64(input.Launch) != d.launch || input.BindingID != d.binding || d.session != "" || !d.notStarted) {
		d.refuse(w, http.StatusConflict, "TASK_HANDBACK_MISMATCH", "the held state differs from the hand back")
		return
	}
	d.given, d.release = true, input.ReleaseID
	d.served = append(d.served, d.snapshot())
	writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: take.Task, ReleaseID: d.release, Launches: []dispatch.TaskLaunchEnd{}})
}

// newHandbackTeam reserves launch 1 of the outside task for the team, and ends it unstarted as the
// team's stop does. It returns the team's local launch.
func newHandbackTeam(t *testing.T) (*store.Store, store.SavedTaskTake, store.SavedTaskLaunch) {
	t.Helper()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	worker, err := claim.NewToken("legion", custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: "legion", Tree: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	reserved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EndUnstartedTaskLaunch(ctx, reserved); err != nil {
		t.Fatal(err)
	}
	stopped, err := st.ReadTaskLaunch(ctx, reserved.TaskLaunch, take.TeamRun)
	if err != nil || stopped.ScopeEnd == nil || stopped.ScopeEnd.Kind != report.TaskScopeNotStarted || stopped.BindingID == "" {
		t.Fatalf("the stopped launch has no binding or no not-started end: %+v, %v", stopped, err)
	}
	return st, take, stopped
}

// toldFromServed reads every source workflow d served, in order, as the source's own daemon reads
// it for the task-finished notice, and returns what that notice told.
func (d *handbackDispatch) toldFromServed(t *testing.T) (*attestRig, []record.NoticeTaskFinished) {
	t.Helper()
	r := newAttestRig(t)
	w := r.runtime(nil)
	d.mu.Lock()
	served := append([]dispatch.WorkflowSnapshot{}, d.served...)
	d.mu.Unlock()
	if len(served) == 0 {
		t.Fatal("Dispatch served no source workflow, so the notice read nothing")
	}
	for i, view := range served {
		// The rig's marks are spelled for its own issue and its plan's generation 1.
		view.Issue, view.Project, view.Revision = r.issue.Key, r.issue.Project, int64(i+1)
		if view.Plan == nil {
			t.Fatal("Dispatch served a source workflow with no plan, so the notice reads nothing")
		}
		plan := *view.Plan
		plan.Generation = 1
		view.Plan = &plan
		r.read(t, w, view)
	}
	return r, r.told(t)
}

func handbackRelease(take store.SavedTaskTake) string {
	return spelledRelease("outside-team-stop", 0, custodyTestIssue, take.Issue, take.Task, take.TeamRun, custodyTestAttempt)
}

// A team stopped before the one launch it reserved for another issue's task started gives that task
// back in one Dispatch write. Dispatch never closes the task, so the source's architect is told
// nothing, and a second pass changes nothing. This holds where Dispatch holds the launch,
// unregistered, and where it never received it and so holds no binding to compare.
func TestAnUnstartedOutsideTaskIsGivenBackWithoutAStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		registered bool
	}{{"Dispatch holds the unregistered launch", true}, {"Dispatch never received the launch", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, take, stopped := newHandbackTeam(t)
			d := &handbackDispatch{t: t, take: take, attempt: custodyTestAttempt}
			if tc.registered {
				d.launch, d.binding = stopped.Launch, stopped.BindingID
			}
			server := httptest.NewServer(d)
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION"}
			release := handbackRelease(take)
			for pass := range 2 {
				if err := work.releaseUnstartedOutsideTasks(t.Context(), client, custodyTestIssue, []store.SavedTaskLaunch{stopped}); err != nil {
					t.Fatalf("pass %d: %v", pass+1, err)
				}
			}
			if _, told := d.toldFromServed(t); len(told) != 0 {
				t.Fatalf("the source's architect was told %+v for a task given back unstarted", told)
			}
			d.mu.Lock()
			handbacks, closes, opens, executions, given := d.handbacks, d.closes, d.opens, d.executions, d.given
			d.mu.Unlock()
			if len(closes) != 0 || len(opens) != 0 {
				t.Fatalf("the hand back split into %d closes and %d opens", len(closes), len(opens))
			}
			want := fmt.Sprintf("%s/%d/%s/%s", custodyTestAttempt, stopped.Launch, stopped.BindingID, release)
			if len(handbacks) != 1 || handbacks[0] != want || !given {
				t.Fatalf("hand backs %v, given %t, want one hand back %s", handbacks, given, want)
			}
			if wantExecutions := map[bool]int{true: 1, false: 0}[tc.registered]; len(executions) != wantExecutions {
				t.Fatalf("recorded %d not-started ends in Dispatch, want %d", len(executions), wantExecutions)
			}
		})
	}
}

// A Dispatch that does not serve the hand back leaves the task as it is. The team sends the same act
// until Dispatch serves it, and never closes the task in its place: that close is a stop, and the
// source's architect would be told of work that never began.
func TestAHandBackStaysOwedUntilDispatchServesIt(t *testing.T) {
	t.Parallel()
	st, take, stopped := newHandbackTeam(t)
	d := &handbackDispatch{t: t, take: take, attempt: custodyTestAttempt, launch: stopped.Launch, binding: stopped.BindingID,
		refusal: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}}
	server := httptest.NewServer(d)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION"}
	giveBack := func() error {
		return work.releaseUnstartedOutsideTasks(t.Context(), client, custodyTestIssue, []store.SavedTaskLaunch{stopped})
	}
	for range 2 {
		if err := giveBack(); !dispatch.NoRoute(err) {
			t.Fatalf("the hand back at a Dispatch without the act = %v, want its NO_ROUTE, so the team sends it again", err)
		}
	}
	d.mu.Lock()
	given, closes, opens := d.given, len(d.closes), len(d.opens)
	d.refusal = nil
	d.mu.Unlock()
	if given || closes != 0 || opens != 0 {
		t.Fatalf("a Dispatch without the act holds the task given back = %t after %d closes and %d opens, want it as it was", given, closes, opens)
	}
	for range 2 {
		if err := giveBack(); err != nil {
			t.Fatalf("the hand back once Dispatch serves it: %v", err)
		}
	}
	d.mu.Lock()
	given, closes, opens = d.given, len(d.closes), len(d.opens)
	handbacks := slices.Clone(d.handbacks)
	d.mu.Unlock()
	if !given || closes != 0 || opens != 0 || len(handbacks) != 3 || len(slices.Compact(handbacks)) != 1 {
		t.Fatalf("hand backs %v, given %t, %d closes, %d opens; want the same act three times, taken by the third, and nothing else", handbacks, given, closes, opens)
	}
	if _, told := d.toldFromServed(t); len(told) != 0 {
		t.Fatalf("the source's architect was told %+v for a task given back unstarted", told)
	}
}

// Dispatch refuses the hand back of a task that the team does not hold. There is nothing of the
// team's to close then, and nothing to tell.
func TestTheHandBackOfATaskThatTheTeamDoesNotHoldClosesNothing(t *testing.T) {
	t.Parallel()
	st, take, stopped := newHandbackTeam(t)
	d := &handbackDispatch{t: t, take: take, attempt: custodyTestAttempt, launch: stopped.Launch, binding: stopped.BindingID,
		refusal: &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}}
	server := httptest.NewServer(d)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION"}
	if err := work.releaseUnstartedOutsideTasks(t.Context(), client, custodyTestIssue, []store.SavedTaskLaunch{stopped}); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	handbacks, closes, opens := len(d.handbacks), len(d.closes), len(d.opens)
	d.mu.Unlock()
	if handbacks != 1 || closes != 0 || opens != 0 {
		t.Fatalf("%d hand backs, %d closes and %d opens, want one refused hand back and nothing more", handbacks, closes, opens)
	}
	if _, told := d.toldFromServed(t); len(told) != 0 {
		t.Fatalf("the source's architect was told %+v for a task that the team does not hold", told)
	}
}

// Where the source's plan cancels the task as the hand back arrives, the plan no longer names the
// task, and Dispatch answers RUN_REPORT_NOT_FOUND and writes nothing. The cancellation is the task's
// end, which the source's notice tells. So the team neither closes the task, which would tell a
// stop, nor sends the act again on the next pass, and it logs nothing.
func TestATaskItsPlanCancelsAsTheHandBackArrivesIsNeitherClosedNorAskedAgain(t *testing.T) {
	t.Parallel()
	st, take, stopped := newHandbackTeam(t)
	d := &handbackDispatch{t: t, take: take, attempt: custodyTestAttempt, launch: stopped.Launch, binding: stopped.BindingID,
		race: func(d *handbackDispatch) { d.cancelled, d.race = true, nil }}
	server := httptest.NewServer(d)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	var logged bytes.Buffer
	work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(&logged, nil))}
	for pass := range 2 {
		if err := work.releaseUnstartedOutsideTasks(t.Context(), client, custodyTestIssue, []store.SavedTaskLaunch{stopped}); err != nil {
			t.Fatalf("pass %d: %v", pass+1, err)
		}
	}
	d.mu.Lock()
	handbacks, closes, opens, given := d.handbacks, d.closes, d.opens, d.given
	d.mu.Unlock()
	if len(handbacks) != 1 || len(closes) != 0 || len(opens) != 0 || given {
		t.Fatalf("hand backs %v, closes %v, opens %v, given %t; want one refused hand back and nothing more", handbacks, closes, opens, given)
	}
	if logged.Len() != 0 {
		t.Fatalf("the daemon logged %q for a task its plan cancelled", logged.String())
	}
	if _, told := d.toldFromServed(t); slices.ContainsFunc(told, func(end record.NoticeTaskFinished) bool { return end.Ended == "stopped" }) {
		t.Fatalf("the source's architect was told %+v, with a stop, for a task its plan cancelled", told)
	}
}

// Where Dispatch refuses the hand back because the state it holds differs, the team closes the task
// instead. That close is a real stop: the source's architect is told stopped once, under the release,
// and a second pass tells nothing more. Where the attempt the team names no longer holds the task,
// Dispatch refuses the close too, and nothing is told: the team no longer holds that task to stop.
func TestARefusedHandbackClosesTheTaskAsOneStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(d *handbackDispatch)
		stops bool
	}{
		{name: "another binding", stops: true, setup: func(d *handbackDispatch) { d.binding = "2f0a9c4e-8d1b-4b7a-a6e3-5c9d0e1f2a3b" }},
		{name: "another launch", stops: true, setup: func(d *handbackDispatch) {
			d.race = func(d *handbackDispatch) { d.launch, d.race = 2, nil }
		}},
		{name: "another attempt", setup: func(d *handbackDispatch) {
			d.race = func(d *handbackDispatch) { d.attempt, d.launch, d.race = handbackRetake, 0, nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, take, stopped := newHandbackTeam(t)
			d := &handbackDispatch{t: t, take: take, attempt: custodyTestAttempt, launch: stopped.Launch, binding: stopped.BindingID}
			tc.setup(d)
			server := httptest.NewServer(d)
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION"}
			release := handbackRelease(take)
			for pass := range 2 {
				if err := work.releaseUnstartedOutsideTasks(t.Context(), client, custodyTestIssue, []store.SavedTaskLaunch{stopped}); err != nil {
					t.Fatalf("pass %d: %v", pass+1, err)
				}
			}
			d.mu.Lock()
			handbacks, closes, opens, given, closedAt, held := d.handbacks, d.closes, d.opens, d.given, d.closedAt, d.release
			d.mu.Unlock()
			if len(handbacks) != 1 || given || len(opens) != 0 {
				t.Fatalf("hand backs %v, given %t, opens %d, want one refused hand back and no open", handbacks, given, len(opens))
			}
			if len(closes) != 1 || closes[0] != custodyTestAttempt {
				t.Fatalf("closes %v, want one close of %s", closes, custodyTestAttempt)
			}
			if tc.stops != (closedAt != nil) || tc.stops && held != release {
				t.Fatalf("closed at %v under %q, want closed %t under %s", closedAt, held, tc.stops, release)
			}
			r, told := d.toldFromServed(t)
			var want []record.NoticeTaskFinished
			if tc.stops {
				want = append(want, r.stopped("build", take.Task, release))
			}
			if !slices.Equal(told, want) {
				t.Fatalf("the source's architect was told %+v, want %+v", told, want)
			}
		})
	}
}
