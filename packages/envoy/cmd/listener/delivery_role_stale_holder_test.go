package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func storeSessionHeartbeat(t *testing.T, client *bus.Client, sessionID string, heartbeat time.Time) {
	t.Helper()
	value, err := json.Marshal(session.SessionEntry{
		MachineID:      "test-machine",
		SelfSubscribed: true,
		UpdatedAt:      heartbeat.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode session %s's entry: %v", sessionID, err)
	}
	sessions, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := sessions.Put(sessionID, value); err != nil {
		t.Fatalf("store session %s's entry: %v", sessionID, err)
	}
}

type staleHolderRig struct {
	harness    listenerDeliveryHarness
	holder     string
	forwards   chan *natsgo.Msg
	exceptions *natsgo.Subscription
}

func newStaleHolderRig(t *testing.T, role, holder string, since time.Duration) staleHolderRig {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	holdHarnessDeliveryBounds(t, &harness)
	storeSessionHeartbeat(t, harness.client, holder, harness.sessionClock.Now().Add(-since))
	if _, err := harness.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: holder, MachineID: "test-machine", Role: role}); err != nil {
		t.Fatalf("claim the role: %v", err)
	}
	forwards := make(chan *natsgo.Msg, 4)
	received, err := harness.client.Conn.Subscribe(contracts.LegacyAgentSubject(holder), func(message *natsgo.Msg) {
		select {
		case forwards <- message:
		default:
		}
	})
	if err != nil {
		t.Fatalf("subscribe the holder's subject: %v", err)
	}
	t.Cleanup(func() { _ = received.Unsubscribe() })
	exceptions, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role)
	if err != nil {
		t.Fatalf("subscribe to the exception lane: %v", err)
	}
	t.Cleanup(func() { _ = exceptions.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the test's subscriptions: %v", err)
	}
	return staleHolderRig{harness: harness, holder: holder, forwards: forwards, exceptions: exceptions}
}

func (r staleHolderRig) settled(t *testing.T, role string) (exceptionReason string, forwarded *natsgo.Msg, claimant string) {
	t.Helper()
	cfg := r.harness.config
	awaitKeptHandoversIdle(t, &cfg, role)
	if !cfg.roleForwards.wait(testwait.Context(t)) {
		t.Fatalf("%d role forwards were still unreported when the shared wait gave up", cfg.roleForwards.outstanding())
	}
	if message := r.exceptionBeforeMarker(t); message != nil {
		var exception contracts.Envelope
		if err := json.Unmarshal(message.Data, &exception); err != nil {
			t.Fatalf("decode the delivery exception envelope: %v", err)
		}
		var payload deliveryExceptionPayload
		if err := json.Unmarshal([]byte(exception.Payload), &payload); err != nil {
			t.Fatalf("decode the delivery exception payload: %v", err)
		}
		exceptionReason = payload.Reason
	}
	forwarded = r.forwardBeforeMarker(t)
	claimant, err := r.harness.registry.RoleHolder(role)
	if err != nil {
		t.Fatalf("read the role's claim after the delivery: %v", err)
	}
	return exceptionReason, forwarded, claimant
}

func (r staleHolderRig) exceptionBeforeMarker(t *testing.T) *natsgo.Msg {
	t.Helper()
	token := "marker " + id.New()
	marker := &natsgo.Msg{Sub: r.exceptions, Reply: markerSubject(r.exceptions.Subject)}
	if err := marker.Respond([]byte(token)); err != nil {
		t.Fatalf("publish the marker to %s: %v", marker.Reply, err)
	}
	heard, err := r.exceptions.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the marker published to %s once the delivery's work ended did not reach the exception lane's probe: %v", marker.Reply, err)
	}
	if heard.Subject == marker.Reply && string(heard.Data) == token {
		return nil
	}
	return heard
}

func (r staleHolderRig) forwardBeforeMarker(t *testing.T) *natsgo.Msg {
	t.Helper()
	subject := contracts.LegacyAgentSubject(r.holder)
	marker := listenerTestEnvelope(subject, "forward-marker-"+id.New())
	if err := r.harness.client.Conn.Publish(subject, marshalListenerEnvelope(t, marker)); err != nil {
		t.Fatalf("publish the marker to %s: %v", subject, err)
	}
	message := testwait.Receive(t, "the marker published to "+subject+" once the delivery's work ended", r.forwards)
	var heard contracts.Envelope
	if err := json.Unmarshal(message.Data, &heard); err == nil && heard.EventID == marker.EventID {
		return nil
	}
	return message
}

