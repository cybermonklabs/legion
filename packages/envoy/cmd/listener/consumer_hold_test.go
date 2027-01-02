package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

type holdRig struct {
	unplaceableDeliveryRun
	target    string
	consumers *bus.SessionConsumers
	name      string
	wakes     *natsgo.Subscription
	acks      *ackWatch
	held      *unplaceableDeferrals
	server    *testnats.Server
}

type holdSession uint8

const (
	holdLive holdSession = iota
	holdBucketOnly
	holdNone
)

type holdOptions struct {
	session    holdSession
	item       *contracts.Envelope
	header     natsgo.Header
	preload    int
	front      func(ctx context.Context, msg *natsgo.Msg, handler durableHandler)
	grant      *consumerGrantAnswer
	unanswered *unansweredConsumer
	youngTerm  bool
	ledger     dedupe.Ledger
	subject    string
}

type unansweredConsumer struct {
	proxy *testnats.Proxy
	clock *clocktest.Fake
}

func startUnansweredConsumer(t *testing.T) *unansweredConsumer {
	t.Helper()
	return &unansweredConsumer{proxy: testnats.StartProxy(t, testnats.URL(t)), clock: heldToTheGiveUp(t)}
}

func (u *unansweredConsumer) withhold(t *testing.T, consumer string) *testnats.Withheld {
	t.Helper()
	read := u.proxy.Withhold("$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, "")
	t.Cleanup(read.Release)
	return read
}

func (u *unansweredConsumer) expire(t *testing.T, read *testnats.Withheld) {
	t.Helper()
	testwait.Receive(t, "the handler's read of the session's consumer", read.Held())
	endUnansweredReads(t, u.clock, 1)
}

func onceReady(t *testing.T, ready <-chan struct{}) func(context.Context, *natsgo.Msg, durableHandler) {
	return func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
		select {
		case <-ready:
			handler(ctx, msg)
		case <-t.Context().Done():
		}
	}
}

func lastOnceReady(t *testing.T, ready <-chan struct{}) func(context.Context, *natsgo.Msg, durableHandler) {
	last := onceReady(t, ready)
	return func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
		if meta, err := msg.Metadata(); err == nil && meta.NumDelivered < consumerMaxDeliver {
			if err := msg.Nak(); err != nil {
				t.Errorf("NAK delivery %d of the copy on %s: %v", meta.NumDelivered, msg.Subject, err)
			}
			return
		}
		last(ctx, msg, handler)
	}
}

func startHold(t *testing.T, target string, opts holdOptions) *holdRig {
	t.Helper()
	harness := unplaceableHarness(t)
	consumers := observeConsumers(t, testnats.URL(t))
	rig := &holdRig{target: target, consumers: consumers, wakes: agentWakeProbe(t, harness), acks: watchHarnessAcks(t)}
	subject := contracts.LegacyAgentSubject(target)
	if opts.session != holdNone {
		start, err := consumers.Ensure(testwait.Context(t), target, []string{subject}, 0)
		if err != nil {
			t.Fatalf("create the consumer of %s: %v", target, err)
		}
		rig.name = start.Name
		entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "e", ConsumerStart: start.StartSeq}
		sessions := harness.sessions
		if opts.session == holdBucketOnly {
			harness.sessions.StopWatch()
			registrar, err := session.OpenSessionRegistry(t.Context(), harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("open the registering listener's session registry: %v", err)
			}
			t.Cleanup(registrar.StopWatch)
			sessions = registrar
		}
		if err := sessions.Put(target, entry); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
		if _, state := harness.sessions.Lookup(target); notGone(state) != (opts.session == holdLive) {
			t.Fatalf("the listener's cache answers %s as %v, want it to hold the record %v", target, state, opts.session == holdLive)
		}
	}
	cfg := harness.config
	cfg.unplaceableRetryWindow = capWait
	cfg.consumerHold = capWait
	rig.held = newUnplaceableDeferrals(capWait)
	preloadDeferrals(t, rig.held, opts.preload)
	cfg.deferredUnplaceable = rig.held
	cfg.now = func() time.Time { return time.Now().Add(capWait) }
	if opts.grant != nil {
		cfg.consumerGrant = opts.grant
	}
	if opts.unanswered != nil {
		cfg.client = setupPublishTestClientOn(t, opts.unanswered.proxy.URL())
		cfg.clock = opts.unanswered.clock
	}
	if opts.youngTerm {
		cfg.undecided.begin(0, 0, cfg.now())
	}
	if opts.ledger != nil {
		cfg.ledger = opts.ledger
	}
	handler := jetStreamDeliveryHandler(cfg)
	if opts.front != nil {
		listener := handler
		handler = func(ctx context.Context, msg *natsgo.Msg) { opts.front(ctx, msg, listener) }
	}
	item := listenerTestEnvelope(subject, "hold-"+target)
	if opts.item != nil {
		item = *opts.item
	}
	stored := subject
	if opts.subject != "" {
		stored = opts.subject
	}
	rig.unplaceableDeliveryRun = startStoredDeliveryThrough(t, harness, handler, target, stored, item, opts.header)
	return rig
}

func (r *holdRig) requireHeld(t *testing.T, delivered uint64) ackRecord {
	t.Helper()
	answer := r.acks.answer(t, r.consumer, r.seq, delivered)
	if !answer.waited(capWait) {
		t.Fatalf("the handler sent %s to delivery %d of the copy for %s, want a NAK holding it %s for the session's consumer", answer, delivered, r.target, capWait)
	}
	return answer
}

func (r *holdRig) requireSentBack(t *testing.T, consumer string, delivered uint64) ackRecord {
	t.Helper()
	answer := r.acks.answer(t, consumer, r.seq, delivered)
	if !answer.waited(capWait) {
		t.Fatalf("the handler sent %s to delivery %d of the copy for %s, which has no record, want a NAK asking the server to wait the agent wait, %s", answer, delivered, r.target, capWait)
	}
	return answer
}

