package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCallerKeyTakeoverReadersTakeBothForms(t *testing.T) {
	t.Parallel()
	t.Run("both_forms_read", func(t *testing.T) {
		t.Parallel()
		role, key := callerKeyName(), "publish."+uuid.NewString()
		const seq = uint64(41)
		msgID := key + ":" + bus.KeptRoleSubject(role) + ":frame:41"
		stored := bus.StoredMessage{Subject: bus.KeptRoleSubject(role), MsgID: msgID}
		for _, prefix := range []string{"publish.", "publish.takeover."} {
			t.Run(prefix, func(t *testing.T) {
				copy := listenerTestEnvelope(contracts.RoleTopicPrefix+role, spelledTakeoverKey(prefix, key, seq))
				copy.Source = "dispatch"
				if original := takenFrameOriginal(copy, stored, role); original.DedupeKey != key || original.EventID != copy.EventID {
					t.Errorf("reader of %q returned %+v, want original key %q and event %q", copy.DedupeKey, original, key, copy.EventID)
				}
				mark := copy
				mark.DedupeKey = "withdrawn." + copy.DedupeKey
				if !isWithdrawnFrame(mark, stored, role) {
					t.Errorf("reader did not recognize withdrawal of %q", copy.DedupeKey)
				}
				other := copy
				other.DedupeKey = spelledTakeoverKey(prefix, key, seq+1)
				if got := takenFrameOriginal(other, stored, role); got.DedupeKey != other.DedupeKey {
					t.Errorf("reader treated another sequence's copy %q as %q", other.DedupeKey, got.DedupeKey)
				}
				mark.DedupeKey = "withdrawn." + other.DedupeKey
				if isWithdrawnFrame(mark, stored, role) {
					t.Error("reader treated another sequence's mark as withdrawn")
				}
			})
		}
	})
	t.Run("mark_keeps_main_form", func(t *testing.T) {
		t.Parallel()
		key, role := "publish."+uuid.NewString(), callerKeyName()
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "envoy.role.forward."+key)
		frame.Source = "dispatch"
		mark := withdrawnFrame(frame, key, 73)
		want := "withdrawn." + spelledTakeoverKey("publish.", key, 73)
		stored := bus.StoredMessage{Subject: bus.KeptRoleSubject(role), MsgID: key + ":" + bus.KeptRoleSubject(role) + ":frame:73"}
		if mark.DedupeKey != want || !isWithdrawnFrame(mark, stored, role) {
			t.Fatalf("withdrawal key %q, want older listeners' form %q", mark.DedupeKey, want)
		}
	})
}

func TestCallerKeyRefusesTheTakeoverForm(t *testing.T) {
	t.Parallel()
	t.Run("publish_route_refused", func(t *testing.T) {
		t.Parallel()
		for _, caller := range []struct {
			name       string
			credential callerKeyCredential
		}{
			{"no_credential", callerKeyCredential{}},
			{"daemon_token", callerKeyDaemon()},
		} {
			t.Run(caller.name, func(t *testing.T) {
				t.Parallel()
				rig := callerKeyRig(t)
				role, holder := callerKeyName(), callerKeyName()
				claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
				for _, frameKey := range []string{"dispatch-" + id.New(), callerKeyFamily()[0]} {
					key := spelledTakeoverKey("agent.takeover.", frameKey, 37)
					response := callerKeyPost(t, rig.deps, "publish", callerKeyPublishBody(role, "", key), caller.credential)
					requireRefusalNaming(t, "caller choosing a takeover key", response.Code, response.Body.String(), http.StatusBadRequest, "dedupe_key")
				}
				callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 0)
				assertNothingKept(t, rig.harness.client, role)
			})
		}
	})
	t.Run("copies_drained", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder := callerKeyName(), callerKeyName()
		for i, source := range []string{"dispatch", "agent"} {
			key := "dispatch-" + id.New()
			if source == "agent" {
				key = callerKeyFamily()[0]
			}
			frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "envoy.role.forward."+key)
			frame.Source = source
			if source == "dispatch" {
				frame.ControllerDelivery = contracts.ControllerDeliveryDeliberate
				frame = frame.ForBroker()
			}
			callerKeyTakeover(t, rig.deps, role, frame, uint64(i+1))
		}
		callerKeyDrain(t, rig.deps, role, holder)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
	t.Run("send_route_refused", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		sender := callerKeyName()
		for _, target := range []string{"takeover", "  takeover  "} {
			body := callerKeySendBody(target, uuid.NewString(), "agent")
			body["source_session"], body["role"] = sender, "example-reviewer"
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			logs := &logtest.Buffer{}
			response := httptest.NewRecorder()
			sendHandler(rig.deps, logging.NewWithWriter("caller-key", logs)).ServeHTTP(response, postJSON("/v1/messages/send", string(data)))
			requireRefusalNaming(t, "send into takeover key space", response.Code, response.Body.String(), http.StatusBadRequest, "target_session")
			assertRecordFields(t, soleRecord(t, logs.String()), map[string]any{
				"msg": "listener send", "route": "/v1/messages/send", "status": float64(http.StatusBadRequest), "outcome": "invalid_request",
				"target_session": "takeover", "role": "example-reviewer", "source": "agent", "source_session": sender,
			})
		}
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject("takeover"), 0)
	})
}

