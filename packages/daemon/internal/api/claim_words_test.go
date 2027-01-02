package api

import (
	"encoding/json"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"testing"
)

var wordOfStoredState = map[supervise.ClaimState]string{
	supervise.StateQueued:        "queued",
	supervise.StateLaunching:     "starting",
	supervise.StateShimConnected: "starting",
	supervise.StateRegistered:    "starting",
	supervise.StateReady:         "running",
	supervise.StateWorking:       "running",
	supervise.StateIdle:          "running",
	supervise.StateFailed:        "failed to start",
	supervise.StateExhausted:     "exhausted",
}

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

func wantClaimView(t *testing.T, where string, view map[string]any, stored supervise.ClaimState) {
	t.Helper()
	if got, _ := view["state"].(string); got != wordOfStoredState[stored] {
		t.Errorf("%s: state %q, want %q", where, got, wordOfStoredState[stored])
	}
	if inTurn := view["inTurn"]; inTurn != (stored == supervise.StateWorking) {
		t.Errorf("%s: inTurn %v, want %t", where, inTurn, stored == supervise.StateWorking)
	}
}

func TestEveryClaimSurfaceServesTheClaimWords(t *testing.T) {
	t.Parallel()
	states := claimStates(t)
	if len(states) != len(wordOfStoredState) {
		t.Fatalf("read the claim states %q from the supervise package, want the %d this test names a word for", states, len(wordOfStoredState))
	}
	for _, stored := range states {
		t.Run(string(stored), func(t *testing.T) {
			state := claimWordsState(stored)
			opts := stateOptions(state, podClaims())
			opts.State = fakeSource{state: state, observed: state, claims: podClaims()}
			handler := NewServer("127.0.0.1", 8437, opts).Handler
			const remote = "192.0.2.1:41000"
			for route, views := range map[string]map[string]map[string]any{
				"the state route":   claimViewsOf(t, stateAsked(t, handler, remote), true),
				"the observed view": claimViewsOf(t, asked(t, handler, remote, "/legion/v1/state?view=observed").Body.Bytes(), true),
				"the issue record":  claimViewsOf(t, recordOf(t, handler, remote, claimWordsIssue), false),
			} {
				for role, view := range views {
					wantClaimView(t, route+"'s "+role, view, stored)
				}
			}
			worker := claimWordsClaim(claim.RoleImplementer, stored)
			if got := agentActionAnswer(worker, "").State; got != wordOfStoredState[stored] {
				t.Errorf("the agent actions' answer: state %q, want %q", got, wordOfStoredState[stored])
			}
			encoded, err := json.Marshal(operatorView(worker, supervise.StepRecord{}))
			if err != nil {
				t.Fatal(err)
			}
			var operator map[string]any
			if err := json.Unmarshal(encoded, &operator); err != nil {
				t.Fatal(err)
			}
			wantClaimView(t, "the operator's claim view", operator, stored)
		})
	}
}

func TestTheStateLaneServesAClaimsWordAndInTurn(t *testing.T) {
	t.Parallel()
	claimMove := func(old, moved string) stateevent.FieldChange {
		return stateevent.FieldChange{Field: stateevent.FieldClaim, Role: claim.RoleImplementer, Old: json.RawMessage(old), New: json.RawMessage(moved)}
	}
	inTurnMove := func(old, moved string) stateevent.FieldChange {
		return stateevent.FieldChange{Field: stateevent.FieldInTurn, Role: claim.RoleImplementer, Old: json.RawMessage(old), New: json.RawMessage(moved)}
	}
	phaseMove := stateevent.FieldChange{Field: stateevent.FieldPhase, Old: stateevent.Null, New: json.RawMessage(`"unrecorded"`)}
	for _, tc := range []struct {
		name string
		row  []stateevent.FieldChange
		want []stateevent.FieldChange
	}{
		{name: "a move inside one word", row: []stateevent.FieldChange{claimMove(`"ready"`, `"idle"`)},
			want: []stateevent.FieldChange{}},
		{name: "a move across words", row: []stateevent.FieldChange{claimMove(`"launching"`, `"ready"`)},
			want: []stateevent.FieldChange{claimMove(`"starting"`, `"running"`)}},
		{name: "a turn's end", row: []stateevent.FieldChange{claimMove(`"working"`, `"idle"`)},
			want: []stateevent.FieldChange{inTurnMove(`true`, `false`)}},
		{name: "a claim's first row beside its issue's phase", row: []stateevent.FieldChange{phaseMove, claimMove(`null`, `"queued"`)},
			want: []stateevent.FieldChange{phaseMove, claimMove(`null`, `"queued"`), inTurnMove(`null`, `false`)}},
		{name: "a failure", row: []stateevent.FieldChange{claimMove(`"registered"`, `"failed"`)},
			want: []stateevent.FieldChange{claimMove(`"starting"`, `"failed to start"`)}},
		{name: "a legacy suspension", row: []stateevent.FieldChange{claimMove(`"working"`, `"suspended"`)},
			want: []stateevent.FieldChange{claimMove(`"running"`, `"queued"`), inTurnMove(`true`, `false`)}},
		{name: "a legacy retirement", row: []stateevent.FieldChange{claimMove(`"idle"`, `"retired"`)},
			want: []stateevent.FieldChange{claimMove(`"running"`, `"queued"`)}},
		{name: "a legacy uncertain launch", row: []stateevent.FieldChange{claimMove(`"launching"`, `"launch_uncertain"`)},
			want: []stateevent.FieldChange{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served, err := StateChanges(tc.row)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(served)
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("the row is served %s, want %s", got, want)
			}
		})
	}
}
