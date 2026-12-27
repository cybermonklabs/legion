package bus_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	streamedComment = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"
	streamedTarget  = "session:ses_a"
	streamedSubject = "notifications.agent.ses_a"
	streamedKey     = "agent.ses_a." + streamedComment + ":" + streamedTarget + ":btw"
)

func streamedSend(mode string) markedCommentSend {
	return markedCommentSend{comment: streamedComment, target: streamedTarget, attempt: 1, mode: mode, event: 41}
}

func streamedEnvelope(t *testing.T, source, key, eventID string, delivery contracts.DispatchCommentDelivery) contracts.Envelope {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"event":    map[string]any{"id": 41, "type": "comment.created", "payload": map[string]any{"id": streamedComment}},
		"delivery": delivery,
	})
	if err != nil {
		t.Fatal(err)
	}
	return contracts.Envelope{EventID: eventID, Source: source, Topic: streamedSubject, DedupeKey: key,
		IssuedAt: contracts.NowMillis(), PayloadSummary: "a mention", Payload: string(payload), TraceID: "trace-" + eventID}
}

func streamedID(tuple string) string { return commentTupleUnder("dispatch-send:v1:", tuple) }

func TestAMarkedSendIsNamedByItsCommentTargetAndModeOnEveryKeyPath(t *testing.T) {
	t.Parallel()
	edited, number := time.UnixMicro(1766837000000001), 2
	const steer = `["` + streamedComment + `","session:ses_a","steer"]`
	numbered := streamedSend("steer")
	numbered.attempt, numbered.retry, numbered.number, numbered.version = 3, true, &number, &edited
	later := streamedSend("steer")
	later.attempt, later.version = 4, &edited
	for _, row := range []struct {
		name, key string
		send      markedCommentSend
		want      string
	}{
		{"a direct send under the comment's first key", streamedKey, streamedSend("steer"), "agent.ses_a." + streamedID(steer)},
		{"the same send in btw", streamedKey, streamedSend("btw"), "agent.ses_a." + streamedID(`["`+streamedComment+`","session:ses_a","btw"]`)},
		{"a later try with an edited text", streamedKey, later, "agent.ses_a." + streamedID(steer)},
		{"a send under a message's key", "agent.ses_a." + streamedComment + ":steer", streamedSend("steer"), "agent.ses_a." + streamedID(steer)},
		{"a role forward", "envoy.role.forward.publish." + streamedComment + ":role:reviewer:btw", streamedSend("steer"), "envoy.role.forward.publish." + streamedID(steer)},
		{"a moved copy, whose key does not name the comment", "publish.takeover.0123456789abcdef0123456789abcdef", streamedSend("steer"),
			"publish.takeover.0123456789abcdef0123456789abcdef." + streamedID(steer)},
		{"a Retry with a number", streamedKey, numbered, "agent.ses_a." + streamedID(`["`+streamedComment+`","session:ses_a","steer",2,"1766837000000001"]`)},
	} {
		item := streamedEnvelope(t, "dispatch", row.key, "event-1", row.send.delivery(t))
		if got := bus.MsgIDKey(item).String(); got != row.want {
			t.Errorf("%s: MsgIDKey = %q, want %q", row.name, got, row.want)
		}
		if got, want := bus.KeyedMsgID(item, streamedSubject), row.want+":"+streamedSubject; got != want {
			t.Errorf("%s: KeyedMsgID = %q, want %q", row.name, got, want)
		}
		if got, want := bus.StoredMsgID(item), row.want+":"+streamedSubject; got != want {
			t.Errorf("%s: StoredMsgID = %q, want %q", row.name, got, want)
		}
		if item.DedupeKey != row.key {
			t.Errorf("%s: the envelope's key is now %q, want main's %q", row.name, item.DedupeKey, row.key)
		}
	}
}

func TestOnlyAWholeMarkFromDispatchChangesAStreamID(t *testing.T) {
	t.Parallel()
	marked := streamedSend("steer").delivery(t)
	partial := marked
	partial.EventKey = ""
	foreign := marked
	foreign.EventID = streamedSend("btw").delivery(t).EventID
	copied := streamedEnvelope(t, "dispatch", "dispatch-41", "dispatch-41", marked)
	copied.Payload = `{"id":41,"type":"comment.created","payload":{"id":"` + streamedComment + `","body":"\"delivery\""},"comment_sends":[{"attempt":1,"mode":"steer","comment_id":"` +
		streamedComment + `","target":"session:ses_a","event_key":"dispatch-41"}]}`
	for _, row := range []struct {
		name string
		item contracts.Envelope
		want string
	}{
		{"an unmarked Dispatch send", streamedEnvelope(t, "dispatch", streamedKey, "event-1", contracts.DispatchCommentDelivery{
			Attempt: 1, Mode: "steer", CommentID: streamedComment, Target: streamedTarget}), streamedKey},
		{"a Dispatch send whose mark has no event key", streamedEnvelope(t, "dispatch", streamedKey, "event-1", partial), streamedKey},
		{"a Dispatch send whose event id is another mode's", streamedEnvelope(t, "dispatch", streamedKey, "event-1", foreign), streamedKey},
		{"a copy that names a send", copied, "dispatch-41"},
		{"a session's own frame with the marks", streamedEnvelope(t, "agent", streamedKey, "event-1", marked), "envoy.caller." + streamedKey},
	} {
		if got := bus.MsgIDKey(row.item).String(); got != row.want {
			t.Errorf("%s: MsgIDKey = %q, want main's %q", row.name, got, row.want)
		}
	}
}

func TestTheStreamKeepsTwoModesOfOneMentionAndDropsARepeatOfEach(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	for _, step := range []struct {
		eventID, mode string
		duplicate     bool
	}{
		{"first-btw", "btw", false},
		{"a-steer", "steer", false},
		{"again-btw", "btw", true},
		{"again-steer", "steer", true},
	} {
		item := streamedEnvelope(t, "dispatch", streamedKey, step.eventID, streamedSend(step.mode).delivery(t))
		ack, err := client.PublishAckWithin(testwait.Context(t), item)
		if err != nil {
			t.Fatalf("publish %s: %v", step.eventID, err)
		}
		if ack.Duplicate != step.duplicate {
			t.Errorf("%s: the stream answered Duplicate == %t, want %t", step.eventID, ack.Duplicate, step.duplicate)
		}
	}
}
