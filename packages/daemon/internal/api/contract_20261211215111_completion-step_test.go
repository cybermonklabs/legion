package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The entry's shape rows carry every nested phase through both answer shapes. They reuse the
// completion-phase states and completionShapeRecords's claimed-record scope; stored-run
// provenance is exercised separately by TestTheClaimedRecordNamesOnlyTheStepRunningAgainBesideTheMerge.
// The carry row lets the common narrowing test require this band's own diagnostic.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  completionStepContract,
		states: func(*testing.T) []State { return []State{completionStepStates()} },
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				issue := issues[keys[0]]
				issue.CompletionStep = &CompletionStep{Task: "a", Position: 2, Phase: phase.Testing}
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

func completionStepStates() State {
	state := completionPhaseStates()
	for key, issue := range state.Issues {
		switch issue.CompletionPhase {
		case "testing", "reviewing", "step":
			issue.CompletionStep = &CompletionStep{Task: "a", Position: 2, Phase: issue.CompletionPhase}
			issue.Phase = phase.Merging
			state.Issues[key] = issue
		default:
			delete(state.Issues, key)
		}
	}
	return state
}

func wantCompletionStep(t *testing.T, body map[string]json.RawMessage, want *CompletionStep) {
	t.Helper()
	value, present := body["completionStep"]
	if want == nil {
		if present {
			t.Fatalf("completionStep = %s, want the whole key absent", value)
		}
		return
	}
	var got CompletionStep
	if err := json.Unmarshal(value, &got); err != nil || got != *want {
		t.Fatalf("completionStep = %s, want task %s step %d in %s (decode: %v)", value, want.Task, want.Position, want.Phase, err)
	}
}

// Fault: a run again beside the merge reads the merger's standing, or no task descriptor; an
// ended run, an unclaimed record or an older strict reader must still receive none.
// Controls in server.go's describeCompletion:
// old: if position.besideMerge { ; new: if false {
// fails with "completionStep = , want task a step 2 in testing".
// old: if position.besideMerge { ; new: if true {
// fails in ended run with "completionStep = ... want the whole key absent".
// Control in this entry's withoutCompletionStep:
// old: issue.CompletionStep = nil ; new: _ = issue.CompletionStep
// fails in older reader with "completionStep = ... want the whole key absent".
func TestTheClaimedRecordNamesOnlyTheStepRunningAgainBesideTheMerge(t *testing.T) {
	const key = "LEGION-208"
	h := newHarness(t)
	rerunning, old := seedRunBesideMerge(t, h, key)
	h.launchAs(key, key, claim.RoleTester, rerunning)
	h.launchAs(key, key, claim.RoleTester, old)
	noRun, _ := h.launch(key, claim.RoleReviewer)
	source := completionRecordSource{
		fakeSource: fakeSource{state: State{Issues: map[string]Issue{
			key: {Key: key, Generation: 1, Phase: phase.Merging, Tree: key},
		}}},
		claims: h.store, key: key,
	}
	handler := NewServer("127.0.0.1", 0, Options{
		Project: testProject, Record: record.NewStore(), StateTransactions: h.store.Pool(), State: source,
	}).Handler
	want := &CompletionStep{Task: "a", Position: 2, Phase: phase.Testing}

	for _, row := range []struct {
		name     string
		token    claim.Token
		contract int
		step     *CompletionStep
		phase    string
	}{
		{name: "running again", token: rerunning, contract: DaemonAPIVersion(), step: want, phase: "testing"},
		{name: "ended run", token: old, contract: DaemonAPIVersion(), phase: "testing"},
		{name: "no run", token: noRun, contract: DaemonAPIVersion()},
		{name: "older reader", token: rerunning, contract: entryNumber(completionStepContract) - 1, phase: "testing"},
		{name: "at the entry", token: rerunning, contract: entryNumber(completionStepContract), step: want, phase: "testing"},
		{name: "unclaimed", contract: DaemonAPIVersion()},
		{name: "unknown claim", token: "legion-legion-legion-208-tester-3", contract: DaemonAPIVersion()},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := recordNaming(t, handler, "192.0.2.1:1", key, row.token, row.contract)
			wantCompletionStep(t, body, row.step)
			wantCompletionPhase(t, body, row.phase)
			if string(body["phase"]) != `"merging"` {
				t.Fatalf("record phase = %s, want the issue's merging standing unchanged", body["phase"])
			}
		})
	}
	// Narrowing an old read cannot change the next current answer.
	current := recordNaming(t, handler, "192.0.2.1:1", key, rerunning, DaemonAPIVersion())
	wantCompletionStep(t, current, want)
	var global struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(stateAsked(t, handler, "192.0.2.1:1"), &global); err != nil {
		t.Fatal(err)
	}
	if _, found := global.Issues[key]; !found {
		t.Fatal("the global state omitted the issue: this case proves nothing")
	}
	wantCompletionStep(t, global.Issues[key], nil)
}

// Fault: stripping the new object damages the source or the independent completion metadata.
// Control in withoutCompletionStep:
// old: issue.CompletionStep = nil ; new: issue.CompletionStep.Phase = ""
// fails with "completionStep band damaged its source or other completion metadata".
func TestTheCompletionStepBandLeavesItsSourceAndOtherMetadataUntouched(t *testing.T) {
	for _, at := range []phase.Phase{"testing", "reviewing", "step"} {
		t.Run(string(at), func(t *testing.T) {
			step := &CompletionStep{Task: "a", Position: 2, Phase: at}
			source := Issue{CompletionStep: step, CompletionPhase: at, CompletionRetroReport: new(false)}
			narrowed, moved := withoutCompletionStep(source)
			if !moved || narrowed.CompletionStep != nil || source.CompletionStep != step || step.Phase != at ||
				narrowed.CompletionPhase != source.CompletionPhase || narrowed.CompletionRetroReport != source.CompletionRetroReport {
				t.Fatal("completionStep band damaged its source or other completion metadata")
			}
			if _, moved := withoutCompletionStep(narrowed); moved {
				t.Fatal("completionStep band reports a change when the key is already absent")
			}
		})
	}
}
