package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTheIdleRigsDispatchFakeHoldsDispatchsTaskLaunchRules(t *testing.T) {
	t.Parallel()
	launch := func(number uint64, retired bool, binding string) dispatch.WorkflowLaunch {
		return dispatch.WorkflowLaunch{Number: number, Retired: retired, BindingID: binding}
	}
	t.Run("a bind", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			rows    []dispatch.WorkflowLaunch
			number  uint64
			refused string
		}{
			{name: "the first launch of an attempt stands", number: 1},
			{name: "a first launch numbered past one is refused", number: 2, refused: "not the attempt's first launch"},
			{name: "the same launch again stands", rows: []dispatch.WorkflowLaunch{launch(1, false, "b1")}, number: 1},
			{name: "the next launch while the one before it is unretired is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, false, "b1")}, number: 2, refused: "while launch 1 is not retired"},
			{name: "the next launch after a retired one stands",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 2},
			{name: "a launch that skips a number is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 3, refused: "not the number after the attempt's launch 1"},
			{name: "a launch older than the attempt's latest is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1"), launch(2, false, "b2")}, number: 1, refused: "older than the attempt's launch 2"},
			{name: "a retired launch bound again is refused",
				rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 1, refused: "launch 1 is retired"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refused := taskFakeBindRefusal(tc.rows, tc.number)
				if tc.refused == "" && refused != "" || tc.refused != "" && !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake refused the bind of launch %d with %q, want %q", tc.number, refused, tc.refused)
				}
			})
		}
	})

	t.Run("the launches a close names to end", func(t *testing.T) {
		t.Parallel()
		rows := []dispatch.WorkflowLaunch{launch(1, true, "b1"), launch(2, false, "b2")}
		census := taskFakeUnretired("a-1", rows, false)
		if len(census) != 1 || census[0] != (dispatch.TaskLaunchEnd{Attempt: "a-1", Number: 2}) {
			t.Errorf("the close named %+v, want the one unretired launch 2 of a-1 and no binding", census)
		}
		owed := taskFakeUnretired("a-1", rows, true)
		if len(owed) != 1 || owed[0] != (dispatch.TaskLaunchEnd{Attempt: "a-1", Number: 2, BindingID: "b2"}) {
			t.Errorf("the open owes the ends %+v, want launch 2 of a-1 under its binding b2", owed)
		}
	})

	t.Run("an open", func(t *testing.T) {
		t.Parallel()
		closed := idleRigTaskSlot{closed: true, releaseID: "r-1"}
		owed := []dispatch.TaskLaunchEnd{{Attempt: "a-1", Number: 2, BindingID: "b2"}}
		for _, tc := range []struct {
			name    string
			slot    idleRigTaskSlot
			asked   string
			ended   []dispatch.TaskLaunchEnd
			owed    []dispatch.TaskLaunchEnd
			refused string
		}{
			{name: "an open that proves each end stands", slot: closed, asked: "r-1", ended: owed, owed: owed},
			{name: "an open with no end proof is refused", slot: closed, asked: "r-1",
				ended: []dispatch.TaskLaunchEnd{}, owed: owed, refused: "the close named the launches"},
			{name: "an open that names another release is refused", slot: closed, asked: "r-2", ended: owed, owed: owed,
				refused: `the open names the release "r-2"`},
			{name: "an open whose proof names another binding is refused", slot: closed, asked: "r-1",
				ended: []dispatch.TaskLaunchEnd{{Attempt: "a-1", Number: 2, BindingID: "b9"}}, owed: owed,
				refused: "proves no end of launch 2"},
			{name: "an open whose proof names another launch is refused", slot: closed, asked: "r-1",
				ended: []dispatch.TaskLaunchEnd{{Attempt: "a-1", Number: 3, BindingID: "b2"}}, owed: owed,
				refused: "proves no end of launch 2"},
			{name: "an open of a task that stands open proves nothing", slot: idleRigTaskSlot{}, owed: owed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refused := taskFakeOpenRefusal(tc.slot, tc.asked, tc.ended, tc.owed)
				if tc.refused == "" && refused != "" || tc.refused != "" && !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake refused the open with %q, want %q", refused, tc.refused)
				}
			})
		}
	})

	t.Run("a take", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			slot    idleRigTaskSlot
			held    string
			asked   int64
			refused string
		}{
			{name: "a take of a task with no attempt at its readiness revision stands", asked: 4},
			{name: "a take while the task's release is closed is refused", slot: idleRigTaskSlot{closed: true, releaseID: "r-1"}, asked: 4,
				refused: "release is closed"},
			{name: "a take of a task that holds an attempt is refused", held: "a-1", asked: 4, refused: "holds the attempt a-1"},
			{name: "a take at an older readiness revision is refused", asked: 3, refused: "the task's is 4"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refused := taskFakeTakeRefusal(tc.slot, tc.held, 4, tc.asked)
				if tc.refused == "" && refused != "" || tc.refused != "" && !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake refused the take with %q, want %q", refused, tc.refused)
				}
			})
		}
	})
}

