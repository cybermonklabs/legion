package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	handoverOld              = "ses_handover_old"
	handoverNew              = "ses_handover_new"
	handoverNext             = "ses_handover_next"
	handoverAddressed        = "ses_handover_addressed"
	handoverHeir             = "ses_handover_heir"
	handoverAddressedProcess = "process-of-the-addressed-session"
	handoverHeirProcess      = "process-of-the-heir"
	handoverOldProcess       = "process-of-the-old-session"
	handoverRole             = "handover-role"
	handoverOther            = "handover-other"
)

func (rig *copiesRig) postClaimReplacing(sessionID, role, replaced, instance string) *httptest.ResponseRecorder {
	fields := map[string]any{"session_id": sessionID, "role": role, "previous_session_id": replaced}
	if instance != "" {
		fields["client_instance_id"] = instance
	}
	body, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/roles/set", string(body)))
	return recorder
}

func (rig *copiesRig) claimReplacing(t *testing.T, sessionID, role, replaced, instance string) {
	t.Helper()
	if recorder := rig.postClaimReplacing(sessionID, role, replaced, instance); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s naming %s as the session it replaces: status %d %s; want 200", sessionID, role, replaced, recorder.Code, recorder.Body.String())
	}
}

func (rig *copiesRig) sendDirect(t *testing.T, sessionID, source, text string) string {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	item := listenerTestEnvelope(subject, contracts.AgentSendDedupeKey(sessionID, id.New()))
	item.Source = source
	if source == "dispatch" {
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	}
	item.PayloadSummary = text
	if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a message to %s on its own subject: %v", sessionID, err)
	}
	return item.EventID
}

func (rig *copiesRig) stopCleanly(t *testing.T, sessionID, instance string, standIn *sessionStandIn, roles ...string) {
	t.Helper()
	for _, role := range roles {
		releaseRoleThrough(t, rig.mux, rig.harness.registry, sessionID, role, instance)
	}
	rig.deregister(t, sessionID, "")
	standIn.close()
	rig.awaitNoConsumer(t, sessionID)
	if _, recorded := rig.resumeRecord(t, sessionID); !recorded {
		t.Fatalf("%s's consumer was deleted with no record of its floor", sessionID)
	}
}

func (rig *copiesRig) handedOverCopies(t *testing.T, sessionID, eventID string) int {
	t.Helper()
	return copiesOf(rig.stored(t, contracts.LegacyAgentSubject(sessionID)), eventID)
}

func (rig *copiesRig) handoverUnread(t *testing.T, sessionID, instance, source string, directs int, roles ...string) (*sessionStandIn, []string, []string) {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, sessionID, copiesHolderAnswer)
	fields := map[string]any(nil)
	if instance != "" {
		fields = map[string]any{"client_instance_id": instance}
	}
	rig.register(t, sessionID, fields)
	for _, role := range roles {
		grantRoleClaim(t, rig.mux, sessionID, role, instance, false)
	}
	read := rig.sendDirect(t, sessionID, source, copiesReadMark+"a message to "+sessionID+" it read")
	var direct, role []string
	for range directs {
		direct = append(direct, rig.sendDirect(t, sessionID, source, "an unread message to "+sessionID))
	}
	for _, name := range roles {
		role = append(role, rig.publish(t, name, "", "an unread role message of "+name, sessionID))
	}
	all := append(append([]string{read}, direct...), role...)
	seqs := copiesSeqs(t, receiveFrames(t, standIn, len(all)), all...)
	awaitAckState(t, rig.consumers, sessionID, len(all)-1, seqs[read])
	return standIn, direct, role
}

func (rig *copiesRig) readMessageOf(t *testing.T, sessionID string) string {
	t.Helper()
	for _, message := range rig.stored(t, contracts.LegacyAgentSubject(sessionID)) {
		if strings.HasPrefix(message.item.PayloadSummary, copiesReadMark) {
			return message.item.EventID
		}
	}
	t.Fatalf("the stream holds no message %s read", sessionID)
	return ""
}

func (rig *copiesRig) requireNoneHandedOver(t *testing.T, received copiesReceived, sessionID, eventID string) {
	t.Helper()
	copiesRequireNone(t, received, sessionID, eventID)
	if n := rig.handedOverCopies(t, sessionID, eventID); n != 0 {
		t.Errorf("%s's own subject holds %d copies of %s, a message the replaced session read; want none", sessionID, n, eventID)
	}
}

