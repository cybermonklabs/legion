package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  planMovesContract,
		states: func(*testing.T) []State { return []State{planMovesState()} },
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
	}}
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
