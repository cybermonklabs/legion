package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const markedComment = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"

type markedSend struct {
	target, mode string
	attempt      int
	retry        bool
	number       *int
	version      *time.Time
}

func (s markedSend) delivery(t *testing.T) contracts.DispatchCommentDelivery {
	t.Helper()
	made, err := model.CommentDeliveryMembers(markedComment, s.target, max(s.attempt, 1), s.mode, &model.Event{ID: 41}, s.retry, s.number, s.version)
	if err != nil {
		t.Fatalf("the members of %+v: %v", s, err)
	}
	return made
}

func markedCommentEvent(project string) model.Event {
	event := issueEvent(project, "comment.created", comment(project+"-1", "@ses please look"))
	payload := event.Payload.(model.CommentEventPayload)
	payload.ID = markedComment
	event.Payload = payload
	return event
}

func markedPayload(t *testing.T, project string, delivery any) string {
	t.Helper()
	return payloadJSON(t, map[string]any{"event": markedCommentEvent(project), "delivery": delivery})
}

func markedID(tuple string) string {
	return "dispatch-send:v1:" + base64.RawURLEncoding.EncodeToString([]byte(tuple))
}

func markedMention(target string) string { return markedComment + ":" + target + ":btw" }

func markedRoleFrame(t *testing.T, role, key string, send markedSend) contracts.Envelope {
	t.Helper()
	delivery := send.delivery(t)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	item.Source, item.EventID, item.Payload = "dispatch", delivery.EventID, markedPayload(t, "PRIV", delivery)
	return item
}

func TestAMovedMarkedSendKeepsItsSequenceAndItsOwnKey(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	original := "publish." + markedMention("role:reviewer")
	send := markedSend{target: "role:reviewer", mode: "steer"}
	forwarded := markedRoleFrame(t, role, "envoy.role.forward."+original, send)
	var taken struct {
		item  contracts.Envelope
		msgID string
	}
	cfg := listenerDeliveryHandlerConfig{keepPublish: func(_ context.Context, _ string, item contracts.Envelope, msgID string, _ bus.Keep) (bus.StoredAck, error) {
		taken.item, taken.msgID = item, msgID
		return bus.StoredAck{Sequence: 90}, nil
	}}
	holdDeliveryBounds(&cfg)
	if _, err := keepTakenRoleFrame(t.Context(), cfg, role, forwarded, 41, bus.Keep{}); err != nil {
		t.Fatalf("take the frame over: %v", err)
	}

	sendID := markedID(`["` + markedComment + `","role:reviewer","steer"]`)
	if want := original + "." + sendID + ":" + bus.KeptRoleSubject(role) + ":frame:41"; taken.msgID != want {
		t.Errorf("the moved copy is stored under %q, want %q", taken.msgID, want)
	}
	if want := spelledTakeoverKey("publish.takeover.", original, 41); taken.item.DedupeKey != want {
		t.Errorf("the moved copy's key is %q, want main's %q", taken.item.DedupeKey, want)
	}
	if taken.item.EventID != forwarded.EventID || taken.item.Payload != forwarded.Payload {
		t.Errorf("the moved copy names event %q with payload %s, want the frame's own", taken.item.EventID, taken.item.Payload)
	}
	if got := takenFrameOriginal(taken.item, taken.msgID, role); got.DedupeKey != original {
		t.Errorf("the reader restores the key %q, want %q", got.DedupeKey, original)
	}
	mark := withdrawnFrame(forwarded, original, 41)
	if mark.Payload != "" || !isWithdrawnFrame(mark.DedupeKey, taken.msgID, role) {
		t.Errorf("the withdrawal mark %+v under %q is not read as one", mark, taken.msgID)
	}
	if got := takenFrameOriginal(taken.item, original+":"+bus.KeptRoleSubject(role)+":frame:41", role); got.DedupeKey != original {
		t.Errorf("a copy that an earlier listener stored restores the key %q, want %q", got.DedupeKey, original)
	}
}