func TestASessionThatReplacesAnotherReceivesItsUnreadMessages(t *testing.T) {
	t.Parallel()
	t.Run("1 the replaced session's claim still stands: it crashed and is past its live window", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(handoverRole)})
		old, direct, role := rig.handoverUnread(t, handoverOld, handoverOldProcess, "agent", 2, handoverRole)
		rig.crash(t, handoverOld, old)
		direct = append(direct, rig.sendDirect(t, handoverOld, "agent", "a message to "+handoverOld+" stored after its crash"))
		rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
		if _, state := rig.harness.sessions.Lookup(handoverOld); state != session.Unresponsive {
			t.Fatalf("%s reads %s past its live window; want %s", handoverOld, state, session.Unresponsive)
		}

		taker := rig.startTaker(t, handoverNew)
		rig.claimReplacing(t, handoverNew, handoverRole, handoverOld, "")
		received := rig.watch(t, taker, handoverNew, handoverRole, append(direct, role...)...)

		t.Run("control: the new session receives no message the replaced session read", func(t *testing.T) {
			rig.requireNoneHandedOver(t, received, handoverNew, rig.readMessageOf(t, handoverOld))
		})

		t.Run("case: the new session receives each unread direct message of the replaced session", func(t *testing.T) {
			copiesRequireEach(t, received, handoverNew, direct...)
		})
		t.Run("case: the new session receives each unread role message of the replaced session", func(t *testing.T) {
			copiesRequireEach(t, received, handoverNew, role...)
		})
		t.Run("control: a copy is a message to the new session, with the message's own event id and sender", func(t *testing.T) {
			for _, eventID := range direct {
				held, ok := copiesStoredEvent(rig.stored(t, contracts.LegacyAgentSubject(handoverNew)), eventID)
				if !ok {
					t.Errorf("the stream holds no copy of %s on %s's own subject", eventID, handoverNew)
					continue
				}
				if held.item.Topic != contracts.LegacyAgentSubject(handoverNew) || held.item.Source != "agent" || !mintedKey(held.item.DedupeKey) {
					t.Errorf("the copy of %s has topic %q, source %q, dedupe key %q; want %s's own topic, the sender's source, and a minted key", eventID, held.item.Topic, held.item.Source, held.item.DedupeKey, handoverNew)
				}
			}
		})
	})

	t.Run("2 the role was free: the replaced session handed it back and stopped", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(handoverRole)})
		old, direct, role := rig.handoverUnread(t, handoverOld, handoverOldProcess, "agent", 2, handoverRole)
		rig.stopCleanly(t, handoverOld, handoverOldProcess, old, handoverRole)

		taker := rig.startTaker(t, handoverNew)
		rig.claimReplacing(t, handoverNew, handoverRole, handoverOld, "")
		received := rig.watch(t, taker, handoverNew, handoverRole, append(direct, role...)...)

		t.Run("control: the new session receives no message the replaced session read", func(t *testing.T) {
			rig.requireNoneHandedOver(t, received, handoverNew, rig.readMessageOf(t, handoverOld))
		})

		t.Run("case: the new session receives each unread direct message of the replaced session", func(t *testing.T) {
			copiesRequireEach(t, received, handoverNew, direct...)
		})
		t.Run("case: the new session receives each unread role message of the replaced session", func(t *testing.T) {
			copiesRequireEach(t, received, handoverNew, role...)
		})
	})
}

