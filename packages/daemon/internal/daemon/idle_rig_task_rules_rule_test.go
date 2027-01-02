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
	"time"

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
		inputs := []dispatch.WorkflowDependencyInput{{Issue: "T-8", TaskKey: "implementer", Attempt: "a-8", Revision: strings.Repeat("c", 40)}}
		for _, tc := range []struct {
			name         string
			slot         idleRigTaskSlot
			held         string
			asked        int64
			dependencies []dispatch.WorkflowDependencyInput
			sent         []dispatch.WorkflowDependencyInput
			refused      string
		}{
			{name: "a take of a task with no attempt at its readiness revision stands", asked: 4},
			{name: "a take while the task's release is closed is refused", slot: idleRigTaskSlot{closed: true, releaseID: "r-1"}, asked: 4,
				refused: "release is closed"},
			{name: "a take of a task that holds an attempt is refused", held: "a-1", asked: 4, refused: "holds the attempt a-1"},
			{name: "a take at an older readiness revision is refused", asked: 3, refused: "the task's is 4"},
			{name: "a take that names the task's dependency inputs stands", asked: 4, dependencies: inputs, sent: inputs},
			{name: "a take that names no dependency inputs of a task that has some is refused", asked: 4, dependencies: inputs,
				refused: "the take names the dependency inputs []"},
			{name: "a take that names dependency inputs of a task that has none is refused", asked: 4, sent: inputs,
				refused: "and the task's are []"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refused := taskFakeTakeRefusal(tc.slot, tc.held, 4, tc.asked, tc.dependencies, tc.sent)
				if tc.refused == "" && refused != "" || tc.refused != "" && !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake refused the take with %q, want %q", refused, tc.refused)
				}
			})
		}
	})

	t.Run("a release", func(t *testing.T) {
		t.Parallel()
		held := idleRigTaskGiven{key: "implementer", attempt: "a-1", team: "team-1"}
		released := idleRigTaskGiven{key: "implementer", team: "team-1", earlier: []string{"a-1"}}
		untaken := idleRigTaskGiven{key: "implementer"}
		closed := idleRigTaskSlot{closed: true, releaseID: "r-1"}
		for _, tc := range []struct {
			name, operation, team, attempt, release string
			given                                   idleRigTaskGiven
			slot                                    idleRigTaskSlot
			status                                  int
			refused                                 string
		}{
			{name: "the owning team's close of its attempt stands", operation: "close", given: held, team: "team-1", attempt: "a-1", release: "r-1"},
			{name: "a close that names a release and no team run is refused as input", operation: "close", given: held, release: "r-1",
				status: http.StatusBadRequest, refused: "release_id requires a held task attempt"},
			{name: "a close that names a release and no team run of a task that holds no attempt is refused as input", operation: "close", given: untaken, release: "r-1",
				status: http.StatusBadRequest, refused: "release_id requires a held task attempt"},
			{name: "a close that names no team run of a task that holds an attempt is refused", operation: "close", given: held,
				status: http.StatusConflict, refused: "holds the attempt a-1"},
			{name: "a close that names no team run of a task that holds no attempt stands", operation: "close", given: untaken},
			{name: "a close from another team run is refused", operation: "close", given: held, team: "team-2", attempt: "a-1",
				status: http.StatusConflict, refused: `names the team run "team-2"`},
			{name: "a close that names another attempt is refused", operation: "close", given: held, team: "team-1", attempt: "a-2",
				status: http.StatusConflict, refused: `the close names the attempt "a-2"`},
			{name: "a close that names a team run of a task no team took is refused", operation: "close", given: untaken, team: "team-1", attempt: "a-1",
				status: http.StatusConflict, refused: `names the team run "team-1"`},
			{name: "the owning team's open of its closed attempt stands", operation: "open", given: held, slot: closed, team: "team-1", release: "r-1"},
			{name: "an open that names no team run of a task that holds an attempt is refused", operation: "open", given: held, slot: closed, release: "r-1",
				status: http.StatusConflict, refused: "holds the attempt a-1"},
			{name: "an open that names no team run of a task that holds no attempt stands", operation: "open", given: released, slot: closed, release: "r-1"},
			{name: "an open from another team run is refused", operation: "open", given: held, slot: closed, team: "team-2", release: "r-1",
				status: http.StatusConflict, refused: `names the team run "team-2"`},
			{name: "an open that names a team run of a closed task that holds no attempt is refused", operation: "open", given: released, slot: closed, team: "team-1", release: "r-1",
				status: http.StatusConflict, refused: `names the team run "team-1"`},
			{name: "the last team's open of a task it released stands", operation: "open", given: released, team: "team-1", release: "r-1"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				status, refused := taskFakeReleaseRefusal(tc.operation, tc.given, tc.slot, tc.team, tc.attempt, tc.release)
				if status != tc.status || (refused == "") != (tc.status == 0) || !strings.Contains(refused, tc.refused) {
					t.Errorf("the fake answered the %s with %d %q, want %d %q", tc.operation, status, refused, tc.status, tc.refused)
				}
			})
		}
	})

	t.Run("a launch's eligibility", func(t *testing.T) {
		t.Parallel()
		if refused := taskFakeLaunchMissing("implementer", "implementer"); refused != "" {
			t.Errorf("the fake refused a launch of the task it asks of as missing with %q, want none", refused)
		}
		for _, of := range []string{"reviewer", ""} {
			if refused := taskFakeLaunchMissing(of, "implementer"); refused == "" {
				t.Errorf("the fake took a launch of the attempt of %q as a launch of the implementer task, want it missing", of)
			}
		}
		given := idleRigTaskGiven{key: "implementer", attempt: "a-1", team: "team-1"}
		ended := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		bound := []dispatch.WorkflowLaunch{launch(1, true, "b1"), {Number: 2, Session: "ses_2", BindingID: "b2"}}
		for _, tc := range []struct {
			name    string
			slot    idleRigTaskSlot
			attempt string
			rows    []dispatch.WorkflowLaunch
			number  uint64
			stale   bool
		}{
			{name: "the latest unretired launch of the current attempt of an open task stands", attempt: "a-1", rows: bound, number: 2},
			{name: "a launch of an earlier attempt is stale", attempt: "a-0", rows: bound, number: 2, stale: true},
			{name: "a launch of a closed task is stale", slot: idleRigTaskSlot{closed: true, releaseID: "r-1"}, attempt: "a-1", rows: bound, number: 2, stale: true},
			{name: "a launch older than the attempt's latest is stale", attempt: "a-1", rows: bound, number: 1, stale: true},
			{name: "a launch the attempt never bound is stale", attempt: "a-1", rows: bound, number: 3, stale: true},
			{name: "a retired latest launch is stale", attempt: "a-1", rows: []dispatch.WorkflowLaunch{launch(1, true, "b1")}, number: 1, stale: true},
			{name: "a latest launch whose scope ended is stale", attempt: "a-1", rows: []dispatch.WorkflowLaunch{{Number: 1, BindingID: "b1", ScopeEndedAt: &ended}}, number: 1, stale: true},
			{name: "a launch of an attempt with no launch is stale", attempt: "a-1", number: 1, stale: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if refused := taskFakeLaunchStale(given, tc.slot, tc.attempt, tc.rows, tc.number); (refused != "") != tc.stale {
					t.Errorf("the fake answered launch %d of %s with %q, want stale %t", tc.number, tc.attempt, refused, tc.stale)
				}
			})
		}
		for _, tc := range []struct {
			name, session, team, binding string
			refused                      bool
		}{
			{name: "the team's daemon that names the launch's session and binding stands", session: "ses_2", team: "team-1", binding: "b2"},
			{name: "another team run is refused", session: "ses_2", team: "team-2", binding: "b2", refused: true},
			{name: "no team run is refused", session: "ses_2", binding: "b2", refused: true},
			{name: "another session is refused", session: "ses_9", team: "team-1", binding: "b2", refused: true},
			{name: "no session is refused", team: "team-1", binding: "b2", refused: true},
			{name: "another binding is refused", session: "ses_2", team: "team-1", binding: "b9", refused: true},
			{name: "no binding is refused", session: "ses_2", team: "team-1", refused: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				headers := http.Header{"X-Dispatch-Task-Session": {tc.session}, "X-Dispatch-Task-Team": {tc.team}, "X-Dispatch-Task-Binding": {tc.binding}}
				if refused := taskFakeLaunchSessionRefusal("team-1", bound, headers); (refused != "") != tc.refused {
					t.Errorf("the fake answered the ask with %q, want refused %t", refused, tc.refused)
				}
			})
		}
	})

	t.Run("an execution observation", func(t *testing.T) {
		t.Parallel()
		model, other, spaced, long := "claude-opus", "gpt-5", "claude opus", strings.Repeat("m", 129)
		ended, later := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 1, 0, time.UTC)
		stopped := report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses_1", Generation: 3, At: ended}
		for _, tc := range []struct {
			name     string
			observed report.LaunchExecution
			refused  bool
		}{
			{name: "a model name stands", observed: report.LaunchExecution{ExecutionModel: &model}},
			{name: "an end time stands", observed: report.LaunchExecution{EndedAt: &ended}},
			{name: "scope evidence stands", observed: report.LaunchExecution{ScopeEnd: &stopped}},
			{name: "an observation of nothing is refused", refused: true},
			{name: "a model name with a space is refused", observed: report.LaunchExecution{ExecutionModel: &spaced}, refused: true},
			{name: "a model name past 128 characters is refused", observed: report.LaunchExecution{ExecutionModel: &long}, refused: true},
			{name: "a zero end time is refused", observed: report.LaunchExecution{EndedAt: &time.Time{}}, refused: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if refused := taskFakeExecutionInput(tc.observed); (refused != "") != tc.refused {
					t.Errorf("the fake answered the observation %+v with %q, want refused %t", tc.observed, refused, tc.refused)
				}
			})
		}
		row := dispatch.WorkflowLaunch{Number: 1, Session: "ses_1", BindingID: "b1"}
		for _, tc := range []struct {
			name, team, binding string
			stale               bool
		}{
			{name: "the launch's team and binding stand", team: "team-1", binding: "b1"},
			{name: "another team run is stale", team: "team-2", binding: "b1", stale: true},
			{name: "another binding is stale", team: "team-1", binding: "b9", stale: true},
		} {
			if refused := taskFakeExecutionStale("team-1", row, report.LaunchExecution{TeamRun: tc.team, BindingID: tc.binding}); (refused != "") != tc.stale {
				t.Errorf("%s: the fake answered with %q, want stale %t", tc.name, refused, tc.stale)
			}
		}
		for _, tc := range []struct {
			name    string
			session string
			proof   *report.TaskScopeEnd
			status  int
		}{
			{name: "no scope evidence stands", session: "ses_1"},
			{name: "a stopped generation of the launch's session stands", session: "ses_1", proof: &stopped},
			{name: "a stopped generation that names no session stands", session: "ses_1",
				proof: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Generation: 3, At: ended}},
			{name: "a launch with no session that never started stands", proof: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: ended}},
			{name: "a stopped generation of another session is stale", session: "ses_9", proof: &stopped, status: http.StatusConflict},
			{name: "a launch with a session that never started is stale", session: "ses_1",
				proof: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: ended}, status: http.StatusConflict},
			{name: "a stopped scope with no generation is refused as input", session: "ses_1",
				proof: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses_1", At: ended}, status: http.StatusBadRequest},
			{name: "scope evidence with no time is refused as input", session: "ses_1",
				proof: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses_1", Generation: 3}, status: http.StatusBadRequest},
		} {
			if status, refused := taskFakeExecutionScopeRefusal(tc.session, tc.proof); status != tc.status || (refused == "") != (tc.status == 0) {
				t.Errorf("%s: the fake answered with %d %q, want %d", tc.name, status, refused, tc.status)
			}
		}
		moved := stopped
		moved.Generation = 4
		for _, tc := range []struct {
			name     string
			held     idleRigTaskExecution
			observed report.LaunchExecution
			conflict bool
		}{
			{name: "a first observation stands", observed: report.LaunchExecution{ExecutionModel: &model, EndedAt: &ended, ScopeEnd: &stopped}},
			{name: "the same observation again stands", held: idleRigTaskExecution{model: &model, ended: &ended, scope: &stopped},
				observed: report.LaunchExecution{ExecutionModel: &model, EndedAt: &ended, ScopeEnd: &stopped}},
			{name: "another model conflicts", held: idleRigTaskExecution{model: &model}, observed: report.LaunchExecution{ExecutionModel: &other}, conflict: true},
			{name: "another end time conflicts", held: idleRigTaskExecution{ended: &ended}, observed: report.LaunchExecution{EndedAt: &later}, conflict: true},
			{name: "other scope evidence conflicts", held: idleRigTaskExecution{scope: &stopped}, observed: report.LaunchExecution{ScopeEnd: &moved}, conflict: true},
			{name: "a model beside a held end time stands", held: idleRigTaskExecution{ended: &ended}, observed: report.LaunchExecution{ExecutionModel: &model}},
		} {
			if refused := taskFakeExecutionConflict(tc.held, tc.observed); (refused != "") != tc.conflict {
				t.Errorf("%s: the fake answered with %q, want conflict %t", tc.name, refused, tc.conflict)
			}
		}
	})
}

