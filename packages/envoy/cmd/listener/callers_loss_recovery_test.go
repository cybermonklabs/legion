package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldListenerClient connects an owning listener bus client through a ReplyHold on an account of
// the shared test server so each row can withhold one reply, cut the connection and observe the
// caller's recovery without touching any other test's stream or buckets.
func heldListenerClient(t *testing.T) (*bus.Client, *testnats.ReplyHold) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	return client, hold
}

// listenerAwaitWithheld waits until hold has withheld the reply of a request on prefix (and, when
// flush is true, forwarded the PONG of its flush), failing the test if answers receives first.
func listenerAwaitWithheld(t *testing.T, what string, held *testnats.HeldReplies, flush bool, answers <-chan error) {
	t.Helper()
	testwait.Until(t, "the hold to withhold the reply of "+what, func() (struct{}, bool) {
		select {
		case err := <-answers:
			t.Fatalf("%s answered %v before the hold withheld its reply", what, err)
		default:
		}
		select {
		case <-held.Withheld():
		default:
			return struct{}{}, false
		}
		if flush {
			select {
			case <-held.Flushed():
			default:
				return struct{}{}, false
			}
		}
		return struct{}{}, true
	})
}

// listenerLossAnswered holds replies on prefix, runs call, cuts the connection once the reply is
// withheld, requires call to answer while nats.go still reads the connection down, then restores
// the hold and waits for the client to reconnect for what the row verifies next.
func listenerLossAnswered(t *testing.T, hold *testnats.ReplyHold, client *bus.Client, what, prefix string, flush bool, call func() error) error {
	t.Helper()
	held := hold.Hold(prefix)
	answers := make(chan error, 1)
	go func() { answers <- call() }()
	listenerAwaitWithheld(t, what, held, flush, answers)
	hold.Cut()
	err := testwait.Receive(t, what+" whose reply the drop lost", answers)
	connected := client.Connection().Status() == nats.CONNECTED
	hold.Restore()
	if connected {
		t.Fatalf("%s answered %v only once the client was connected again, want it answered while the client was disconnected", what, err)
	}
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().Status() == nats.CONNECTED
	})
	return err
}