func TestASecretRequestReceiptStaysWithTheSessionItReached(t *testing.T) {
	t.Parallel()
	rig := newCopiesRig(t)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(handoverRole)})
	enrolled, _, role := rig.handoverUnread(t, handoverOld, handoverOldProcess, "agent", 0, handoverRole)

	const brokerAccount = "system:serviceaccount:example-broker:cipherd"
	issuer := newClusterIssuer(t)
	route := apiAuth(listenerAPIAuth{
		token: rigSharedToken, verifier: issuer.verifier, accounts: []string{brokerAccount, listenerListedSubject},
		wakeAccount: brokerAccount, logger: rig.harness.config.logger,
	}, rig.mux)
	broker := "Bearer " + issuer.token(t, brokerAccount)
	shared := "Bearer " + rigSharedToken
	otherAccount := "Bearer " + issuer.token(t, listenerListedSubject)
	send := func(credential string, body listenerwire.MessageBody) string {
		t.Helper()
		request := bearerPost("/v1/messages/send", credential, marshalled(t, listenerwire.SendRequest{
			MessageBody: body, TargetSession: handoverOld,
		}))
		recorder := httptest.NewRecorder()
		route.ServeHTTP(recorder, request)
		var response listenerwire.SendResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); recorder.Code != http.StatusOK || err != nil || response.EventID == "" || response.Recipient != handoverOld {
			t.Fatalf("send to the enrolled session = HTTP %d %s (%v); want its receipt and event ID", recorder.Code, recorder.Body.String(), err)
		}
		return response.EventID
	}

	const sender = "ses_handover_sender"
	rig.register(t, sender, nil)
	direct := send(shared, listenerwire.MessageBody{
		Source: "agent", SourceSession: sender, Message: "An unread message from another agent.",
	})
	now := rig.listenerClock.Now()
	dropped := listenerTestEnvelope(contracts.RoleTopicPrefix+handoverRole, "expired-role-message")
	dropped.SourceSession = handoverOld
	letter, _ := keptRoleDeadLetter(handoverRole, bus.StoredMessage{
		Sequence: 1, Time: now.Add(-time.Hour),
	}, dropped, now, rolenotice.Drop{Reason: rolenotice.Expired})
	if _, err := rig.harness.client.JS().Publish(letter.Topic, marshalListenerEnvelope(t, letter)); err != nil {
		t.Fatalf("store the dead letter for the enrolled session: %v", err)
	}
	var receipts, ordinary []string
	for _, state := range []string{"expired", "denied"} {
		payload := marshalled(t, map[string]string{
			"type": "secret-request", "request_id": "request-" + state, "state": state,
		})
		body := listenerwire.MessageBody{Source: "envoy", Message: "secret request " + state, Payload: &payload}
		receipts = append(receipts, send(broker, body))
		ordinary = append(ordinary, send(shared, body), send(otherAccount, body))
	}
	ordinary = append(ordinary, send(broker, listenerwire.MessageBody{
		Source: "envoy", Message: "An ordinary message from the broker's account.",
	}))
	replayPayload := `{"type":"secret-request","request_id":"request-replayed","state":"expired"}`
	replay := listenerwire.MessageBody{
		Source: "envoy", Message: "secret request expired", Payload: &replayPayload, IdempotencyKey: "stored-broker-receipt",
	}
	replayedBroker := send(broker, replay)
	send(shared, replay)
	replay.IdempotencyKey = "stored-ordinary-send"
	replayedOrdinary := send(shared, replay)
	send(broker, replay)
	want := append(append([]string{direct, letter.EventID, replayedBroker, replayedOrdinary}, receipts...), ordinary...)
	seqs := copiesSeqs(t, receiveFrames(t, enrolled, len(want)), want...)
	rig.requireUnacknowledged(t, handoverOld, seqs, want...)
	rig.stopCleanly(t, handoverOld, handoverOldProcess, enrolled, handoverRole)

	successor := rig.startTaker(t, handoverNew)
	rig.claimReplacing(t, handoverNew, handoverRole, handoverOld, "")
	received := rig.watch(t, successor, handoverNew, handoverRole, append(role, direct, letter.EventID)...)
	rig.sweepPass()
	for event, n := range rig.watch(t, successor, handoverNew, handoverRole) {
		received[event] += n
	}
	t.Run("unmarked receipt-shaped messages still hand over", func(t *testing.T) {
		copiesRequireEach(t, received, handoverNew, ordinary...)
		for _, event := range ordinary {
			if n := rig.handedOverCopies(t, handoverNew, event); n != 1 {
				t.Errorf("the successor holds %d copies of ordinary send %s; want one", n, event)
			}
		}
	})
	t.Run("replay keeps the first publication's delivery scope", func(t *testing.T) {
		copiesRequireNone(t, received, handoverNew, replayedBroker)
		copiesRequireEach(t, received, handoverNew, replayedOrdinary)
		if broker, ordinary := rig.handedOverCopies(t, handoverNew, replayedBroker), rig.handedOverCopies(t, handoverNew, replayedOrdinary); broker != 0 || ordinary != 1 {
			t.Errorf("stored after replay and takeover: broker=%d ordinary=%d; want 0 and 1", broker, ordinary)
		}
		for _, event := range []string{replayedBroker, replayedOrdinary} {
			if n := rig.handedOverCopies(t, handoverOld, event); n != 1 {
				t.Errorf("the first session holds %d copies of replayed event %s; want one", n, event)
			}
		}
	})
	t.Run("the successor received the unread agent message", func(t *testing.T) {
		copiesRequireEach(t, received, handoverNew, direct)
	})
	t.Run("the successor received the unread Envoy dead letter", func(t *testing.T) {
		copiesRequireEach(t, received, handoverNew, letter.EventID)
	})
	t.Run("the enrolled session received each receipt once", func(t *testing.T) {
		for _, receipt := range receipts {
			if n := rig.handedOverCopies(t, handoverOld, receipt); n != 1 {
				t.Errorf("the enrolled session's own subject holds %d copies of receipt %s; want one", n, receipt)
			}
		}
	})
	t.Run("the successor received no broker receipt", func(t *testing.T) {
		copiesRequireNone(t, received, handoverNew, receipts...)
		for _, receipt := range receipts {
			if n := rig.handedOverCopies(t, handoverNew, receipt); n != 0 {
				t.Errorf("the successor's own subject holds %d copies of receipt %s; want none", n, receipt)
			}
		}
	})
}

