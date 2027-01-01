package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  claimWordsContract,
		states: func(*testing.T) []State { return []State{claimWordsEveryState()} },
		carry: func(state State) State {
			for key, issue := range state.Issues {
				changed, _ := withEachClaimView(issue, func(view ClaimView) ClaimView {
					view.InTurn = new(InTurn(view.stored))
					return view
				})
				state.Issues[key] = changed
			}
			return state
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			bodies := []any{}
			for _, stored := range slices.Sorted(maps.Keys(wordOfStoredState)) {
				bodies = append(bodies, agentActionAnswer(claimWordsClaim(claim.RoleImplementer, stored), ""))
			}
			return map[AnswerID]answerFixture{AnswerAgentAction: {bodies: bodies}}
		},
	})
}

var wordOfStoredState = map[supervise.ClaimState]string{
	supervise.StateQueued:        "queued",
	supervise.StateLaunching:     "starting",
	supervise.StateShimConnected: "starting",
	supervise.StateRegistered:    "starting",
	supervise.StateReady:         "running",
	supervise.StateWorking:       "running",
	supervise.StateIdle:          "running",
	supervise.StateFailed:        "failed to start",
}

var claimWordsServed = []string{"queued", "starting", "running", "failed to start"}

const claimWordsIssue = "LEGION-208"

func claimWordsClaim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	token, _ := claim.NewToken("legion", claimWordsIssue, role)
	return supervise.Claim{Token: token, Issue: claimWordsIssue, Role: role, State: state, Session: "ses_" + string(role)}
}

func claimWordsState(state supervise.ClaimState) State {
	architect := ClaimViewOf(claimWordsClaim(claim.RoleArchitect, state))
	return State{Issues: map[string]Issue{claimWordsIssue: {
		Key: claimWordsIssue, Phase: phase.Implementing, Architect: &architect,
		Workers: map[claim.Role]PhaseView{
			claim.RoleImplementer: {Claim: ClaimViewOf(claimWordsClaim(claim.RoleImplementer, state))},
		},
	}}}
}

func claimWordsEveryState() State {
	state := State{Issues: map[string]Issue{}}
	for n, stored := range slices.Sorted(maps.Keys(wordOfStoredState)) {
		issue := claimWordsState(stored).Issues[claimWordsIssue]
		issue.Key = fmt.Sprintf("WORDS-%d", n+1)
		state.Issues[issue.Key] = issue
	}
	return state
}

func claimViewsOf(t *testing.T, body []byte, whole bool) map[string]map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if whole {
		issues, _ := object["issues"].(map[string]any)
		object, _ = issues[claimWordsIssue].(map[string]any)
	}
	architect, _ := object["architect"].(map[string]any)
	workers, _ := object["workers"].(map[string]any)
	implementer, _ := workers[string(claim.RoleImplementer)].(map[string]any)
	worker, _ := implementer["claim"].(map[string]any)
	if architect == nil || worker == nil {
		t.Fatalf("%s carries no architect's or implementer's claim view of %s: this proves nothing", body, claimWordsIssue)
	}
	return map[string]map[string]any{"architect": architect, "implementer": worker}
}

func wantClaimView(t *testing.T, where string, view map[string]any, stored supervise.ClaimState, contract int) {
	t.Helper()
	got, _ := view["state"].(string)
	inTurn, carried := view["inTurn"]
	if contract < entryNumber(claimWordsContract) {
		if got != string(stored) || carried {
			t.Errorf("%s at %d below the entry: state %q, inTurn %v (carried %t); want %q and no inTurn", where, contract, got, inTurn, carried, stored)
		}
		return
	}
	if !slices.Contains(claimWordsServed, got) || got != wordOfStoredState[stored] {
		t.Errorf("%s at %d: state %q, want %q, one of %q", where, contract, got, wordOfStoredState[stored], claimWordsServed)
	}
	if inTurn != (stored == supervise.StateWorking) {
		t.Errorf("%s at %d: inTurn %v (carried %t), want %t", where, contract, inTurn, carried, stored == supervise.StateWorking)
	}
}