// listenerLostWhileCut is listenerLossAnswered for a caller that must answer the loss itself.
func listenerLostWhileCut(t *testing.T, hold *testnats.ReplyHold, client *bus.Client, what, prefix string, flush bool, call func() error) {
	t.Helper()
	if err := listenerLossAnswered(t, hold, client, what, prefix, flush, call); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s whose reply the drop lost answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

// Every durable consumer and edge startup call whose reply the drop of its connection lost recovers
// as its caller requires: awaitDurableBound retries across the outage and succeeds once the
// connection is back; durableProbe treats the unclassified loss as success while still disconnected
// so the self-health monitor does not falsely rebuild; listenerDurable and
// startListenerSubscription's AddConsumer and UpdateConsumer answer the loss so bindListenerDurable
// logs it and binds on the new connection; and an edge listener's streamReader.present answers the
// loss while still disconnected and succeeds on a fresh read once reconnected.
func TestEveryDurableAndEdgeStartCallLostWithItsConnectionRecovers(t *testing.T) {
	t.Parallel()
	noop := func(msg *nats.Msg) { _ = msg.Ack() }

	t.Run("awaitDurableBound", func(t *testing.T) {
		t.Parallel()
		const consumer = "listener-loss-await-bound"
		client, hold := heldListenerClient(t)
		if _, err := startListenerSubscription(t.Context(), client, consumer, noop); err != nil {
			t.Fatalf("bind the durable before the hold: %v", err)
		}
		held := hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer)
		answers := make(chan error, 1)
		go func() {
			answers <- awaitDurableBound(testwait.Context(t), clock.Real(), client, consumer, 25*time.Millisecond, 10*time.Second)
		}()
		listenerAwaitWithheld(t, "awaitDurableBound's ConsumerInfo", held, false, answers)
		hold.Cut()
		testwait.Until(t, "nats.go to read the connection down through the cut", func() (bool, bool) {
			connected := client.Connection().IsConnected()
			return connected, !connected
		})
		select {
		case err := <-answers:
			t.Fatalf("awaitDurableBound answered %v while the connection was still cut, want it to retry until reconnected", err)
		default:
		}
		hold.Restore()
		if err := testwait.Receive(t, "awaitDurableBound once reconnected", answers); err != nil {
			t.Fatalf("awaitDurableBound whose read the drop lost = %v, want nil once reconnected", err)
		}
	})

	t.Run("durableProbe", func(t *testing.T) {
		t.Parallel()
		const consumer = "listener-loss-durable-probe"
		client, hold := heldListenerClient(t)
		if _, err := startListenerSubscription(t.Context(), client, consumer, noop); err != nil {
			t.Fatalf("bind the durable before the hold: %v", err)
		}
		if err := listenerLossAnswered(t, hold, client, "durableProbe", "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, false, func() error {
			return durableProbe(testwait.Context(t), client, consumer)
		}); err != nil {
			t.Fatalf("durableProbe whose read the drop lost = %v, want nil (unclassified error counts as success)", err)
		}
		// Control: once reconnected, deleting the durable makes durableProbe report ErrConsumerNotFound.
		if err := client.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
			t.Fatalf("delete the durable for the control read: %v", err)
		}
		if err := durableProbe(testwait.Context(t), client, consumer); !errors.Is(err, nats.ErrConsumerNotFound) {
			t.Fatalf("durableProbe after deleting the durable = %v, want nats.ErrConsumerNotFound", err)
		}
	})

	t.Run("listenerDurable under bindListenerDurable", func(t *testing.T) {
		t.Parallel()
		const consumer = "listener-loss-lookup"
		client, hold := heldListenerClient(t)
		logs := &logtest.Buffer{}
		logger := logging.NewWithWriter("test", logs)
		held := hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer)
		answers := make(chan error, 1)
		var result durableBind
		go func() {
			var err error
			result, err = bindListenerDurable(testwait.Context(t), clock.Real(), client, consumer, noop, logger, 25*time.Millisecond, 10*time.Second)
			answers <- err
		}()
		listenerAwaitWithheld(t, "listenerDurable's ConsumerInfo", held, false, answers)
		hold.Cut()
		logtest.AwaitLogged(t, logs, "bindListenerDurable to log the lost lookup and retry",
			"subscribe failed, retrying", bus.ErrRequestLostWithConnection.Error())
		hold.Restore()
		if err := testwait.Receive(t, "bindListenerDurable once reconnected", answers); err != nil {
			t.Fatalf("bindListenerDurable whose lookup the drop lost = %v, want nil once reconnected", err)
		}
		if result.attempts < 2 || !client.SubOK() {
			t.Fatalf("bindListenerDurable = %+v (SubOK=%v), want retry after the lost lookup and bound subscription", result, client.SubOK())
		}
	})

	t.Run("startListenerSubscription's AddConsumer under bindListenerDurable", func(t *testing.T) {
		t.Parallel()
		const consumer = "listener-loss-add-consumer"
		client, hold := heldListenerClient(t)
		logs := &logtest.Buffer{}
		logger := logging.NewWithWriter("test", logs)
		held := hold.Hold("$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer)
		answers := make(chan error, 1)
		var result durableBind
		go func() {
			var err error
			result, err = bindListenerDurable(testwait.Context(t), clock.Real(), client, consumer, noop, logger, 25*time.Millisecond, 10*time.Second)
			answers <- err
		}()
		listenerAwaitWithheld(t, "startListenerSubscription's AddConsumer", held, false, answers)
		hold.Cut()
		logtest.AwaitLogged(t, logs, "bindListenerDurable to log the lost create and retry",
			"subscribe failed, retrying", bus.ErrRequestLostWithConnection.Error())
		hold.Restore()
		if err := testwait.Receive(t, "bindListenerDurable once reconnected", answers); err != nil {
			t.Fatalf("bindListenerDurable whose create the drop lost = %v, want nil once reconnected", err)
		}
		if result.attempts < 2 || !client.SubOK() {
			t.Fatalf("bindListenerDurable = %+v (SubOK=%v), want retry reading back the landed durable and binding", result, client.SubOK())
		}
	})

	t.Run("startListenerSubscription's UpdateConsumer under bindListenerDurable", func(t *testing.T) {
		t.Parallel()
		const consumer = "listener-loss-update-consumer"
		client, hold := heldListenerClient(t)
		// Pre-create the durable with a drifted AckWait so startListenerSubscription sends UpdateConsumer.
		drifted := nats.ConsumerConfig{
			Durable:        consumer,
			DeliverSubject: client.Connection().NewInbox(),
			DeliverPolicy:  nats.DeliverNewPolicy,
		}
		applyListenerConsumerPolicy(&drifted, bus.StreamSubjects())
		drifted.AckWait = consumerAckWait / 2
		if _, err := client.JS().AddConsumer(bus.Stream, &drifted); err != nil {
			t.Fatalf("create the drifted durable: %v", err)
		}
		logs := &logtest.Buffer{}
		logger := logging.NewWithWriter("test", logs)
		held := hold.Hold("$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer)
		answers := make(chan error, 1)
		var result durableBind
		go func() {
			var err error
			result, err = bindListenerDurable(testwait.Context(t), clock.Real(), client, consumer, noop, logger, 25*time.Millisecond, 10*time.Second)
			answers <- err
		}()
		listenerAwaitWithheld(t, "startListenerSubscription's UpdateConsumer", held, false, answers)
		hold.Cut()
		logtest.AwaitLogged(t, logs, "bindListenerDurable to log the lost update and retry",
			"subscribe failed, retrying", bus.ErrRequestLostWithConnection.Error())
		hold.Restore()
		if err := testwait.Receive(t, "bindListenerDurable once reconnected", answers); err != nil {
			t.Fatalf("bindListenerDurable whose drift update the drop lost = %v, want nil once reconnected", err)
		}
		if result.attempts < 2 || !client.SubOK() {
			t.Fatalf("bindListenerDurable = %+v (SubOK=%v), want retry after the lost update and bound subscription", result, client.SubOK())
		}
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		if err != nil || info.Config.AckWait != consumerAckWait {
			t.Fatalf("durable after bind = %+v (%v), want AckWait %s", info, err, consumerAckWait)
		}
	})

	t.Run("streamReader.present", func(t *testing.T) {
		t.Parallel()
		// Create the stream through a direct owning client, then connect a non-owning edge client
		// through the hold so no owning-stream ensure interferes with the STREAM.INFO hold.
		uri := testnats.URL(t)
		owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the stream owner: %v", err)
		}
		t.Cleanup(owner.Close)
		hold := testnats.StartReplyHold(t, uri)
		t.Cleanup(hold.Restore)
		client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
		if err != nil {
			t.Fatalf("connect the edge client through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		listenerLostWhileCut(t, hold, client, "streamReader.present", "$JS.API.STREAM.INFO."+bus.Stream, false, func() error {
			return edgeReader.present(client, clock.Real(), streamRead)
		})
		if err := edgeReader.present(client, clock.Real(), streamRead); err != nil {
			t.Fatalf("streamReader.present once reconnected = %v, want nil", err)
		}
	})
}

