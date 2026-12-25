package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storedOrigins(t *testing.T, client *bus.Client, subject, eventID string) [][]string {
	t.Helper()
	messages, err := readStoredFrom(testwait.Context(t), client, subject, 1)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	var origins [][]string
	for _, message := range messages {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) != nil || item.EventID != eventID {
			continue
		}
		raw, err := client.JS().GetMsg(bus.Stream, message.Sequence)
		if err != nil {
			t.Fatalf("read the message at %d on %s: %v", message.Sequence, subject, err)
		}
		origins = append(origins, raw.Header[originWire])
	}
	return origins
}

func requireEachOrigin(t *testing.T, client *bus.Client, what, subject, eventID, want string) {
	t.Helper()
	originsOf(t, client, subject, eventID)
	copies := storedOrigins(t, client, subject, eventID)
	t.Logf("%s: subject %s, event %s, %d stored copies, Envoy-Origin-Subject per copy %q, want [%s] alone", what, subject, eventID, len(copies), copies, want)
	for i, got := range copies {
		requireOrigin(t, fmt.Sprintf("%s (stored copy %d of %d on %s)", what, i+1, len(copies), subject), got, want)
	}
}

func storeAsPublisher(t *testing.T, client *bus.Client, url string, item contracts.Envelope, origins ...string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the publisher's JetStream context: %v", err)
	}
	header := natsgo.Header{natsgo.MsgIdHdr: {item.DedupeKey}}
	for _, origin := range origins {
		header.Add(originWire, origin)
	}
	ack, err := js.PublishMsg(&natsgo.Msg{Subject: item.Topic, Header: header, Data: marshalListenerEnvelope(t, item)})
	if err != nil {
		t.Fatalf("the publisher's store on %s: %v", item.Topic, err)
	}
	raw, err := client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the publisher's message back at %d: %v", ack.Sequence, err)
	}
	t.Logf("the stored source message on %s (seq %d), read back from the stream: Envoy-Origin-Subject %q", raw.Subject, ack.Sequence, raw.Header[originWire])
}

func handOverAfterCrash(t *testing.T, rig *copiesRig, old *sessionStandIn, role, previous, successor, eventID string) {
	t.Helper()
	receiveFrames(t, old, 1)
	rig.crash(t, previous, old)
	rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
	taker := rig.startTaker(t, successor)
	rig.claimReplacing(t, successor, role, previous, "")
	rig.watch(t, taker, successor, role, eventID)
}

// TestAnOriginFromAPublisherThatIsNoListenerIsKeptOnlyWhereKeepOfTrustsIt holds the store call's
// origin to bus.KeepOf's rule: a forged Envoy-Origin-Subject that Dispatch's grant stores on the
// three-token agent subject stays on the successor's hand-over, and the
// forward retry and the hand-over of a copy on a project agent subject or of a role-lane message
// replace a forged value with the subject the message was first published on.
func TestAnOriginFromAPublisherThatIsNoListenerIsKeptOnlyWhereKeepOfTrustsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"the forward retry", forgedOriginForwardRetry},
		{"the hand-over of a copy whose first origin the listener stored", forgedOriginForwardedOnce},
		{"the hand-over of a copy on the three-token agent subject", forgedOriginThreeToken},
		{"the hand-over of a copy on a project agent subject", forgedOriginProjectForm},
		{"the hand-over of a role-lane message", forgedOriginRoleLane},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func forgedOriginForwardRetry(t *testing.T) {
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_forged_retry_a", "ses_forged_retry_b", "forged-retry"
	routes := rig.mux
	forging := http.NewServeMux()
	forging.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages/publish" {
			r.Header.Set(originWire, originForged)
			t.Logf("the publish request carries its caller's own %s %q", originWire, r.Header.Values(originWire))
		}
		routes.ServeHTTP(w, r)
	})
	rig.mux = forging
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, "a publish whose late forward was withdrawn, its caller's origin forged")
	rig.mux = routes
	subject := contracts.RoleTopicPrefix + role
	requireEachOrigin(t, rig.harness.client, "the withdrawn forward to "+a+" (the retry's stored source)", contracts.LegacyAgentSubject(a), withdrawn.eventID, subject)
	requireEachOrigin(t, rig.harness.client, "the forward to "+b+" past the frame withdrawn from "+a, contracts.LegacyAgentSubject(b), withdrawn.eventID, subject)
}