func (r *holdRig) requireAcknowledged(t *testing.T, delivered uint64) {
	t.Helper()
	if answer := r.acks.answer(t, r.consumer, r.seq, delivered); !answer.acknowledged() {
		t.Fatalf("the handler sent %s to delivery %d of the copy for %s, want its acknowledgement", answer, delivered, r.target)
	}
	awaitDurableState(t, r.harness.client, r.consumer, 0, r.seq)
}

func (r *holdRig) take(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	pull, err := r.consumers.Pull(ctx, r.target, r.name, nil)
	if err != nil {
		t.Fatalf("pull the consumer of %s: %v", r.target, err)
	}
	defer pull.Stop()
	msg, err := pull.Next(ctx)
	if err != nil || msg.StreamSeq != r.seq {
		t.Fatalf("the consumer of %s delivered stream sequence %d, %v; want the copy at %d", r.target, msg.StreamSeq, err, r.seq)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("acknowledge the copy for %s: %v", r.target, err)
	}
	awaitAcked(t, r.consumers, r.target, r.seq)
}

func (r *holdRig) end(t *testing.T, taken bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := r.harness.sessions.Delete(ctx, r.target); err != nil {
		t.Fatalf("delete the record of %s: %v", r.target, err)
	}
	deleted, err := r.consumers.Delete(ctx, r.target, nil)
	if err != nil {
		t.Fatalf("delete the consumer of %s: %v", r.target, err)
	}
	floor := deleted.Floor
	if took := floor >= r.seq; took != taken {
		t.Fatalf("the delete of %s's consumer recorded floor %d against the copy at %d, want it taken %v", r.target, floor, r.seq, taken)
	}
}

func (r *holdRig) stop(t *testing.T, taken bool) {
	t.Helper()
	if taken {
		r.take(t)
	}
	r.end(t, taken)
	testwait.Until(t, "the listener's cache to hold no record of "+r.target, func() (session.State, bool) {
		_, state := r.harness.sessions.Lookup(r.target)
		return state, !notGone(state)
	})
}

func (r *holdRig) startBeside(t *testing.T) string {
	t.Helper()
	harness := unplaceableHarness(t)
	cfg := harness.config
	cfg.unplaceableRetryWindow = capWait
	cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
	cfg.now = func() time.Time { return time.Now().Add(capWait) }
	durable := r.consumer + "-beside"
	startDurable(t, harness, jetStreamDeliveryHandler(cfg), durable, contracts.LegacyAgentSubject(r.target))
	return durable
}

func (r *holdRig) requireWake(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		msg, err := r.wakes.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("no agent wake report named %s: %v", r.target, err)
		}
		report := wakeReportIn(t, msg)
		if !wakeNamed(report, wakeKindAgent, r.target) {
			requireNotForbidden(t, r.wakes, report)
			continue
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("decode the wake report of %s: %v", r.target, err)
		}
		if want := agentWakeID(r.target, bus.MsgIDKey(r.item)); item.DedupeKey != want {
			t.Fatalf("the wake report of %s is keyed %q, want the copy's own key %q", r.target, item.DedupeKey, want)
		}
		break
	}
	if reports := deliveryRecords(t, r.harness.logs.String(), "listener agent wake reported"); len(reports) != 1 || reports[0].Level != "INFO" || reports[0].SessionID != r.target || reports[0].EventID != r.item.EventID {
		t.Fatalf("want one INFO wake line naming %s and event %s, got %+v", r.target, r.item.EventID, reports)
	}
	requireNoWake(t, newTestWakeReporter(t, r.harness.client), r.wakes, wakeKindAgent, r.target)
}

func startDispatchGrantHold(t *testing.T, target string, live bool) *holdRig {
	t.Helper()
	server, listenerURL, dispatchURL := grantHub(t)
	connect := func(url string) *bus.Client {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}
	harness := newListenerDeliveryHarnessOn(t, connect(listenerURL))
	dispatchClient := connect(dispatchURL)
	delivery, err := connectSessionDelivery([]string{dispatchURL}, 0, dispatchClient, harness.config.logger, heldClient(t)...)
	if err != nil {
		t.Fatalf("open the dispatch user's session delivery: %v", err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	consumers := observeConsumers(t, listenerURL)
	subject := contracts.LegacyAgentSubject(target)
	start, err := consumers.Ensure(testwait.Context(t), target, []string{subject}, 0)
	if err != nil {
		t.Fatalf("create the consumer of %s: %v", target, err)
	}
	if live {
		entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "e", ConsumerStart: start.StartSeq}
		if err := harness.sessions.Put(target, entry); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
		if _, state := harness.sessions.Lookup(target); !notGone(state) {
			t.Fatalf("the listener's cache answers %s as %v, want the record it holds", target, state)
		}
	}
	cfg := harness.config
	cfg.client = dispatchClient
	cfg.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	cfg.consumerGrant.setRefused(delivery.grantRefused)
	cfg.unplaceableRetryWindow = capWait
	cfg.consumerHold = capWait
	held := newUnplaceableDeferrals(capWait)
	cfg.deferredUnplaceable = held
	cfg.now = func() time.Time { return time.Now().Add(capWait) }
	rig := &holdRig{target: target, consumers: consumers, name: start.Name, wakes: agentWakeProbe(t, harness),
		acks: watchAcks(t, listenerURL), held: held, server: server}
	rig.unplaceableDeliveryRun = startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target, subject,
		listenerTestEnvelope(subject, "dispatch-grant-"+target), nil)
	return rig
}