// A session connection probe (probeRelaySubject) and the DPoP spent-proof store's create and
// release (spentProofs.CheckAndSetDPoPProofUsed, proofSpend.release) whose reply the drop of their
// connection lost each answer while the client is still disconnected: the probe answers the loss
// as a probe that failed, which the rule reads connected for a session whose entry stands; a lost
// proof create answers the loss without recording a spend (and a later check sees the landed create
// as a replay); and a lost proof release under proofReleasingWriter logs a WARN naming the loss
// and still writes 503.
func TestEveryProbeAndDPoPCallLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()

	t.Run("probeRelaySubject", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_probe_loss"
		uri := testnats.URL(t)
		direct := testnats.Connect(t, uri)
		t.Cleanup(direct.Close)
		sub, err := direct.Subscribe(bus.DeliverSubject(sessionID), func(msg *nats.Msg) {
			_ = msg.Respond([]byte("ok"))
		})
		if err != nil {
			t.Fatalf("subscribe the session relay subject: %v", err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		if err := direct.Flush(); err != nil {
			t.Fatalf("flush the session relay subscription: %v", err)
		}
		hold := testnats.StartReplyHold(t, uri)
		t.Cleanup(hold.Restore)
		client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		// A standing fake clock prevents the 1 s probe timeout from firing: only the drop ends the probe.
		fake := clocktest.New(time.Now())
		var heard relayProbe
		var probeErr error
		if err := listenerLossAnswered(t, hold, client, "probeRelaySubject", bus.DeliverSubject(sessionID), true, func() error {
			heard, probeErr = probeRelaySubject(testwait.Context(t), fake, client, nil, sessionID)
			return nil
		}); err != nil {
			t.Fatalf("probeRelaySubject: %v", err)
		}
		if heard != relayFailed || !errors.Is(probeErr, bus.ErrRequestLostWithConnection) {
			t.Fatalf("probeRelaySubject whose reply the drop lost heard %d with %v, want the failed probe naming %v", heard, probeErr, bus.ErrRequestLostWithConnection)
		}
		if heard, err := probeRelaySubject(testwait.Context(t), fake, client, nil, sessionID); heard != relayAnswered || err != nil {
			t.Fatalf("probeRelaySubject once reconnected heard %d with %v, want the reply", heard, err)
		}
	})

	// A probe whose connection is already reconnecting when it starts waits for the connection
	// until its own second ends, and nothing was sent: that is a probe that failed, naming the
	// reconnect, never silence, though the caller's context lives on.
	t.Run("probeRelaySubject while its connection reconnects", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_probe_reconnecting"
		proxy := testnats.StartProxy(t, testnats.URL(t))
		client, err := bus.Connect([]string{proxy.URL()}, bus.WithReconnectWait(10*time.Millisecond))
		if err != nil {
			t.Fatalf("connect through the proxy: %v", err)
		}
		t.Cleanup(client.Close)
		proxy.Cut()
		testwait.Eventually(t, "the client to lose its connection", func() bool { return !client.Connected() })
		heard, err := probeRelaySubject(testwait.Context(t), clock.Real(), client, nil, sessionID)
		if heard != relayFailed || !errors.Is(err, bus.ErrReconnecting) {
			t.Fatalf("a probe made while the connection reconnects heard %d with %v, want the failed probe naming %v", heard, err, bus.ErrReconnecting)
		}
	})

	t.Run("spentProofs.CheckAndSetDPoPProofUsed", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{
			Bucket:  bus.DPoPProofBucket,
			Storage: nats.MemoryStorage,
		})
		if err != nil {
			t.Fatalf("open the DPoP proof bucket: %v", err)
		}
		store := spentProofs{kv: kv}
		var spend proofSpend
		var used bool
		listenerLostWhileCut(t, hold, client, "spentProofs.CheckAndSetDPoPProofUsed", "$KV."+bus.DPoPProofBucket+".", false, func() error {
			var err error
			used, err = store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &spend), "jti-loss-1", "", "", "", "https://envoy.example/v1/sessions", time.Time{})
			return err
		})
		if used || spend.key != "" {
			t.Fatalf("after a lost create: used=%v spend=%+v, want used=false and empty spend", used, spend)
		}
		// Once reconnected, presenting the same proof sees the landed create as a replay, while a
		// fresh proof succeeds and records its spend.
		if replay, err := store.CheckAndSetDPoPProofUsed(testwait.Context(t), "jti-loss-1", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || !replay {
			t.Fatalf("presenting the same proof after reconnect = (%v, %v), want (true, nil)", replay, err)
		}
		if freshUsed, err := store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &spend), "jti-loss-2", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || freshUsed || spend.key == "" {
			t.Fatalf("presenting a fresh proof after reconnect = (%v, %v) spend=%+v, want (false, nil) with spend recorded", freshUsed, err, spend)
		}
	})

	t.Run("proofSpend.release under proofReleasingWriter", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{
			Bucket:  bus.DPoPProofBucket,
			Storage: nats.MemoryStorage,
		})
		if err != nil {
			t.Fatalf("open the DPoP proof bucket: %v", err)
		}
		store := spentProofs{kv: kv}
		var spend proofSpend
		if used, err := store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &spend), "jti-release-1", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || used || spend.key == "" {
			t.Fatalf("record the proof before release: used=%v err=%v spend=%+v", used, err, spend)
		}
		logs := &logtest.Buffer{}
		logger := logging.NewWithWriter("test", logs)
		rec := httptest.NewRecorder()
		writer := &proofReleasingWriter{
			ResponseWriter: rec,
			r:              httptest.NewRequest(http.MethodGet, "/v1/sessions", nil),
			spend:          &spend,
			logger:         logger,
		}
		if err := listenerLossAnswered(t, hold, client, "proofSpend.release", "$KV."+bus.DPoPProofBucket+"."+spend.key, false, func() error {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return nil
		}); err != nil {
			t.Fatalf("proofReleasingWriter.WriteHeader: %v", err)
		}
		if rec.Code != http.StatusServiceUnavailable || spend.key != "" {
			t.Fatalf("after lost release: code=%d spend=%+v, want 503 and cleared spend", rec.Code, spend)
		}
		if lines := logs.Lines("listener: a 503 could not give its request's DPoP proof back"); !strings.Contains(lines, `"level":"WARN"`) ||
			!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("proofReleasingWriter logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
		}
		// Control: once reconnected, spending and releasing a fresh proof succeeds and lets it be presented again.
		var fresh proofSpend
		if used, err := store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &fresh), "jti-release-2", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || used || fresh.key == "" {
			t.Fatalf("record the control proof: used=%v err=%v spend=%+v", used, err, fresh)
		}
		if err := fresh.release(testwait.Context(t)); err != nil {
			t.Fatalf("release the control proof once reconnected: %v", err)
		}
		if used, err := store.CheckAndSetDPoPProofUsed(testwait.Context(t), "jti-release-2", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || used {
			t.Fatalf("re-presenting the released control proof = (%v, %v), want (false, nil)", used, err)
		}
	})
}