func TestTheIdleRigsDispatchFakeRefusesWhatDispatchRefuses(t *testing.T) {
	t.Parallel()
	const issue, task, attempt = "T-9", "implementer", "a-1"
	w := &idleRigTaskWork{rig: &idleWakeRig{t: t}, t: t, fail: t.Errorf, held: map[string][]idleRigTaskGiven{issue: {{key: task, attempt: attempt, team: "team-1", revision: 4}}},
		runs: map[string]string{"/api/v2/issues/" + issue + "/runs/" + attempt + "/launches/": issue}, folds: map[string]int{},
		launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{issue + "/" + attempt: task},
		slots: map[string]idleRigTaskSlot{}, takes: map[string]idleRigTaskTake{}}
	call := func(method, path string, body any, binding ...string) *httptest.ResponseRecorder {
		t.Helper()
		var sent bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&sent).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		asked := httptest.NewRequest(method, path, &sent)
		for _, id := range binding {
			asked.Header.Set("X-Dispatch-Task-Binding", id)
		}
		answered := httptest.NewRecorder()
		w.serve(answered, asked)
		return answered
	}
	launchPath := func(number string) string {
		return "/api/v2/issues/" + issue + "/runs/" + attempt + "/launches/" + number
	}
	releasePath := func(operation string) string {
		return "/api/v2/issues/" + issue + "/tasks/" + task + "/release/" + operation
	}

	if got := call(http.MethodPut, launchPath("1"), report.Binding{BindingID: "b1", TeamRun: "team-1", ReadinessRevision: 4}); got.Code != http.StatusOK {
		t.Fatalf("the bind of the first launch answered %d %s, want 200", got.Code, got.Body)
	}
	if got := call(http.MethodPut, launchPath("2"), report.Binding{BindingID: "b2", TeamRun: "team-1", ReadinessRevision: 4}); got.Code != http.StatusConflict {
		t.Fatalf("the bind of launch 2 while launch 1 is unretired answered %d %s, want 409", got.Code, got.Body)
	}

	closing := call(http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{ReleaseID: "r-1"})
	var closed dispatch.TaskRelease
	if err := json.Unmarshal(closing.Body.Bytes(), &closed); err != nil || closing.Code != http.StatusOK {
		t.Fatalf("the close answered %d %s (%v), want 200", closing.Code, closing.Body, err)
	}
	census := []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1}}
	if closed.ReleaseID != "r-1" || closed.ClosedAt == nil || !closed.ScopeEndCensus || len(closed.Launches) != 1 || closed.Launches[0] != census[0] {
		t.Fatalf("the close answered %+v, want release r-1 closed with the census %+v of the unretired launch", closed, census)
	}

	for _, refused := range []struct {
		name string
		open dispatch.TaskReleaseOpen
	}{
		{"no end proof", dispatch.TaskReleaseOpen{ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}}},
		{"another release", dispatch.TaskReleaseOpen{ReleaseID: "r-2", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}}},
		{"another binding", dispatch.TaskReleaseOpen{ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b9"}}}},
	} {
		if got := call(http.MethodPost, releasePath("open"), refused.open); got.Code != http.StatusConflict {
			t.Errorf("the open with %s answered %d %s, want 409", refused.name, got.Code, got.Body)
		}
	}
	opening := call(http.MethodPost, releasePath("open"), dispatch.TaskReleaseOpen{ReleaseID: "r-1",
		Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}})
	var opened dispatch.TaskRelease
	if err := json.Unmarshal(opening.Body.Bytes(), &opened); err != nil || opening.Code != http.StatusOK || opened.ClosedAt != nil || opened.ReleaseID != "r-1" {
		t.Fatalf("the open with the exact end proof answered %d %s (%v), want release r-1 open", opening.Code, opening.Body, err)
	}
	if rows := w.launchesOf(issue, attempt); len(rows) != 1 || !rows[0].Retired {
		t.Fatalf("the open left the launches %+v, want launch 1 retired", rows)
	}
	if given := w.givenTo(issue); len(given) != 1 || given[0].attempt != "" || given[0].revision != 6 || !slices.Equal(given[0].earlier, []string{attempt}) {
		t.Fatalf("the open left the task %+v, want no attempt, the readiness revision 6 after the close's and the open's, and %s an earlier attempt", given, attempt)
	}

	if got := call(http.MethodDelete, launchPath("7"), nil); got.Code != http.StatusNotFound {
		t.Errorf("the retirement of a launch the attempt never had answered %d %s, want 404", got.Code, got.Body)
	}
	if got := call(http.MethodDelete, launchPath("1"), nil); got.Code != http.StatusOK {
		t.Fatalf("the retirement of launch 1 answered %d %s, want 200", got.Code, got.Body)
	}
	if got := call(http.MethodDelete, launchPath("1")+"?result=checkout_mismatch", nil, "b1"); got.Code != http.StatusConflict {
		t.Errorf("a checkout mismatch of launch 1, retired with no result, answered %d %s, want 409", got.Code, got.Body)
	}
	if got := call(http.MethodPut, launchPath("2"), report.Binding{BindingID: "b2", Session: "ses_2", TeamRun: "team-1", ReadinessRevision: 6}); got.Code != http.StatusConflict {
		t.Fatalf("the bind of launch 2 of %s, which the open cleared, answered %d %s, want 409", attempt, got.Code, got.Body)
	}

	takePath := "/api/v2/issues/" + issue + "/tasks/" + task + "/take"
	if got := call(http.MethodPost, takePath, dispatch.TaskTake{TeamRun: "team-1", RequestID: "q-1", ReadinessRevision: 5}); got.Code != http.StatusConflict {
		t.Errorf("a take at the readiness revision before the open answered %d %s, want 409", got.Code, got.Body)
	}
	var grant dispatch.TaskGrant
	taking := call(http.MethodPost, takePath, dispatch.TaskTake{TeamRun: "team-1", RequestID: "q-2", ReadinessRevision: 6})
	if err := json.Unmarshal(taking.Body.Bytes(), &grant); err != nil || taking.Code != http.StatusOK || grant.Task != task ||
		grant.TeamRun != "team-1" || grant.Attempt == "" || grant.Attempt == attempt {
		t.Fatalf("the take after the open answered %d %s (%v), want a new attempt of %s for team-1", taking.Code, taking.Body, err, task)
	}
	var again dispatch.TaskGrant
	if retaking := call(http.MethodPost, takePath, dispatch.TaskTake{TeamRun: "team-1", RequestID: "q-2", ReadinessRevision: 6}); json.Unmarshal(retaking.Body.Bytes(), &again) != nil ||
		retaking.Code != http.StatusOK || again != grant {
		t.Errorf("the same take again answered %d %s, want the grant %+v", retaking.Code, retaking.Body, grant)
	}
	if got := call(http.MethodPost, takePath, dispatch.TaskTake{TeamRun: "team-1", RequestID: "q-3", ReadinessRevision: 6}); got.Code != http.StatusConflict {
		t.Errorf("another take while the task holds %s answered %d %s, want 409", grant.Attempt, got.Code, got.Body)
	}
	taken := func(number string) string {
		return "/api/v2/issues/" + issue + "/runs/" + grant.Attempt + "/launches/" + number
	}
	if got := call(http.MethodPut, taken("2"), report.Binding{BindingID: "c2", TeamRun: "team-1", ReadinessRevision: 7}); got.Code != http.StatusConflict {
		t.Errorf("a first launch of the new attempt numbered 2 answered %d %s, want 409", got.Code, got.Body)
	}
	if got := call(http.MethodPut, taken("1"), report.Binding{BindingID: "c1", Session: "ses_1", TeamRun: "team-1", ReadinessRevision: 7}); got.Code != http.StatusOK {
		t.Fatalf("the bind of launch 1 of the new attempt answered %d %s, want 200", got.Code, got.Body)
	}
	if got := call(http.MethodDelete, taken("1")+"?result=checkout_mismatch", nil, "c1"); got.Code != http.StatusConflict {
		t.Errorf("a checkout mismatch of launch 1 of the new attempt, which has a session, answered %d %s, want 409", got.Code, got.Body)
	}
	if got := call(http.MethodDelete, taken("1"), nil); got.Code != http.StatusOK {
		t.Fatalf("the retirement of launch 1 of the new attempt answered %d %s, want 200", got.Code, got.Body)
	}
	if rows := w.launchesOf(issue, grant.Attempt); len(rows) != 1 || !rows[0].Retired || rows[0].EndedAt != nil {
		t.Errorf("the retirement left the launches %+v, want launch 1 retired with no end time: Dispatch's retirement records none", rows)
	}
}

