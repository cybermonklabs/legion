package delivery

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/listenerwire"
)

func removalMail(eventID string, topics ...string) listenerwire.Envelope {
	event, _ := json.Marshal(map[string]any{
		"type": "subscription.removed", "actor": map[string]any{"kind": "user", "id": "person@example.com"},
		"payload": map[string]any{"session_id": session, "topics": topics},
	})
	return listenerwire.Envelope{EventID: eventID, Source: "dispatch", Topic: "notifications.dispatch.session." + session, DedupeKey: "dispatch." + eventID, IssuedAt: 1_799_999_000_000, Payload: string(event)}
}

func shownByID(t *testing.T, shown []abi.Message, id string) abi.Message {
	t.Helper()
	for _, m := range shown {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("no message %q among %+v", id, shown)
	return abi.Message{}
}

func TestAGapNoticeIsQuiet(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1", GapKey: &listenerwire.GapKey{StreamID: "stream-1", Sequence: 4}}})
	if notice := shownByID(t, r.sink.messages(), "envoy-gap:stream-1:4"); !notice.Quiet {
		t.Fatalf("the gap notice is not quiet: %+v", notice)
	}
}

func TestAnEndedSubscriptionIsQuietAndOtherCardsAreNot(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.receive(frameOf("stream-1", 1, "r1", removalMail("removal-1", "notifications.dispatch.issue.INFRA.>")))
	r.receive(frameOf("stream-1", 2, "r2", dispatchMail("event-2", "dispatch.delivery-2")))
	r.receive(frameOf("stream-1", 3, "r3", agentMail("event-3")))
	shown := r.sink.messages()
	if removal := shownByID(t, shown, "removal-1"); !removal.Quiet {
		t.Fatalf("the card of an ended subscription is not quiet: %+v", removal)
	}
	for _, id := range []string{"event-2", "event-3"} {
		if other := shownByID(t, shown, id); other.Quiet {
			t.Fatalf("the card %s is quiet: %+v", id, other)
		}
	}
}

func TestTheInboxRowsKeepTheSocketsJSON(t *testing.T) {
	fields := agentsocket.Message{ID: "m1", At: "2027-01-02T00:00:00Z", From: "agent:sender-1", Topic: "notifications.agent.x", Text: "hello", State: "waiting"}
	want, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	plain := abi.Message{ID: fields.ID, At: fields.At, From: fields.From, Topic: fields.Topic, Text: fields.Text, State: fields.State}
	carded := plain
	carded.Quiet, carded.Urgency, carded.ExpectsReply = true, "high", listenerwire.ExpectsReplyRequired
	carded.ReplyWith = &abi.ReplyHint{Tool: "envoy_send", Args: []abi.ReplyArg{{Name: "session_id", Value: "sender-1"}}}
	for _, row := range []abi.Message{plain, carded} {
		got, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("the inbox row of %+v is %s; the socket's message is %s", row, got, want)
		}
	}
	r := newRig(t, &memStore{}).start()
	r.receive(frameOf("stream-1", 1, "r1", removalMail("removal-1", "notifications.dispatch.issue.INFRA.>")))
	if !shownByID(t, r.sink.messages(), "removal-1").Quiet {
		t.Fatal("the inbox check needs a quiet message")
	}
	rows, err := json.Marshal(r.engine.Recent(10))
	if err != nil {
		t.Fatal(err)
	}
	var read []map[string]any
	if err := json.Unmarshal(rows, &read); err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 {
		t.Fatalf("inbox = %s; want the one quiet card", rows)
	}
	if _, named := read[0]["quiet"]; named || len(read[0]) != 6 {
		t.Fatalf("an inbox row has other members than the socket's message: %s", rows)
	}
}
