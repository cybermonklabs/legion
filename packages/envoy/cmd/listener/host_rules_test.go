package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func registrationWithRules(t *testing.T, sessionID, epoch string, rules []string) string {
	t.Helper()
	body := map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": epoch}}
	if rules != nil {
		body["host_rules"] = rules
	}
	return payloadJSON(t, body)
}

func shownHostRules(t *testing.T, handler http.Handler, path, sessionID string) ([]string, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	requireStatus(t, recorder, http.StatusOK, "GET "+path)
	raw := bytes.TrimSpace(recorder.Body.Bytes())
	if len(raw) > 0 && raw[0] == '{' {
		raw = slices.Concat([]byte("["), raw, []byte("]"))
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode GET %s: %v: %s", path, err, raw)
	}
	for _, row := range rows {
		if jsonText(row["session_id"]) != sessionID {
			continue
		}
		var rules []string
		shown := row["host_rules"] != nil
		if shown {
			if err := json.Unmarshal(row["host_rules"], &rules); err != nil {
				t.Fatalf("decode host_rules of %s: %v", sessionID, err)
			}
		}
		return rules, shown
	}
	t.Fatalf("GET %s does not list %s: %s", path, sessionID, raw)
	return nil, false
}

func TestASessionIsListedWithTheHostRulesOfItsLastRegistration(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_host_rules"
	for _, step := range []struct {
		name  string
		rules []string
	}{
		{"a host with the rules", []string{"comment-once"}},
		{"the same request again", []string{"comment-once"}},
		{"a host with a rule more", []string{"comment-once", "a-later-rule"}},
		{"an older host, which states none", nil},
		{"the older host's heartbeat", nil},
		{"a host with the rules again", []string{"comment-once"}},
	} {
		rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", step.rules))
		for _, path := range []string{"/v1/sessions", "/v1/registry/" + sessionID} {
			got, shown := shownHostRules(t, rig.mux, path, sessionID)
			if !slices.Equal(got, step.rules) || shown != (step.rules != nil) {
				t.Errorf("after %s, GET %s shows host_rules %v (present %t), want %v", step.name, path, got, shown, step.rules)
			}
		}
	}
}

func markedFrameFor(t *testing.T, sessionID string, send markedSend) contracts.Envelope {
	t.Helper()
	send.target = "session:" + sessionID
	delivery := send.delivery(t)
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "agent."+sessionID+"."+markedMention(send.target))
	item.Source, item.EventID, item.Payload = "dispatch", delivery.EventID, markedPayload(t, "PRIV", delivery)
	return item
}

func (rig *relayRig) storeMarked(t *testing.T, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.PublishAckWithin(t.Context(), item)
	if err != nil || ack.Duplicate {
		t.Fatalf("store %s: %+v, %v; want a new frame", item.EventID, ack, err)
	}
	return ack.Sequence
}

func requireStoredWhole(t *testing.T, rig *relayRig, seq uint64, item contracts.Envelope) {
	t.Helper()
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the stored frame at %d: %v", seq, err)
	}
	if want := marshalListenerEnvelope(t, item); !bytes.Equal(stored.Data, want) {
		t.Errorf("the stream now holds %s, want the frame as Dispatch sent it %s", stored.Data, want)
	}
}

func TestAMarkedSendIsHandedOnByTheRulesTheSessionRegistered(t *testing.T) {
	t.Parallel()
	edited, number := time.UnixMicro(1766837000000001), 2
	for _, row := range []struct {
		name  string
		send  markedSend
		older func(delivery contracts.DispatchCommentDelivery) (eventID, key string)
	}{
		{"a first steer", markedSend{mode: "steer"}, func(delivery contracts.DispatchCommentDelivery) (string, string) {
			return "dispatch-41", "dispatch-41"
		}},
		{"a first aside with an edited text", markedSend{mode: "aside", version: &edited}, func(delivery contracts.DispatchCommentDelivery) (string, string) {
			return "dispatch-41", "dispatch-41"
		}},
		{"a person's Retry", markedSend{mode: "steer", attempt: 2, retry: true, number: &number, version: &edited}, func(delivery contracts.DispatchCommentDelivery) (string, string) {
			return delivery.EventID, delivery.RetryKey
		}},
		{"a person's Retry in btw", markedSend{mode: "btw", attempt: 2, retry: true}, func(delivery contracts.DispatchCommentDelivery) (string, string) {
			return delivery.EventID, delivery.RetryKey
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t)
			const current, old = "ses_current_host", "ses_older_host"
			currentHost := startSessionStandIn(t, rig.url, current, answerDone)
			oldHost := startSessionStandIn(t, rig.url, old, answerDone)
			rig.subscribe(t, registrationWithRules(t, current, "epoch-1", []string{"comment-once"}))
			rig.subscribe(t, registrationWithRules(t, old, "epoch-1", nil))

			forCurrent, forOld := markedFrameFor(t, current, row.send), markedFrameFor(t, old, row.send)
			currentSeq, oldSeq := rig.storeMarked(t, forCurrent), rig.storeMarked(t, forOld)
			if frame := currentHost.receive(t, 1)[0]; !bytes.Equal(frame.msg.Data, marshalListenerEnvelope(t, forCurrent)) {
				t.Errorf("a host with comment-once is handed %s, want the stored bytes", frame.msg.Data)
			}
			frame := oldHost.receive(t, 1)[0]
			send := row.send
			send.target = "session:" + old
			eventID, key := row.older(send.delivery(t))
			want := forOld
			want.EventID, want.DedupeKey = eventID, key
			if payloadJSON(t, frame.item) != payloadJSON(t, want) {
				t.Errorf("an older host is handed %s, want %s", payloadJSON(t, frame.item), payloadJSON(t, want))
			}
			awaitAcked(t, rig.consumers, current, currentSeq)
			awaitAcked(t, rig.consumers, old, oldSeq)
			requireStoredWhole(t, rig, currentSeq, forCurrent)
			requireStoredWhole(t, rig, oldSeq, forOld)
		})
	}
}