func callTaskFake(t *testing.T, w *idleRigTaskWork, method, path string, body any, binding ...string) *httptest.ResponseRecorder {
	t.Helper()
	var sent bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&sent).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	asked := httptest.NewRequest(method, path, &sent)
	for _, id := range binding {
		asked.Header.Set("X-Dispatch-Task-Binding", id)
	}
	answered := httptest.NewRecorder()
	w.serve(answered, asked)
	return answered
}

func TestTheIdleRigsDispatchFakeShowsAReadAnOpenWhole(t *testing.T) {
	t.Parallel()
	const issue, task = "T-9", "implementer"
	open := "/api/v2/issues/" + issue + "/tasks/" + task + "/release/open"
	for round := range 300 {
		attempt := fmt.Sprintf("a-%d", round)
		w := &idleRigTaskWork{rig: &idleWakeRig{t: t}, t: t, fail: t.Errorf, held: map[string][]idleRigTaskGiven{issue: {{key: task, attempt: attempt, team: "team-1", revision: 4}}},
			runs: map[string]string{"/api/v2/issues/" + issue + "/runs/" + attempt + "/launches/": issue}, folds: map[string]int{},
			launches: map[string][]dispatch.WorkflowLaunch{issue + "/" + attempt: {{Number: 1, BindingID: "b1", Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}}},
			attempts: map[string]string{issue + "/" + attempt: task}, slots: map[string]idleRigTaskSlot{issue + "/" + task: {closed: true, releaseID: "r-1"}},
			takes: map[string]idleRigTaskTake{}}
		body, err := json.Marshal(dispatch.TaskReleaseOpen{ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}})
		if err != nil {
			t.Fatal(err)
		}
		opened, code := make(chan struct{}), 0
		go func() {
			defer close(opened)
			answered := httptest.NewRecorder()
			w.serve(answered, httptest.NewRequest(http.MethodPost, open, bytes.NewReader(body)))
			code = answered.Code
		}()
		var torn []string
		for reading := true; reading; {
			select {
			case <-opened:
				reading = false
			default:
			}
			snapshot := dispatch.WorkflowSnapshot{Open: true, Status: liveInFlight[0]}
			w.foldTasks(issue, &snapshot)
			if len(snapshot.Tasks) != 1 || len(snapshot.Attempts) != 1 {
				torn = append(torn, fmt.Sprintf("the read showed the tasks %+v and the attempts %+v, want the one task and its one attempt", snapshot.Tasks, snapshot.Attempts))
				continue
			}
			held, read := snapshot.Tasks[0], snapshot.Attempts[0]
			if read.Current != (held.Attempt == read.ID) {
				torn = append(torn, fmt.Sprintf("the attempt %s reads as current %t while the task holds %q", read.ID, read.Current, held.Attempt))
			}
			for _, launch := range read.Launches {
				if launch.Retired == read.Current {
					torn = append(torn, fmt.Sprintf("launch %d of the attempt %s reads as retired %t while the attempt reads as current %t", launch.Number, read.ID, launch.Retired, read.Current))
				}
			}
		}
		if code != http.StatusOK || len(torn) != 0 {
			t.Fatalf("round %d: the open answered %d, want 200, and %d reads were torn, want none; the first: %v", round, code, len(torn), torn[:min(1, len(torn))])
		}
	}
}