// TestCoreRoleDeliverySkipsAHolderThatStoppedHeartbeating covers role delivery's test of a role's
// holder (sessionIsLive, session.StateOf), which resolveCoreRoleHolder applies for the role lane:
// a claim naming a session whose record is still in the session bucket, and so answers every
// read, but whose last registration is past session.LiveWindow is a holder role delivery does not
// forward to, because a message dropped into a session that is not answering reaches nobody. The
// lane keeps the message on the role's kept lane instead (roleKeepable), for the next session that
// holds the role live - this holder answering again, or a successor - and publishes no delivery
// exception, since the message is not lost. What the lane does not do is take the role away: a
// holder inside session.GoneHorizon is unresponsive and not gone, so its claim stands and only the
// role reaper, finding it gone, ever releases one. The same holder, registering, takes the
// message: the state of its record is what separates the two, and nothing else about the two
// deliveries differs.
func TestCoreRoleDeliverySkipsAHolderThatStoppedHeartbeating(t *testing.T) {
	t.Parallel()
	const (
		role   = "reviewer"
		holder = "ses_role_heartbeat"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	holderSubject := contracts.LegacyAgentSubject(holder)
	for _, tc := range []struct {
		name          string
		since         time.Duration
		wantDelivered bool
	}{
		{"a holder that registered a moment ago", time.Second, true},
		{"a holder whose last registration is past the live window", session.LiveWindow + time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newStaleHolderRig(t, role, holder, tc.since)

			item := listenerTestEnvelope(roleTopic, "role-holder-heartbeat")
			rig.harness.coreHandler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})

			exceptionReason, forwarded, claimant := rig.settled(t, role)
			if !tc.wantDelivered {
				if forwarded != nil {
					var delivered contracts.Envelope
					if err := json.Unmarshal(forwarded.Data, &delivered); err != nil {
						t.Fatalf("decode the message the stale holder received: %v", err)
					}
					t.Fatalf("the role lane delivered event %s to %s on %s, whose session record last registered %s ago - past session.LiveWindow (%s); want no forward to the unresponsive holder, the message kept and its claim left where it is",
						delivered.EventID, holder, holderSubject, tc.since, session.LiveWindow)
				}
				if exceptionReason != "" || claimant != holder {
					t.Fatalf("a role whose holder last registered %s ago: exception reason %q, claim now held by %q; want no exception, since the message is kept, and the claim still held by %s",
						tc.since, exceptionReason, claimant, holder)
				}
				if kept := waitForKeptRoleMessage(t, rig.harness.client, role, item.EventID); kept.Topic != roleTopic {
					t.Fatalf("the kept copy's topic is %q, want the role topic %s it was published on", kept.Topic, roleTopic)
				}
				return
			}
			if forwarded == nil || exceptionReason != "" || claimant != holder {
				t.Fatalf("a role whose holder heartbeated %s ago: forward to %s received=%t, exception reason %q, claim now held by %q; want the forward, no exception and the claim still held by %s",
					tc.since, holderSubject, forwarded != nil, exceptionReason, claimant, holder)
			}
			var delivered contracts.Envelope
			if err := json.Unmarshal(forwarded.Data, &delivered); err != nil {
				t.Fatalf("decode the message the holder received: %v", err)
			}
			if delivered.EventID != item.EventID || delivered.Topic != roleTopic {
				t.Fatalf("the holder received event %s on topic %s; want the role message %s on %s", delivered.EventID, delivered.Topic, item.EventID, roleTopic)
			}
		})
	}
}

// A sender that holds a queue of its own and redelivers from it - the Legion daemon's notice
// queue, a phase worker's stall reminder - opts out of the keep. That opt-out is the publish
// route's own request field and nothing else: no envelope carries a keep key, so a raw role
// publish on the lane cannot ask for it and the lane always keeps (keepForNextHolder), and the
// opt-out can only be exercised through POST /v1/messages/publish, which answers its sender
// rather than publishing an exception.
//
// So that sender gets the refusal it had before the kept lane, by the route's own shape: with
// keep: false against a role nobody claims - one of the two states the listener keeps for, beside
// a claim whose holder is not live (roleKeepable), which
// TestAPublishWithKeepFalseToALapsedClaimIsRefusedAndKeepsNothing covers - nothing is kept and
// the answer is the 404 naming unclaimed, which the Legion daemon reads as notify.ErrNoHolder.
func TestAPublishWithKeepFalseToAnUnclaimedRoleIsRefusedAndKeepsNothing(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t))
	holdHarnessDeliveryBounds(t, &harness)

	refusal, _ := publishThrough(harness.publishDeps(t),
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","message":"the sender redelivers this itself","keep":false}`)

	if refusal.Code != http.StatusNotFound {
		t.Fatalf("publish with keep: false to an unclaimed role: status %d, body %s; want 404", refusal.Code, refusal.Body.String())
	}
	var answer listenerwire.RoleRefusal
	if err := json.Unmarshal(refusal.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the refusal %s: %v", refusal.Body.String(), err)
	}
	if answer.Reason != roles.Unclaimed || answer.Holder != "" {
		t.Fatalf("the refusal is %+v, want reason unclaimed naming no holder", answer)
	}
	assertNothingKept(t, harness.client, role)
}