func (r *holdRig) requireNoConsumerRead(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the server to refuse the dispatch user's consumer list in its log", func() (int, bool) {
		refused := refusedProbes(r.server)
		return refused, refused > 0
	})
	for line := range strings.SplitSeq(r.server.Log(), "\n") {
		if strings.Contains(line, "Publish Violation") && strings.Contains(line, "$JS.API.CONSUMER.INFO."+bus.Stream) && strings.Contains(line, r.target) {
			t.Errorf("the server refused a read of %s's consumer by the listener beside envoy-dispatch: %s", r.target, line)
		}
	}
	if logs := r.harness.logs.String(); strings.Contains(logs, `"consumer_unread"`) {
		t.Errorf("the listener beside envoy-dispatch logged a consumer read that did not answer:\n%s", logs)
	}
}

func (r *holdRig) requireNoWake(t *testing.T) {
	t.Helper()
	requireNoWake(t, newTestWakeReporter(t, r.harness.client), r.wakes, wakeKindAgent, r.target)
	if reports := deliveryRecords(t, r.harness.logs.String(), "listener agent wake reported"); len(reports) != 0 {
		t.Fatalf("want no wake line for %s, got %+v", r.target, reports)
	}
}

func (r *holdRig) decidedByAnotherPod(t *testing.T) {
	t.Helper()
	podA, attempt := r.anotherPodsAttempt(t)
	if err := podA.Record(attempt); err != nil {
		t.Fatalf("pod A's record of the copy to %s: %v", r.target, err)
	}
}

func (r *holdRig) anotherPodIsDeciding(t *testing.T) {
	t.Helper()
	r.anotherPodsAttempt(t)
	if verdict := ledgerVerdict(t, r.harness.config, bus.MsgIDKey(r.item).String(), r.target); verdict != dedupe.Deferred {
		t.Fatalf("the listener's delivery ledger answers %s for pod A's attempt of the copy to %s, want %s", verdict, r.target, dedupe.Deferred)
	}
}

func (r *holdRig) anotherPodsAttempt(t *testing.T) (*dedupe.KV, dedupe.Attempt) {
	t.Helper()
	podA := testDeliveryLedger(t, r.harness.client.Conn, "test-machine", "boot-pod-a")
	attempt, err := podA.Attempt(bus.MsgIDKey(r.item).String(), r.target)
	if err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("pod A's attempt of the copy to %s = %v, %v; want it to proceed", r.target, attempt.Verdict, err)
	}
	return podA, attempt
}