func TestOnlyTheRecordedLegacyControllerNoticeIsRetiredOnTakeover(t *testing.T) {
	t.Parallel()
	const role = "legion-demo-controller"
	const key = "legion-outbox:73:1797665400123456:r2"
	now := time.Now()
	legacy := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+key)
	legacy.Source = "agent"
	legacy.SourceSession = "legion-daemon:DEMO"
	legacy.PayloadSummary = "triage on DEMO-2"
	legacy.Payload = `{"kind":"triage","origin":"daemon","class":"wake","key":"` + key + `"}`
	for _, row := range []struct {
		name   string
		edit   func(*contracts.Envelope)
		proved bool
		want   takenKind
	}{
		{"marked automatic notice", func(*contracts.Envelope) {}, true, takenNone},
		{"old unmarked automatic notice", func(item *contracts.Envelope) {
			item.DedupeKey = "envoy.role.forward.publish.legion-outbox:73"
			item.Payload = `{"kind":"triage"}`
		}, true, takenNone},
		{"no-session role send with the same metadata", func(item *contracts.Envelope) {
			item.SourceSession = ""
		}, false, takenRoleCopy},
		{"unverified session that names the daemon", func(*contracts.Envelope) {}, false, takenRoleCopy},
		{"deliberate send with the same text and payload", func(item *contracts.Envelope) {
			item.SourceSession = "ses_helpful_agent"
		}, false, takenRoleCopy},
		{"same daemon with a different key", func(item *contracts.Envelope) {
			item.DedupeKey = contracts.RoleForwardDedupePrefix + "legion-outbox:74"
		}, true, takenRoleCopy},
		{"same key and text without the provenance", func(item *contracts.Envelope) {
			item.Payload = `{"kind":"triage","origin":"daemon"}`
		}, true, takenRoleCopy},
		{"Dispatch feed", func(item *contracts.Envelope) {
			item.Source = "dispatch"
			item.SourceSession = ""
			item.DedupeKey = "dispatch.controller.feed.DEMO"
		}, false, takenRoleCopy},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := legacy
			row.edit(&item)
			stored := bus.StoredMessage{
				Subject: contracts.LegacyAgentSubject(handoverOld),
				Data:    marshalListenerEnvelope(t, item), Time: now,
				Keep: bus.Keep{Receipts: row.proved},
			}
			_, got := takenMessage(stored, bus.TakeoverRecord{Role: role, Previous: handoverOld}, true, now)
			if got != row.want {
				t.Errorf("takeover classified the stored frame as %v, want %v", got, row.want)
			}
		})
	}
}

