package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  goalCheckContract,
		states: func(*testing.T) []State { return []State{goalCheckState()} },
		carry: func(state State) State {
			fixture := goalCheckState()
			state.Settings.GoalCheckIntervalMinutes = fixture.Settings.GoalCheckIntervalMinutes
			state.Issues = maps.Clone(state.Issues)
			if root, ok := state.Issues["LEGION-208"]; ok {
				root.Goal = fixture.Issues["LEGION-208"].Goal
				state.Issues["LEGION-208"] = root
			}
			return state
		},
	})
}

func goalCheckState() State {
	opened := time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)
	return State{
		Settings: Settings{GoalCheckIntervalMinutes: 60},
		Issues: map[string]Issue{
			"LEGION-208": {Key: "LEGION-208", Tree: "LEGION-208", Generation: 2,
				Phase: phase.Implementing, Status: "in_progress",
				Goal: &GoalView{OpenedAt: opened, NextCheckAt: opened.Add(time.Hour)}},
		},
	}
}

func TestGoalCheckContractNarrowsStateAndRecord(t *testing.T) {
	t.Parallel()
	const operator = "192.0.2.1:41000"
	const goal = `{"openedAt":"2026-11-28T08:00:00Z","nextCheckAt":"2026-11-28T09:00:00Z"}`
	const root = "LEGION-208"
	entry := entryNumber(goalCheckContract)
	type issueWire struct {
		Key  string          `json:"key"`
		Goal json.RawMessage `json:"goal"`
	}
	for _, tc := range []struct {
		name, remote string
		stated, pod  int
		wantGoal     string
		wantInterval string
	}{
		{"stated older contract", operator, entry - 1, entry, "", ""},
		{"unstated caller from a pod with a pre-floor claim", statePodAddr + ":41000", 0, shapedAnswersContract - 1, goal, "60"},
		{"entry contract", operator, entry, entry - 1, goal, "60"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, goalCheckState(), podClaims(tc.pod))
			var state struct {
				Issues   map[string]issueWire `json:"issues"`
				Settings struct {
					Interval json.RawMessage `json:"goal_check_interval_minutes"`
				} `json:"settings"`
			}
			if err := json.Unmarshal(stateStating(t, handler, tc.remote, tc.stated), &state); err != nil {
				t.Fatal(err)
			}
			if got := state.Issues[root]; got.Key != root || string(got.Goal) != tc.wantGoal {
				t.Errorf("state: issue %q goal %s, want issue %s goal %q", got.Key, got.Goal, root, tc.wantGoal)
			}
			if got := string(state.Settings.Interval); got != tc.wantInterval {
				t.Errorf("state: settings.goal_check_interval_minutes = %q, want %q", got, tc.wantInterval)
			}

			response := asked(t, handler, tc.remote, "/legion/v1/issues/"+root+"/record", tc.stated)
			if response.Code != http.StatusOK {
				t.Fatalf("record returned %d: %s", response.Code, response.Body)
			}
			var record issueWire
			if err := json.Unmarshal(response.Body.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			if record.Key != root || string(record.Goal) != tc.wantGoal {
				t.Errorf("record: issue %q goal %s, want issue %s goal %q", record.Key, record.Goal, root, tc.wantGoal)
			}
		})
	}
}