func TestTheIdleRigsDispatchFakeRefusesABindOrMismatchDispatchCallsStale(t *testing.T) {
	t.Parallel()
	const issue, task, attempt, team = "T-9", "implementer", "a-1", "team-1"
	fake := func(t *testing.T, given idleRigTaskGiven, slot idleRigTaskSlot) *idleRigTaskWork {
		w := &idleRigTaskWork{rig: &idleWakeRig{t: t}, t: t, fail: t.Errorf, held: map[string][]idleRigTaskGiven{issue: {given}},
			runs: map[string]string{}, folds: map[string]int{}, launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{},
			slots: map[string]idleRigTaskSlot{issue + "/" + task: slot}, takes: map[string]idleRigTaskTake{}}
		if given.attempt != "" {
			w.runs["/api/v2/issues/"+issue+"/runs/"+given.attempt+"/launches/"] = issue
			w.attempts[issue+"/"+given.attempt] = task
		}
		return w
	}
	held := idleRigTaskGiven{key: task, attempt: attempt, team: team, revision: 4}
	launchPath := func(run, number string) string {
		return "/api/v2/issues/" + issue + "/runs/" + run + "/launches/" + number
	}
	releasePath := func(operation string) string {
		return "/api/v2/issues/" + issue + "/tasks/" + task + "/release/" + operation
	}
	revision := func(t *testing.T, w *idleRigTaskWork) int64 {
		t.Helper()
		given := w.givenTo(issue)
		if len(given) != 1 {
			t.Fatalf("the fake holds the tasks %+v, want one", given)
		}
		return given[0].revision
	}
	want := func(t *testing.T, got *httptest.ResponseRecorder, code int, what string) {
		t.Helper()
		if got.Code != code {
			t.Errorf("%s answered %d %s, want %d", what, got.Code, got.Body, code)
		}
	}

	t.Run("a close moves the task's readiness revision once", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{ReleaseID: "r-1"}), http.StatusOK, "the close")
		if got := revision(t, w); got != 5 {
			t.Errorf("the close left the readiness revision %d, want 5", got)
		}
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{ReleaseID: "r-1"}), http.StatusOK, "the same close again")
		if got := revision(t, w); got != 5 {
			t.Errorf("the same close again left the readiness revision %d, want 5", got)
		}
	})
	t.Run("an open of a closed task that holds no attempt moves its readiness revision", func(t *testing.T) {
		t.Parallel()
		w := fake(t, idleRigTaskGiven{key: task, team: team, revision: 4}, idleRigTaskSlot{closed: true, releaseID: "r-1"})
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("open"), dispatch.TaskReleaseOpen{ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}}), http.StatusOK, "the open")
		if got := revision(t, w); got != 5 {
			t.Errorf("the open left the readiness revision %d, want 5", got)
		}
	})
	t.Run("a take moves the task's readiness revision, and a bind wants the revision after it", func(t *testing.T) {
		t.Parallel()
		w := fake(t, idleRigTaskGiven{key: task, revision: 5}, idleRigTaskSlot{})
		taking := callTaskFake(t, w, http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+task+"/take", dispatch.TaskTake{TeamRun: team, RequestID: "q-1", ReadinessRevision: 5})
		var grant dispatch.TaskGrant
		if err := json.Unmarshal(taking.Body.Bytes(), &grant); err != nil || taking.Code != http.StatusOK || grant.Attempt == "" {
			t.Fatalf("the take answered %d %s (%v), want a grant", taking.Code, taking.Body, err)
		}
		if got := revision(t, w); got != 6 {
			t.Errorf("the take left the readiness revision %d, want 6", got)
		}
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(grant.Attempt, "1"), report.Binding{BindingID: "c1", TeamRun: team, ReadinessRevision: 5}), http.StatusConflict,
			"the bind of launch 1 at the readiness revision the take named")
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(grant.Attempt, "1"), report.Binding{BindingID: "c1", TeamRun: team, ReadinessRevision: 6}), http.StatusOK,
			"the bind of launch 1 at the readiness revision after the take")
	})
	t.Run("a bind at a readiness revision other than the task's is refused", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 3}), http.StatusConflict,
			"the bind at the readiness revision 3")
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4}), http.StatusOK,
			"the bind at the task's readiness revision 4")
	})
	t.Run("a bind from another team run is refused", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), report.Binding{BindingID: "b1", TeamRun: "team-2", ReadinessRevision: 4}), http.StatusConflict,
			"the bind from team-2")
	})
	t.Run("a bind read before a close and sent after it is refused", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		bound := report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4}
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), bound), http.StatusOK, "the bind before the close")
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{ReleaseID: "r-1"}), http.StatusOK, "the close")
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), bound), http.StatusConflict, "the same bind after the close")
	})
	t.Run("a checkout mismatch of a launch placed at no revision is refused", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4}), http.StatusOK, "the bind")
		want(t, callTaskFake(t, w, http.MethodDelete, launchPath(attempt, "1")+"?result=checkout_mismatch", nil, "b1"), http.StatusConflict,
			"the checkout mismatch of a launch placed at no revision")
		if rows := w.launchesOf(issue, attempt); len(rows) != 1 || rows[0].Retired {
			t.Errorf("the refused checkout mismatch left the launches %+v, want launch 1 unretired", rows)
		}
	})
	t.Run("a checkout mismatch of a launch placed at the revision its bind named stands", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		binding := callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4, Revision: repositoriesGitHubHead})
		var confirmed report.Confirmation
		if err := json.Unmarshal(binding.Body.Bytes(), &confirmed); err != nil || binding.Code != http.StatusOK || confirmed.Placement == nil ||
			confirmed.Placement.Revision != repositoriesGitHubHead {
			t.Fatalf("the bind at the revision %s answered %d %s (%v), want a placement at that revision", repositoriesGitHubHead, binding.Code, binding.Body, err)
		}
		want(t, callTaskFake(t, w, http.MethodDelete, launchPath(attempt, "1")+"?result=checkout_mismatch", nil, "b1"), http.StatusOK,
			"the checkout mismatch of a launch placed at a revision, with no session")
		if rows := w.launchesOf(issue, attempt); len(rows) != 1 || !rows[0].Retired || rows[0].EndResult != "checkout_mismatch" {
			t.Errorf("the checkout mismatch left the launches %+v, want launch 1 retired with the result checkout_mismatch", rows)
		}
	})
	t.Run("a checkout mismatch of a launch placed at a revision that has a session is refused", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), report.Binding{BindingID: "b1", Session: "ses_1", TeamRun: team, ReadinessRevision: 4, Revision: repositoriesGitHubHead}), http.StatusOK,
			"the bind of a session at a revision")
		want(t, callTaskFake(t, w, http.MethodDelete, launchPath(attempt, "1")+"?result=checkout_mismatch", nil, "b1"), http.StatusConflict,
			"the checkout mismatch of a launch placed at a revision that has a session")
		if rows := w.launchesOf(issue, attempt); len(rows) != 1 || rows[0].Retired || rows[0].Session != "ses_1" || rows[0].Placement == nil ||
			rows[0].Placement.Revision != repositoriesGitHubHead {
			t.Errorf("the refused checkout mismatch left the launches %+v, want launch 1 unretired, with the session ses_1, at the revision %s", rows, repositoriesGitHubHead)
		}
	})
	t.Run("a second bind of a launch that names another revision is refused", func(t *testing.T) {
		t.Parallel()
		w := fake(t, held, idleRigTaskSlot{})
		first := report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4, Revision: repositoriesGitHubHead}
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), first), http.StatusOK, "the first bind at a revision")
		moved := first
		moved.Session, moved.Revision = "ses_1", strings.Repeat("b", 40)
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), moved), http.StatusConflict,
			"the second bind of launch 1 with a session at another revision")
		if rows := w.launchesOf(issue, attempt); len(rows) != 1 || rows[0].Session != "" || rows[0].Placement == nil ||
			rows[0].Placement.Revision != repositoriesGitHubHead {
			t.Errorf("the refused second bind left the launches %+v, want launch 1 with no session at the revision %s", rows, repositoriesGitHubHead)
		}
		same := first
		same.Session = "ses_1"
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), same), http.StatusOK,
			"the second bind of launch 1 with a session at its own revision")
		unnamed := same
		unnamed.Revision = ""
		want(t, callTaskFake(t, w, http.MethodPut, launchPath(attempt, "1"), unnamed), http.StatusOK,
			"a bind of launch 1 again that names no revision")
	})
}