func TestAFirstBtwIsAnOrdinaryCardOnAnOlderHost(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_btw_card"
	host := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	edited := time.UnixMicro(1766837000000001).UTC()
	event := markedCommentEvent("PRIV")
	payload := map[string]any{}
	if err := json.Unmarshal([]byte(payloadJSON(t, event.Payload)), &payload); err != nil {
		t.Fatal(err)
	}
	payload["edited_at"] = edited
	event.Payload = payload
	item := markedFrameFor(t, sessionID, markedSend{mode: "btw", version: &edited})
	delivery := markedSend{target: "session:" + sessionID, mode: "btw", version: &edited}.delivery(t)
	item.Payload = payloadJSON(t, map[string]any{"event": event, "delivery": delivery})
	seq := rig.storeMarked(t, item)

	frame := host.receive(t, 1)[0]
	want := item
	want.EventID, want.DedupeKey, want.Payload = "dispatch-41", "dispatch-41", payloadJSON(t, event)
	if payloadJSON(t, frame.item) != payloadJSON(t, want) {
		t.Errorf("an older host is handed %s, want the event's card %s", payloadJSON(t, frame.item), payloadJSON(t, want))
	}
	awaitAcked(t, rig.consumers, sessionID, seq)
	requireStoredWhole(t, rig, seq, item)
}

func TestAFrameThatComesAgainFollowsTheRulesRegisteredSince(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.nakDelay = time.Millisecond
	rig.relays.setOwned(true)
	const sessionID = "ses_rules_change"
	host := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", []string{"comment-once"}))
	item := markedFrameFor(t, sessionID, markedSend{mode: "steer"})
	seq := rig.storeMarked(t, item)
	first := host.receive(t, 1)[0]
	if first.item.EventID != item.EventID || first.item.DedupeKey != item.DedupeKey {
		t.Fatalf("the host with the rules is handed event %q under %q, want the stored frame's", first.item.EventID, first.item.DedupeKey)
	}

	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	host.reply(first, bus.RelayReplyNak)
	again := host.receive(t, 1)[0]
	if again.seq != seq || again.item.EventID != "dispatch-41" || again.item.DedupeKey != "dispatch-41" {
		t.Errorf("sequence %d comes again as event %q under %q, want the event's own id and key dispatch-41", again.seq, again.item.EventID, again.item.DedupeKey)
	}
	host.reply(again, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, seq)
}

func TestAnUnmarkedFrameIsHandedOnAsStoredToEveryHost(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_unmarked"
	host := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	marked := markedFrameFor(t, sessionID, markedSend{mode: "btw"})
	unmarked := marked
	unmarked.EventID = "main-event"
	unmarked.Payload = markedPayload(t, "PRIV", contracts.DispatchCommentDelivery{Attempt: 1, Mode: "btw", CommentID: markedComment, Target: "session:" + sessionID})
	sessions := marked
	sessions.EventID, sessions.Source, sessions.SourceSession = "session-event", "agent", "ses_sender"
	broken := marked
	broken.EventID, broken.DedupeKey = "broken-event", "agent."+sessionID+".broken"
	whole := markedSend{target: "session:" + sessionID, mode: "btw"}.delivery(t)
	whole.EventID = "dispatch-comment:v1:e30"
	broken.Payload = markedPayload(t, "PRIV", whole)

	var last uint64
	for _, item := range []contracts.Envelope{unmarked, sessions, broken} {
		last = rig.storeMarked(t, item)
		if frame := host.receive(t, 1)[0]; !bytes.Equal(frame.msg.Data, marshalListenerEnvelope(t, item)) {
			t.Errorf("%s is handed on as %s, want the stored bytes", item.EventID, frame.msg.Data)
		}
	}
	awaitAcked(t, rig.consumers, sessionID, last)
}

func TestARoleCopyThatNamesItsSendsHasTheEventsKeyOnAnOlderHost(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const current, old = "ses_copy_current", "ses_copy_older"
	currentHost := startSessionStandIn(t, rig.url, current, answerDone)
	oldHost := startSessionStandIn(t, rig.url, old, answerDone)
	rig.subscribe(t, registrationWithRules(t, current, "epoch-1", []string{"comment-once"}))
	rig.subscribe(t, registrationWithRules(t, old, "epoch-1", nil))
	copied := func(sessionID string) contracts.Envelope {
		var item contracts.Envelope
		event := map[string]any{}
		if err := json.Unmarshal(routed(t, markedCommentEvent("PRIV"), contracts.LegacyAgentSubject(sessionID), "envoy.role.forward.dispatch-41"), &item); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatal(err)
		}
		event["comment_sends"] = []any{}
		item.Payload = payloadJSON(t, event)
		return item
	}
	forCurrent, forOld := copied(current), copied(old)
	rig.storeMarked(t, forCurrent)
	rig.storeMarked(t, forOld)
	if frame := currentHost.receive(t, 1)[0]; !bytes.Equal(frame.msg.Data, marshalListenerEnvelope(t, forCurrent)) {
		t.Errorf("a host with comment-once is handed %s, want the stored copy", frame.msg.Data)
	}
	want := forOld
	want.DedupeKey = "dispatch-41"
	if frame := oldHost.receive(t, 1)[0]; payloadJSON(t, frame.item) != payloadJSON(t, want) {
		t.Errorf("an older host is handed %s, want the copy under its event's key %s", payloadJSON(t, frame.item), payloadJSON(t, want))
	}
}
