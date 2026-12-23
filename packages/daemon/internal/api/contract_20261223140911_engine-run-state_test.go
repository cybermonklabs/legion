package api

import (
	"encoding/json"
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
		wire, err := json.Marshal(stateFor(s, contract, contract, nil).Issues[key])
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
	current, legacy := encode(version), encode(version-1)
	if string(current["runEpoch"]) != "3" || legacy["runEpoch"] != nil {
		t.Errorf("current epoch %s and legacy epoch %s, want 3 and absent", current["runEpoch"], legacy["runEpoch"])
	}
	for _, key := range []string{"generation", "ancestry", "pullRequest", "check"} {
		if current[key] != nil || legacy[key] == nil {
			t.Errorf("%s: current %s, legacy %s; want absence only for the current contract", key, current[key], legacy[key])
		}
	}
}