func TestTheIdleRigsDispatchFakeCountsAWorkflowReadOnlyOnceItsAnswerIsWritten(t *testing.T) {
	t.Parallel()
	const issue, task, attempt = "T-9", "implementer", "a-1"
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	fault := errors.New("the disk under the answer failed")
	for _, tc := range []struct {
		name  string
		write error
		ended bool
		folds int
	}{
		{name: "a read whose answer was written whole counts", folds: 1},
		{name: "a read whose answer failed while the request was live does not count", write: fault},
		{name: "a read the daemon hung up on does not count", write: fmt.Errorf("write tcp: %w", syscall.EPIPE)},
		{name: "a read the daemon reset does not count", write: fmt.Errorf("write tcp: %w", syscall.ECONNRESET)},
		{name: "a read whose request ended before its answer does not count", write: fault, ended: true},
		{name: "a read whose request ended before its answer was written whole does not count", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := newLiveDispatch(t, "LEGION")
			board.showWorkflow(issue, dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Status: liveInFlight[0]})
			w := &idleRigTaskWork{rig: &idleWakeRig{t: t, board: board}, t: t, fail: func(string, ...any) {},
				held: map[string][]idleRigTaskGiven{issue: {{key: task, attempt: attempt, team: "team-1", revision: 4}}},
				runs: map[string]string{}, folds: map[string]int{}, launches: map[string][]dispatch.WorkflowLaunch{},
				attempts: map[string]string{issue + "/" + attempt: task}, slots: map[string]idleRigTaskSlot{}, takes: map[string]idleRigTaskTake{}}
			asked := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil)
			if tc.ended {
				asked = asked.WithContext(ended)
			}
			var rw http.ResponseWriter = httptest.NewRecorder()
			if tc.write != nil {
				rw = failingAnswerWriter{ResponseRecorder: httptest.NewRecorder(), err: tc.write}
			}
			w.serve(rw, asked)
			if got := w.foldsOf(issue, attempt); got != tc.folds {
				t.Errorf("the read left %d counted reads of the attempt %s, want %d", got, attempt, tc.folds)
			}
		})
	}
}

type failingAnswerWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (f failingAnswerWriter) Write([]byte) (int, error) { return 0, f.err }

func TestTheIdleRigsDispatchFakeReportsAnAnswerItCouldNotGiveALiveRequest(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	fault := errors.New("the disk under the answer failed")
	for _, tc := range []struct {
		name     string
		body     any
		write    error
		ended    bool
		reported string
	}{
		{name: "an answer it cannot encode is reported", body: make(chan int), reported: "encode the Dispatch answer"},
		{name: "a write that fails while the request is live is reported", body: "ok", write: fault, reported: "write the Dispatch answer"},
		{name: "a write the daemon hung up on is not reported", body: "ok", write: fmt.Errorf("write tcp: %w", syscall.EPIPE)},
		{name: "a write the daemon reset is not reported", body: "ok", write: fmt.Errorf("write tcp: %w", syscall.ECONNRESET)},
		{name: "a write after the request ended is not reported", body: "ok", write: fault, ended: true},
		{name: "an answer written whole is not reported", body: "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reported []string
			w := &idleRigTaskWork{t: t, fail: func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }}
			asked := httptest.NewRequest(http.MethodGet, "/api/v2/issues/T-9/workflow", nil)
			if tc.ended {
				asked = asked.WithContext(ended)
			}
			var rw http.ResponseWriter = httptest.NewRecorder()
			if tc.write != nil {
				rw = failingAnswerWriter{ResponseRecorder: httptest.NewRecorder(), err: tc.write}
			}
			w.answer(rw, asked, tc.body)
			switch {
			case tc.reported == "" && len(reported) != 0:
				t.Errorf("the fake reported %q, want nothing", reported)
			case tc.reported != "" && (len(reported) != 1 || !strings.Contains(reported[0], tc.reported)):
				t.Errorf("the fake reported %q, want one report naming %q", reported, tc.reported)
			}
		})
	}
}

