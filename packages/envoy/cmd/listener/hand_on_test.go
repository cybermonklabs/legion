package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestHandOnProjectsAMarkedSendByTheSessionsRules(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_hand_on"
	edited, number := time.UnixMicro(1766837000000001).UTC(), 2
	frame := func(send markedSend, change func(item *contracts.Envelope)) []byte {
		t.Helper()
		item := markedFrameFor(t, sessionID, send)
		if change != nil {
			change(&item)
		}
		return marshalListenerEnvelope(t, item)
	}
	retry := markedSend{target: "session:" + sessionID, mode: "btw", attempt: 2, retry: true, number: &number, version: &edited}
	retried := retry.delivery(t)
	cardPayload := payloadJSON(t, markedCommentEvent("PRIV"))
	broken := func(item *contracts.Envelope) {
		delivery := markedSend{target: "session:" + sessionID, mode: "btw"}.delivery(t)
		delivery.EventID = "dispatch-comment:v1:e30"
		item.Payload = markedPayload(t, "PRIV", delivery)
	}
	copied := func(sends any) func(item *contracts.Envelope) {
		return func(item *contracts.Envelope) {
			event := map[string]any{}
			if err := json.Unmarshal([]byte(cardPayload), &event); err != nil {
				t.Fatal(err)
			}
			if sends != nil {
				event["comment_sends"] = sends
			}
			item.EventID, item.DedupeKey, item.Payload = "dispatch-41", "envoy.role.forward.dispatch-41", payloadJSON(t, event)
		}
	}
	for _, row := range []struct {
		name    string
		data    []byte
		rules   []string
		eventID string
		key     string
		payload string
		card    bool
		refused bool
	}{
		{name: "first steer, comment-once", data: frame(markedSend{mode: "steer"}, nil), rules: []string{"a-later-rule", "comment-once"}},
		{name: "first btw, comment-once", data: frame(markedSend{mode: "btw"}, nil), rules: []string{"comment-once"}},
		{name: "Retry, comment-once", data: frame(retry, nil), rules: []string{"comment-once"}},
		{name: "first steer", data: frame(markedSend{mode: "steer"}, nil), eventID: "dispatch-41", key: "dispatch-41"},
		{name: "first aside, a rule that is not this one", data: frame(markedSend{mode: "aside"}, nil), rules: []string{"comment-once-more"}, eventID: "dispatch-41", key: "dispatch-41"},
		{name: "first btw", data: frame(markedSend{mode: "btw"}, nil), eventID: "dispatch-41", key: "dispatch-41", payload: cardPayload, card: true},
		{name: "a moved first btw", data: frame(markedSend{mode: "btw"}, func(item *contracts.Envelope) {
			item.DedupeKey = "publish.takeover.0123456789abcdef0123456789abcdef"
		}), eventID: "dispatch-41", key: "dispatch-41", payload: cardPayload, card: true},
		{name: "Retry in btw", data: frame(retry, nil), eventID: retried.EventID, key: retried.RetryKey},
		{name: "a copy that names its sends", data: frame(markedSend{mode: "steer"}, copied([]any{})), eventID: "dispatch-41", key: "dispatch-41"},
		{name: "a copy that names none", data: frame(markedSend{mode: "steer"}, copied(nil))},
		{name: "an unmarked mention", data: frame(markedSend{mode: "btw"}, func(item *contracts.Envelope) {
			item.Payload = markedPayload(t, "PRIV", contracts.DispatchCommentDelivery{Attempt: 1, Mode: "btw", CommentID: markedComment, Target: "session:" + sessionID})
		})},
		{name: "a session's frame with the marks", data: frame(markedSend{mode: "btw"}, func(item *contracts.Envelope) { item.Source = "agent" })},
		{name: "a broken mark", data: frame(markedSend{mode: "btw"}, broken), refused: true},
		{name: "no JSON", data: []byte("not json")},
	} {
		stored := bytes.Clone(row.data)
		got, err := handOn(row.data, row.rules)
		if (err != nil) != row.refused {
			t.Errorf("%s: handOn error = %v, want one %t", row.name, err, row.refused)
		}
		if !bytes.Equal(row.data, stored) {
			t.Errorf("%s: handOn changed the stored bytes", row.name)
		}
		if got.card != row.card {
			t.Errorf("%s: handed on as a card = %t, want %t", row.name, got.card, row.card)
		}
		if row.eventID == "" {
			if !bytes.Equal(got.data, stored) {
				t.Errorf("%s: handed on as %s, want the stored bytes", row.name, got.data)
			}
			continue
		}
		var want, handed contracts.Envelope
		if err := json.Unmarshal(stored, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(got.data, &handed); err != nil {
			t.Errorf("%s: handed on as %s: %v", row.name, got.data, err)
			continue
		}
		want.EventID, want.DedupeKey = row.eventID, row.key
		if row.payload != "" {
			want.Payload = row.payload
		}
		if payloadJSON(t, handed) != payloadJSON(t, want) {
			t.Errorf("%s: handed on as %s, want %s", row.name, payloadJSON(t, handed), payloadJSON(t, want))
		}
	}
}

func TestAReportNamesTheAttemptAsTheStoredFrameDoes(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_reporting"
	marked := markedFrameFor(t, "ses_replaced", markedSend{mode: "btw", attempt: 3})
	unmarked := marked
	unmarked.EventID = "main-event"
	unmarked.Payload = markedPayload(t, "PRIV", contracts.DispatchCommentDelivery{Attempt: 2, Mode: "steer", CommentID: markedComment, Target: "role:reviewer"})
	var direct contracts.Envelope
	if err := json.Unmarshal(sent(t, apiEvent("", "message.created", message("", "Look at the build.", "session:"+payloadSession)),
		map[string]any{"attempt": 4, "mode": "aside"}, "m-1:aside", ""), &direct); err != nil {
		t.Fatal(err)
	}
	topic := marked
	topic.Payload = payloadJSON(t, markedCommentEvent("PRIV"))
	sessions := marked
	sessions.Source = "agent"
	twice := marked
	twice.Payload = `{"event":` + payloadJSON(t, markedCommentEvent("PRIV")) + `,"delivery":{"attempt":1,"mode":"btw","comment_id":"a","COMMENT_ID":"b","target":"session:ses_s"}}`
	noAttempt := marked
	noAttempt.Payload = markedPayload(t, "PRIV", map[string]any{"mode": "btw", "comment_id": markedComment, "target": "session:ses_s"})
	comment := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: markedComment}
	for _, row := range []struct {
		name string
		item contracts.Envelope
		want *listenerwire.DeliveryReport
	}{
		{"a marked send to a session that this one replaced", marked, &listenerwire.DeliveryReport{SessionID: sessionID, Post: comment,
			Target: "session:ses_replaced", Attempt: 3, Mode: "btw", EventID: marked.EventID}},
		{"an unmarked mention of a role", unmarked, &listenerwire.DeliveryReport{SessionID: sessionID, Post: comment,
			Target: "role:reviewer", Attempt: 2, Mode: "steer", EventID: "main-event"}},
		{"a message", direct, &listenerwire.DeliveryReport{SessionID: sessionID, Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: messageID},
			Target: "session:" + payloadSession, Attempt: 4, Mode: "aside", EventID: direct.EventID}},
		{"a frame of the topic", topic, nil},
		{"a session's frame with the marks", sessions, nil},
		{"a frame that names its comment twice", twice, nil},
		{"a frame that names no attempt", noAttempt, nil},
	} {
		got, named := deliveryAttemptOf(sessionID, marshalListenerEnvelope(t, row.item))
		if named != (row.want != nil) || (named && got != *row.want) {
			t.Errorf("%s: deliveryAttemptOf = %+v, %t; want %+v", row.name, got, named, row.want)
		}
	}
}