func TestACopyLeftToItsSessionsConsumerIsHeldUntilTheConsumerTakesIt(t *testing.T) {
	t.Parallel()

	t.Run("consumed, then the session goes: no wake", func(t *testing.T) {
		t.Parallel()
		rig := startHold(t, "ses_hold_taken_gone_"+id.New(), holdOptions{})
		first := rig.requireHeld(t, 1)
		rig.take(t)
		rig.end(t, true)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireNoWake(t)
		if got := counterValue(t, metricsBody(t, rig.harness), deliveredSeries("skipped")); got != 1 {
			t.Errorf("%s = %d, want 1: the copy the consumer took is acknowledged as a skip", deliveredSeries("skipped"), got)
		}
		requireNoException(t, rig.unplaceableDeliveryRun)
	})

	t.Run("not consumed, record stands: one wake under the copy's key", func(t *testing.T) {
		t.Parallel()
		rig := startHold(t, "ses_hold_untaken_live_"+id.New(), holdOptions{})
		first := rig.requireHeld(t, 1)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireWake(t)
		body := metricsBody(t, rig.harness)
		if got := counterValue(t, body, deliveredSeries("wake_reported")); got != 1 {
			t.Errorf("%s = %d, want 1", deliveredSeries("wake_reported"), got)
		}
		if got := counterValue(t, body, nakedCounter); got != 1 {
			t.Errorf("%s = %d, want 1: the hold's NAK and no other", nakedCounter, got)
		}
		requireNoException(t, rig.unplaceableDeliveryRun)
	})

	t.Run("not consumed, record gone during the hold: one wake", func(t *testing.T) {
		t.Parallel()
		rig := startHold(t, "ses_hold_untaken_gone_"+id.New(), holdOptions{})
		first := rig.requireHeld(t, 1)
		rig.end(t, false)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireWake(t)
		requireNoException(t, rig.unplaceableDeliveryRun)
	})

	t.Run("the cached-live fast path holds the copy before it decodes it", func(t *testing.T) {
		t.Parallel()
		rig := startHold(t, "ses_hold_fast_path_"+id.New(), holdOptions{})
		first := rig.requireHeld(t, 1)
		if lines := eventLines(rig.harness.logs.String(), rig.item.EventID); len(lines) != 0 {
			t.Errorf("the held copy wrote %v, want no line: the gate holds it before any delivery path", lines)
		}
		if got := counterValue(t, metricsBody(t, rig.harness), deliveredSeries("skipped")); got != -1 {
			t.Errorf("%s = %d while the copy is held, want no series: the skip is counted when the consumer's read acknowledges it", deliveredSeries("skipped"), got)
		}
		rig.take(t)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireNoWake(t)
		if got := counterValue(t, metricsBody(t, rig.harness), deliveredSeries("skipped")); got != 1 {
			t.Errorf("%s = %d, want 1 once the consumer took the copy", deliveredSeries("skipped"), got)
		}
	})

	t.Run("a record only the bucket holds is held on the delivery path", func(t *testing.T) {
		t.Parallel()
		rig := startHold(t, "ses_hold_bucket_"+id.New(), holdOptions{session: holdBucketOnly})
		first := rig.requireHeld(t, 1)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireWake(t)
	})

	t.Run("a role forward's copy", func(t *testing.T) {
		t.Parallel()
		forward := func(holder string) *contracts.Envelope {
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+"hold-role-"+id.New(), "hold-forward-"+holder)
			item.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
			return &item
		}
		t.Run("to a live holder whose consumer did not take it: one wake", func(t *testing.T) {
			t.Parallel()
			holder := "ses_hold_forward_live_" + id.New()
			rig := startHold(t, holder, holdOptions{item: forward(holder)})
			first := rig.requireHeld(t, 1)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireWake(t)
		})
		t.Run("to a live holder whose consumer took it: no wake", func(t *testing.T) {
			t.Parallel()
			holder := "ses_hold_forward_taken_" + id.New()
			rig := startHold(t, holder, holdOptions{session: holdBucketOnly, item: forward(holder)})
			first := rig.requireHeld(t, 1)
			rig.take(t)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireNoWake(t)
		})
		t.Run("to a holder with no record: the agent wait, then one wake", func(t *testing.T) {
			t.Parallel()
			holder := "ses_hold_forward_gone_" + id.New()
			rig := startHold(t, holder, holdOptions{session: holdNone, item: forward(holder)})
			first := rig.acks.answer(t, rig.consumer, rig.seq, 1)
			if !first.waited(capWait) {
				t.Fatalf("the handler sent %s to the forward's copy for a holder with no record, want a NAK asking the server to wait the agent wait, %s", first, capWait)
			}
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireWake(t)
		})
		t.Run("to a holder with no record whose copy another pod decided: one skip on the agent subject's line", func(t *testing.T) {
			t.Parallel()
			holder := "ses_hold_forward_decided_" + id.New()
			ready := make(chan struct{})
			rig := startHold(t, holder, holdOptions{session: holdNone, item: forward(holder), front: func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
				select {
				case <-ready:
					handler(ctx, msg)
				case <-t.Context().Done():
				}
			}})
			rig.decidedByAnotherPod(t)
			close(ready)
			rig.requireAcknowledged(t, 1)
			rig.requireNoWake(t)
			logs := rig.harness.logs.String()
			if lines := linesIn(logs, "listener dedupe skip", map[string]any{"session_id": holder, "event_id": rig.item.EventID}); len(lines) != 1 {
				t.Errorf("want one %q line naming %s and the copy, got %v", "listener dedupe skip", holder, lines)
			}
			if lines := linesIn(logs, "listener role dedupe skip", map[string]any{"session_id": holder}); len(lines) != 0 {
				t.Errorf("the copy on %s's agent subject was logged as a role lane skip: %v", holder, lines)
			}
		})
	})

	t.Run("the handler's last try is decided, never held", func(t *testing.T) {
		t.Parallel()
		last := func(t *testing.T, target string, taken bool) *holdRig {
			ready := make(chan struct{})
			rig := startHold(t, target, holdOptions{front: lastOnceReady(t, ready)})
			if taken {
				rig.take(t)
			}
			close(ready)
			rig.requireAcknowledged(t, consumerMaxDeliver)
			if lines := linesIn(rig.harness.logs.String(), consumerCopyUnheldLine, map[string]any{"session_id": target, "reason": "last_delivery", "level": "WARN"}); len(lines) != 1 {
				t.Errorf("want one WARN %q naming %s and the last delivery, got %v", consumerCopyUnheldLine, target, lines)
			}
			if got := counterValue(t, metricsBody(t, rig.harness), nakedCounter); got != -1 {
				t.Errorf("%s = %d, want no series: the listener sends nothing back at the last delivery", nakedCounter, got)
			}
			return rig
		}
		t.Run("not consumed: one wake", func(t *testing.T) {
			t.Parallel()
			last(t, "ses_hold_last_untaken_"+id.New(), false).requireWake(t)
		})
		t.Run("consumed: no wake", func(t *testing.T) {
			t.Parallel()
			last(t, "ses_hold_last_taken_"+id.New(), true).requireNoWake(t)
		})
	})

	t.Run("the delivery ledger", func(t *testing.T) {
		t.Parallel()
		t.Run("the hold and a copy the consumer took ask it nothing", func(t *testing.T) {
			t.Parallel()
			rig := startHold(t, "ses_hold_ledger_unasked_"+id.New(), holdOptions{ledger: unavailableLedger{}})
			first := rig.requireHeld(t, 1)
			rig.take(t)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireNoWake(t)
			if lines := linesIn(rig.harness.logs.String(), ledgerUnavailableLine, map[string]any{}); len(lines) != 0 {
				t.Fatalf("the hold or the consumer's read asked the delivery ledger: %v", lines)
			}
		})
		t.Run("a wake reported is recorded delivered", func(t *testing.T) {
			t.Parallel()
			rig := startHold(t, "ses_hold_ledger_recorded_"+id.New(), holdOptions{})
			first := rig.requireHeld(t, 1)
			if verdict := ledgerVerdict(t, rig.harness.config, bus.MsgIDKey(rig.item).String(), rig.target); verdict != dedupe.Proceed {
				t.Fatalf("the delivery ledger holds %s for the held copy to %s, want nothing: the hold writes nothing", verdict, rig.target)
			}
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireWake(t)
			if !ledgerDelivered(t, rig.harness.config, bus.MsgIDKey(rig.item).String(), rig.target) {
				t.Fatalf("the delivery ledger holds no delivered record of the wake reported for the held copy to %s: another pod of the machine would report it again", rig.target)
			}
		})
		t.Run("a copy whose wake another pod recorded is not reported again", func(t *testing.T) {
			t.Parallel()
			rig := startHold(t, "ses_hold_ledger_other_pod_"+id.New(), holdOptions{})
			first := rig.requireHeld(t, 1)
			rig.decidedByAnotherPod(t)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireNoWake(t)
			if lines := linesIn(rig.harness.logs.String(), "listener dedupe skip", map[string]any{"session_id": rig.target, "event_id": rig.item.EventID}); len(lines) != 1 {
				t.Fatalf("want one %q line naming %s and the copy, got %v", "listener dedupe skip", rig.target, lines)
			}
		})
	})

	t.Run("a copy that finds the cap reached is decided at once", func(t *testing.T) {
		t.Parallel()
		full := func(t *testing.T, target string, taken bool) *holdRig {
			ready := make(chan struct{})
			rig := startHold(t, target, holdOptions{preload: unplaceableDeferralCap, front: onceReady(t, ready)})
			if taken {
				rig.take(t)
			}
			close(ready)
			rig.requireAcknowledged(t, 1)
			if lines := linesIn(rig.harness.logs.String(), consumerCopyUnheldLine, map[string]any{"session_id": target, "reason": "deferral_cap", "level": "WARN"}); len(lines) != 1 {
				t.Errorf("want one WARN %q naming %s and the cap, got %v", consumerCopyUnheldLine, target, lines)
			}
			if got := rig.held.size(); got != unplaceableDeferralCap {
				t.Errorf("the set holds %d slots after the copy, want the %d it started with", got, unplaceableDeferralCap)
			}
			if got := counterValue(t, metricsBody(t, rig.harness), nakedCounter); got != -1 {
				t.Errorf("%s = %d, want no series: a copy decided at once is never NAKed", nakedCounter, got)
			}
			return rig
		}
		t.Run("not consumed: one wake", func(t *testing.T) {
			t.Parallel()
			full(t, "ses_hold_cap_untaken_"+id.New(), false).requireWake(t)
		})
		t.Run("consumed: no wake", func(t *testing.T) {
			t.Parallel()
			full(t, "ses_hold_cap_taken_"+id.New(), true).requireNoWake(t)
		})
	})

	t.Run("the grant gate", func(t *testing.T) {
		t.Parallel()
		answer := func(refused bool) *consumerGrantAnswer {
			grant := answeredBy(func(context.Context) (bool, error) { return false, errors.New("the grant read did not answer") })
			grant.setRefused(func() bool { return refused })
			return grant
		}
		t.Run("a grant read that did not answer still holds the copy", func(t *testing.T) {
			t.Parallel()
			rig := startHold(t, "ses_hold_grant_unanswered_"+id.New(), holdOptions{grant: answer(false)})
			first := rig.requireHeld(t, 1)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireWake(t)
		})
		t.Run("a known refusal leaves the copy", func(t *testing.T) {
			t.Parallel()
			rig := startHold(t, "ses_hold_grant_refused_"+id.New(), holdOptions{grant: answer(true)})
			rig.requireAcknowledged(t, 1)
			rig.requireNoWake(t)
		})

		t.Run("a refusal that begins during the hold reports the held copy's wake", func(t *testing.T) {
			t.Parallel()
			var refused atomic.Bool
			grant := answeredBy(func(context.Context) (bool, error) { return !refused.Load(), nil })
			grant.setRefused(refused.Load)
			rig := startHold(t, "ses_hold_grant_refused_mid_hold_"+id.New(), holdOptions{grant: grant})
			first := rig.requireHeld(t, 1)
			refused.Store(true)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			if reports := deliveryRecords(t, rig.harness.logs.String(), "listener agent wake reported"); len(reports) != 1 {
				t.Fatalf("the held copy was acknowledged with %d wake lines once the refusal began, want the one its mark owes", len(reports))
			}
			rig.requireWake(t)
		})
	})

	t.Run("a wake report the stream did not store is made again at the next delivery", func(t *testing.T) {
		t.Parallel()
		server, uri := testnats.StartConfig(t, listenerGrantConfig(bus.LegionWakeTopic), []string{"-js"}, false)
		uri = asListenerUser(t, uri)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
			bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		consumers := observeConsumers(t, uri)
		target := "ses_hold_refused_report_" + id.New()
		subject := contracts.LegacyAgentSubject(target)
		start, err := consumers.Ensure(testwait.Context(t), target, []string{subject}, 0)
		if err != nil {
			t.Fatalf("create the consumer of %s: %v", target, err)
		}
		entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "e", ConsumerStart: start.StartSeq}
		if err := harness.sessions.Put(target, entry); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
		cfg := harness.config
		cfg.unplaceableRetryWindow = capWait
		cfg.consumerHold = capWait
		held := newUnplaceableDeferrals(capWait)
		cfg.deferredUnplaceable = held
		rig := &holdRig{target: target, consumers: consumers, name: start.Name, wakes: agentWakeProbe(t, harness), acks: watchAcks(t, uri), held: held}
		rig.unplaceableDeliveryRun = startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target, subject,
			listenerTestEnvelope(subject, "hold-refused-report-"+target), nil)
		first := rig.requireHeld(t, 1)
		rig.acks.redeliverNow(t, first)
		second := rig.acks.answer(t, rig.consumer, rig.seq, 2)
		if !second.waited(capWait) {
			t.Fatalf("the handler sent %s to the delivery whose report the server refused, want a NAK sending it back for the agent wait, %s", second, capWait)
		}
		if got := storedWakeCount(t, client); got != 0 {
			t.Fatalf("the stream holds %d wake reports while the grant leaves the wake subject out, want none", got)
		}
		if err := server.Reload(t, listenerGrantConfig()); err != nil {
			t.Fatalf("give the listener's user the wake subject: %v", err)
		}
		rig.acks.redeliverNow(t, second)
		rig.requireAcknowledged(t, 3)
		if got := storedWakeCount(t, client); got != 1 {
			t.Errorf("the stream holds %d wake reports, want the one the third delivery stored", got)
		}
		rig.requireWake(t)
		if lines := deliveryRecords(t, harness.logs.String(), "listener agent wake not stored"); len(lines) != 0 {
			t.Errorf("%d lines say a report was not stored, want none below the handler's last try", len(lines))
		}
	})

	t.Run("a listener that restarts during the hold decides the copy after holding it again", func(t *testing.T) {
		t.Parallel()
		restart := func(t *testing.T, target string, taken bool) *holdRig {
			var current atomic.Pointer[durableHandler]
			rig := startHold(t, target, holdOptions{front: func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
				if restarted := current.Load(); restarted != nil {
					(*restarted)(ctx, msg)
					return
				}
				handler(ctx, msg)
			}})
			first := rig.requireHeld(t, 1)
			cfg := rig.harness.config
			cfg.unplaceableRetryWindow = capWait
			cfg.consumerHold = capWait
			cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
			restarted := jetStreamDeliveryHandler(cfg)
			current.Store(&restarted)
			if taken {
				rig.take(t)
			}
			rig.acks.redeliverNow(t, first)
			second := rig.requireHeld(t, 2)
			rig.acks.redeliverNow(t, second)
			rig.requireAcknowledged(t, 3)
			return rig
		}
		t.Run("not consumed: one wake", func(t *testing.T) {
			t.Parallel()
			restart(t, "ses_hold_restart_untaken_"+id.New(), false).requireWake(t)
		})
		t.Run("consumed: no wake", func(t *testing.T) {
			t.Parallel()
			restart(t, "ses_hold_restart_taken_"+id.New(), true).requireNoWake(t)
		})
	})
}