func TestTheIdleRigsDispatchFakeRefusesWhatDispatchRefuses(t *testing.T) {
	t.Parallel()
	const issue, task, attempt = "T-9", "implementer", "a-1"
	board := newLiveDispatch(t, "T")
	board.show(issue, "in_progress")
	w := newTaskFakeOf(t, board, issue, idleRigTaskGiven{key: task, attempt: attempt, team: "team-1", revision: 4}, idleRigTaskSlot{})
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

	for _, refused := range []struct {
		name  string
		close dispatch.TaskReleaseClose
		code  int
	}{
		{"a release and no team run", dispatch.TaskReleaseClose{ReleaseID: "r-1"}, http.StatusBadRequest},
		{"no team run", dispatch.TaskReleaseClose{}, http.StatusConflict},
		{"another team run", dispatch.TaskReleaseClose{TeamRun: "team-2", Attempt: attempt, ReleaseID: "r-1"}, http.StatusConflict},
		{"another attempt", dispatch.TaskReleaseClose{TeamRun: "team-1", Attempt: "a-2", ReleaseID: "r-1"}, http.StatusConflict},
	} {
		if got := call(http.MethodPost, releasePath("close"), refused.close); got.Code != refused.code {
			t.Errorf("the close with %s answered %d %s, want %d", refused.name, got.Code, got.Body, refused.code)
		}
	}
	if given := w.givenTo(issue); len(given) != 1 || given[0].attempt != attempt || given[0].revision != 4 {
		t.Fatalf("the refused closes left the task %+v, want the attempt %s at the readiness revision 4", given, attempt)
	}
	closing := call(http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{TeamRun: "team-1", Attempt: attempt, ReleaseID: "r-1"})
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
		{"no end proof", dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}}},
		{"another release", dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-2", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}}},
		{"another binding", dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b9"}}}},
		{"no team run", dispatch.TaskReleaseOpen{ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}}},
		{"another team run", dispatch.TaskReleaseOpen{TeamRun: "team-2", ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}}},
	} {
		if got := call(http.MethodPost, releasePath("open"), refused.open); got.Code != http.StatusConflict {
			t.Errorf("the open with %s answered %d %s, want 409", refused.name, got.Code, got.Body)
		}
	}
	opening := call(http.MethodPost, releasePath("open"), dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-1",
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

func newTaskFakeOf(t *testing.T, board *liveDispatch, issue string, given idleRigTaskGiven, slot idleRigTaskSlot) *idleRigTaskWork {
	t.Helper()
	w := &idleRigTaskWork{rig: &idleWakeRig{t: t, board: board}, t: t, fail: t.Errorf, project: board.project, held: map[string][]idleRigTaskGiven{issue: {given}},
		runs: map[string]string{}, folds: map[string]int{}, launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{}, teams: map[string]string{},
		slots: map[string]idleRigTaskSlot{issue + "/" + given.key: slot}, takes: map[string]idleRigTaskTake{}, executions: map[string]idleRigTaskExecution{}}
	for _, attempt := range append(slices.Clone(given.earlier), given.attempt) {
		if attempt == "" {
			continue
		}
		w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
		w.attempts[issue+"/"+attempt] = given.key
		w.teams[issue+"/"+attempt] = given.team
	}
	return w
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
	board := newLiveDispatch(t, "T")
	board.show(issue, "in_progress")
	for round := range 300 {
		attempt := fmt.Sprintf("a-%d", round)
		w := newTaskFakeOf(t, board, issue, idleRigTaskGiven{key: task, attempt: attempt, team: "team-1", revision: 4}, idleRigTaskSlot{closed: true, releaseID: "r-1"})
		w.launches[issue+"/"+attempt] = []dispatch.WorkflowLaunch{{Number: 1, BindingID: "b1", Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}}
		body, err := json.Marshal(dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1, BindingID: "b1"}}})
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

	closing := "/api/v2/issues/" + issue + "/tasks/" + task + "/release/close"
	for round := range 300 {
		attempt := fmt.Sprintf("b-%d", round)
		board := newLiveDispatchWithoutServer(t, "T")
		board.show(issue, "in_progress")
		w := newTaskFakeOf(t, board, issue, idleRigTaskGiven{key: task, attempt: attempt, team: "team-1", revision: 4}, idleRigTaskSlot{})
		read := func() (dispatch.WorkflowSnapshot, string) {
			answered := callTaskFake(t, w, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil)
			var snapshot dispatch.WorkflowSnapshot
			if err := json.Unmarshal(answered.Body.Bytes(), &snapshot); err != nil || answered.Code != http.StatusOK || len(snapshot.Tasks) != 1 {
				return snapshot, fmt.Sprintf("the workflow read answered %d %s (%v), want 200 and the one task", answered.Code, answered.Body, err)
			}
			return snapshot, ""
		}
		before, unread := read()
		if unread != "" {
			t.Fatalf("round %d: before the release, %s", round, unread)
		}
		closeBody, err := json.Marshal(dispatch.TaskReleaseClose{TeamRun: "team-1", Attempt: attempt, ReleaseID: "r-1"})
		if err != nil {
			t.Fatal(err)
		}
		openBody, err := json.Marshal(dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}})
		if err != nil {
			t.Fatal(err)
		}
		released, codes := make(chan struct{}), [2]int{}
		go func() {
			defer close(released)
			for i, step := range []struct {
				path string
				body []byte
			}{{closing, closeBody}, {open, openBody}} {
				answered := httptest.NewRecorder()
				w.serve(answered, httptest.NewRequest(http.MethodPost, step.path, bytes.NewReader(step.body)))
				codes[i] = answered.Code
			}
		}()
		var torn []string
		for reading := true; reading; {
			select {
			case <-released:
				reading = false
			default:
			}
			snapshot, unread := read()
			if unread != "" {
				torn = append(torn, unread)
				continue
			}
			held, moved := snapshot.Tasks[0], snapshot.Revision-before.Revision
			if held.ReadinessRevision != 4+moved || (held.ClosedAt != nil) != (moved == 1) {
				torn = append(torn, fmt.Sprintf("the workflow answer showed the issue at the revision %d, %d past its revision before the close, with the task at the readiness revision %d and closed %t; "+
					"want the readiness revision %d and the task closed only between the close and the open: each release appends one task change and moves the readiness revision once, "+
					"and Dispatch reads the issue's revision and its tasks in one transaction", snapshot.Revision, moved, held.ReadinessRevision, held.ClosedAt != nil, 4+moved))
			}
		}
		if codes != [2]int{http.StatusOK, http.StatusOK} || len(torn) != 0 {
			t.Fatalf("round %d: the close and the open answered %v, want 200 each, and %d workflow answers were torn, want none; the first: %v", round, codes, len(torn), torn[:min(1, len(torn))])
		}
	}
}

