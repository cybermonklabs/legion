package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  planMovesContract,
		states: func(*testing.T) []State { return []State{planMovesState()} },
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerRefusal: {roots: typesOf(GoalTasksRefusal{}), bodies: []any{planMovesRefusal()}},
			}
		},
		carry: func(state State) State {
			state.Issues = maps.Clone(state.Issues)
			fixture := planMovesState().Issues["LEGION-208"]
			if issue, ok := state.Issues["LEGION-208"]; ok {
				issue.Plan = fixture.Plan
				if len(issue.Tasks) == 0 {
					issue.Tasks = fixture.Tasks
				} else {
					issue.Tasks = slices.Clone(issue.Tasks)
					issue.Tasks[0].LastMovedAt = fixture.Tasks[0].LastMovedAt
					issue.Tasks[0].WorkerState = fixture.Tasks[0].WorkerState
					issue.Tasks[0].WorkerInTurn = fixture.Tasks[0].WorkerInTurn
				}
				state.Issues["LEGION-208"] = issue
			}
			return state
		},
	})
}

func planMovesState() State {
	moved := time.Date(2026, 11, 20, 11, 5, 0, 0, time.UTC)
	return State{Issues: map[string]Issue{
		"LEGION-208": {Key: "LEGION-208", Tree: "LEGION-208", Generation: 2, Phase: phase.Reviewing, Status: "needs_review",
			Plan:  &PlanView{Document: "plan-doc", Version: 7, Source: "owner"},
			Tasks: []TaskView{{ID: "a", Needs: []string{}, State: "running", LastMovedAt: &moved, WorkerState: string(ClaimRunning), WorkerInTurn: new(true)}}},
		// An issue imported into Dispatch's task workflow that Dispatch selects no plan for, as the goal
		// view shows it.
		"LEGION-209": {Key: "LEGION-209", Tree: "LEGION-208", Generation: 1, Phase: phase.Implementing, Status: "in_progress",
			NoPlanSelected: true},
	}}
}

func planMovesRefusal() GoalTasksRefusal {
	return GoalTasksRefusal{Error: goalTasksUnavailable,
		Reason: "Dispatch selected a step-based plan for LEGION-209, an issue imported into Dispatch's task workflow"}
}

// TestACallerBelowPlanMovesGetsNeitherNoPlanSelectedNorTheGoalRefusalsReason: the goal view's
// `noPlanSelected` and the reason its refusal gives are served from the plan-moves entry on; a
// caller below it is served the issue without the mark and the bare refusal it reads already.
func TestACallerBelowPlanMovesGetsNeitherNoPlanSelectedNorTheGoalRefusalsReason(t *testing.T) {
	const key, operator = "LEGION-209", "192.0.2.1:41000"
	entry := entryNumber(planMovesContract)
	for _, tc := range []struct {
		name     string
		contract int
		want     bool
	}{
		{name: "one below", contract: entry - 1},
		{name: "at entry", contract: entry, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, planMovesState(), podClaims(entry))
			var state struct {
				Issues map[string]json.RawMessage `json:"issues"`
			}
			if err := json.Unmarshal(stateStating(t, handler, operator, tc.contract), &state); err != nil {
				t.Fatal(err)
			}
			response := asked(t, handler, operator, "/legion/v1/issues/"+key+"/record", tc.contract)
			if response.Code != http.StatusOK {
				t.Fatalf("issue record status %d: %s", response.Code, response.Body)
			}
			for what, data := range map[string][]byte{"state": state.Issues[key], "record": response.Body.Bytes()} {
				var issue struct {
					Key            string          `json:"key"`
					NoPlanSelected json.RawMessage `json:"noPlanSelected"`
				}
				if err := json.Unmarshal(data, &issue); err != nil {
					t.Fatal(err)
				}
				if issue.Key != key {
					t.Fatalf("the %s names the issue %q, want %s; this proves nothing: %s", what, issue.Key, key, data)
				}
				if want := map[bool]string{false: "", true: "true"}[tc.want]; string(issue.NoPlanSelected) != want {
					t.Errorf("the %s served to a caller at %d carries noPlanSelected %q, want %q: %s", what, tc.contract, issue.NoPlanSelected, want, data)
				}
			}
			served, _ := shapeAnswer(AnswerRefusal, planMovesRefusal(), tc.contract, tc.contract)
			encoded, err := json.Marshal(served)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"error":"goal task state unavailable"}`
			if tc.want {
				want = `{"error":"goal task state unavailable","reason":"Dispatch selected a step-based plan for LEGION-209, an issue imported into Dispatch's task workflow"}`
			}
			if string(encoded) != want {
				t.Errorf("the goal refusal served to a caller at %d = %s, want %s", tc.contract, encoded, want)
			}
		})
	}
}

func TestACallerBelowPlanMovesGetsNeitherKey(t *testing.T) {
	const key, operator = "LEGION-208", "192.0.2.1:41000"
	entry := entryNumber(planMovesContract)
	for _, tc := range []struct {
		name     string
		contract int
		want     bool
	}{
		{name: "one below", contract: entry - 1},
		{name: "at entry", contract: entry, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, planMovesState(), podClaims(entry))
			var state struct {
				Issues map[string]json.RawMessage `json:"issues"`
			}
			if err := json.Unmarshal(stateStating(t, handler, operator, tc.contract), &state); err != nil {
				t.Fatal(err)
			}
			checkPlanMovesWire(t, state.Issues[key], tc.want)
			response := asked(t, handler, operator, "/legion/v1/issues/"+key+"/record", tc.contract)
			if response.Code != http.StatusOK {
				t.Fatalf("issue record status %d: %s", response.Code, response.Body)
			}
			checkPlanMovesWire(t, response.Body.Bytes(), tc.want)
		})
	}
}

func checkPlanMovesWire(t *testing.T, data []byte, want bool) {
	t.Helper()
	var issue struct {
		Plan  json.RawMessage `json:"plan"`
		Tasks []struct {
			ID           string          `json:"id"`
			LastMovedAt  json.RawMessage `json:"lastMovedAt"`
			WorkerState  json.RawMessage `json:"workerState"`
			WorkerInTurn json.RawMessage `json:"workerInTurn"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(data, &issue); err != nil {
		t.Fatal(err)
	}
	if len(issue.Tasks) != 1 || issue.Tasks[0].ID != "a" {
		t.Fatalf("task was not preserved: %s", data)
	}
	task := issue.Tasks[0]
	if want {
		if string(issue.Plan) != `{"document":"plan-doc","version":7,"source":"owner"}` ||
			string(task.LastMovedAt) != `"2026-11-20T11:05:00Z"` || string(task.WorkerState) != `"running"` ||
			string(task.WorkerInTurn) != `true` {
			t.Fatalf("state did not carry the plan and task's movement and claim state: %s", data)
		}
	} else if len(issue.Plan)+len(task.LastMovedAt)+len(task.WorkerState)+len(task.WorkerInTurn) != 0 {
		t.Fatalf("older caller received plan-moves fields: %s", data)
	}
}