func TestTheGonePathDoesNotWakeASessionWhoseConsumerTookTheMessage(t *testing.T) {
	t.Parallel()
	waiting := func(t *testing.T, target string, taken bool, unanswered *unansweredConsumer) (*holdRig, ackRecord) {
		t.Helper()
		ready := make(chan struct{})
		rig := startHold(t, target, holdOptions{front: onceReady(t, ready), unanswered: unanswered})
		rig.stop(t, taken)
		close(ready)
		return rig, rig.requireSentBack(t, rig.consumer, 1)
	}
	gone := func(t *testing.T, target string, taken bool) *holdRig {
		t.Helper()
		rig, first := waiting(t, target, taken, nil)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		return rig
	}
	t.Run("the consumer took the copy before the stop: no wake", func(t *testing.T) {
		t.Parallel()
		rig := gone(t, "ses_gone_taken_"+id.New(), true)
		rig.requireNoWake(t)
		if verdict := ledgerVerdict(t, rig.harness.config, bus.MsgIDKey(rig.item).String(), rig.target); verdict != dedupe.Proceed {
			t.Fatalf("the delivery ledger holds %s for the copy to %s, which its consumer took, want nothing: the gone path's attempt stands", verdict, rig.target)
		}
	})
	t.Run("control: the consumer did not take it: one wake", func(t *testing.T) {
		t.Parallel()
		rig := gone(t, "ses_gone_untaken_"+id.New(), false)
		rig.requireWake(t)
		if !ledgerDelivered(t, rig.harness.config, bus.MsgIDKey(rig.item).String(), rig.target) {
			t.Fatalf("the delivery ledger holds no delivered record of the wake reported for the copy to %s", rig.target)
		}
	})
	t.Run("the consumer took the copy, and one of two listeners gets no answer to its read of it: no wake", func(t *testing.T) {
		t.Parallel()
		target := "ses_gone_unread_" + id.New()
		unanswered := startUnansweredConsumer(t)
		rig, first := waiting(t, target, true, unanswered)
		beside := rig.startBeside(t)
		besideFirst := rig.requireSentBack(t, beside, 1)

		read := unanswered.withhold(t, rig.name)
		rig.acks.redeliverNow(t, first)
		unanswered.expire(t, read)
		second := rig.acks.answer(t, rig.consumer, rig.seq, 2)
		rig.requireNoWake(t)
		if !second.waited(capWait) {
			t.Fatalf("the handler sent %s to the delivery whose read of %s's consumer got no answer, want a NAK asking the server to wait the agent wait, %s", second, target, capWait)
		}
		if lines := linesIn(rig.harness.logs.String(), consumerUnreadLine, map[string]any{"session_id": target, "level": "WARN"}); len(lines) != 1 {
			t.Errorf("want one WARN %q naming %s, got %v", consumerUnreadLine, target, lines)
		}

		read.Release()
		rig.acks.redeliverNow(t, besideFirst)
		if answer := rig.acks.answer(t, beside, rig.seq, 2); !answer.acknowledged() {
			t.Fatalf("the listener that read %s's consumer sent %s, want its acknowledgement", target, answer)
		}
		rig.acks.redeliverNow(t, second)
		rig.requireAcknowledged(t, 3)
		rig.requireNoWake(t)
	})
	t.Run("the read of the consumer gets no answer on the handlers last try either: one wake", func(t *testing.T) {
		t.Parallel()
		unanswered := startUnansweredConsumer(t)
		ready := make(chan struct{})
		rig := startHold(t, "ses_gone_unread_last_"+id.New(), holdOptions{front: lastOnceReady(t, ready), unanswered: unanswered})
		rig.stop(t, true)
		read := unanswered.withhold(t, rig.name)
		close(ready)
		unanswered.expire(t, read)
		rig.requireAcknowledged(t, consumerMaxDeliver)
		rig.requireWake(t)
	})
	for _, cancelled := range []bool{false, true} {
		name := "a young term retries an unanswered consumer read after delivery 20"
		if cancelled {
			name = "a cancelled handling retries an unanswered consumer read after delivery 20"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			unanswered := startUnansweredConsumer(t)
			ready := make(chan struct{})
			front := lastOnceReady(t, ready)
			if cancelled {
				last := front
				front = func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
					last(ctx, msg, func(ctx context.Context, msg *natsgo.Msg) {
						ctx, cancel := context.WithCancelCause(ctx)
						cancel(handBackCancel{delay: handBackDelay})
						handler(ctx, msg)
					})
				}
			}
			rig := startHold(t, "ses_gone_unread_retry_"+id.New(), holdOptions{front: front, unanswered: unanswered, youngTerm: !cancelled})
			rig.stop(t, true)
			read := unanswered.withhold(t, rig.name)
			close(ready)
			unanswered.expire(t, read)
			answer := rig.acks.answer(t, rig.consumer, rig.seq, consumerMaxDeliver)
			want := durableRetryDelay
			if cancelled {
				want = handBackDelay
			}
			if !answer.waited(want) {
				t.Fatalf("the unanswered consumer read was answered %s, want a retry after %s", answer, want)
			}
			rig.requireNoWake(t)
		})
	}
}