func TestTheIdleRigsDispatchFakeShowsAnEarlierAttemptWithTheTeamRunThatTookIt(t *testing.T) {
	t.Parallel()
	const issue, task = "T-9", "implementer"
	board := newLiveDispatch(t, "T")
	board.show(issue, "in_progress")
	w := newTaskFakeOf(t, board, issue, idleRigTaskGiven{key: task, attempt: "a-1", team: "team-1", revision: 4}, idleRigTaskSlot{})
	releasePath := func(operation string) string {
		return "/api/v2/issues/" + issue + "/tasks/" + task + "/release/" + operation
	}
	if got := callTaskFake(t, w, http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{TeamRun: "team-1", Attempt: "a-1", ReleaseID: "r-1"}); got.Code != http.StatusOK {
		t.Fatalf("the close of the attempt a-1 of team-1 answered %d %s, want 200", got.Code, got.Body)
	}
	if got := callTaskFake(t, w, http.MethodPost, releasePath("open"), dispatch.TaskReleaseOpen{TeamRun: "team-1", ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}}); got.Code != http.StatusOK {
		t.Fatalf("the open after the close answered %d %s, want 200", got.Code, got.Body)
	}
	taking := callTaskFake(t, w, http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+task+"/take", dispatch.TaskTake{TeamRun: "team-2", RequestID: "q-1", ReadinessRevision: 6})
	var grant dispatch.TaskGrant
	if err := json.Unmarshal(taking.Body.Bytes(), &grant); err != nil || taking.Code != http.StatusOK || grant.Attempt == "" || grant.Attempt == "a-1" || grant.TeamRun != "team-2" {
		t.Fatalf("the take of team-2 after the open answered %d %s (%v), want a new attempt of team-2", taking.Code, taking.Body, err)
	}
	snapshot := dispatch.WorkflowSnapshot{Open: true, Status: liveInFlight[0]}
	w.foldTasks(issue, &snapshot)
	shown := map[string]dispatch.WorkflowAttempt{}
	for _, attempt := range snapshot.Attempts {
		shown[attempt.ID] = attempt
	}
	earlier, current := shown["a-1"], shown[grant.Attempt]
	if len(snapshot.Attempts) != 2 || earlier.TeamRun != "team-1" || earlier.Current || current.TeamRun != "team-2" || !current.Current {
		t.Errorf("the read showed the attempts %+v, want the earlier attempt a-1 with team-1, which took it, and the current attempt %s with team-2: "+
			"Dispatch shows each attempt with the team run that took it", snapshot.Attempts, grant.Attempt)
	}
}