func TestTheIdleRigsDispatchFakeNumbersEachFilledEventOnceAndAnswersItByItsID(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "T")
	w := &idleRigTaskWork{rig: &idleWakeRig{t: t, board: board}, t: t, fail: t.Errorf, held: map[string][]idleRigTaskGiven{},
		runs: map[string]string{}, folds: map[string]int{}, launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{},
		slots: map[string]idleRigTaskSlot{}, takes: map[string]idleRigTaskTake{}}
	read := func(path string) []json.RawMessage {
		t.Helper()
		answered := httptest.NewRecorder()
		w.serve(answered, httptest.NewRequest(http.MethodGet, path, nil))
		var page []json.RawMessage
		if answered.Code != http.StatusOK || json.Unmarshal(answered.Body.Bytes(), &page) != nil {
			t.Fatalf("GET %s answered %d %s, want 200 and a list of events", path, answered.Code, answered.Body.String())
		}
		return page
	}
	numbered := map[int64]string{}
	for _, issue := range []string{"T-1", "T-2"} {
		board.show(issue, "in_progress")
		board.sequence(issue, "a", 2)
		w.held[issue] = []idleRigTaskGiven{{key: "implementer", attempt: "a-1", team: "team-1", revision: 2}}
		first, again := read("/api/v1/issues/"+issue+"/events?after=0"), read("/api/v1/issues/"+issue+"/events?after=0")
		if len(first) != 2 || len(again) != 2 {
			t.Fatalf("the pages of %s hold %d and %d events, want its 2 filled events in each", issue, len(first), len(again))
		}
		for i, raw := range first {
			var filled struct {
				ID  int64 `json:"id"`
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(raw, &filled); err != nil || filled.Seq != int64(i+1) {
				t.Fatalf("the filled event %s of %s at %d: %v", raw, issue, i+1, err)
			}
			name := fmt.Sprintf("the event of %s at %d", issue, filled.Seq)
			if earlier, taken := numbered[filled.ID]; taken {
				t.Errorf("the fake gave %s the id %d it gave %s: Dispatch numbers each event once", name, filled.ID, earlier)
			}
			numbered[filled.ID] = name
			if string(again[i]) != string(raw) {
				t.Errorf("a second read gave %s as %s, want the event the first read gave, %s", name, again[i], raw)
			}
			if byID := read(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", issue, filled.ID)); len(byID) != 1 || string(byID[0]) != string(raw) {
				t.Errorf("a read of %s by its id %d answered %s, want the event the page gave, %s", name, filled.ID, byID, raw)
			}
			if reads := board.idReadsOf(filled.ID); len(reads) != 1 || reads[0].Issue != issue {
				t.Errorf("the board recorded the reads %+v of %s by its id %d, want the one read of %s", reads, name, filled.ID, issue)
			}
			if byID := read(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d&after=%d", issue, filled.ID, len(first))); len(byID) != 1 || string(byID[0]) != string(raw) {
				t.Errorf("a read of %s by its id %d with a position past it answered %s, want the event by its id, %s: Dispatch reads ids before a position", name, filled.ID, byID, raw)
			}
			if reads := board.idReadsOf(filled.ID); len(reads) != 2 {
				t.Errorf("the board recorded the reads %+v of %s by its id %d, want the two reads by its id", reads, name, filled.ID)
			}
		}
	}
	if log := read("/api/v1/events/log?after=0"); len(log) != 0 {
		t.Errorf("the board's global log holds %s, want none of the filled events, which no test stored", log)
	}
	for _, after := range []string{"2147483648", "9223372036854775807"} {
		answered := httptest.NewRecorder()
		w.serve(answered, httptest.NewRequest(http.MethodGet, "/api/v1/issues/T-1/events?after="+after+"&limit=1", nil))
		if answered.Code != http.StatusBadRequest {
			t.Errorf("a page of T-1 after %s answered %d %s, want 400: Dispatch refuses a position past its integer column", after, answered.Code, answered.Body.String())
		}
	}
}