func TestEveryClaimSurfaceServesTheClaimWordsFromTheEntryAndTheStoredStateBelowIt(t *testing.T) {
	t.Parallel()
	// A later entry's state is served by that entry's own test: exhausted by claims-exhausted
	// (contract_20261231051937_claims-exhausted_test.go), which no architect reaches.
	states := slices.DeleteFunc(claimStates(t), func(state supervise.ClaimState) bool { return state == supervise.StateExhausted })
	if len(states) != len(wordOfStoredState) {
		t.Fatalf("read the claim states %q from the supervise package, want the %d this test names a word for", states, len(wordOfStoredState))
	}
	entry := entryNumber(claimWordsContract)
	contracts := []int{entry - 1, entry, DaemonAPIVersion()}
	for _, stored := range states {
		if _, named := wordOfStoredState[stored]; !named {
			t.Fatalf("a claim can be %s, which this test names no word for", stored)
		}
		t.Run(string(stored), func(t *testing.T) {
			state := claimWordsState(stored)
			opts := stateOptions(state, podClaims(0))
			opts.State = fakeSource{state: state, observed: state, claims: podClaims(0)}
			handler := NewServer("127.0.0.1", 8437, opts).Handler
			for _, contract := range contracts {
				for route, body := range map[string][]byte{
					"the state route":   stateStating(t, handler, "192.0.2.1:41000", contract),
					"the observed view": observedStating(t, handler, contract),
				} {
					for role, view := range claimViewsOf(t, body, true) {
						wantClaimView(t, fmt.Sprintf("%s's %s", route, role), view, stored, contract)
					}
				}
				for role, view := range claimViewsOf(t, recordOf(t, handler, "192.0.2.1:41000", claimWordsIssue, contract), false) {
					wantClaimView(t, "the issue record's "+role, view, stored, contract)
				}
				shaped, _ := shapeAnswer(AnswerAgentAction, agentActionAnswer(claimWordsClaim(claim.RoleImplementer, stored), ""), contract, contract)
				var action map[string]any
				if err := json.Unmarshal(jsonBytes(t, shaped), &action); err != nil {
					t.Fatal(err)
				}
				want := string(stored)
				if contract >= entry {
					want = wordOfStoredState[stored]
				}
				if got, _ := action["state"].(string); got != want || (contract >= entry && !slices.Contains(claimWordsServed, got)) {
					t.Errorf("the agent actions' answer at %d: state %q, want %q", contract, got, want)
				}
				if _, carried := action["inTurn"]; carried {
					t.Errorf("the agent actions' answer at %d carries inTurn, which is no key of that answer", contract)
				}
			}
			var operator map[string]any
			if err := json.Unmarshal(jsonBytes(t, operatorView(claimWordsClaim(claim.RoleImplementer, stored), supervise.StepRecord{})), &operator); err != nil {
				t.Fatal(err)
			}
			wantClaimView(t, "the operator's claim view", operator, stored, DaemonAPIVersion())
		})
	}
}

func observedStating(t *testing.T, handler http.Handler, contract int) []byte {
	t.Helper()
	recorder := asked(t, handler, "192.0.2.1:41000", "/legion/v1/state?view=observed", contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the observed view at %d answered %d: %s", contract, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

func jsonBytes(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return encoded
}

func TestTheStateLaneServesAClaimsWordAndInTurnFromTheEntryAndTheStoredStateBelowIt(t *testing.T) {
	t.Parallel()
	claimMove := func(old, moved string) stateevent.FieldChange {
		return stateevent.FieldChange{Field: stateevent.FieldClaim, Role: claim.RoleImplementer, Old: json.RawMessage(old), New: json.RawMessage(moved)}
	}
	inTurnMove := func(old, moved string) stateevent.FieldChange {
		return stateevent.FieldChange{Field: stateevent.FieldInTurn, Role: claim.RoleImplementer, Old: json.RawMessage(old), New: json.RawMessage(moved)}
	}
	phaseMove := stateevent.FieldChange{Field: stateevent.FieldPhase, Old: stateevent.Null, New: json.RawMessage(`"unrecorded"`)}
	entry := entryNumber(claimWordsContract)
	for _, tc := range []struct {
		name    string
		row     []stateevent.FieldChange
		atEntry []stateevent.FieldChange
	}{
		{name: "a move inside one word", row: []stateevent.FieldChange{claimMove(`"ready"`, `"idle"`)},
			atEntry: []stateevent.FieldChange{}},
		{name: "a move across words", row: []stateevent.FieldChange{claimMove(`"launching"`, `"ready"`)},
			atEntry: []stateevent.FieldChange{claimMove(`"starting"`, `"running"`)}},
		{name: "a turn's end", row: []stateevent.FieldChange{claimMove(`"working"`, `"idle"`)},
			atEntry: []stateevent.FieldChange{inTurnMove(`true`, `false`)}},
		{name: "a claim's first row beside its issue's phase", row: []stateevent.FieldChange{phaseMove, claimMove(`null`, `"queued"`)},
			atEntry: []stateevent.FieldChange{phaseMove, claimMove(`null`, `"queued"`), inTurnMove(`null`, `false`)}},
		{name: "a failure", row: []stateevent.FieldChange{claimMove(`"registered"`, `"failed"`)},
			atEntry: []stateevent.FieldChange{claimMove(`"starting"`, `"failed to start"`)}},
		{name: "a legacy suspension", row: []stateevent.FieldChange{claimMove(`"working"`, `"suspended"`)},
			atEntry: []stateevent.FieldChange{claimMove(`"running"`, `"queued"`), inTurnMove(`true`, `false`)}},
		{name: "a legacy retirement", row: []stateevent.FieldChange{claimMove(`"idle"`, `"retired"`)},
			atEntry: []stateevent.FieldChange{claimMove(`"running"`, `"queued"`)}},
		{name: "a legacy uncertain launch", row: []stateevent.FieldChange{claimMove(`"launching"`, `"launch_uncertain"`)},
			atEntry: []stateevent.FieldChange{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, contract := range []int{entry - 1, entry, DaemonAPIVersion()} {
				served, err := StateChangesAt(tc.row, contract)
				if err != nil {
					t.Fatalf("at %d: %v", contract, err)
				}
				want := tc.atEntry
				if contract < entry {
					want = tc.row
				}
				if got, wanted := jsonOf(t, served), jsonOf(t, want); got != wanted {
					t.Errorf("at %d the row %s is served %s, want %s", contract, jsonOf(t, tc.row), got, wanted)
				}
			}
		})
	}
}