// TestTheStreamsLastDeliveryReportsTheWakeWhateverTheLedgerAnswers: a wake this listener owes for a
// message on a session's agent subject asks the delivery ledger first - the gone path's for a
// session with no record (decideAgentMessage), and the wake of a copy the session's own consumer
// holds and did not take (reportConsumerCopyWake). Below the stream's last delivery a ledger that
// cannot be read, or another pod's attempt that may still be deciding the message, sends the
// message back for a later delivery. The stream's last delivery (consumerMaxDeliver) has no later
// delivery: the server sends the message no more, so a copy sent back there ended with no wake and
// no line. It is decided there instead, under no attempt of this listener's: the session's wake is
// reported once, and a report of it from the other pod is the same report under agentWakeID, which
// the stream stores once. Another pod's attempt is left standing for that pod to settle.
//
// Each row drives one copy through the listener's own durable handler over a real durable, with a
// handler in front that NAKs every delivery before the last, so the listener's first sight of the
// copy is the last delivery. Each row fails on a listener that sends the copy back at its last
// delivery: the handler's answer is then a NAK where the row wants the acknowledgement. The
// control is an earlier delivery, which still defers to the other pod's attempt: a NAK until that
// attempt can be taken over, and no wake.
func TestTheStreamsLastDeliveryReportsTheWakeWhateverTheLedgerAnswers(t *testing.T) {
	t.Parallel()
	paths := []struct {
		name    string
		session holdSession
	}{
		{"a copy its session's consumer holds", holdLive},
		{"a copy to a session with no record", holdNone},
	}
	lastDelivery := func(t *testing.T, target string, opts holdOptions, before func(*holdRig)) *holdRig {
		t.Helper()
		ready := make(chan struct{})
		opts.front = func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
			if meta, err := msg.Metadata(); err == nil && meta.NumDelivered < consumerMaxDeliver {
				if err := msg.Nak(); err != nil {
					t.Errorf("NAK delivery %d of the copy for %s: %v", meta.NumDelivered, target, err)
				}
				return
			}
			select {
			case <-ready:
				handler(ctx, msg)
			case <-t.Context().Done():
			}
		}
		rig := startHold(t, target, opts)
		before(rig)
		close(ready)
		rig.requireAcknowledged(t, consumerMaxDeliver)
		rig.requireWake(t)
		return rig
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			t.Run("another pod's attempt at the last delivery: one wake", func(t *testing.T) {
				t.Parallel()
				target := "ses_last_delivery_deciding_" + id.New()
				rig := lastDelivery(t, target, holdOptions{session: path.session}, func(rig *holdRig) { rig.anotherPodIsDeciding(t) })
				if lines := linesIn(rig.harness.logs.String(), lastDeliveryDecidesLine, map[string]any{"session_id": target, "ledger": dedupe.Deferred.String(), "level": "WARN"}); len(lines) != 1 {
					t.Errorf("want one WARN %q naming %s and the other pod's attempt, got %v", lastDeliveryDecidesLine, target, lines)
				}
				if verdict := ledgerVerdict(t, rig.harness.config, bus.MsgIDKey(rig.item).String(), target); verdict != dedupe.Deferred {
					t.Errorf("the delivery ledger holds %s for the copy to %s after the last delivery, want pod A's attempt still standing (%s): the listener decides it under no attempt of its own", verdict, target, dedupe.Deferred)
				}
			})
			t.Run("a ledger that cannot be read at the last delivery: one wake", func(t *testing.T) {
				t.Parallel()
				target := "ses_last_delivery_unread_ledger_" + id.New()
				rig := lastDelivery(t, target, holdOptions{session: path.session, ledger: unavailableLedger{}}, func(*holdRig) {})
				if lines := linesIn(rig.harness.logs.String(), ledgerUnavailableLine, map[string]any{"session_id": target, "retry": false, "last_delivery": true}); len(lines) != 1 {
					t.Errorf("want one %q line naming %s with no retry at the last delivery, got %v", ledgerUnavailableLine, target, lines)
				}
			})
		})
	}

	t.Run("control: another pod's attempt at an earlier delivery is deferred to", func(t *testing.T) {
		t.Parallel()
		deferred := func(t *testing.T, rig *holdRig, delivered uint64) {
			t.Helper()
			answer := rig.acks.answer(t, rig.consumer, rig.seq, delivered)
			if answer.answer != string(natsserver.AckNak) || answer.delay <= 0 || answer.delay > durableRetryDelay {
				t.Fatalf("the handler sent %s to delivery %d of the copy for %s while pod A's attempt stands, want a NAK until that attempt can be taken over", answer, delivered, rig.target)
			}
			if lines := linesIn(rig.harness.logs.String(), "listener delivery deferred to another pod's attempt", map[string]any{"session_id": rig.target, "ledger": dedupe.Deferred.String()}); len(lines) != 1 {
				t.Fatalf("want one deferral line naming %s, got %v", rig.target, lines)
			}
			rig.requireNoWake(t)
		}
		t.Run("a copy its session's consumer holds", func(t *testing.T) {
			t.Parallel()
			rig := startHold(t, "ses_earlier_delivery_held_"+id.New(), holdOptions{})
			first := rig.requireHeld(t, 1)
			rig.anotherPodIsDeciding(t)
			rig.acks.redeliverNow(t, first)
			deferred(t, rig, 2)
		})
		t.Run("a copy to a session with no record", func(t *testing.T) {
			t.Parallel()
			ready := make(chan struct{})
			rig := startHold(t, "ses_earlier_delivery_gone_"+id.New(), holdOptions{session: holdNone, front: func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
				select {
				case <-ready:
					handler(ctx, msg)
				case <-t.Context().Done():
				}
			}})
			rig.anotherPodIsDeciding(t)
			close(ready)
			deferred(t, rig, 1)
		})
	})
}

