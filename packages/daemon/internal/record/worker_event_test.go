package record

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
)

func TestWorkerOutboxRowDecodesAsItsOwnLane(t *testing.T) {
	row := OutboxRow{ID: 1, Kind: OutboxKind("worker_event"), Issue: "LEGION", Payload: json.RawMessage(`{"project":"LEGION","run":"run-1","at":"2026-01-01T00:00:00Z","events":[{"kind":"end","issue":"LEGION-1","role":"implementer","session":"session-1"}]}`)}
	if _, err := DecodeOutboxPayload(row); err != nil {
		t.Fatalf("decode worker event: %v", err)
	}
	if lane := LaneOf(row.Kind); lane == "" || lane == LaneState {
		t.Fatalf("worker event lane = %q, want its own outbox lane", lane)
	}
}

func TestWorkerLaunchRequiresRelease(t *testing.T) {
	event := WorkerEvent{Project: "LEGION", Run: "run-1", At: time.Now(), Events: []workerevent.Event{{
		Kind: "launch", Issue: "LEGION-1", Role: "implementer", Session: "session-1", Start: "fresh",
	}}}
	if _, err := NewOutboxRow("LEGION", event, time.Now()); err == nil {
		t.Fatal("launch with no release was accepted")
	}
}

func TestWorkerLaunchNamesAnUnsetModelWithoutInventingOne(t *testing.T) {
	event := WorkerEvent{Project: "LEGION", Run: "run-1", At: time.Now(), Events: []workerevent.Event{{
		Kind: "launch", Issue: "LEGION-1", Role: "implementer", Session: "session-1", Release: "v1", Start: "fresh",
	}}}
	row, err := NewOutboxRow("LEGION", event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(row.Payload, &message); err != nil {
		t.Fatal(err)
	}
	if value, ok := message.Events[0]["model"]; !ok || value != "" {
		t.Fatalf("model = %v, present %t; want an explicitly unset model", value, ok)
	}
}

func TestAReleaseWithAnUnreadPodSaysSoWithoutRefusingTheRelease(t *testing.T) {
	event := WorkerEvent{Project: "LEGION", Run: "run-1", At: time.Now(), Events: []workerevent.Event{{
		Kind: "release", Issue: "LEGION-1", Role: "implementer", Session: "session-1",
	}}}
	row, err := NewOutboxRow("LEGION", event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(row.Payload, &message); err != nil {
		t.Fatal(err)
	}
	if value, ok := message.Events[0]["pod"]; !ok || value != "" {
		t.Fatalf("pod = %v, present %t; want an explicitly unread pod", value, ok)
	}
}

func TestPromptResultRetainsOutcomeInOutbox(t *testing.T) {
	now := time.Now()
	event := WorkerEvent{Project: "LEGION", Run: "run-1", At: now, Events: []workerevent.Event{{
		Kind: "prompt_result", Issue: "LEGION-1", Role: "implementer", Session: "session-1", Delivery: "delivery-1", Send: "delivery-1.a", Outcome: "refused",
	}}}
	row, err := NewOutboxRow("LEGION", event, now)
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(row.Payload, &message); err != nil {
		t.Fatal(err)
	}
	if len(message.Events) != 1 || message.Events[0]["kind"] != "prompt_result" || message.Events[0]["outcome"] != "refused" ||
		message.Events[0]["delivery"] != "delivery-1" || message.Events[0]["send"] != "delivery-1.a" {
		t.Fatalf("stored events = %+v", message.Events)
	}
	event.Events[0].Outcome = ""
	if _, err := NewOutboxRow("LEGION", event, now); err == nil {
		t.Fatal("prompt result without outcome was accepted")
	}
	event.Events[0].Outcome, event.Events[0].Delivery = "sent", ""
	if _, err := NewOutboxRow("LEGION", event, now); err == nil {
		t.Fatal("prompt result without its delivery was accepted")
	}
	event.Events[0].Delivery, event.Events[0].Send = "delivery-1", ""
	if _, err := NewOutboxRow("LEGION", event, now); err == nil {
		t.Fatal("prompt result without its send was accepted")
	}
}

func TestPromptRefusedRetainsItsReasonInOutbox(t *testing.T) {
	now := time.Now()
	event := WorkerEvent{Project: "LEGION", Run: "run-1", At: now, Events: []workerevent.Event{{
		Kind: "prompt_refused", Issue: "LEGION-1", Role: "implementer", Session: "session-1", Delivery: "delivery-1", Send: "delivery-1.a", Reason: "agent_busy",
	}}}
	row, err := NewOutboxRow("LEGION", event, now)
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(row.Payload, &message); err != nil {
		t.Fatal(err)
	}
	if len(message.Events) != 1 || message.Events[0]["kind"] != "prompt_refused" || message.Events[0]["reason"] != "agent_busy" ||
		message.Events[0]["delivery"] != "delivery-1" || message.Events[0]["send"] != "delivery-1.a" {
		t.Fatalf("stored events = %+v", message.Events)
	}
	event.Events[0].Reason = ""
	if _, err := NewOutboxRow("LEGION", event, now); err == nil {
		t.Fatal("a refused prompt without its reason was accepted")
	}
	for _, kind := range []string{"prompt", "prompt_refused"} {
		event.Events[0].Kind, event.Events[0].Reason, event.Events[0].Delivery = kind, "agent_busy", ""
		if _, err := NewOutboxRow("LEGION", event, now); err == nil {
			t.Fatalf("a %s without its delivery was accepted", kind)
		}
		event.Events[0].Delivery, event.Events[0].Send = "delivery-1", ""
		if _, err := NewOutboxRow("LEGION", event, now); err == nil {
			t.Fatalf("a %s without its send was accepted", kind)
		}
		event.Events[0].Send = "delivery-1.a"
	}
}