// The secrets broker holds each session name it records to contracts.ServiceSendTarget, the rule
// for which targets this route takes for a message no agent sends, such as the broker's receipt
// for a request (source envoy). The route refuses each name that rule refuses, for its target, and
// takes each name the rule takes, so here, with no session live, answers 404. So the rule and the
// route cannot drift apart. The route trims the target before it checks it, and the rule reads the
// name as it is, so no name here opens or ends with a space. The names are those of the rule's own
// tests, in the broker's enrollment and request tests, and a few shapes the broker stores.
func TestTheSendRouteRefusesTheTargetsServiceSendTargetRefuses(t *testing.T) {
	t.Parallel()
	rig := callerKeyRig(t)
	for _, target := range []string{
		"a.b", "ada.devbox", "ada-devbox.", "legacy.dotted", "request.dotted", "planner.session-2",
		"takeover", "subagent~YQ~worker", "ada devbox", "ada-*", "ada->",
		"ada-devbox", "legion-daemon:ada", "pod/pod-uid-one", "ses-wake-target", "takeover-not", "session\u202eb",
	} {
		if strings.TrimSpace(target) != target {
			t.Fatalf("the target %q opens or ends with a space, which the route trims and the rule does not", target)
		}
		response := callerKeyPost(t, rig.deps, "send", callerKeySendBody(target, uuid.NewString(), "envoy"), callerKeyCredential{})
		body := strings.TrimSpace(response.Body.String())
		t.Logf("a send from source envoy to %q answered %d %s", target, response.Code, body)
		refusedForItsTarget := (response.Code == http.StatusBadRequest && strings.Contains(body, "target_session")) ||
			(response.Code == http.StatusForbidden && strings.Contains(body, "task subagent addresses"))
		takenWithNoSessionLive := response.Code == http.StatusNotFound && strings.Contains(body, "no live session")
		switch takes := contracts.ServiceSendTarget(target); {
		case takes && !takenWithNoSessionLive:
			t.Errorf("a send from source envoy to %q answered %d %s; contracts.ServiceSendTarget takes it, so want 404, no live session",
				target, response.Code, body)
		case !takes && !refusedForItsTarget:
			t.Errorf("a send from source envoy to %q answered %d %s; contracts.ServiceSendTarget refuses it, so want the route to refuse its target",
				target, response.Code, body)
		}
	}
}