// A role forward started through startRoleForward whose publish flush (StartRequestStoredTo) or
// stream acknowledgement (PendingForward.Wait) the drop of its connection lost answers
// bus.ErrRequestLostWithConnection while the client is still disconnected, and sending the same
// forward again under the same Nats-Msg-Id once the connection is back recovers the stored copy.
// The flush row withholds the stream's acknowledgement as well as the flush's PONG, so nothing of
// the server's answer reaches the client: a forward whose acknowledgement is already in its inbox
// when its flush is lost answers that acknowledgement instead (bus's
// TestAConfirmedRequestWhoseAnswerIsInItsInboxAtTheDropAnswersIt).
func TestARoleForwardLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()

	t.Run("StartRequestStoredTo", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		subject := contracts.AgentSubject(contracts.NoProject, "ses_role_fwd_start")
		item := contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "role-fwd-start"}
		msgID := bus.ForwardMsgID(item.DedupeKey, subject)
		forward := startRoleForward(client, clock.Real())

		heldFlush := hold.HoldFlush(subject)
		hold.Hold(subject)
		answers := make(chan error, 1)
		go func() {
			wait, err := forward(context.Background(), subject, item, msgID, 10*time.Second, bus.Keep{})
			if err == nil {
				_, _ = wait()
				err = errors.New("startRoleForward returned nil, want StartRequestStoredTo to fail at the drop")
			}
			answers <- err
		}()
		testwait.Until(t, "the hold to withhold the forward flush's PONG", func() (struct{}, bool) {
			select {
			case err := <-answers:
				t.Fatalf("startRoleForward answered %v before the hold withheld the flush's PONG", err)
			default:
			}
			select {
			case <-heldFlush.Withheld():
				return struct{}{}, true
			default:
				return struct{}{}, false
			}
		})
		hold.Cut()
		err := testwait.Receive(t, "startRoleForward whose flush the drop lost", answers)
		connected := client.Connection().Status() == nats.CONNECTED
		hold.Restore()
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			t.Fatalf("startRoleForward whose flush the drop lost = %v, want bus.ErrRequestLostWithConnection", err)
		}
		if connected {
			t.Fatal("startRoleForward answered only once reconnected, want it failed while disconnected")
		}
		testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
			return client.Connection().Status().String(), client.Connection().Status() == nats.CONNECTED
		})
		wait, err := forward(context.Background(), subject, item, msgID, 10*time.Second, bus.Keep{})
		if err != nil {
			t.Fatalf("startRoleForward once reconnected: %v", err)
		}
		if ack, err := wait(); err != nil || ack.Sequence == 0 {
			t.Fatalf("wait once reconnected = (%+v, %v), want stored ack", ack, err)
		}
	})

	t.Run("PendingForward.Wait", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		subject := contracts.AgentSubject(contracts.NoProject, "ses_role_fwd_wait")
		item := contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "role-fwd-wait"}
		msgID := bus.ForwardMsgID(item.DedupeKey, subject)
		forward := startRoleForward(client, clock.Real())

		listenerLostWhileCut(t, hold, client, "startRoleForward's PendingForward.Wait", subject, true, func() error {
			wait, err := forward(context.Background(), subject, item, msgID, 10*time.Second, bus.Keep{})
			if err != nil {
				return err
			}
			_, err = wait()
			return err
		})
		// Resending under the same Nats-Msg-Id once reconnected recovers the stored copy as a duplicate.
		wait, err := forward(context.Background(), subject, item, msgID, 10*time.Second, bus.Keep{})
		if err != nil {
			t.Fatalf("startRoleForward resend once reconnected: %v", err)
		}
		if ack, err := wait(); err != nil || ack.Sequence == 0 || !ack.Duplicate {
			t.Fatalf("resend wait once reconnected = (%+v, %v), want duplicate ack naming the stored copy", ack, err)
		}
	})
}