func TestAHandedOverMarkedSendIsStoredOnceForEachModeAcrossHops(t *testing.T) {
	t.Parallel()
	hop := func(item contracts.Envelope, previous, successor string, seq uint64) (contracts.Envelope, string) {
		t.Helper()
		frame, kind := takenFrame(marshalListenerEnvelope(t, item), "some-role", previous, true)
		if kind != takenDirectCopy {
			t.Fatalf("a handover pass of %s takes the frame as %v, want a direct copy", previous, kind)
		}
		var handed contracts.Envelope
		var stored string
		cfg := listenerDeliveryHandlerConfig{keepPublish: func(_ context.Context, _ string, item contracts.Envelope, msgID string, _ bus.Keep) (bus.StoredAck, error) {
			handed, stored = item, msgID
			return bus.StoredAck{Sequence: seq + 100}, nil
		}}
		holdDeliveryBounds(&cfg)
		if err := handOverDirectFrame(t.Context(), cfg, previous, successor, frame, seq); err != nil {
			t.Fatalf("hand the frame over: %v", err)
		}
		return handed, stored
	}
	ids := map[string]string{}
	for _, mode := range []string{"btw", "steer"} {
		delivery := markedSend{target: "session:ses_a", mode: mode}.delivery(t)
		item := listenerTestEnvelope(contracts.LegacyAgentSubject("ses_a"), "agent.ses_a."+markedMention("session:ses_a"))
		item.Source, item.EventID, item.Payload = "dispatch", delivery.EventID, markedPayload(t, "PRIV", delivery)
		toB, first := hop(item, "ses_a", "ses_b", 5)
		toA, _ := hop(toB, "ses_b", "ses_a", 9)
		_, again := hop(toA, "ses_a", "ses_b", 12)
		want := contracts.LegacyAgentSubject("ses_b") + ":handover:" + delivery.EventID + "." + markedID(`["`+markedComment+`","session:ses_a","`+mode+`"]`)
		if first != want || again != want {
			t.Errorf("%s reaches ses_b under %q and then %q, want %q both times", mode, first, again, want)
		}
		if toA.EventID != delivery.EventID || toA.Payload != item.Payload {
			t.Errorf("%s arrives as event %q with payload %s, want the send's own", mode, toA.EventID, toA.Payload)
		}
		ids[mode] = first
	}
	if ids["btw"] == ids["steer"] {
		t.Errorf("both modes are stored under %q", ids["btw"])
	}
}

func TestAKeptMarkedSendNamesItsKeepAndItsRoleForwardItsMode(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	key := "publish." + markedMention("role:reviewer")
	item := markedRoleFrame(t, role, key, markedSend{target: "role:reviewer", mode: "steer"})
	sendID := markedID(`["` + markedComment + `","role:reviewer","steer"]`)
	stored := bus.StoredMessage{Sequence: 77, MsgID: "publish." + sendID + ":" + bus.KeptRoleSubject(role) + ":attempt:3"}
	notice := keptCopyExpiry(role, stored, item, time.UnixMilli(1766837000000), false)
	if notice.Attempt != 3 || notice.DedupeKey != key || notice.EventID != item.EventID || notice.Sequence != 77 {
		t.Errorf("the expiry notice is %+v, want keep 3 of sequence 77 under main's key %q", notice, key)
	}

	subject := contracts.LegacyAgentSubject("ses_holder")
	if got, want := (roleForward{item: item, sessionID: "ses_holder"}).msgID(subject), "envoy.role.forward.publish."+sendID+":"+subject; got != want {
		t.Errorf("the forward to the role's holder is stored under %q, want %q", got, want)
	}
}

func markedRequest(t *testing.T, target, source string, delivery any) map[string]any {
	t.Helper()
	body := callerKeySendBody(target, markedMention("session:"+target), source)
	body["payload"] = markedPayload(t, "PRIV", delivery)
	return body
}