func TestOrdinaryControllerPublishesResemblingOldNoticesSurviveHandover(t *testing.T) {
	t.Parallel()
	const role = "legion-demo-controller"
	rig := newCopiesRig(t)
	rig.deps.legionKeyPolicy = legionKeyObserve
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(role)})
	old, _, expected := rig.handoverUnread(t, handoverOld, handoverOldProcess, "agent", 0, role)
	sender := "ses_handover_controller_sender"
	rig.register(t, sender, nil)
	var sent []string
	for _, row := range []struct{ session, key string }{
		{"", "legion-outbox:91"},
		{sender, "legion-outbox:92"},
	} {
		payload := `{"kind":"triage","origin":"daemon","class":"wake","key":"` + row.key + `"}`
		body, err := json.Marshal(listenerwire.PublishRequest{
			Topic: contracts.RoleTopicPrefix + role,
			Keep:  new(false),
			MessageBody: listenerwire.MessageBody{
				Source: "agent", SourceSession: row.session, DedupeKey: row.key,
				Message: "triage on DEMO-2", Payload: &payload,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", string(body)))
		var answer struct {
			EventID string `json:"event_id"`
			Holder  string `json:"holder"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); recorder.Code != http.StatusOK ||
			err != nil || answer.Holder != handoverOld || answer.EventID == "" {
			t.Fatalf("publish by %q = %d %s (%v), want an accepted message for %s",
				row.session, recorder.Code, recorder.Body.String(), err, handoverOld)
		}
		sent = append(sent, answer.EventID)
	}
	seqs := copiesSeqs(t, receiveFrames(t, old, len(sent)), sent...)
	rig.requireUnacknowledged(t, handoverOld, seqs, sent...)
	rig.stopCleanly(t, handoverOld, handoverOldProcess, old, role)

	successor := rig.startTaker(t, handoverNew)
	rig.claimReplacing(t, handoverNew, role, handoverOld, "")
	received := rig.watch(t, successor, handoverNew, role, append(expected, sent...)...)
	copiesRequireEach(t, received, handoverNew, sent...)
	for _, event := range sent {
		if n := rig.handedOverCopies(t, handoverNew, event); n != 1 {
			t.Errorf("the successor holds %d copies of ordinary publish %s; want one", n, event)
		}
	}
}

func TestTheHandoverHoldsForEachRoleAndForTheMessagesAPersonSent(t *testing.T) {
	t.Parallel()
	t.Run("1 the replaced session held two roles, and the new session claims both", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: func(role string, seq uint64) error {
			return errors.Join(copiesRelayCopyHeld(handoverRole)(role, seq), copiesRelayCopyHeld(handoverOther)(role, seq))
		}})
		old, direct, role := rig.handoverUnread(t, handoverOld, handoverOldProcess, "agent", 1, handoverRole, handoverOther)
		rig.stopCleanly(t, handoverOld, handoverOldProcess, old, handoverRole, handoverOther)

		taker := rig.startTaker(t, handoverNew)
		rig.claimReplacing(t, handoverNew, handoverRole, handoverOld, "")
		rig.claimReplacing(t, handoverNew, handoverOther, handoverOld, "")
		received := rig.watch(t, taker, handoverNew, handoverRole, append(direct, role...)...)
		rig.awaitHandoverIdle(t, handoverOther)

		t.Run("case: the new session receives the unread role message of each of the two roles", func(t *testing.T) {
			copiesRequireEach(t, received, handoverNew, role...)
		})
		t.Run("case: the new session receives the unread direct message, and the stream holds one copy of it", func(t *testing.T) {
			copiesRequireEach(t, received, handoverNew, direct...)
			for _, eventID := range direct {
				if n := rig.handedOverCopies(t, handoverNew, eventID); n != 1 {
					t.Errorf("%s's own subject holds %d copies of %s after two claims naming %s; want exactly one", handoverNew, n, eventID, handoverOld)
				}
			}
		})
	})

	t.Run("2 the replaced session held two roles, and the new session claims one of them", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: func(role string, seq uint64) error {
			return errors.Join(copiesRelayCopyHeld(handoverRole)(role, seq), copiesRelayCopyHeld(handoverOther)(role, seq))
		}})
		old, _, role := rig.handoverUnread(t, handoverOld, handoverOldProcess, "agent", 1, handoverRole, handoverOther)
		other := role[1]
		rig.stopCleanly(t, handoverOld, handoverOldProcess, old, handoverRole, handoverOther)

		taker := rig.startTaker(t, handoverNew)
		rig.claimReplacing(t, handoverNew, handoverRole, handoverOld, "")
		received := rig.watch(t, taker, handoverNew, handoverRole, role[0])
		rig.awaitHandoverIdle(t, handoverOther)

		t.Run("control: the new session does not receive the role message of the role it did not claim", func(t *testing.T) {
			copiesRequireNone(t, received, handoverNew, other)
		})
		t.Run("case: the role message of the role the new session did not claim waits on that role's kept lane", func(t *testing.T) {
			if n := rig.keptCopiesOf(t, handoverOther, other); n != 1 {
				t.Errorf("role %s's kept lane holds %d copies of %s; want exactly one", handoverOther, n, other)
			}
		})

		next := rig.startTaker(t, handoverNext)
		rig.claim(t, handoverNext, handoverOther, false)
		later := rig.watch(t, next, handoverNext, handoverOther, other)
		t.Run("case: the next session to claim that role receives it", func(t *testing.T) {
			copiesRequireEach(t, later, handoverNext, other)
		})
	})

	t.Run("3 a session a person messaged handed its role back and stopped, and a session of its principal replaces it", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(handoverRole)})
		addressed, direct, role := rig.handoverUnread(t, handoverAddressed, handoverAddressedProcess, "dispatch", 2, handoverRole)
		rig.stopCleanly(t, handoverAddressed, handoverAddressedProcess, addressed, handoverRole)

		heir := startCopiesStandIn(t, rig.url, handoverHeir, answerDone)
		rig.register(t, handoverHeir, map[string]any{"client_instance_id": handoverHeirProcess})
		rig.claimReplacing(t, handoverHeir, handoverRole, handoverAddressed, handoverHeirProcess)
		received := rig.watch(t, heir, handoverHeir, handoverRole, append(direct, role...)...)

		t.Run("case: the session that replaced it receives each unread message a person sent it", func(t *testing.T) {
			copiesRequireEach(t, received, handoverHeir, direct...)
		})
		t.Run("case: the session that replaced it receives its unread role message", func(t *testing.T) {
			copiesRequireEach(t, received, handoverHeir, role...)
		})
	})

	t.Run("4 a session names a session a person messaged that is still live", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(handoverRole)})
		addressed, direct, role := rig.handoverUnread(t, handoverAddressed, handoverAddressedProcess, "dispatch", 1, handoverRole)
		seqs := map[string]uint64{}
		for _, message := range rig.stored(t, contracts.LegacyAgentSubject(handoverAddressed)) {
			seqs[message.item.EventID] = message.seq
		}

		heir := startCopiesStandIn(t, rig.url, handoverHeir, answerDone)
		rig.register(t, handoverHeir, map[string]any{"client_instance_id": handoverHeirProcess})
		rig.claimReplacing(t, handoverHeir, handoverRole, handoverAddressed, handoverHeirProcess)
		received := rig.watch(t, heir, handoverHeir, handoverRole, role...)

		t.Run("control: while the session a person messaged is live, the session that names it receives none of its direct messages", func(t *testing.T) {
			copiesRequireNone(t, received, handoverHeir, direct...)
			for _, eventID := range direct {
				if n := rig.handedOverCopies(t, handoverHeir, eventID); n != 0 {
					t.Errorf("%s's own subject holds %d copies of %s; want none", handoverHeir, n, eventID)
				}
			}
			rig.requireUnacknowledged(t, handoverAddressed, seqs, direct...)
		})

		rig.deregister(t, handoverAddressed, "")
		addressed.close()
		rig.awaitNoConsumer(t, handoverAddressed)
		rig.sweepPass()
		after := rig.watch(t, heir, handoverHeir, handoverRole, direct...)
		t.Run("case: once the session a person messaged has stopped, the session that named it receives its unread direct message", func(t *testing.T) {
			copiesRequireEach(t, after, handoverHeir, direct...)
		})
	})
}

func mintedKey(key string) bool {
	return contracts.DedupeKeyNamesTheUpstreamEvent(contracts.Envelope{DedupeKey: key})
}