// A tick's read of a copied bucket (checkCopiedBuckets, readBuckets) whose reply the drop of its
// connection lost answers the loss while the client is still disconnected: the bucket stays as the
// last read found it, missing here, and the tick warns naming the loss. The next tick, once the
// connection is back, finds the bucket present. The hold withholds the read's reply, then cuts the
// connection and refuses every reconnect until the tick has answered, so a read that waited out its
// own bound answers a deadline, and one that waited for the reconnect never answers.
func TestACopiedBucketReadLostWithItsConnectionIsReadAgainAtTheNextTick(t *testing.T) {
	t.Parallel()
	const bucket = "listener_bucket_read_loss"
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	missing := &missingBuckets{}
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	checkCopiedBuckets(context.Background(), logger, js, []string{bucket}, missing)
	if got := missing.list(); !slices.Equal(got, []string{bucket}) {
		t.Fatalf("a read before the bucket exists left missing = %v, want [%s]", got, bucket)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)

	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bucket)
	ticked := make(chan bucketReads, 1)
	go func() {
		ticked <- checkCopiedBuckets(context.Background(), logger, client.JS(), []string{bucket}, missing)
	}()
	testwait.Receive(t, "the hold to withhold the bucket read's reply", held.Withheld())
	hold.Cut()
	reads := testwait.Receive(t, "the tick whose bucket read the drop lost", ticked)
	if client.Connection().Status() == nats.CONNECTED {
		t.Fatalf("the tick answered %+v only once the client was connected again, want it answered while the client was disconnected", reads)
	}
	if err := reads.unread[bucket]; !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the tick whose read the drop lost left the bucket unread with %v, want bus.ErrRequestLostWithConnection", err)
	}
	if got := missing.list(); !slices.Equal(got, []string{bucket}) {
		t.Fatalf("after the lost read missing = %v, want [%s] as the last read found it", got, bucket)
	}
	if lines := logs.Lines("listener could not read whether its KV buckets exist"); !strings.Contains(lines, `"level":"WARN"`) ||
		!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the tick whose read the drop lost logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
	}
	hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().Status() == nats.CONNECTED
	})
	if reads := checkCopiedBuckets(context.Background(), logger, client.JS(), []string{bucket}, missing); !slices.Equal(reads.present, []string{bucket}) || len(missing.list()) != 0 {
		t.Fatalf("the next tick once the connection was back read %+v and left missing = %v, want the bucket present and none missing", reads, missing.list())
	}
}