func TestTheIdleRigsDispatchFakeServesAWritesOwnEventAtTheSequenceItTook(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "T")
	w := &idleRigTaskWork{rig: &idleWakeRig{t: t, board: board}, t: t, fail: t.Errorf, held: map[string][]idleRigTaskGiven{},
		runs: map[string]string{}, folds: map[string]int{}, launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{},
		slots: map[string]idleRigTaskSlot{}, takes: map[string]idleRigTaskTake{}}
	type event struct {
		ID      int64          `json:"id"`
		Seq     int64          `json:"seq"`
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	page := func(issue string) []event {
		t.Helper()
		answered := httptest.NewRecorder()
		w.serve(answered, httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+issue+"/events?after=0", nil))
		var events []event
		if answered.Code != http.StatusOK || json.Unmarshal(answered.Body.Bytes(), &events) != nil {
			t.Fatalf("a page of %s answered %d %s, want 200 and a list of events", issue, answered.Code, answered.Body.String())
		}
		return events
	}
	for _, tc := range []struct {
		issue string
		kept  bool
	}{
		{issue: "T-1", kept: true},
		{issue: "T-2", kept: false},
	} {
		board.show(tc.issue, "in_progress")
		board.sequence(tc.issue, "a", 2)
		w.held[tc.issue] = []idleRigTaskGiven{{key: "implementer", attempt: "a-1", team: "team-1", revision: 2}}
		if tc.kept {
			board.keepLogOf(tc.issue)
		}
		if before := page(tc.issue); len(before) != 2 {
			t.Fatalf("the page of %s before the write holds %+v, want its 2 filled events", tc.issue, before)
		}
		wrote := httptest.NewRecorder()
		w.serve(wrote, httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+tc.issue+"/comments", strings.NewReader(`{"body":"a note"}`)))
		if wrote.Code != http.StatusOK {
			t.Fatalf("the comment on %s answered %d %s, want 200", tc.issue, wrote.Code, wrote.Body.String())
		}
		if !tc.kept {
			board.mu.Lock()
			write, took := board.unlogged[tc.issue][3]
			stored := len(board.events[tc.issue])
			board.mu.Unlock()
			if !took || stored != 0 {
				t.Errorf("control: the comment on %s, whose log the rig does not keep, left %d stored events and the unlogged write %q at 3, want no event and the comment's write held as unlogged so a page that fills 3 fails",
					tc.issue, stored, write)
			}
			continue
		}
		after := page(tc.issue)
		if len(after) != 3 || after[2].Seq != 3 || after[2].Type != "comment.created" {
			t.Fatalf("the page of %s after the comment holds %+v, want a third event at 3 of type comment.created", tc.issue, after)
		}
		if after[2].Payload["body"] != "a note" {
			t.Errorf("the event of the comment on %s holds %+v, want the comment it wrote", tc.issue, after[2].Payload)
		}
	}
}
