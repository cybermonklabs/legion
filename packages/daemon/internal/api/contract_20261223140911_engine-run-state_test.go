package api

import (
	"encoding/json"
	"strconv"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: engineRunStateContract,
		states: func(*testing.T) []State {
			return []State{withEngineRunStateFixture(stateWithEngineAttempt(State{}))}
		},
		carry: withEngineRunStateFixture,
	})
}

func withEngineRunStateFixture(state State) State {
	if state.Issues == nil {
		state.Issues = map[string]Issue{"LEGION-208": {Key: "LEGION-208", Phase: Unrecorded}}
	}
	for key, issue := range state.Issues {
		issue.RunEpoch = new(int64(3))
		state.Issues[key] = issue
		break
	}
	if len(state.EngineAttempts) != 0 {
		state.EngineAttempts[0].RunEpoch = new(int64(3))
		state.EngineAttempts[0].Cause = "process_lost"
	}
	return state
}

func TestStateSeparatesDaemonRunFromDispatchFacts(t *testing.T) {
	const key = "LEGION-208"
	s := State{Issues: map[string]Issue{key: {
		Key: key, Generation: 8, RunEpoch: new(int64(3)), Ancestry: []string{"LEGION-1"},
		PullRequest: &PullRequestView{}, Check: &CheckView{},
	}}}
	encode := func(contract int) map[string]json.RawMessage {
		t.Helper()
		shaped, _ := shapeAnswer(AnswerState, s, contract, contract)
		wire, err := json.Marshal(shaped.(State).Issues[key])
		if err != nil {
			t.Fatal(err)
		}
		var issue map[string]json.RawMessage
		if err := json.Unmarshal(wire, &issue); err != nil {
			t.Fatal(err)
		}
		return issue
	}
	version := entryNumber(engineRunStateContract)
	current, legacy := encode(DaemonAPIVersion()), encode(version-1)
	if string(current["runEpoch"]) != "3" || legacy["runEpoch"] != nil {
		t.Errorf("current epoch %s and legacy epoch %s, want 3 and absent", current["runEpoch"], legacy["runEpoch"])
	}
	for _, key := range []string{"generation", "ancestry", "pullRequest", "check"} {
		if current[key] != nil || legacy[key] == nil {
			t.Errorf("%s: current %s, legacy %s; want absence only for the current contract", key, current[key], legacy[key])
		}
	}
}

func TestCurrentStateShapingDoesNotAllocateAnIssueMap(t *testing.T) {
	state := State{Issues: make(map[string]Issue, 24)}
	for n := range 24 {
		key := "LEGION-" + strconv.Itoa(n+1)
		state.Issues[key] = Issue{Key: key, Generation: 8, RunEpoch: new(int64(3))}
	}
	version := DaemonAPIVersion()
	allocations := func(input State) float64 {
		var shaped State
		got := testing.AllocsPerRun(20, func() {
			var took tookOff
			shaped = stateFor(input, version, version, &took)
		})
		if len(shaped.Issues) != len(input.Issues) {
			t.Fatalf("current shaping returned %d issues, want %d", len(shaped.Issues), len(input.Issues))
		}
		return got
	}
	withoutIssues, withIssues := allocations(State{}), allocations(state)
	if withIssues != withoutIssues {
		t.Fatalf("current shaping allocated %.0f times for %d issues, want %.0f as for no issues",
			withIssues, len(state.Issues), withoutIssues)
	}
}