func TestTheIdleRigsDispatchFakeRefusesABindOrMismatchDispatchCallsStale(t *testing.T) {
	t.Parallel()
	const issue, task, attempt, team = "T-9", "implementer", "a-1", "team-1"
	fake := func(t *testing.T, given idleRigTaskGiven, slot idleRigTaskSlot) *idleRigTaskWork {
		board := newLiveDispatch(t, "T")
		board.show(issue, "in_progress")
		return newTaskFakeOf(t, board, issue, given, slot)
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
		closing := dispatch.TaskReleaseClose{TeamRun: team, Attempt: attempt, ReleaseID: "r-1"}
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("close"), closing), http.StatusOK, "the close")
		if got := revision(t, w); got != 5 {
			t.Errorf("the close left the readiness revision %d, want 5", got)
		}
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("close"), closing), http.StatusOK, "the same close again")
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
		want(t, callTaskFake(t, w, http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{TeamRun: team, Attempt: attempt, ReleaseID: "r-1"}), http.StatusOK, "the close")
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
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if answered.Code != http.StatusOK || json.Unmarshal(answered.Body.Bytes(), &page) != nil || page.Items == nil {
			t.Fatalf("GET %s answered %d %s, want 200 and a page of events", path, answered.Code, answered.Body.String())
		}
		return page.Items
	}
	numbered := map[int64]string{}
	for _, issue := range []string{"T-1", "T-2"} {
		board.show(issue, "in_progress")
		board.sequence(issue, "a", 2)
		w.held[issue] = []idleRigTaskGiven{{key: "implementer", attempt: "a-1", team: "team-1", revision: 2}}
		first, again := read("/api/v2/issues/"+issue+"/events?after=0"), read("/api/v2/issues/"+issue+"/events?after=0")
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
			if byID := read(fmt.Sprintf("/api/v2/issues/%s/events?ids=%d", issue, filled.ID)); len(byID) != 1 || string(byID[0]) != string(raw) {
				t.Errorf("a read of %s by its id %d answered %s, want the event the page gave, %s", name, filled.ID, byID, raw)
			}
			if reads := board.idReadsOf(filled.ID); len(reads) != 1 || reads[0].Issue != issue {
				t.Errorf("the board recorded the reads %+v of %s by its id %d, want the one read of %s", reads, name, filled.ID, issue)
			}
			if byID := read(fmt.Sprintf("/api/v2/issues/%s/events?ids=%d&after=%d", issue, filled.ID, len(first))); len(byID) != 1 || string(byID[0]) != string(raw) {
				t.Errorf("a read of %s by its id %d with a position past it answered %s, want the event by its id, %s: Dispatch reads ids before a position", name, filled.ID, byID, raw)
			}
			if reads := board.idReadsOf(filled.ID); len(reads) != 2 {
				t.Errorf("the board recorded the reads %+v of %s by its id %d, want the two reads by its id", reads, name, filled.ID)
			}
		}
	}
	if log := read("/api/v2/events?after=0"); len(log) != 0 {
		t.Errorf("the board's global log holds %s, want none of the filled events, which no test stored", log)
	}
	for _, after := range []string{"2147483648", "9223372036854775807"} {
		answered := httptest.NewRecorder()
		w.serve(answered, httptest.NewRequest(http.MethodGet, "/api/v2/issues/T-1/events?after="+after+"&limit=1", nil))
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
		w.serve(answered, httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+issue+"/events?after=0", nil))
		var events struct {
			Items []event `json:"items"`
		}
		if answered.Code != http.StatusOK || json.Unmarshal(answered.Body.Bytes(), &events) != nil {
			t.Fatalf("a page of %s answered %d %s, want 200 and a page of events", issue, answered.Code, answered.Body.String())
		}
		return events.Items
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
		w.serve(wrote, httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+tc.issue+"/comments", strings.NewReader(`{"body":"a note"}`)))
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

