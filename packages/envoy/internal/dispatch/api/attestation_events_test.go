package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// INFRA-979 plan row 75: the daemon's attestation write appends attestation.recorded, so each
// verdict a step gave reaches the event log, the bus and the event store. The test reads the
// events as JSON rather than through this package's types, so the same file builds against the
// release before this one, where the write appends none: that run is its control.

// attestationEvent is one attestation.recorded of an issue's log: its actor and its payload.
type attestationEvent struct {
	Actor   struct{ Kind, ID string } `json:"actor"`
	Payload map[string]any            `json:"payload"`
}

// attestationEvents is every attestation.recorded of issue's log, oldest first.
func attestationEvents(t *testing.T, handler http.Handler, issue string) []attestationEvent {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("read %s's events: status=%d body=%s", issue, listed.Code, listed.Body.String())
	}
	var events []attestationEvent
	for _, event := range decodeBody[[]struct {
		Type    string          `json:"type"`
		Actor   json.RawMessage `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}](t, listed) {
		if event.Type != "attestation.recorded" {
			continue
		}
		var decoded attestationEvent
		if err := json.Unmarshal(event.Actor, &decoded.Actor); err != nil {
			t.Fatalf("decode an attestation.recorded actor: %v", err)
		}
		if err := json.Unmarshal(event.Payload, &decoded.Payload); err != nil {
			t.Fatalf("decode an attestation.recorded payload: %v", err)
		}
		events = append(events, decoded)
	}
	return events
}

// The daemon's write of an attestation appends exactly one attestation.recorded on the issue, its
// actor the daemon's session and its payload the attestation's key and the fact the write set. The
// same write again, which sets nothing, appends none, and so does a write of a lower attempt; a
// later attempt's different fact appends one more, carrying that attempt's verdict. A write with no
// report carries report null.
func TestAnAttestationWriteAppendsOneEventEachTimeItSetsTheFact(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "Attested work")
	step := uuid.NewString()
	body := attestationBody(daemonSessionOf("LEG"), step, "pass")

	put := func(what string, body map[string]any) {
		t.Helper()
		if written := putAttestationAt(t, handler, "/api/v2", issue, "1/a/c/1", body); written.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", what, written.Code, written.Body.String())
		}
	}
	put("the first write", body)
	events := attestationEvents(t, handler, issue)
	if len(events) != 1 {
		t.Fatalf("the first write appended %d attestation.recorded, want 1", len(events))
	}
	want := map[string]any{
		"generation": float64(1), "task": "a", "attester": "c", "place": float64(1), "step": step,
		"entry": float64(1), "attempt": float64(1), "source_head": hexOf("a"), "read_head": hexOf("c"),
		"verdict": "pass", "report": body["report"],
	}
	if got := events[0]; got.Actor.Kind != "session" || got.Actor.ID != "legion-daemon:LEG" || !sameJSON(got.Payload, want) {
		t.Fatalf("the event is %+v, want the daemon's session and payload %v", got, want)
	}

	put("the same write again", body)
	lower := attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "fail")
	lower["attempt"] = 0
	put("a write of a lower attempt", lower)
	if events := attestationEvents(t, handler, issue); len(events) != 1 {
		t.Fatalf("a write that sets nothing appended: the log holds %d attestation.recorded, want 1", len(events))
	}

	later := attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "fail")
	later["attempt"] = 2
	delete(later, "report")
	put("a later attempt's write", later)
	events = attestationEvents(t, handler, issue)
	if len(events) != 2 {
		t.Fatalf("the later attempt's write: the log holds %d attestation.recorded, want 2", len(events))
	}
	if last := events[1].Payload; last["attempt"] != float64(2) || last["verdict"] != "fail" || last["step"] != later["step"] {
		t.Fatalf("the later attempt's event carries %v, want attempt 2, verdict fail and its step", last)
	} else if report, held := last["report"]; !held || report != nil {
		t.Fatalf("a write with no report carries report %v (present %t), want null", report, held)
	}
}

// sameJSON reports whether got holds exactly the members of want, each equal.
func sameJSON(got, want map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for name, value := range want {
		if held, ok := got[name]; !ok || held != value {
			return false
		}
	}
	return true
}
