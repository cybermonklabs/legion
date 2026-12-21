package api

import (
	"encoding/json"
	"testing"
	"time"
)

// withRetiredP0BoundStandIns writes into admission, a decoded admission block of this daemon's own
// body, the two keys a caller at or above p0BoundContract and below retiredP0BoundContract is
// served in their place (withRetiredP0Bound): `p0Holders` 0, and `p0Bound` with no bound in force
// or configured. It writes no `live`, which the tests that call it read from a state with no stored
// change of the retired bound.
func withRetiredP0BoundStandIns(admission map[string]any) {
	admission["p0Holders"] = float64(0)
	admission["p0Bound"] = map[string]any{"bound": nil, "configured": nil}
}

// TestACallerBelowTheRetiringEntryIsServedTheP0StandIns: a caller of this daemon's own contract,
// such as Dispatch's whole read, which states none from an address no claim's pod names, is served
// no `admission.p0Holders` and no `admission.p0Bound`, since no P0 holder stands apart and no bound
// is in force. A reader at the P0 start's entry states that contract in pluginContractHeader, as
// every build from shapedAnswersContract on does (podContracts leaves their claims out), and is
// served both, as it requires: `p0Holders` 0, a null bound in force and configured, and as `live`
// the value the project's newest stored change left standing, which the state source read
// (store.LegacyP0BoundLiveTx and LegacyP0BoundLiveViewOf) and which no body of this daemon's own carries.
func TestACallerBelowTheRetiringEntryIsServedTheP0StandIns(t *testing.T) {
	state := populatedState(t)
	stored := &P0BoundLiveView{Bound: new(3), SetBy: PauseActorView{Kind: "controller", Session: "ses_controller"},
		SetAt: time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC), Reason: "Four P0 issues at once"}
	state.Admission.LegacyP0BoundLive = stored
	handler := stateServer(t, state, podClaims(entryNumber(p0BoundContract)))
	admissionServed := func(remote string, contract int) map[string]json.RawMessage {
		t.Helper()
		var body struct {
			Admission map[string]json.RawMessage `json:"admission"`
		}
		if err := json.Unmarshal(stateStating(t, handler, remote, contract), &body); err != nil {
			t.Fatalf("decode the state served %s at contract %d: %v", remote, contract, err)
		}
		return body.Admission
	}

	own := admissionServed("192.0.2.1:41000", 0)
	for _, key := range []string{"p0Holders", "p0Bound"} {
		if raw, carried := own[key]; carried {
			t.Errorf("a caller in no pod stating no contract is served admission.%s %s, want none at this daemon's own contract", key, raw)
		}
	}

	below := admissionServed(statePodAddr+":41000", entryNumber(p0BoundContract))
	if raw := string(below["p0Holders"]); raw != "0" {
		t.Errorf("a reader stating the P0 start's entry is served admission.p0Holders %q, want 0: no holder stands outside the ceiling", raw)
	}
	var bound P0BoundView
	raw, carried := below["p0Bound"]
	if !carried {
		t.Fatal("a reader stating the P0 start's entry is served no admission.p0Bound, which its reader requires")
	}
	if err := json.Unmarshal(raw, &bound); err != nil {
		t.Fatalf("decode admission.p0Bound %s: %v", raw, err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("decode admission.p0Bound %s: %v", raw, err)
	}
	if string(keys["bound"]) != "null" || string(keys["configured"]) != "null" {
		t.Errorf("admission.p0Bound is %s, want a null bound and a null configured one: no bound is in force or configured", raw)
	}
	if bound.Live == nil || bound.Live.Bound == nil || *bound.Live.Bound != 3 || bound.Live.SetBy != stored.SetBy ||
		!bound.Live.SetAt.Equal(stored.SetAt) || bound.Live.Reason != stored.Reason {
		t.Errorf("admission.p0Bound.live is %+v, want the stored change %+v", bound.Live, stored)
	}
}