type taskFakeChange struct {
	ID    int64  `json:"id"`
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

func taskFakeChanges(t *testing.T, w *idleRigTaskWork, issue string) ([]json.RawMessage, []taskFakeChange) {
	t.Helper()
	answered := callTaskFake(t, w, http.MethodGet, "/api/v2/issues/"+issue+"/events?after=0", nil)
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if answered.Code != http.StatusOK || json.Unmarshal(answered.Body.Bytes(), &page) != nil {
		t.Fatalf("the page of %s answered %d %s, want 200 and a page of events", issue, answered.Code, answered.Body)
	}
	raw := page.Items
	events := make([]taskFakeChange, len(raw))
	for i := range raw {
		if err := json.Unmarshal(raw[i], &events[i]); err != nil {
			t.Fatalf("decode the event %s of %s: %v", raw[i], issue, err)
		}
	}
	return raw, events
}

func TestTheIdleRigsDispatchFakeRecordsWhatDispatchRecords(t *testing.T) {
	t.Parallel()
	const issue, task, team = "T-9", "implementer", "team-1"
	fake := func(t *testing.T, given idleRigTaskGiven) (*liveDispatch, *idleRigTaskWork) {
		board := newLiveDispatch(t, "T")
		board.show(issue, "in_progress")
		return board, newTaskFakeOf(t, board, issue, given, idleRigTaskSlot{})
	}
	held := idleRigTaskGiven{key: task, attempt: "a-1", team: team, revision: 4}
	launchPath := func(run, number string) string {
		return "/api/v2/issues/" + issue + "/runs/" + run + "/launches/" + number
	}
	releasePath := func(operation string) string {
		return "/api/v2/issues/" + issue + "/tasks/" + task + "/release/" + operation
	}

	t.Run("each custody write appends and publishes one task change at the issue's next sequence, and a repeat appends none", func(t *testing.T) {
		t.Parallel()
		board, w := fake(t, idleRigTaskGiven{key: task, revision: 4})
		type sent struct {
			subject  string
			envelope []byte
		}
		var published []sent
		w.publish = func(subject string, data []byte) { published = append(published, sent{subject, data}) }
		takePath := "/api/v2/issues/" + issue + "/tasks/" + task + "/take"
		taking := callTaskFake(t, w, http.MethodPost, takePath, dispatch.TaskTake{TeamRun: team, RequestID: "q-1", ReadinessRevision: 4})
		var grant dispatch.TaskGrant
		if err := json.Unmarshal(taking.Body.Bytes(), &grant); err != nil || taking.Code != http.StatusOK || grant.Attempt == "" {
			t.Fatalf("the take answered %d %s (%v), want a grant", taking.Code, taking.Body, err)
		}
		closing := dispatch.TaskReleaseClose{TeamRun: team, Attempt: grant.Attempt, ReleaseID: "r-1"}
		opening := dispatch.TaskReleaseOpen{TeamRun: team, ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}}
		for _, write := range []struct {
			what, path string
			body       any
		}{
			{"the same take again", takePath, dispatch.TaskTake{TeamRun: team, RequestID: "q-1", ReadinessRevision: 4}},
			{"the close", releasePath("close"), closing},
			{"the same close again", releasePath("close"), closing},
			{"the open", releasePath("open"), opening},
			{"the same open again", releasePath("open"), opening},
		} {
			if got := callTaskFake(t, w, http.MethodPost, write.path, write.body); got.Code != http.StatusOK {
				t.Fatalf("%s answered %d %s, want 200", write.what, got.Code, got.Body)
			}
		}
		raw, events := taskFakeChanges(t, w, issue)
		if len(events) != 4 {
			t.Fatalf("the page of %s after the take, the close and the open holds %d events, want the filled event at 1 and three task changes", issue, len(events))
		}
		subject := "notifications.dispatch.issue." + issue + "." + report.TaskChangedEvent
		for i, what := range []string{"the take", "the close", "the open"} {
			event, seq := events[i+1], int64(i+2)
			if event.Seq != seq || event.Type != report.TaskChangedEvent || string(event.Payload) != `{"task":"implementer"}` ||
				event.Actor.Kind != "session" || event.Actor.ID != dispatch.DaemonSession(issue) {
				t.Errorf("the event of %s is %s, want the task change of %s at %d by the daemon's session %s", what, raw[i+1], task, seq, dispatch.DaemonSession(issue))
			}
			board.mu.Lock()
			_, filled := board.filled[issue][seq]
			board.mu.Unlock()
			if filled {
				t.Errorf("the page filled the sequence %d, which %s took", seq, what)
			}
			if i >= len(published) {
				t.Errorf("the fake published nothing for %s, want its task change on %s", what, subject)
				continue
			}
			var envelope struct {
				EventID string `json:"event_id"`
				Source  string `json:"source"`
				Topic   string `json:"topic"`
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(published[i].envelope, &envelope); err != nil || published[i].subject != subject || envelope.Topic != subject ||
				envelope.Source != "dispatch" || envelope.EventID != fmt.Sprintf("dispatch-%d", event.ID) || envelope.Payload != string(raw[i+1]) {
				t.Errorf("the fake published %s on %s for %s (%v), want the stored event %s as dispatch-%d on %s", published[i].envelope, published[i].subject, what, err, raw[i+1], event.ID, subject)
			}
		}
		if len(published) != 3 {
			t.Errorf("the fake published %d task changes, want one for each of the take, the close and the open and none for a repeat", len(published))
		}
	})

	t.Run("a launch appends one task change when it gets its session and when it is retired", func(t *testing.T) {
		t.Parallel()
		_, w := fake(t, held)
		launch := launchPath("a-1", "1")
		for _, write := range []struct {
			what, method, path string
			body               any
			changes            int
		}{
			{"the launch without a session", http.MethodPut, launch, report.Binding{TeamRun: team, BindingID: "b1", ReadinessRevision: 4}, 0},
			{"the launch with its session", http.MethodPut, launch, report.Binding{TeamRun: team, BindingID: "b1", Session: "ses_1", ReadinessRevision: 4}, 1},
			{"the same launch again", http.MethodPut, launch, report.Binding{TeamRun: team, BindingID: "b1", Session: "ses_1", ReadinessRevision: 4}, 1},
			{"the retirement", http.MethodDelete, launch + "?cancel=true", nil, 2},
			{"the same retirement again", http.MethodDelete, launch + "?cancel=true", nil, 2},
		} {
			if got := callTaskFake(t, w, write.method, write.path, write.body); got.Code != http.StatusOK {
				t.Fatalf("%s answered %d %s, want 200", write.what, got.Code, got.Body)
			}
			if _, events := taskFakeChanges(t, w, issue); len(events) != 1+write.changes {
				t.Errorf("the page of %s after %s holds %d events, want the filled event at 1 and %d task changes", issue, write.what, len(events), write.changes)
			}
		}
	})

	t.Run("an execution observation is stored once, ends the launch, and appends one task change", func(t *testing.T) {
		t.Parallel()
		_, w := fake(t, held)
		w.launches[issue+"/a-1"] = []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_1", BindingID: "b1"}}
		execution := launchPath("a-1", "1") + "/execution"
		model := "claude-opus"
		ended := time.Date(2026, 12, 1, 0, 0, 0, 123456789, time.UTC)
		stopped := time.Date(2026, 12, 1, 0, 0, 2, 987654321, time.UTC)
		observed := report.LaunchExecution{BindingID: "b1", TeamRun: team, ExecutionModel: &model, EndedAt: &ended}
		if got := callTaskFake(t, w, http.MethodPut, execution, observed); got.Code != http.StatusOK {
			t.Fatalf("the execution observation answered %d %s, want 200", got.Code, got.Body)
		}
		truncated := ended.Truncate(time.Microsecond)
		if rows := w.launchesOf(issue, "a-1"); len(rows) != 1 || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(truncated) || rows[0].ScopeEndedAt != nil {
			t.Errorf("the observation left the launches %+v, want launch 1 ended at %s, the end time at Dispatch's precision", rows, truncated)
		}
		if got := callTaskFake(t, w, http.MethodPut, execution, observed); got.Code != http.StatusOK {
			t.Errorf("the same observation again answered %d %s, want 200", got.Code, got.Body)
		}
		later := ended.Add(time.Second)
		if got := callTaskFake(t, w, http.MethodPut, execution, report.LaunchExecution{BindingID: "b1", TeamRun: team, EndedAt: &later}); got.Code != http.StatusConflict {
			t.Errorf("an observation of another end time answered %d %s, want 409", got.Code, got.Body)
		}
		scope := report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses_1", Generation: 3, At: stopped}
		precise := stopped.Truncate(time.Microsecond)
		scoping := callTaskFake(t, w, http.MethodPut, execution, report.LaunchExecution{BindingID: "b1", TeamRun: team, ScopeEnd: &scope})
		var receipt report.LaunchExecutionReceipt
		if err := json.Unmarshal(scoping.Body.Bytes(), &receipt); err != nil || scoping.Code != http.StatusOK || receipt.ScopeEnd == nil ||
			receipt.ScopeEnd.Kind != scope.Kind || receipt.ScopeEnd.Session != scope.Session || receipt.ScopeEnd.Generation != scope.Generation ||
			!receipt.ScopeEnd.At.Equal(precise) {
			t.Errorf("the scope evidence answered %d %s (%v), want 200 and the evidence echoed at %s, Dispatch's precision", scoping.Code, scoping.Body, err, precise)
		}
		if rows := w.launchesOf(issue, "a-1"); len(rows) != 1 || rows[0].ScopeEndedAt == nil || !rows[0].ScopeEndedAt.Equal(precise) ||
			rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(truncated) {
			t.Errorf("the scope evidence left the launches %+v, want launch 1's scope ended at %s and its end time kept at %s", rows, precise, truncated)
		}
		raw, events := taskFakeChanges(t, w, issue)
		if len(events) != 3 {
			t.Fatalf("the page of %s after two new observations holds %d events, want the filled event at 1 and two task changes", issue, len(events))
		}
		for i, event := range events[1:] {
			if event.Seq != int64(i+2) || event.Type != report.TaskChangedEvent || string(event.Payload) != `{"task":"implementer"}` ||
				event.Actor.Kind != "system" || event.Actor.ID != "legion-launch-execution" {
				t.Errorf("the event at %d is %s, want the task change of %s by the system actor legion-launch-execution", i+2, raw[i+1], task)
			}
		}
		_, scoped := fake(t, held)
		scoped.launches[issue+"/a-1"] = []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_1", BindingID: "b1"}}
		if got := callTaskFake(t, scoped, http.MethodPut, execution, report.LaunchExecution{BindingID: "b1", TeamRun: team, ScopeEnd: &scope}); got.Code != http.StatusOK {
			t.Fatalf("scope evidence alone answered %d %s, want 200", got.Code, got.Body)
		}
		if rows := scoped.launchesOf(issue, "a-1"); len(rows) != 1 || rows[0].EndedAt == nil || !rows[0].EndedAt.Equal(precise) {
			t.Errorf("scope evidence alone left the launches %+v, want launch 1 ended at %s: Dispatch's end time falls back to the evidence's", rows, precise)
		}
	})

	t.Run("a bind confirms the durable write route only when it asks for it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, query, route string
		}{
			{"a bind that asks for the durable write route", "?report_write_route=reports", report.DurableWriteRoute},
			{"a bind that asks for no write route", "", ""},
		} {
			_, w := fake(t, held)
			binding := callTaskFake(t, w, http.MethodPut, launchPath("a-1", "1")+tc.query, report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4})
			var confirmed report.Confirmation
			if err := json.Unmarshal(binding.Body.Bytes(), &confirmed); err != nil || binding.Code != http.StatusOK || confirmed.ReportWriteRoute != tc.route {
				t.Errorf("%s answered %d %s (%v), want 200 and the write route %q", tc.name, binding.Code, binding.Body, err, tc.route)
			}
			if rows := w.launchesOf(issue, "a-1"); len(rows) != 1 || rows[0].ReportWriteRoute != tc.route {
				t.Errorf("%s left the launches %+v, want launch 1 with the write route %q", tc.name, rows, tc.route)
			}
		}
	})

	t.Run("an ordinary retirement keeps a launch whose report stands, and a cancel retires it", func(t *testing.T) {
		t.Parallel()
		const id = "00000000-0000-4000-8001-000000000001"
		standing := func(t *testing.T, status string, launch uint64) *idleRigTaskWork {
			board, w := fake(t, held)
			w.launches[issue+"/a-1"] = []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_1", BindingID: "b1"}}
			board.mu.Lock()
			board.reportReceipts[id] = report.Receipt{ID: id, Issue: issue, Run: "a-1", Launch: launch, Session: "ses_1", Status: status}
			board.latestReports["/api/v2/issues/"+issue+"/runs/a-1"] = id
			board.mu.Unlock()
			return w
		}
		retire := func(t *testing.T, w *idleRigTaskWork, query string) (report.Retirement, bool) {
			t.Helper()
			answered := callTaskFake(t, w, http.MethodDelete, launchPath("a-1", "1")+query, nil)
			var retirement report.Retirement
			if err := json.Unmarshal(answered.Body.Bytes(), &retirement); err != nil || answered.Code != http.StatusOK {
				t.Fatalf("the retirement %q answered %d %s (%v), want 200", query, answered.Code, answered.Body, err)
			}
			rows := w.launchesOf(issue, "a-1")
			return retirement, len(rows) == 1 && rows[0].Retired
		}
		for _, status := range []string{report.Accepted, report.Applied} {
			w := standing(t, status, 1)
			if retirement, retired := retire(t, w, ""); retired || retirement.Receipt == nil || retirement.Receipt.ID != id {
				t.Errorf("an ordinary retirement of launch 1, whose %s report stands, answered %+v and retired it %t, want the standing receipt %s and launch 1 unretired", status, retirement, retired, id)
			}
			if retirement, retired := retire(t, w, "?cancel=true"); !retired || retirement.Receipt != nil {
				t.Errorf("a cancel of launch 1, whose %s report stands, answered %+v and retired it %t, want launch 1 retired", status, retirement, retired)
			}
		}
		for _, tc := range []struct {
			name, status string
			launch       uint64
		}{
			{"a returned report", report.Returned, 1},
			{"a standing report of another launch", report.Accepted, 2},
		} {
			w := standing(t, tc.status, tc.launch)
			if retirement, retired := retire(t, w, ""); !retired || retirement.Receipt != nil {
				t.Errorf("control: an ordinary retirement of launch 1 beside %s answered %+v and retired it %t, want launch 1 retired", tc.name, retirement, retired)
			}
		}
	})

	t.Run("a release of a task the workflow does not hold is refused as missing and appends no task change", func(t *testing.T) {
		t.Parallel()
		_, w := fake(t, held)
		published := 0
		w.publish = func(string, []byte) { published++ }
		const absent = "reviewer"
		for _, tc := range []struct {
			name, operation string
			body            any
			status          int
			code, message   string
		}{
			{"a close that names no team run and no attempt", "close", dispatch.TaskReleaseClose{},
				http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no task or attempt with that identity"},
			{"a close that names a team run and an attempt", "close", dispatch.TaskReleaseClose{TeamRun: team, Attempt: "a-1", ReleaseID: "r-1"},
				http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no task or attempt with that identity"},
			{"an open that names no team run", "open", dispatch.TaskReleaseOpen{ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}},
				http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no task or attempt with that identity"},
			{"an open that names a team run", "open", dispatch.TaskReleaseOpen{TeamRun: team, ReleaseID: "r-1", Ended: []dispatch.TaskLaunchEnd{}},
				http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no task or attempt with that identity"},
			{"a close that names a release and no team run, whose input Dispatch refuses before it looks up the task", "close", dispatch.TaskReleaseClose{ReleaseID: "r-1"},
				http.StatusBadRequest, "RUN_REPORT_INPUT", "release_id requires a held task attempt"},
		} {
			answered := callTaskFake(t, w, http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+absent+"/release/"+tc.operation, tc.body)
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(answered.Body.Bytes(), &refusal); err != nil || answered.Code != tc.status || refusal.Code != tc.code || refusal.Error != tc.message {
				t.Errorf("%s of the %s task, which the workflow does not hold, answered %d %s (%v), want %d %s %q, as Dispatch answers it",
					tc.name, absent, answered.Code, answered.Body, err, tc.status, tc.code, tc.message)
			}
		}
		w.mu.Lock()
		_, slotted := w.slots[issue+"/"+absent]
		w.mu.Unlock()
		if slotted || published != 0 {
			t.Errorf("the refused releases left a release of the %s task %t and published %d task changes, want no release and none published", absent, slotted, published)
		}
		if got := callTaskFake(t, w, http.MethodPost, releasePath("close"), dispatch.TaskReleaseClose{TeamRun: team, Attempt: "a-1", ReleaseID: "r-1"}); got.Code != http.StatusOK {
			t.Fatalf("control: the close of the %s task, which the workflow holds, answered %d %s, want 200", task, got.Code, got.Body)
		}
		raw, events := taskFakeChanges(t, w, issue)
		if len(events) != 2 || events[0].Type == report.TaskChangedEvent || events[1].Seq != 2 || events[1].Type != report.TaskChangedEvent ||
			string(events[1].Payload) != `{"task":"implementer"}` {
			t.Errorf("the page of %s after the refused releases and the close of the %s task holds %s, want the filled event at 1 and the close's task change at 2: "+
				"Dispatch appends no task change for a refused release", issue, task, raw)
		}
	})
}

func TestTheIdleRigsDispatchFakeRefusesAStaleRetakeObservationOrRebind(t *testing.T) {
	t.Parallel()
	const issue, task, team = "T-9", "implementer", "team-1"
	fake := func(t *testing.T, given idleRigTaskGiven) (*liveDispatch, *idleRigTaskWork) {
		board := newLiveDispatch(t, "T")
		board.show(issue, "in_progress")
		return board, newTaskFakeOf(t, board, issue, given, idleRigTaskSlot{})
	}
	held := idleRigTaskGiven{key: task, attempt: "a-1", team: team, revision: 4}
	launchPath := func(number string) string {
		return "/api/v2/issues/" + issue + "/runs/a-1/launches/" + number
	}
	want := func(t *testing.T, got *httptest.ResponseRecorder, code int, what string) {
		t.Helper()
		if got.Code != code {
			t.Errorf("%s answered %d %s, want %d", what, got.Code, got.Body, code)
		}
	}

	t.Run("a take names the dependency inputs the task's slot shows, on a fresh take and on its exact retry", func(t *testing.T) {
		t.Parallel()
		inputs := []dispatch.WorkflowDependencyInput{{Issue: "T-8", TaskKey: "implementer", Attempt: "a-8", Revision: strings.Repeat("c", 40)}}
		board, w := fake(t, idleRigTaskGiven{key: task, revision: 4, dependencies: inputs})
		board.showWorkflow(issue, dispatch.WorkflowSnapshot{Issue: issue, Project: "T", Open: true, Status: liveInFlight[0]})
		read := callTaskFake(t, w, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil)
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(read.Body.Bytes(), &snapshot); err != nil || read.Code != http.StatusOK || len(snapshot.Tasks) != 1 {
			t.Fatalf("the workflow of %s answered %d %s (%v), want one task", issue, read.Code, read.Body, err)
		}
		slot := snapshot.Tasks[0]
		if !slices.Equal(slot.DependencyInputs, inputs) {
			t.Errorf("the workflow shows the slot %+v, want the task's dependency inputs %+v", slot, inputs)
		}
		take := func(request string, sent []dispatch.WorkflowDependencyInput) *httptest.ResponseRecorder {
			return callTaskFake(t, w, http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+task+"/take",
				dispatch.TaskTake{TeamRun: team, RequestID: request, ReadinessRevision: slot.ReadinessRevision, DependencyInputs: sent})
		}
		want(t, take("q-1", nil), http.StatusConflict, "a take that names no dependency inputs of a task that has some")
		taking := take("q-2", slot.DependencyInputs)
		var grant dispatch.TaskGrant
		if err := json.Unmarshal(taking.Body.Bytes(), &grant); err != nil || taking.Code != http.StatusOK || grant.Attempt == "" {
			t.Fatalf("the take that names the slot's dependency inputs answered %d %s (%v), want a grant", taking.Code, taking.Body, err)
		}
		other := slices.Clone(inputs)
		other[0].Revision = strings.Repeat("d", 40)
		want(t, take("q-2", nil), http.StatusConflict, "the take q-2 again without its dependency inputs")
		want(t, take("q-2", other), http.StatusConflict, "the take q-2 again with other dependency inputs")
		again := take("q-2", slot.DependencyInputs)
		var regrant dispatch.TaskGrant
		if err := json.Unmarshal(again.Body.Bytes(), &regrant); err != nil || again.Code != http.StatusOK || regrant != grant {
			t.Errorf("the take q-2 again with its dependency inputs answered %d %s (%v), want the grant %+v", again.Code, again.Body, err, grant)
		}
	})

	t.Run("an observation of a launch the attempt never bound, from another team or binding, or with bad scope evidence is refused", func(t *testing.T) {
		t.Parallel()
		_, w := fake(t, held)
		w.launches[issue+"/a-1"] = []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_1", BindingID: "b1"}}
		model, spaced := "claude-opus", "claude opus"
		at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name, number string
			observed     report.LaunchExecution
			code         int
		}{
			{"an observation of launch 2, which the attempt never bound", "2", report.LaunchExecution{BindingID: "b2", TeamRun: team, ExecutionModel: &model}, http.StatusNotFound},
			{"an observation from another team run", "1", report.LaunchExecution{BindingID: "b1", TeamRun: "team-2", ExecutionModel: &model}, http.StatusConflict},
			{"an observation under another binding", "1", report.LaunchExecution{BindingID: "b9", TeamRun: team, ExecutionModel: &model}, http.StatusConflict},
			{"scope evidence of another session", "1", report.LaunchExecution{BindingID: "b1", TeamRun: team,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses_9", Generation: 3, At: at}}, http.StatusConflict},
			{"scope evidence of a stopped scope with no generation", "1", report.LaunchExecution{BindingID: "b1", TeamRun: team,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses_1", At: at}}, http.StatusBadRequest},
			{"an observation of nothing", "1", report.LaunchExecution{BindingID: "b1", TeamRun: team}, http.StatusBadRequest},
			{"a model name with a space", "1", report.LaunchExecution{BindingID: "b1", TeamRun: team, ExecutionModel: &spaced}, http.StatusBadRequest},
		} {
			want(t, callTaskFake(t, w, http.MethodPut, launchPath(tc.number)+"/execution", tc.observed), tc.code, tc.name)
		}
		if rows := w.launchesOf(issue, "a-1"); len(rows) != 1 || rows[0].EndedAt != nil || rows[0].ScopeEndedAt != nil {
			t.Errorf("the refused observations left the launches %+v, want launch 1 with no end", rows)
		}
		if raw, _ := taskFakeChanges(t, w, issue); len(raw) != 1 {
			t.Errorf("the refused observations left the events %s, want only the filled event at 1", raw)
		}
	})

	t.Run("a rebind that names another write route is refused", func(t *testing.T) {
		t.Parallel()
		_, w := fake(t, held)
		bound := report.Binding{BindingID: "b1", TeamRun: team, ReadinessRevision: 4}
		want(t, callTaskFake(t, w, http.MethodPut, launchPath("1")+"?report_write_route=reports", bound), http.StatusOK, "the bind with the durable write route")
		want(t, callTaskFake(t, w, http.MethodPut, launchPath("1"), bound), http.StatusConflict, "the same bind with no write route")
		want(t, callTaskFake(t, w, http.MethodPut, launchPath("1")+"?report_write_route=reports", bound), http.StatusOK, "the same bind with the durable write route again")
	})

	t.Run("a launch's eligibility answers only the current bound launch and the team's daemon", func(t *testing.T) {
		t.Parallel()
		_, w := fake(t, held)
		w.launches[issue+"/a-1"] = []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_1", BindingID: "b1"}}
		ask := func(number, of, session, team, binding string) *httptest.ResponseRecorder {
			asked := httptest.NewRequest(http.MethodGet, launchPath(number)+"?task="+of, nil)
			for name, value := range map[string]string{"X-Dispatch-Task-Session": session, "X-Dispatch-Task-Team": team, "X-Dispatch-Task-Binding": binding} {
				if value != "" {
					asked.Header.Set(name, value)
				}
			}
			answered := httptest.NewRecorder()
			w.serve(answered, asked)
			return answered
		}
		eligible := ask("1", task, "ses_1", team, "b1")
		var answer report.TaskLaunchEligibility
		if err := json.Unmarshal(eligible.Body.Bytes(), &answer); err != nil || eligible.Code != http.StatusOK || !answer.Eligible {
			t.Errorf("the ask of the team's daemon for launch 1 answered %d %s (%v), want 200 and eligible", eligible.Code, eligible.Body, err)
		}
		want(t, ask("1", "reviewer", "ses_1", team, "b1"), http.StatusNotFound, "an ask of another task")
		want(t, ask("2", task, "ses_1", team, "b1"), http.StatusConflict, "an ask of launch 2, which the attempt never bound")
		want(t, ask("1", task, "ses_1", team, "b9"), http.StatusForbidden, "an ask under another binding")
		want(t, ask("1", task, "ses_1", "team-2", "b1"), http.StatusForbidden, "an ask from another team run")
		want(t, ask("1", task, "ses_9", team, "b1"), http.StatusForbidden, "an ask for another session")
		want(t, ask("1", task, "", "", ""), http.StatusForbidden, "an ask with no daemon headers")
		want(t, callTaskFake(t, w, http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+task+"/release/close",
			dispatch.TaskReleaseClose{TeamRun: team, Attempt: "a-1", ReleaseID: "r-1"}), http.StatusOK, "the close")
		want(t, ask("1", task, "ses_1", team, "b1"), http.StatusConflict, "the ask of the team's daemon for launch 1 after the close")
	})
}