func callerKeyPastWithdrawn(t *testing.T, key, source string, credential callerKeyCredential) {
	t.Helper()
	rig, _ := newLateForwardRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	a, b, role := callerKeyName(), callerKeyName(), callerKeyName()
	toB := rig.relayed(b, answerDone)
	rig.gone(a)
	if response := rig.claimThrough(rig.away, a, role, lateForwardProcess); response.Code != http.StatusOK {
		t.Fatalf("claim before late forward: %d %s", response.Code, response.Body.String())
	}
	request := callerKeyPublishRequest(role, key, source)
	request.Payload = nil
	waiting, release := rig.holdForwardOf(func(item contracts.Envelope) bool {
		return item.DedupeKey == "envoy.role.forward.publish."+key
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- callerKeyPost(t, rig.deps, "publish", request, credential) }()
	testwait.Receive(t, "the late forward to pass its fence", waiting)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := callerKeyAccepted(t, testwait.Receive(t, "the late publish to answer", answered), http.StatusOK, false)
	crashAwaitEvents(t, toB, []string{first.EventID}, nil, "the forward after withdrawal to B")
	original := callerKeyCopy(t, rig.harness.client, contracts.LegacyAgentSubject(a), first.EventID)
	if marks := withdrawalMarks(t, rig, role, first.EventID); marks != 1 {
		t.Fatalf("kept lane holds %d withdrawal marks, want one", marks)
	}
	back := startSessionStandIn(t, rig.url, a, answerDone)
	rig.register(rig.mux, a, "epoch-2")
	awaitAcked(t, rig.consumers, a, original.seq)
	rig.claim(rig.mux, a, role)
	retry := rig.harness.publishDeps(t)
	retry.clock, retry.delivery = rig.deps.clock, rig.deps.delivery
	useDispatchPrincipal(retry, rigDispatchPrincipal)
	callerKeyAccepted(t, callerKeyPost(t, retry, "publish", request, credential), http.StatusOK, true)
	crashAwaitEvents(t, back, []string{first.EventID}, nil, "the retry past A's withdrawn frame")
	found := false
	for _, message := range callerKeyStored(t, rig.harness.client, contracts.LegacyAgentSubject(a)) {
		if strings.Contains(message.MsgID, ":past-withdrawn:") {
			found = true
			callerKeyAssertBase(t, message, source)
		}
	}
	if !found {
		t.Fatal("retry stored no forward past the withdrawn frame")
	}
	for _, message := range callerKeyStored(t, rig.harness.client, bus.KeptRoleSubject(role)) {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(item.DedupeKey, "withdrawn.") {
			wantID := "publish." + key + ":" + bus.KeptRoleSubject(role) + ":frame:" + strconv.FormatUint(original.seq, 10)
			if message.MsgID != wantID {
				t.Errorf("withdrawal's own id %q, want unchanged raw frame id %q", message.MsgID, wantID)
			}
			wantKey := "withdrawn." + spelledTakeoverKey("publish.", "publish."+key, original.seq)
			if item.DedupeKey != wantKey {
				t.Errorf("withdrawal key %q, want older listener form %q", item.DedupeKey, wantKey)
			}
		}
	}
}

var takeoverSpellings = []string{bus.PublishDedupePrefix, bus.PublishDedupePrefix + "takeover."}

func TestCallerKeyBoundaryAndRetainedRecords(t *testing.T) {
	t.Parallel()
	t.Run("prefix_already_present", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		d, client := rig.deps, rig.harness.client
		role, holder := callerKeyName(), callerKeyName()
		key := "dispatch-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		claimRoleFor(t, d.registry, d.sessions, holder, role, nil)
		callerKeyAccepted(t, callerKeyPost(t, d, "publish", callerKeyPublishBody(role, callerKeyName(), "envoy.caller."+key), callerKeyCredential{}), http.StatusOK, false)
		subject := contracts.LegacyAgentSubject(holder)
		stored := callerKeyStored(t, client, subject)
		if want := "envoy.caller.envoy.role.forward.envoy.caller." + key + ":" + subject; len(stored) != 1 || stored[0].MsgID != want {
			t.Fatalf("the caller's forward is stored as %+v, want one copy under %q", stored, want)
		}
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
		item.Source, item.SourceEventID = "dispatch", strings.TrimPrefix(key, "dispatch-")
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
		item = item.ForBroker()
		forward := item
		forward.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
		ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), subject, forward, bus.ForwardMsgID(forward.DedupeKey, subject), bus.Keep{})
		if err != nil || ack.Duplicate {
			t.Fatalf("Dispatch forward acknowledgement: %+v, error %v; want Duplicate == false", ack, err)
		}
		callerKeyCount(t, client, subject, 2)
	})
	for _, prefix := range takeoverSpellings {
		t.Run("frozen_takeover_drains/"+prefix, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			role, holder := callerKeyName(), callerKeyName()
			key := bus.PublishDedupePrefix + uuid.NewString()
			const seq = uint64(61)
			frozen := listenerTestEnvelope(contracts.RoleTopicPrefix+role, spelledTakeoverKey(prefix, key, seq))
			frozen.Source, frozen.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
			frozen = frozen.ForBroker()
			if err := rig.harness.client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), frozen, bus.TakenFrameMsgID(key, role, seq)); err != nil {
				t.Fatalf("store the frozen takeover copy: %v", err)
			}
			callerKeyDrain(t, rig.deps, role, holder)
			callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 1)
		})
		t.Run("frozen_takeover_expiry_and_receipt/"+prefix, func(t *testing.T) {
			t.Parallel()
			const role, holder, sendersKey, seq = "frozen-takeover", "ses_frozen_holder", "legion-outbox:17", uint64(5)
			item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: receiptDaemon, Text: "a kept message"},
				contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+sendersKey)
			frozen := item
			frozen.DedupeKey = spelledTakeoverKey(prefix, item.DedupeKey, seq)
			stored := bus.StoredMessage{Subject: bus.KeptRoleSubject(role), Sequence: 9, Time: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), Keep: bus.Keep{Receipts: true},
				MsgID: bus.TakenFrameMsgID(item.DedupeKey, role, seq)}
			at := stored.Time.Add(time.Minute)
			letter, _ := keptRoleDeadLetter(role, stored, frozen, at, rolenotice.Drop{Reason: rolenotice.Expired})
			if letter.SourceDedupeKey != sendersKey {
				t.Errorf("the expired copy's dead letter names key %q, want the sender's %q", letter.SourceDedupeKey, sendersKey)
			}
			owed := keptCopyReceipt(role, bus.KeyedMsgID(frozen, contracts.LegacyAgentSubject(holder)), stored, frozen)
			receipt, _, ok := keptRoleReceipt(owed, frozen, holder, stored.Time, at)
			if !ok || receipt.SourceDedupeKey != sendersKey {
				t.Errorf("the copy's receipt (%t) names key %q, want the sender's %q", ok, receipt.SourceDedupeKey, sendersKey)
			}
		})
		t.Run("withdrawal_mark/"+prefix, func(t *testing.T) {
			t.Parallel()
			rig := callerKeyRig(t)
			d, client := rig.deps, rig.harness.client
			role, holder := callerKeyName(), callerKeyName()
			key := bus.PublishDedupePrefix + uuid.NewString()
			const seq = uint64(67)
			forwarded := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+key)
			forwarded.Source = "dispatch"
			mark := forwarded
			mark.DedupeKey, mark.Payload = "withdrawn."+spelledTakeoverKey(prefix, key, seq), ""
			if err := client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(role), mark, bus.TakenFrameMsgID(key, role, seq)); err != nil {
				t.Fatalf("store the withdrawal mark: %v", err)
			}
			callerKeyDrain(t, d, role, holder)
			callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 0)
			ack, err := keepTakenRoleFrame(testwait.Context(t), *d.delivery, originCopyTakeover, role, forwarded, seq, bus.Keep{})
			if err != nil || !ack.Duplicate {
				t.Fatalf("a takeover copy after the drain passed the mark: %+v, %v; want the mark's duplicate", ack, err)
			}
			if withdrawn, _, err := keptMarkAt(testwait.Context(t), *d.delivery, role, ack.Sequence); err != nil || !withdrawn {
				t.Fatalf("the entry at %d reads as withdrawn %t, %v; want the mark", ack.Sequence, withdrawn, err)
			}
			if err := drainKeptRole(testwait.Context(t), *d.delivery, role, d.delivery.now); err != nil {
				t.Fatal(err)
			}
			callerKeyCount(t, client, contracts.LegacyAgentSubject(holder), 0)
		})
	}
}