func TestTheSendRouteStoresDispatchsMarkedSendUnderItsOwnEvent(t *testing.T) {
	t.Parallel()
	rig := callerKeyRig(t)
	target, dispatch := callerKeyName(), callerKeyCredential{principal: rigDispatchPrincipal}
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, target, callerKeyName(), []string{"aside", "btw", "steer"})
	subject := contracts.LegacyAgentSubject(target)
	for i, mode := range []string{"btw", "steer"} {
		delivery := markedSend{target: "session:" + target, mode: mode}.delivery(t)
		answer := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", markedRequest(t, target, "dispatch", delivery), dispatch), http.StatusOK, false)
		stored, item := storedCopyOn(t, rig.harness.client, target)
		if answer.EventID != delivery.EventID || item.EventID != delivery.EventID {
			t.Errorf("%s: the route answers event %q and stores %q, want %q", mode, answer.EventID, item.EventID, delivery.EventID)
		}
		callerKeyRequireEnvelope(t, item, "dispatch", "agent."+target+"."+markedMention("session:"+target))
		if want := "agent." + target + "." + markedID(`["`+markedComment+`","session:`+target+`","`+mode+`"]`) + ":" + subject; stored.MsgID != want {
			t.Errorf("%s: stored under %q, want %q", mode, stored.MsgID, want)
		}
		var frame struct {
			Delivery contracts.DispatchCommentDelivery `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil || frame.Delivery != delivery {
			t.Errorf("%s: the stored delivery part is %+v (%v), want %+v", mode, frame.Delivery, err, delivery)
		}
		callerKeyCount(t, rig.harness.client, subject, uint64(i+1))
	}
}

func TestAnUnheldRolesMarkedSendIsKeptUnderItsOwnEvent(t *testing.T) {
	t.Parallel()
	rig := callerKeyRig(t)
	role := callerKeyName()
	delivery := markedSend{target: "role:" + role, mode: "steer"}.delivery(t)
	request := dispatchRolePublish(role)
	payload := markedPayload(t, "PRIV", delivery)
	request.Payload, request.IdempotencyKey = &payload, markedMention("role:"+role)
	request.DispatchPost = &listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: markedComment}
	answer := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", request, callerKeyCredential{principal: rigDispatchPrincipal}), http.StatusAccepted, false)
	stored, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the kept copy: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the kept copy: %v", err)
	}
	if answer.EventID != delivery.EventID || item.EventID != delivery.EventID {
		t.Errorf("the route answers event %q and keeps %q, want %q", answer.EventID, item.EventID, delivery.EventID)
	}
	if want := "publish." + markedID(`["`+markedComment+`","role:`+role+`","steer"]`) + ":" + bus.KeptRoleSubject(role); stored.MsgID != want {
		t.Errorf("kept under %q, want %q", stored.MsgID, want)
	}
}

func TestASessionsOwnMarksNameNeitherItsEventNorItsKey(t *testing.T) {
	t.Parallel()
	rig := callerKeyRig(t)
	target, sender := callerKeyName(), callerKeyName()
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, target, callerKeyName(), []string{"steer"})
	number := 2
	delivery := markedSend{target: "session:" + target, mode: "steer", retry: true, number: &number}.delivery(t)
	body := markedRequest(t, target, "agent", delivery)
	body["source_session"] = sender
	answer := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "send", body, callerKeyCredential{}), http.StatusOK, false)
	stored, item := storedCopyOn(t, rig.harness.client, target)
	if answer.EventID == delivery.EventID || item.EventID != answer.EventID {
		t.Errorf("the session's frame is stored as event %q and answered as %q, want one id of the listener's own", item.EventID, answer.EventID)
	}
	key := "agent." + target + "." + markedMention("session:"+target)
	if item.DedupeKey != key || strings.Contains(stored.MsgID, "dispatch-send:v1:") || strings.Contains(stored.MsgID, delivery.RetryKey) {
		t.Errorf("the session's frame has key %q under %q, want %q and no mark in the id", item.DedupeKey, stored.MsgID, key)
	}
	if item.Payload != body["payload"] {
		t.Errorf("the stored payload is %s, want the session's own", item.Payload)
	}
}

func TestARequestWithABrokenMarkIsRefusedAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := callerKeyRig(t)
	target, dispatch := callerKeyName(), callerKeyCredential{principal: rigDispatchPrincipal}
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, target, callerKeyName(), []string{"aside", "btw", "steer"})
	whole := markedSend{target: "session:" + target, mode: "steer"}.delivery(t)
	noEventKey, otherEvent, retryKeyAlone := whole, whole, whole
	noEventKey.EventKey = ""
	otherEvent.EventID = markedSend{target: "session:" + target, mode: "btw"}.delivery(t).EventID
	retryKeyAlone.RetryKey = "dispatch-retry:v1:e30"
	for _, row := range []struct {
		name     string
		delivery any
	}{
		{"no event key", noEventKey},
		{"another mode's event id", otherEvent},
		{"a retry key on a send that is no Retry", retryKeyAlone},
		{"an event key that is a number", map[string]any{"attempt": 1, "mode": "steer", "comment_id": markedComment, "target": whole.Target, "event_key": 41}},
	} {
		response := callerKeyPost(t, rig.deps, "send", markedRequest(t, target, "dispatch", row.delivery), dispatch)
		requireRefusalNaming(t, "a send with "+row.name, response.Code, response.Body.String(), http.StatusBadRequest, "payload")

		role := callerKeyName()
		request := dispatchRolePublish(role)
		payload := markedPayload(t, "PRIV", row.delivery)
		request.Payload = &payload
		response = callerKeyPost(t, rig.deps, "publish", request, dispatch)
		requireRefusalNaming(t, "a role publish with "+row.name, response.Code, response.Body.String(), http.StatusBadRequest, "payload")
		assertNothingKept(t, rig.harness.client, role)
	}
	callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(target), 0)
}