func forgedOriginForwardedOnce(t *testing.T) {
	rig := newCopiesRig(t)
	const role, previous, successor = "forged-forwarded-handover", "ses_forged_forwarded_previous", "ses_forged_forwarded_successor"
	const origin = "notifications.envoy.notice.PRIV.ses_origin_first"
	old := rig.startHolder(t, previous)
	rig.claim(t, previous, role, false)
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "forged-forwarded-handover")
	item.Source = "envoy"
	storeAsPublisher(t, rig.harness.client, rig.url, item, origin, originForged)
	handOverAfterCrash(t, rig, old, role, previous, successor, item.EventID)
	requireEachOrigin(t, rig.harness.client, "the successor's copy of the earlier forward", contracts.LegacyAgentSubject(successor), item.EventID, origin)
}

func forgedOriginThreeToken(t *testing.T) {
	rig := newCopiesRig(t)
	const role, previous, successor = "forged-alone-handover", "ses_forged_alone_previous", "ses_forged_alone_successor"
	old := rig.startHolder(t, previous)
	rig.claim(t, previous, role, false)
	stored := contracts.LegacyAgentSubject(previous)
	item := listenerTestEnvelope(stored, "forged-alone-handover")
	item.Source = "envoy"
	storeAsPublisher(t, rig.harness.client, rig.url, item, originForged)
	handOverAfterCrash(t, rig, old, role, previous, successor, item.EventID)
	requireEachOrigin(t, rig.harness.client, "the successor's copy of an Envoy message a listener's grant stored on "+stored, contracts.LegacyAgentSubject(successor), item.EventID, originForged)
}

func forgedOriginProjectForm(t *testing.T) {
	rig := newCopiesRig(t)
	const role, previous, successor = "forged-form-handover", "ses_forged_form_previous", "ses_forged_form_successor"
	old := rig.startHolder(t, previous)
	rig.claim(t, previous, role, false)
	stored := contracts.AgentTopicPrefix + originProject + "." + previous
	item := listenerTestEnvelope(stored, "forged-form-handover")
	item.Source = "envoy"
	storeAsPublisher(t, rig.harness.client, rig.url, item, originForged)
	handOverAfterCrash(t, rig, old, role, previous, successor, item.EventID)
	requireEachOrigin(t, rig.harness.client, "the successor's copy of a message first published on "+stored, contracts.LegacyAgentSubject(successor), item.EventID, stored)
}

func forgedOriginRoleLane(t *testing.T) {
	rig := newCopiesRig(t)
	role := originProject + ".forged-lane-handover"
	const previous, successor = "ses_forged_lane_previous", "ses_forged_lane_successor"
	subject := contracts.RoleTopicPrefix + role
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(role)})
	lane, _, err := bus.ConnectRoleLane([]string{rig.url}, rig.deps.delivery.machineID, coreNATSDeliveryHandler(*rig.deps.delivery), heldClient(t)...)
	if err != nil {
		t.Fatalf("open the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	publisher := testnats.Connect(t, rig.url)
	t.Cleanup(publisher.Close)
	old := rig.startHolder(t, previous)
	rig.claim(t, previous, role, false)
	item := publishOnLane(t, publisher, subject, subject, originForged, "a role message its holder had not read when it was replaced")
	requireEachOrigin(t, rig.harness.client, "the role lane's forward to "+previous+" (the hand-over's stored source)", contracts.LegacyAgentSubject(previous), item.EventID, subject)
	onRole := storedOrigins(t, rig.harness.client, subject, item.EventID)
	t.Logf("the publisher's message on %s, read back from the stream: %d stored copies %q", subject, len(onRole), onRole)
	handOverAfterCrash(t, rig, old, role, previous, successor, item.EventID)
	requireEachOrigin(t, rig.harness.client, "the hand-over's copy on the kept lane", bus.KeptRoleSubject(role), item.EventID, subject)
	requireEachOrigin(t, rig.harness.client, "the successor's copy of the role message", contracts.LegacyAgentSubject(successor), item.EventID, subject)
}