func TestCallerKeyTakeoverCopiesKeepTheirScope(t *testing.T) {
	t.Parallel()
	t.Run("dispatch_takeover_key", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder := callerKeyName(), callerKeyName()
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, takeoverHostFrameKey)
		frame.Source, frame.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
		frame = frame.ForBroker()
		const seq = takeoverHostSeq
		hexKey := strings.TrimPrefix(spelledTakeoverKey("publish.", frame.DedupeKey, seq), "publish.")
		caller := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", callerKeyIdempotentBody(role, callerKeyName(), hexKey), callerKeyCredential{}), http.StatusAccepted, false)
		callerKeyTakeover(t, rig.deps, role, frame, seq)
		copied := callerKeyCopy(t, rig.harness.client, bus.KeptRoleSubject(role), frame.EventID)
		callerKeyMinted(t, copied.item.DedupeKey, true)
		if copied.item.DedupeKey == caller.DedupeKey {
			t.Errorf("takeover copy and caller's frame share key %q", caller.DedupeKey)
		}
		callerKeyDrain(t, rig.deps, role, holder)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
		mainForm, _ := takeoverHostCallers(t)
		requireForwardedAsHostCaller(t, rig.harness.client, holder, caller.EventID, mainForm)
	})
	t.Run("uuid_both_kept", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, nextRole, holder, key := callerKeyName(), callerKeyName(), callerKeyName(), uuid.NewString()
		first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", callerKeyIdempotentBody(role, callerKeyName(), key), callerKeyCredential{}), http.StatusAccepted, false)
		second := callerKeyDispatchPublish(t, rig.deps, role, key, http.StatusAccepted)
		if first.EventID == second.EventID {
			t.Fatal("Dispatch's kept publish was answered the caller's event")
		}
		callerKeyCount(t, rig.harness.client, bus.KeptRoleSubject(role), 2)
		for _, original := range storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)) {
			frame := original.item
			frame.Topic = contracts.RoleTopicPrefix + nextRole
			callerKeyTakeover(t, rig.deps, nextRole, frame, original.seq)
			copy := callerKeyCopy(t, rig.harness.client, bus.KeptRoleSubject(nextRole), frame.EventID)
			callerKeyMinted(t, copy.item.DedupeKey, frame.Source == "dispatch")
		}
		callerKeyDrain(t, rig.deps, nextRole, holder)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
	t.Run("three_takeovers", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		a, b, role := callerKeyName(), callerKeyName(), callerKeyName()
		first := rig.relayed(a, crashAnswerReceived)
		rig.claim(rig.mux, a, role)
		sent := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", callerKeyIdempotentBody(role, callerKeyName(), uuid.NewString()), callerKeyCredential{}), http.StatusOK, false)
		crashAwaitEvents(t, first, []string{sent.EventID}, nil, "A's unread initial forward")
		first.close()
		awaitNoRelaySubscriber(t, rig.url, a)
		second := rig.relayed(b, crashAnswerReceived)
		rig.claim(rig.mux, b, role)
		callerKeyCountAfterDrain(t, rig, role, b, sent.EventID, 1)
		callerKeyAwaitMinted(t, second, sent.EventID, "B's unread first takeover")
		second.close()
		awaitNoRelaySubscriber(t, rig.url, b)
		backA := startSessionStandIn(t, rig.url, a, crashAnswerReceived)
		rig.register(rig.mux, a, "epoch-2")
		awaitAcked(t, rig.consumers, a, rig.seqOn(contracts.LegacyAgentSubject(a), sent.EventID))
		rig.claim(rig.mux, a, role)
		callerKeyCountAfterDrain(t, rig, role, a, sent.EventID, 2)
		callerKeyAwaitMinted(t, backA, sent.EventID, "A's unread second takeover")
		backA.close()
		awaitNoRelaySubscriber(t, rig.url, a)
		backB := startSessionStandIn(t, rig.url, b, crashAnswerReceived)
		rig.register(rig.mux, b, "epoch-2")
		awaitAcked(t, rig.consumers, b, rig.seqOn(contracts.LegacyAgentSubject(b), sent.EventID))
		rig.claim(rig.mux, b, role)
		callerKeyCountAfterDrain(t, rig, role, b, sent.EventID, 2)
		callerKeyAwaitMinted(t, backB, sent.EventID, "B's unread third takeover")
		head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: role})
		if err != nil || head.left {
			t.Fatalf("kept lane has not drained to its end: %+v, %v", head, err)
		}
	})
	t.Run("live_publish_before_drain", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, holder := callerKeyName(), callerKeyName()
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, takeoverHostFrameKey)
		frame.Source, frame.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
		frame = frame.ForBroker()
		const seq = takeoverHostSeq
		hexKey := strings.TrimPrefix(spelledTakeoverKey("publish.", frame.DedupeKey, seq), "publish.")
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		caller := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", callerKeyIdempotentBody(role, callerKeyName(), "takeover."+hexKey), callerKeyCredential{}), http.StatusOK, false)
		callerKeyTakeover(t, rig.deps, role, frame, seq)
		if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, role, rig.deps.delivery.now); err != nil {
			t.Fatal(err)
		}
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
		_, newForm := takeoverHostCallers(t)
		requireForwardedAsHostCaller(t, rig.harness.client, holder, caller.EventID, newForm)
	})
	t.Run("dispatch_under_copy_hex", func(t *testing.T) {
		t.Parallel()
		rig := callerKeyRig(t)
		role, previous, holder := callerKeyName(), callerKeyName(), callerKeyName()
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, previous, role, nil)
		first := callerKeyAccepted(t, callerKeyPost(t, rig.deps, "publish", callerKeyIdempotentBody(role, callerKeyName(), uuid.NewString()), callerKeyCredential{}), http.StatusOK, false)
		frame := callerKeyCopy(t, rig.harness.client, contracts.LegacyAgentSubject(previous), first.EventID)
		callerKeyTakeover(t, rig.deps, role, frame.item, frame.seq)
		callerKeyDrain(t, rig.deps, role, holder)
		copy := callerKeyCopy(t, rig.harness.client, bus.KeptRoleSubject(role), first.EventID)
		hexKey := strings.TrimPrefix(copy.item.DedupeKey, "publish.")
		callerKeyDispatchPublish(t, rig.deps, role, hexKey, http.StatusOK)
		callerKeyCount(t, rig.harness.client, contracts.LegacyAgentSubject(holder), 2)
	})
}

