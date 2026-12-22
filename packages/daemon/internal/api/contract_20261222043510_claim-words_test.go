package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The test rows of the claim-words entry: a state whose claim views stand in each state a claim
// is stored in, so a fixture body carries each word at both claim views' `state` and `inTurn` on
// each view; the key the band takes, written into the narrowing state; and an agent actions'
// answer of a claim stored in each state, so a fixture body of that answer carries each word.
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

// wordOfStoredState is the claim word a reader at or above the claim-words entry reads for each
// state a claim is stored in, written out here rather than read from the code under test.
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

// claimWordsServed is the four words, the only values a reader at or above the entry is served.
var claimWordsServed = []string{"queued", "starting", "running", "failed to start"}

// claimWordsIssue is the issue every claim of this file is on.
const claimWordsIssue = "LEGION-208"

// claimWordsClaim is a claim of claimWordsIssue in role, stored in state.
func claimWordsClaim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	token, _ := claim.NewToken("legion", claimWordsIssue, role)
	return supervise.Claim{Token: token, Issue: claimWordsIssue, Role: role, State: state, Session: "ses_" + string(role)}
}

// claimWordsState is a state whose claimWordsIssue shows its architect and its implementer, each
// stored in state, as the daemon's state source builds the two views (ClaimViewOf).
func claimWordsState(state supervise.ClaimState) State {
	architect := ClaimViewOf(claimWordsClaim(claim.RoleArchitect, state))
	return State{Issues: map[string]Issue{claimWordsIssue: {
		Key: claimWordsIssue, Phase: phase.Implementing, Architect: &architect,
		Workers: map[claim.Role]PhaseView{
			claim.RoleImplementer: {Claim: ClaimViewOf(claimWordsClaim(claim.RoleImplementer, state))},
		},
	}}}
}

// claimWordsEveryState is a state of one issue per state a claim can be stored in, `WORDS-<n>` in
// the order of the states' names, each showing its architect and its implementer stored in that
// state.
func claimWordsEveryState() State {
	state := State{Issues: map[string]Issue{}}
	for n, stored := range slices.Sorted(maps.Keys(wordOfStoredState)) {
		issue := claimWordsState(stored).Issues[claimWordsIssue]
		issue.Key = fmt.Sprintf("WORDS-%d", n+1)
		state.Issues[issue.Key] = issue
	}
	return state
}

// claimViewsOf is the architect's and the implementer's claim view of claimWordsIssue in body, an
// issue's record or a whole state (the full view or the observed one), by their names.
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

// wantClaimView holds one served claim view to what a reader at contract reads of a claim stored
// in stored: at or above the entry its word and `inTurn`, true for a turn under way alone; below
// it the stored state, as every release before the entry served it, and no `inTurn`.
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

// Every claim surface serves a claim stored in each of the eight states a claim can be in as one
// of the four claim words from the claim-words entry on, with `inTurn` beside the word on each
// claim view, and below the entry exactly the stored state it served before: the state route, its
// observed view and the issue record (each claim view, ClaimViewOf), the operator's claim view
// (operatorView), which no contract shapes, and the agent actions' answer (agentActionAnswer).
//
// The control: the eight states are read from the supervise package's source (claimStates), so a
// state added there is a state this test reads; and every state but queued is served something
// else at the entry than below it, so a surface that served one form to every contract fails one
// of the two rows.
func TestEveryClaimSurfaceServesTheClaimWordsFromTheEntryAndTheStoredStateBelowIt(t *testing.T) {
	states := claimStates(t)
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

// observedStating is the observed view (`GET /legion/v1/state?view=observed`) on handler, asked
// from outside every pod stating contract.
func observedStating(t *testing.T, handler http.Handler, contract int) []byte {
	t.Helper()
	recorder := asked(t, handler, "192.0.2.1:41000", "/legion/v1/state?view=observed", contract)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the observed view at %d answered %d: %s", contract, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

// jsonBytes is value marshalled.
func jsonBytes(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return encoded
}

// The state lane serves a row's claim change at the claim-words entry as the claim's word and its
// inTurn, each only where it moved, and below the entry as the row holds it, the stored states. A
// move inside one word that leaves inTurn as it was (ready to idle) is no change at the entry and
// the row's change below it; a move across words (launching to ready) is a change of the word
// alone; a turn's end (working to idle) is a change of inTurn alone; a claim's first row (no row
// to queued) is both, from null. A change of another field stays as it is at every contract.
//
// The control: below the entry every row comes back as it was written, so a serving that mapped
// at every contract fails that row, and one that mapped at none fails every row at the entry.
func TestTheStateLaneServesAClaimsWordAndInTurnFromTheEntryAndTheStoredStateBelowIt(t *testing.T) {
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
		// Rows the release before queued, in states this release does not have.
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