// freshLossRig is a lone server with the stream and the selection bucket, its sentinel saying the
// cutover is done; an owning client in the fresh naming mode on the server itself, which sets up
// each row's consumers and records; and a non-owning listener client in the fresh mode through a
// hold (testnats.ReplyHold), whose bind of the listener's durable each row loses one reply of.
type freshLossRig struct {
	setup   *bus.Client
	client  *bus.Client
	hold    *testnats.ReplyHold
	durable string
	logs    *logtest.Buffer
}

func newFreshLossRig(t *testing.T) *freshLossRig {
	t.Helper()
	_, uri := testnats.Start(t)
	setup, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatalf("connect the setup client: %v", err)
	}
	t.Cleanup(setup.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithConsumerNames(consumernames.ModeFresh), bus.WithReconnectWait(10*time.Millisecond), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect the listener's client through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return &freshLossRig{setup: setup, client: client, hold: hold, durable: bus.ListenerDurable("fresh-loss-" + id.New()), logs: &logtest.Buffer{}}
}

// record is the durable's selection record as the bucket holds it.
func (r *freshLossRig) record(t *testing.T) consumernames.Record {
	t.Helper()
	record, _, err := r.setup.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(r.durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", r.durable, err)
	}
	return record
}

// seed writes record as the durable's first record, as an operator's tool leaves one.
func (r *freshLossRig) seed(t *testing.T, record consumernames.Record) {
	t.Helper()
	if _, err := r.setup.SelectionStore().Write(testwait.Context(t), consumernames.DurableKey(r.durable), record, 0); err != nil {
		t.Fatalf("seed the record of %s: %v", r.durable, err)
	}
}