func spelledTakeoverKey(prefix, frameKey string, seq uint64) string {
	sum := sha256.Sum256([]byte(frameKey + ":frame:" + strconv.FormatUint(seq, 10)))
	return prefix + hex.EncodeToString(sum[:16])
}

func callerKeyTakeover(t *testing.T, d *listenerDeps, role string, frame contracts.Envelope, seq uint64) bus.StoredAck {
	t.Helper()
	ack, err := keepTakenRoleFrame(testwait.Context(t), *d.delivery, originCopyTakeover, role, frame, seq, bus.Keep{})
	if err != nil || ack.Duplicate {
		t.Fatalf("take over frame %s at %d: %+v, %v; want a newly stored copy", frame.EventID, seq, ack, err)
	}
	return ack
}

func callerKeyMinted(t *testing.T, key string, dispatch bool) {
	t.Helper()
	key = strings.TrimPrefix(key, "envoy.role.forward.")
	minted := regexp.MustCompile(contracts.MintedDedupeKeyPattern).MatchString(key)
	if dispatch {
		if !strings.HasPrefix(key, "publish.takeover.") || minted {
			t.Errorf("Dispatch takeover key %q must start publish.takeover. outside the minted form", key)
		}
	} else if !strings.HasPrefix(key, "publish.") || !minted {
		t.Errorf("session takeover key %q must keep the publish.<32 hex> minted form", key)
	}
}

func callerKeyAwaitMinted(t *testing.T, standIn *sessionStandIn, eventID, what string) {
	t.Helper()
	for _, frame := range crashAwaitEvents(t, standIn, []string{eventID}, nil, what) {
		if frame.item.EventID == eventID {
			callerKeyMinted(t, frame.item.DedupeKey, false)
		}
	}
}

func callerKeyCountAfterDrain(t *testing.T, rig *crashRig, role, holder, eventID string, want int) {
	t.Helper()
	rig.idle(rig.cfg(), role)
	if got := copiesOf(rig.stored(contracts.LegacyAgentSubject(holder)), eventID); got != want {
		t.Fatalf("%s's subject holds %d forwards of %s after the takeover, want %d", holder, got, eventID, want)
	}
}
