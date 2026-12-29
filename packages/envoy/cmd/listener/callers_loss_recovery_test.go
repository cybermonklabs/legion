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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func listenerLostWhileCut(t *testing.T, hold *testnats.ReplyHold, client *bus.Client, what, prefix string, flush bool, call func() error) {
	t.Helper()
	if err := listenerLossAnswered(t, hold, client, what, prefix, flush, call); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s whose reply the drop lost answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

func TestEveryDurableAndEdgeStartCallLostWithItsConnectionRecovers(t *testing.T) {
	t.Parallel()
	noop := func(msg *nats.Msg) { _ = msg.Ack() }

	t.Run("awaitDurableBound", func(t *testing.T) {
		t.Parallel()
		const consumer = "listener-loss-await-bound"
		client, hold := heldListenerClient(t)
		if _, err := startListenerSubscription(t.Context(), client, consumer, noop, nil); err != nil {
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
		if _, err := startListenerSubscription(t.Context(), client, consumer, noop, nil); err != nil {
			t.Fatalf("bind the durable before the hold: %v", err)
		}
		if err := listenerLossAnswered(t, hold, client, "durableProbe", "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, false, func() error {
			return durableProbe(testwait.Context(t), client, consumer)
		}); err != nil {
			t.Fatalf("durableProbe whose read the drop lost = %v, want nil (unclassified error counts as success)", err)
		}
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
			result, err = bindListenerDurable(testwait.Context(t), clock.Real(), client, consumer, noop, logger, 25*time.Millisecond, 10*time.Second, nil)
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
			result, err = bindListenerDurable(testwait.Context(t), clock.Real(), client, consumer, noop, logger, 25*time.Millisecond, 10*time.Second, nil)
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
			result, err = bindListenerDurable(testwait.Context(t), clock.Real(), client, consumer, noop, logger, 25*time.Millisecond, 10*time.Second, nil)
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

func TestEveryProbeAndDPoPCallLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()

	t.Run("probeSessionConnection", func(t *testing.T) {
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
		logs := &logtest.Buffer{}
		logger := logging.NewWithWriter("test", logs)
		fake := clocktest.New(time.Now())
		var connected bool
		if err := listenerLossAnswered(t, hold, client, "probeSessionConnection", bus.DeliverSubject(sessionID), true, func() error {
			connected = probeSessionConnection(testwait.Context(t), fake, client, sessionID, logger)
			return nil
		}); err != nil {
			t.Fatalf("probeSessionConnection: %v", err)
		}
		if !connected {
			t.Fatal("probeSessionConnection whose reply the drop lost reported disconnected, want true (counts as connected)")
		}
		if lines := logs.Lines("listener connection probe did not complete; the session counts as connected"); !strings.Contains(lines, `"level":"WARN"`) ||
			!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("probeSessionConnection logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
		}
		before := logs.Len()
		if !probeSessionConnection(testwait.Context(t), fake, client, sessionID, logger) {
			t.Fatal("probeSessionConnection once reconnected reported disconnected, want true")
		}
		if logs.Len() != before {
			t.Fatalf("probeSessionConnection once reconnected logged %q, want no WARN", logs.String()[before:])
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

func TestARoleForwardLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()

	t.Run("StartRequestStoredTo", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		subject := contracts.AgentSubject(contracts.NoProject, "ses_role_fwd_start")
		item := contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "role-fwd-start"}
		msgID := bus.KeyedMsgID(item, subject)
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
		msgID := bus.KeyedMsgID(item, subject)
		forward := startRoleForward(client, clock.Real())

		listenerLostWhileCut(t, hold, client, "startRoleForward's PendingForward.Wait", subject, true, func() error {
			wait, err := forward(context.Background(), subject, item, msgID, 10*time.Second, bus.Keep{})
			if err != nil {
				return err
			}
			_, err = wait()
			return err
		})
		wait, err := forward(context.Background(), subject, item, msgID, 10*time.Second, bus.Keep{})
		if err != nil {
			t.Fatalf("startRoleForward resend once reconnected: %v", err)
		}
		if ack, err := wait(); err != nil || ack.Sequence == 0 || !ack.Duplicate {
			t.Fatalf("resend wait once reconnected = (%+v, %v), want duplicate ack naming the stored copy", ack, err)
		}
	})
}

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