// create makes consumer name on the stream with config, delivering to the setup client's inbox,
// at deliver policy new.
func (r *freshLossRig) create(t *testing.T, config nats.ConsumerConfig) {
	t.Helper()
	config.DeliverPolicy = nats.DeliverNewPolicy
	if _, err := r.setup.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create consumer %s: %v", config.Durable, err)
	}
}

// loseThenBind binds the durable while the hold withholds the first reply to a request on prefix,
// cuts the connection once it is withheld, and requires the bind to log the loss while the
// connection is still down; it then restores the hold and requires the bind to land once the
// connection is back, on an attempt after the lost one.
func (r *freshLossRig) loseThenBind(t *testing.T, prefix string) {
	t.Helper()
	held := r.hold.Hold(prefix)
	answers := make(chan error, 1)
	var result durableBind
	go func() {
		var err error
		result, err = bindListenerDurable(testwait.Context(t), clock.Real(), r.client, r.durable, func(msg *nats.Msg) { _ = msg.Ack() }, logging.NewWithWriter("test", r.logs), 25*time.Millisecond, 10*time.Second)
		answers <- err
	}()
	listenerAwaitWithheld(t, "the bind's request on "+prefix, held, false, answers)
	r.hold.Cut()
	logtest.AwaitLogged(t, r.logs, "the bind to log the lost request and retry", "subscribe failed, retrying", bus.ErrRequestLostWithConnection.Error())
	if r.client.Connection().IsConnected() {
		t.Fatal("the client read connected again while the hold still refused every reconnect, so the row cannot tell a loss answered at the drop from one answered after it")
	}
	r.hold.Restore()
	if err := testwait.Receive(t, "the bind once the connection was back", answers); err != nil {
		t.Fatalf("the bind whose request on %s the drop lost = %v, want nil once the connection was back", prefix, err)
	}
	if result.attempts < 2 || !r.client.SubOK() {
		t.Fatalf("the bind = %+v (SubOK=%v), want an attempt after the lost one and a bound subscription", result, r.client.SubOK())
	}
}

