package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAControllerThatTakesItsRoleAfterTheOrdinaryHourGetsItsOwnMessageOnce(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const sender, controllerSession, lateImplementer = "ses_late_receipt_sender", "ses_late_receipt_controller", "ses_late_receipt_implementer"
	const controllerRole, ordinaryRole = "legion-tt-controller", "legion-tt-tt-1-implementer"
	publish := sessionPublisher(t, rig.listeners[0], sender)
	senderFrames := rig.senderReceives(sender)
	direct := publish(controllerRole, "A note the sender wrote for the controller alone", "late-receipt-controller")
	ordinaryAnswer := publish(ordinaryRole, "A note for an implementer that nobody holds", "late-receipt-implementer")
	var ordinaryReceipt listenerwire.PublishResponse
	if err := json.Unmarshal(ordinaryAnswer.Body.Bytes(), &ordinaryReceipt); err != nil || ordinaryAnswer.Code != http.StatusAccepted || !ordinaryReceipt.Kept {
		t.Fatalf("the publish to the vacant role %s answered %d %s (%v), want 202 kept", ordinaryRole, ordinaryAnswer.Code, ordinaryAnswer.Body.String(), err)
	}
	ordinary := rig.copyOf(ordinaryRole, ordinaryReceipt.EventID)
	rig.settle(controllerRole)
	rig.settle(ordinaryRole)
	rig.holdClock(ordinary.stored.Add(time.Hour + time.Minute))
	rig.sweep()
	rig.waitPassed(ordinaryRole, ordinary.sequence)

	controllerFrames := startStandIn(t, rig.uri, controllerSession)
	rig.claim(rig.listeners[1], controllerSession, controllerRole, liveRoleActEntry)
	rig.settle(controllerRole)
	received, marker := framesBeforeMarker(t, rig, controllerSession, controllerFrames)
	var sent listenerwire.PublishResponse
	_ = json.Unmarshal(direct.Body.Bytes(), &sent)
	if len(received) != 1 || sent.EventID == "" || received[0].EventID != sent.EventID {
		t.Fatalf("the controller session that took the role after the ordinary hour received %d messages %v, want once the message its sender addressed to it (the publish answered %d %s)",
			len(received), eventIDsOf(received), direct.Code, strings.TrimSpace(direct.Body.String()))
	}

	if direct.Code != http.StatusAccepted || !sent.Kept {
		t.Fatalf("the publish to the vacant controller answered %d %s, want 202 kept", direct.Code, direct.Body.String())
	}
	held, cursorSubject := controllerRetentionCopy(rig, controllerRole, sent.EventID)
	if cursorSubject != "notifications.envoy.kept.for.180.cursor."+controllerRole {
		t.Fatalf("the controller's message was kept under cursor %s, want the 180-minute cursor", cursorSubject)
	}
	if want := held.stored.Add(3 * time.Hour).UnixMilli(); sent.KeptUntil != want {
		t.Fatalf("the publish answer keeps the controller's message until %d, want %d, three hours after it was stored", sent.KeptUntil, want)
	}
	if got := received[0].KeptAt; got == nil || *got != held.stored.UnixMilli() {
		t.Fatalf("the controller's frame carries kept_at %v, want %d, the time its copy was stored", got, held.stored.UnixMilli())
	}
	if letters := rig.deadLetters(sender, sent.EventID); len(letters) != 0 {
		t.Fatalf("the sender holds %d dead letters of the message it sent to the controller, want none: %+v", len(letters), letters)
	}

	letters := rig.deadLetters(sender, ordinary.item.EventID)
	if len(letters) != 1 || !strings.Contains(letters[0].Payload, hourExpiryExplained) {
		t.Fatalf("the sender holds %d dead letters of its message to the vacant ordinary role, want one that says the hour ended with no holder: %+v", len(letters), letters)
	}
	senderFrames.receivedDeadLetter(t, letters[0], ordinary)
	for _, subject := range []string{
		contracts.LegacyAgentSubject(controllerSession),
		"notifications.legion.tt.controller",
		contracts.RoleTopicPrefix + controllerRole,
		bus.KeptRoleSubject(controllerRole),
		"notifications.envoy.kept.for.180.role." + controllerRole,
	} {
		if copies := copiesNaming(rig.envelopesOn(subject), ordinary.item.EventID); len(copies) != 0 {
			t.Fatalf("%s holds %d copies of the ordinary role's message or its dead letter, want none: %+v", subject, len(copies), copies)
		}
	}
	rig.checkNoLateExpiryDelivery(ordinaryRole, lateImplementer)

	rig.sweep()
	assertControllerRetentionPassed(rig, controllerRole, cursorSubject, held)
	var stored []string
	for _, item := range rig.envelopesOn(contracts.LegacyAgentSubject(controllerSession)) {
		if item.EventID != marker {
			stored = append(stored, item.EventID)
		}
	}
	if len(stored) != 1 || stored[0] != sent.EventID {
		t.Fatalf("the controller session's subject holds %v, want only the message %s", stored, sent.EventID)
	}
	noFurtherFrame(t, rig.client().Conn, controllerSession, controllerFrames)
}

func sessionPublisher(t *testing.T, listener *hourListener, sender string) func(role, text, key string) *httptest.ResponseRecorder {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-of-the-late-receipt-sender"
	broker.Says(token, sessionAnswer(sender, "ada@example.com", caller.JKT()))
	mux := messageRoutesMux(t, listener.route, newClusterIssuer(t), listenerBrokerTokens(t, broker))
	return func(role, text, key string) *httptest.ResponseRecorder {
		t.Helper()
		fields := roleMessage(role, sender, text)
		fields["idempotency_key"] = key
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, string(mustJSON(t, fields))))
		return answer
	}
}

func framesBeforeMarker(t *testing.T, rig *hourRig, sessionID string, frames <-chan contracts.Envelope) ([]contracts.Envelope, string) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	marker := listenerTestEnvelope(subject, "frame-marker-"+id.New())
	if err := rig.client().Conn.Publish(subject, marshalListenerEnvelope(t, marker)); err != nil {
		t.Fatalf("publish the marker frame to %s: %v", subject, err)
	}
	var before []contracts.Envelope
	for {
		frame := testwait.Receive(t, "the marker frame published to "+sessionID+" after the role's hand-over settled", frames)
		if frame.EventID == marker.EventID {
			return before, marker.EventID
		}
		before = append(before, frame)
	}
}

func eventIDsOf(items []contracts.Envelope) []string {
	found := make([]string, 0, len(items))
	for _, item := range items {
		found = append(found, item.EventID)
	}
	return found
}

func copiesNaming(items []contracts.Envelope, eventID string) []contracts.Envelope {
	var found []contracts.Envelope
	for _, item := range items {
		if item.EventID == eventID || item.SourceEventID == eventID {
			found = append(found, item)
		}
	}
	return found
}