func TestTheConsumerReadComparesTheSessionsCurrentFloor(t *testing.T) {
	t.Parallel()
	harness := unplaceableHarness(t)
	consumers := observeConsumers(t, testnats.URL(t))
	ctx := testwait.Context(t)
	store := func(t *testing.T, target string) uint64 {
		t.Helper()
		ack, err := harness.client.PublishAckWithin(ctx, listenerTestEnvelope(contracts.LegacyAgentSubject(target), "successor-"+id.New()))
		if err != nil {
			t.Fatalf("store a copy for %s: %v", target, err)
		}
		return ack.Sequence
	}
	took := func(t *testing.T, target string, seq uint64) bool {
		t.Helper()
		taken, err := consumerTookCopy(harness.config, target, seq)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", target, err)
		}
		return taken
	}
	filter := func(target string) []string { return []string{contracts.LegacyAgentSubject(target)} }
	ensure := func(t *testing.T, target string) bus.SessionConsumerStart {
		t.Helper()
		start, err := consumers.Ensure(ctx, target, filter(target), 0)
		if err != nil {
			t.Fatalf("create the consumer of %s: %v", target, err)
		}
		return start
	}
	taken := func(t *testing.T, target, name string, seq uint64) {
		t.Helper()
		rig := &holdRig{target: target, consumers: consumers, name: name}
		rig.seq = seq
		rig.take(t)
	}

	t.Run("the predecessor took the copy and a relaunch replaced it: taken", func(t *testing.T) {
		target := "ses_successor_relaunch_" + id.New()
		first := ensure(t, target)
		seq := store(t, target)
		taken(t, target, first.Name, seq)
		if _, err := consumers.Delete(ctx, target, nil); err != nil {
			t.Fatalf("delete the consumer of %s: %v", target, err)
		}
		if successor := ensure(t, target); successor.StartSeq <= seq {
			t.Fatalf("the relaunch's consumer of %s starts at %d, want past the copy at %d its predecessor took", target, successor.StartSeq, seq)
		}
		if !took(t, target, seq) {
			t.Errorf("a copy the predecessor of %s took read as not taken under the relaunch's consumer", target)
		}
	})

	t.Run("the predecessor took the copy and a relay restart replaced it: taken", func(t *testing.T) {
		target := "ses_successor_restart_" + id.New()
		first := ensure(t, target)
		seq := store(t, target)
		taken(t, target, first.Name, seq)
		later := store(t, target)
		pull, err := consumers.Pull(ctx, target, first.Name, nil, bus.PullRequeued(2))
		if err != nil {
			t.Fatalf("pull the consumer of %s: %v", target, err)
		}
		defer pull.Stop()
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != later {
			t.Fatalf("the consumer of %s delivered %v, %v; want the later message at %d", target, msg, err, later)
		}
		restarted, err := consumers.RestartAtFloor(ctx, target, filter(target))
		if err != nil {
			t.Fatalf("restart the consumer of %s at its floor: %v", target, err)
		}
		if !restarted.Created || restarted.StartSeq <= seq || restarted.StartSeq > later {
			t.Fatalf("the restart of %s = %+v, want a consumer created again past the copy at %d and at or below the later message at %d", target, restarted, seq, later)
		}
		if !took(t, target, seq) {
			t.Errorf("a copy the predecessor of %s took read as not taken under the consumer its relay restart created at %d", target, restarted.StartSeq)
		}
		if took(t, target, later) {
			t.Errorf("the later message of %s, which nobody acknowledged, read as taken", target)
		}
	})

	t.Run("the predecessor did not take it: not taken", func(t *testing.T) {
		target := "ses_successor_untaken_" + id.New()
		ensure(t, target)
		seq := store(t, target)
		if _, err := consumers.Delete(ctx, target, nil); err != nil {
			t.Fatalf("delete the consumer of %s: %v", target, err)
		}
		if successor := ensure(t, target); successor.StartSeq > seq {
			t.Fatalf("the successor of %s starts at %d, want at or below the copy at %d its predecessor did not take", target, successor.StartSeq, seq)
		}
		if took(t, target, seq) {
			t.Errorf("a copy no consumer of %s took read as taken", target)
		}
	})

	t.Run("control: the consumer that holds the copy, before and after it takes it", func(t *testing.T) {
		target := "ses_successor_control_" + id.New()
		start := ensure(t, target)
		seq := store(t, target)
		if took(t, target, seq) {
			t.Fatalf("a consumer that has not taken the copy at %d read as having taken it", seq)
		}
		taken(t, target, start.Name, seq)
		if !took(t, target, seq) {
			t.Errorf("a consumer created at %d that took the copy at %d read as not having taken it", start.StartSeq, seq)
		}
	})
}