// Every request of the fresh naming mode's bind of the listener's durable whose reply the drop of
// its connection lost ends the bind's attempt while the connection is still down, and
// bindListenerDurable binds on the new connection: the first read of the stream
// (ensureFreshDurable's First), the record's write (consumernames.KVStore through the client's
// requester, clientRequester), the create of the candidate (ensureFreshDurable's Create), whose
// operation the next attempt's Step 0 settles by adopting the consumer the lost create made, the
// read of the current the record names (durableServer.Info), the delete of the fixed name a
// convert's replace left open (durableServer.Delete), which the next attempt's Step 0 reads gone,
// and the read of the stream's identity for an open delete's start (durableNames' StreamID). The
// hold withholds one reply, cuts the connection and refuses every reconnect until the bind has
// logged the loss, so a request that waited out its own bound logs a deadline, not the loss.
func TestEveryFreshModeDurableCallLostWithItsConnectionRecovers(t *testing.T) {
	t.Parallel()
	subjects := bus.StreamSubjects()

	t.Run("ensureFreshDurable's first stream read", func(t *testing.T) {
		t.Parallel()
		r := newFreshLossRig(t)
		r.loseThenBind(t, "$JS.API.STREAM.INFO."+bus.Stream)
		if r.record(t).Current == "" {
			t.Fatal("the bound durable's record names no current")
		}
	})

	t.Run("clientRequester's write of the record", func(t *testing.T) {
		t.Parallel()
		r := newFreshLossRig(t)
		r.loseThenBind(t, "$KV."+consumernames.SessionBucket+".")
		if record := r.record(t); record.Current == "" || record.Op != nil {
			t.Fatalf("the bound durable's record = %+v, want a current and no open operation", record)
		}
	})

	t.Run("ensureFreshDurable's create", func(t *testing.T) {
		t.Parallel()
		r := newFreshLossRig(t)
		r.loseThenBind(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+r.durable+"~")
		current := r.record(t).Current
		var family []string
		for name := range r.setup.JS().ConsumerNames(bus.Stream) {
			if strings.HasPrefix(name, r.durable+"~") {
				family = append(family, name)
			}
		}
		if !slices.Equal(family, []string{current}) {
			t.Fatalf("the stream holds the durable's consumers %v, want the current %s alone: the consumer the lost create made is adopted", family, current)
		}
	})

	t.Run("durableServer.Info of the current", func(t *testing.T) {
		t.Parallel()
		r := newFreshLossRig(t)
		current := consumernames.FreshName(r.durable)
		r.create(t, durableCreateConfig(r.setup, current, r.durable, subjects))
		r.seed(t, consumernames.Record{Current: current, Start: 1})
		r.loseThenBind(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+current)
		if got := r.record(t).Current; got != current {
			t.Fatalf("the bound durable's record names %s, want the current %s it named", got, current)
		}
	})

	t.Run("durableServer.Delete of a convert's fixed name", func(t *testing.T) {
		t.Parallel()
		r := newFreshLossRig(t)
		r.create(t, listenerDurableConfig(r.setup, r.durable, subjects))
		candidate := consumernames.FreshName(r.durable)
		r.create(t, durableCreateConfig(r.setup, candidate, r.durable, subjects))
		r.seed(t, consumernames.Record{Current: candidate, Start: 1, Op: &consumernames.Op{Kind: consumernames.OpReplace, Owner: "test", Old: r.durable, Candidate: candidate, ReservedAt: time.Now()}})
		r.loseThenBind(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+r.durable)
		if _, err := r.setup.JS().ConsumerInfo(bus.Stream, r.durable); !errors.Is(err, nats.ErrConsumerNotFound) {
			t.Fatalf("the fixed name after the bind = %v, want it deleted", err)
		}
		if record := r.record(t); record.Current != candidate || record.Op != nil {
			t.Fatalf("the bound durable's record = %+v, want the current %s and the replace closed", record, candidate)
		}
	})

	t.Run("durableNames' stream read for an open delete", func(t *testing.T) {
		t.Parallel()
		r := newFreshLossRig(t)
		stream, err := r.setup.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		streamID := stream.Config.Metadata[bus.StreamIDMetadataKey]
		if streamID == "" {
			t.Fatalf("the stream carries no %s, so the open delete's start reads no identity", bus.StreamIDMetadataKey)
		}
		gone := consumernames.FreshName(r.durable)
		r.seed(t, consumernames.Record{Current: gone, Start: 1, LastFloor: &consumernames.Floor{Floor: 1, Name: gone, StreamID: streamID},
			Op: &consumernames.Op{Kind: consumernames.OpDelete, Owner: "test", Old: gone, ReservedAt: time.Now()}})
		r.loseThenBind(t, "$JS.API.STREAM.INFO."+bus.Stream)
		if record := r.record(t); record.Current == "" || record.Current == gone || record.Op != nil {
			t.Fatalf("the bound durable's record = %+v, want the delete of %s settled and a current created after it", record, gone)
		}
	})
}
