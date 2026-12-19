package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdRig is one copy on a session's agent subject driven through the listener's own durable
// handler over a real durable, beside the session's own consumer, which the row reads, takes
// the copy from, or deletes (consumer_hold.go). The handler's hold and agent wait are capWait,
// which no row waits out: a row that needs the delivery after a hold asks the server for it
// (ackWatch.redeliverNow) once it has read, or changed, what the hold waits on.
type holdRig struct {
	unplaceableDeliveryRun
	target    string
	consumers *bus.SessionConsumers
	// name is the session consumer's name, empty for a session the row gave none.
	name  string
	wakes *natsgo.Subscription
	acks  *ackWatch
	held  *unplaceableDeferrals
	// server is the rig's own NATS server where the row reads its log (startDispatchGrantHold),
	// nil on the shared one.
	server *testnats.Server
}

// holdSession says what the row registers for its session before the copy is stored.
type holdSession uint8

const (
	// holdLive: a record the listener's cache holds, naming consumer delivery, and the
	// consumer it names, created before the copy is stored, so the copy is in it.
	holdLive holdSession = iota
	// holdBucketOnly: the same record and consumer, with the listener's cache stopped before the
	// record is written, so the durable's gate finds no record and the delivery path reads the
	// bucket (agentSubjectDelivery, session.AgentHasRecord).
	holdBucketOnly
	// holdNone: no record and no consumer.
	holdNone
)

// holdOptions are what a row changes of the rig: the session it registers, the copy's subject
// when it is not the copy's topic (a role forward's copy), the slots the set starts with, a
// handler put in front of the listener's that sees each delivery first, the consumer-grant
// answer the handler reads in place of the harness's (readsSessionConsumers), and the delivery
// ledger it asks in place of the harness's, the machine's shared one (dedupe.KV).
type holdOptions struct {
	session holdSession
	item    *contracts.Envelope
	preload int
	front   func(ctx context.Context, msg *natsgo.Msg, handler durableHandler)
	grant   *consumerGrantAnswer
	ledger  dedupe.Ledger
}

// startHold registers target as opts says, stores the copy on target's agent subject and runs
// the listener's handler over it, returning once the handler is bound. The wake probe and the
// answer watch are made before anything is delivered.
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
	if opts.grant != nil {
		cfg.consumerGrant = opts.grant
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
	rig.unplaceableDeliveryRun = startStoredDeliveryThrough(t, harness, handler, target, subject, item)
	return rig
}

// requireHeld fails the test unless the handler's answer to delivery delivered is the hold: a
// NAK asking the server to wait capWait, the rig's hold. It returns that answer, for
// ackWatch.redeliverNow.
func (r *holdRig) requireHeld(t *testing.T, delivered uint64) ackRecord {
	t.Helper()
	answer := r.acks.answer(t, r.consumer, r.seq, delivered)
	if !answer.waited(capWait) {
		t.Fatalf("the handler sent %s to delivery %d of the copy for %s, want a NAK holding it %s for the session's consumer", answer, delivered, r.target, capWait)
	}
	return answer
}

// requireAcknowledged fails the test unless the handler acknowledged delivery delivered, and
// waits until the durable holds the copy acknowledged with nothing pending, so the server
// delivers it no more.
func (r *holdRig) requireAcknowledged(t *testing.T, delivered uint64) {
	t.Helper()
	if answer := r.acks.answer(t, r.consumer, r.seq, delivered); !answer.acknowledged() {
		t.Fatalf("the handler sent %s to delivery %d of the copy for %s, want its acknowledgement", answer, delivered, r.target)
	}
	awaitDurableState(t, r.harness.client, r.consumer, 0, r.seq)
}

// take has the session's consumer deliver the copy and acknowledges it, as the session's relay
// does once the session answers the frame, and waits until the consumer holds it acknowledged.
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

// end stops the session as its clean stop does: its record is deleted, and then its consumer,
// whose delete records the consumer's floor on the session's resume lane. taken says whether the
// consumer took the copy before it went, which the recorded floor must say too.
func (r *holdRig) end(t *testing.T, taken bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := r.harness.sessions.Delete(ctx, r.target); err != nil {
		t.Fatalf("delete the record of %s: %v", r.target, err)
	}
	floor, err := r.consumers.Delete(ctx, r.target, nil)
	if err != nil {
		t.Fatalf("delete the consumer of %s: %v", r.target, err)
	}
	if took := floor >= r.seq; took != taken {
		t.Fatalf("the delete of %s's consumer recorded floor %d against the copy at %d, want it taken %v", r.target, floor, r.seq, taken)
	}
}

// requireWake waits for the agent wake report naming the session and fails the test unless it is
// keyed on the copy's own dedupe key (agentWakeID), the key the gone path and the send route
// report the same message under; then requires one INFO wake line for the copy and no second
// report of the session (requireNoWake).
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
		if want := agentWakeID(r.target, r.item.DedupeKey); item.DedupeKey != want {
			t.Fatalf("the wake report of %s is keyed %q, want the copy's own key %q", r.target, item.DedupeKey, want)
		}
		break
	}
	if reports := deliveryRecords(t, r.harness.logs.String(), "listener agent wake reported"); len(reports) != 1 || reports[0].Level != "INFO" || reports[0].SessionID != r.target || reports[0].EventID != r.item.EventID {
		t.Fatalf("want one INFO wake line naming %s and event %s, got %+v", r.target, r.item.EventID, reports)
	}
	requireNoWake(t, newWakeReporter(t.Context(), r.harness.client), r.wakes, wakeKindAgent, r.target)
}

// startDispatchGrantHold is startHold on the grant hub (grantHub): the handler's client connects
// as the hub's dispatch user, which holds none of the session consumers' calls
// (natsgrant.Dispatch), and its consumer-grant answer and refusal are that user's own session
// delivery's (sessionDelivery.holdsConsumerGrant, grantRefused), as main.go wires the listener beside envoy-dispatch. The
// rig's durable, its session registry and the session's consumer are on the hub's listener user,
// as the listeners that hold the calls keep them. live registers a record naming consumer
// delivery from the consumer's start, which the harness's cache holds before the copy is stored;
// otherwise the session has a consumer and no record, as one whose stop landed does.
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
	rig := &holdRig{target: target, consumers: consumers, name: start.Name, wakes: agentWakeProbe(t, harness),
		acks: watchAcks(t, listenerURL), held: held, server: server}
	rig.unplaceableDeliveryRun = startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target, subject,
		listenerTestEnvelope(subject, "dispatch-grant-"+target))
	return rig
}

// requireNoConsumerRead fails the test unless the listener made no read of the session's
// consumer: the server refused no CONSUMER.INFO naming the rig's session, and the listener wrote
// no consumer_unread line. Its control is the consumer list the grant answer asks with, which the
// server refuses the dispatch user (refusedProbes): it waits for that refusal in the server's log,
// so a log that shows none cannot read as no consumer read.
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
	if logs := r.harness.logs.String(); strings.Contains(logs, "listener could not read how far the session's consumer has read") {
		t.Errorf("the listener beside envoy-dispatch logged a consumer read that did not answer:\n%s", logs)
	}
}

// requireNoWake proves no wake report of the session was raised, by a marker after the
// handler's last answer (requireNoWake), and no wake line written.
func (r *holdRig) requireNoWake(t *testing.T) {
	t.Helper()
	requireNoWake(t, newWakeReporter(t.Context(), r.harness.client), r.wakes, wakeKindAgent, r.target)
	if reports := deliveryRecords(t, r.harness.logs.String(), "listener agent wake reported"); len(reports) != 0 {
		t.Fatalf("want no wake line for %s, got %+v", r.target, reports)
	}
}

// decidedByAnotherPod records the copy's pair delivered in the machine's delivery ledger as
// another pod of the machine records a wake it reported for the copy (reportNoRecordWake): a pod
// whose acknowledgement of the copy was lost, so the stream delivers the copy to this one again.
func (r *holdRig) decidedByAnotherPod(t *testing.T) {
	t.Helper()
	podA, attempt := r.anotherPodsAttempt(t)
	if err := podA.Record(attempt); err != nil {
		t.Fatalf("pod A's record of the copy to %s: %v", r.target, err)
	}
}

// anotherPodIsDeciding takes the copy's pair in the machine's delivery ledger as another pod of the
// machine takes it before it decides the copy, and leaves that attempt unsettled, as a pod still
// deciding the copy leaves it: younger than its takeover age, so the listener's own ledger
// answers it dedupe.Deferred, which the row reads back.
func (r *holdRig) anotherPodIsDeciding(t *testing.T) {
	t.Helper()
	r.anotherPodsAttempt(t)
	if verdict := ledgerVerdict(t, r.harness.config, r.item.DedupeKey, r.target); verdict != dedupe.Deferred {
		t.Fatalf("the listener's delivery ledger answers %s for pod A's attempt of the copy to %s, want %s", verdict, r.target, dedupe.Deferred)
	}
}

// anotherPodsAttempt is pod A's attempt of the copy's pair in the machine's delivery ledger: pod A
// is another boot of the machine the rig's listener belongs to.
func (r *holdRig) anotherPodsAttempt(t *testing.T) (*dedupe.KV, dedupe.Attempt) {
	t.Helper()
	podA := testDeliveryLedger(t, r.harness.client.Conn, "test-machine", "boot-pod-a")
	attempt, err := podA.Attempt(r.item.DedupeKey, r.target)
	if err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("pod A's attempt of the copy to %s = %v, %v; want it to proceed", r.target, attempt.Verdict, err)
	}
	return podA, attempt
}

// TestACopyLeftToItsSessionsConsumerIsHeldUntilTheConsumerTakesIt: a message the listener leaves to
// a session's own consumer is
// held in the stream until that consumer takes it, and the session's wake is reported, under the
// message's own key, when it did not. Before the fix the listener acknowledged such a copy at its
// first delivery and reported nothing, so a session whose process had ended while its record
// still stood - the Legion daemon sends a role's clean stop after the process has ended - never
// woke for a message sent in between.
//
// Each row drives one copy through the listener's own durable handler over a real durable,
// beside the session's real consumer, with a hold and an agent wait of capWait, which no row waits
// out: the row asks the server for the delivery after a hold itself (ackWatch.redeliverNow) once
// it has taken the copy from the consumer, ended the session, or left both as they were. Each row
// that expects a hold fails at its first answer on a listener that acknowledges the copy at once,
// and each row that expects a wake fails on one that reports none.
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

	// The cached-live fast path: the durable's gate finds the session's record in its cache and
	// holds the copy before it decodes it (agentSubjectNeedsDelivery), where it acknowledged it
	// before. The hold writes no line, and the skip is counted only once the consumer took it.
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

	// A record only the bucket holds: the gate finds none in the cache and delivers the copy, and
	// the delivery path reads the record from the bucket (session.AgentHasRecord) and holds it.
	t.Run("a record only the bucket holds is held on the delivery path", func(t *testing.T) {
		t.Parallel()
		rig := startHold(t, "ses_hold_bucket_"+id.New(), holdOptions{session: holdBucketOnly})
		first := rig.requireHeld(t, 1)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireWake(t)
	})

	// A role forward's copy keeps the role's topic on its holder's agent subject. It is decided by
	// the session its subject names, as every copy on that subject is: held for a live holder's
	// consumer, and waited for and woken for a holder with no record. Before the fix every such
	// copy was acknowledged at once as a stored forward copy.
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
		// The stored copy asks the delivery ledger under its own key, the forward's, for the
		// holder (agentSubjectDelivery). The role lane's line for a skip is the role lane's own;
		// the copy is decided as a message on its holder's agent subject, so its skip is logged
		// under that subject's line (ledgerAttempt, deliveryMessage.onAgentSubject). The copy
		// waits for the row to record it as another pod's decision before the listener sees it.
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

	// The stream's last delivery: the server sends the copy no more after it, so the copy is
	// decided there on the consumer's read and never sent back, with one WARN naming the delivery.
	// The rig's own handler NAKs every delivery before the last, so the listener's first sight of
	// the copy is the last delivery.
	t.Run("the stream's last delivery is decided, never held", func(t *testing.T) {
		t.Parallel()
		last := func(t *testing.T, target string, taken bool) *holdRig {
			ready := make(chan struct{})
			rig := startHold(t, target, holdOptions{front: func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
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
			}})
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

	// The delivery ledger the machine's pods share (dedupe.KV) is asked only before the wake a
	// copy's decision reports (reportConsumerCopyWake), as the gone path asks it before its own
	// (decideAgentMessage): the hold and a copy the consumer took ask it nothing, a wake reported
	// is recorded delivered under the copy's own key for the session, and a copy whose wake
	// another pod of the machine recorded is not reported again.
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
			if verdict := ledgerVerdict(t, rig.harness.config, rig.item.DedupeKey, rig.target); verdict != dedupe.Proceed {
				t.Fatalf("the delivery ledger holds %s for the held copy to %s, want nothing: the hold writes nothing", verdict, rig.target)
			}
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			rig.requireWake(t)
			if !ledgerDelivered(t, rig.harness.config, rig.item.DedupeKey, rig.target) {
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

	// The cap: a copy that finds unplaceableDeferralCap messages already held reports its wake at
	// once, with one WARN naming the cap, takes no slot and is acknowledged.
	t.Run("a copy that finds the cap reached reports its wake at once", func(t *testing.T) {
		t.Parallel()
		target := "ses_hold_cap_" + id.New()
		rig := startHold(t, target, holdOptions{preload: unplaceableDeferralCap})
		rig.requireAcknowledged(t, 1)
		rig.requireWake(t)
		if lines := linesIn(rig.harness.logs.String(), consumerCopyUnheldLine, map[string]any{"session_id": target, "reason": "deferral_cap", "level": "WARN"}); len(lines) != 1 {
			t.Errorf("want one WARN %q naming %s and the cap, got %v", consumerCopyUnheldLine, target, lines)
		}
		if got := rig.held.size(); got != unplaceableDeferralCap {
			t.Errorf("the set holds %d slots after the copy, want the %d it started with", got, unplaceableDeferralCap)
		}
		if got := counterValue(t, metricsBody(t, rig.harness), nakedCounter); got != -1 {
			t.Errorf("%s = %d, want no series: a copy decided at once is never NAKed", nakedCounter, got)
		}
	})

	// The grant gate leaves a copy only on a known refusal (readsSessionConsumers). A grant read
	// that did not answer - a NATS outage on the session-consumer connection - answers no with no
	// refusal episode (sessionDelivery.holdsConsumerGrant returns the read's own error and
	// grantRefused stays false), and the copy is then held and decided as on any granted listener:
	// a gate keyed on that no would acknowledge it at its first delivery and lose its wake. A known
	// refusal leaves the copy, acknowledged at its first delivery, as l1 row m shows with the
	// server's own refusal. The two answers here are the ones sessionDelivery gives in each case.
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

		// A refusal episode that begins during a hold: the copy was held while the listener could
		// read the consumer, and by its next delivery the server refuses the calls. The copy's mark
		// says this listener owes the decision, so it reports the session's wake with no read
		// rather than acknowledge the copy silently. The wake line is written before the
		// acknowledgement (reportNoRecordWake), so it is read at once after it: a listener that
		// acknowledged the held copy as one it may not read writes none, and the row fails there.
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

	// A report the stream did not store: the server refuses the wake subject to the listener's
	// user until the row gives it back, as l1 row g does. The copy is sent back with its hold mark
	// standing (reportNoRecordWake), so the delivery after it decides it on the consumer's read
	// again and stores the report. A path that acknowledged the copy at the refused report, or
	// lost its mark and acknowledged the next delivery, leaves the stream with no wake: this row
	// fails then.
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
			listenerTestEnvelope(subject, "hold-refused-report-"+target))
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
			t.Errorf("%d lines say a report was not stored, want none below the stream's last delivery", len(lines))
		}
	})

	// A listener that restarts during the hold has forgotten that it held the copy: the stream
	// still holds it, and redelivers it to the new process, which holds it once more and decides it
	// at the delivery after that. The restart is a second handler, built from the same
	// configuration with a new set of held-back messages, as the new process starts with, taking
	// every delivery after the first.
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

// TestTheGonePathDoesNotWakeASessionWhoseConsumerTookTheMessage: a session whose process read a
// copy, and whose stop then landed before this listener's durable delivered the copy, has no
// record at that delivery, so the copy takes the gone path. That path waits once and then decides
// the copy, and it reads the session's consumer first (decideNoRecordAgentMessage): the floor its
// delete recorded is at or past the copy, so the copy is acknowledged with no wake, and the
// delivery-ledger attempt the path took for the pair (decideAgentMessage) is given up, as a
// message handed to nobody records nothing. The control is the same order with a consumer that
// did not take the copy, which is woken, and whose wake the ledger records delivered.
func TestTheGonePathDoesNotWakeASessionWhoseConsumerTookTheMessage(t *testing.T) {
	t.Parallel()
	gone := func(t *testing.T, target string, taken bool) *holdRig {
		t.Helper()
		ready := make(chan struct{})
		var rig *holdRig
		rig = startHold(t, target, holdOptions{front: func(ctx context.Context, msg *natsgo.Msg, handler durableHandler) {
			select {
			case <-ready:
				handler(ctx, msg)
			case <-t.Context().Done():
			}
		}})
		if taken {
			rig.take(t)
		}
		rig.end(t, taken)
		testwait.Until(t, "the listener's cache to hold no record of "+target, func() (session.State, bool) {
			_, state := rig.harness.sessions.Lookup(target)
			return state, !notGone(state)
		})
		close(ready)
		first := rig.acks.answer(t, rig.consumer, rig.seq, 1)
		if !first.waited(capWait) {
			t.Fatalf("the handler sent %s to the first delivery of a copy whose session has no record, want a NAK asking the server to wait the agent wait, %s", first, capWait)
		}
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		return rig
	}
	t.Run("the consumer took the copy before the stop: no wake", func(t *testing.T) {
		t.Parallel()
		rig := gone(t, "ses_gone_taken_"+id.New(), true)
		rig.requireNoWake(t)
		if verdict := ledgerVerdict(t, rig.harness.config, rig.item.DedupeKey, rig.target); verdict != dedupe.Proceed {
			t.Fatalf("the delivery ledger holds %s for the copy to %s, which its consumer took, want nothing: the gone path's attempt stands", verdict, rig.target)
		}
	})
	t.Run("control: the consumer did not take it: one wake", func(t *testing.T) {
		t.Parallel()
		rig := gone(t, "ses_gone_untaken_"+id.New(), false)
		rig.requireWake(t)
		if !ledgerDelivered(t, rig.harness.config, rig.item.DedupeKey, rig.target) {
			t.Fatalf("the delivery ledger holds no delivered record of the wake reported for the copy to %s", rig.target)
		}
	})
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
		// A record whose consumer holds the copy: decided on the consumer's read, never held, at
		// the last delivery (decideConsumerCopy), and woken where the consumer did not take it.
		{"a copy its session's consumer holds", holdLive},
		// No record and no consumer: the gone path, whose one wait is spent by the last delivery.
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
				if verdict := ledgerVerdict(t, rig.harness.config, rig.item.DedupeKey, target); verdict != dedupe.Deferred {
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

	// An earlier delivery has a later one to decide the copy: it sends the copy back until the
	// other pod's attempt can be taken over (ledgerAttempt), and reports no wake. The copy to a
	// live session is held at its first delivery, which asks the ledger nothing, so its deferral
	// is at the delivery after the hold; the gone path asks at its first.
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

// TestTheConsumerReadComparesTheSessionsCurrentFloor pins the floor the consumer read
// (consumerTookCopy) compares a held copy against: the session's current consumer's, whichever
// consumer that is, and the floor the last delete recorded once there is none
// (bus.Client.SessionReadFloor). A successor consumer starts past a copy only where its session
// had acknowledged through it, so its own floor, which bus.AckFloor reads no lower than the
// sequence before its start, says taken:
//   - the predecessor took the copy and was deleted, so the relaunch's consumer starts past it:
//     taken;
//   - the predecessor took the copy and a relay restarted it at its floor, which deletes it and
//     creates it again past the copy and writes no resume record (RestartAtFloor): taken. A read
//     that answered such a successor by the resume record instead woke a session that read its
//     message, at every relay restart during a hold;
//   - the predecessor did not take it, so the successor starts at or below it and will deliver it:
//     not taken, which reports a wake: a mark on a live claim, never a lost message.
//
// The control is a consumer created before the copy, read before and after it takes it.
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
	// taken has target's consumer take the copy at seq, as its session's relay does.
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
		// A later message the consumer delivered and nobody acknowledged keeps the restart from
		// keeping the consumer: it deletes it and creates it again at its floor's next sequence.
		later := store(t, target)
		pull, err := consumers.Pull(ctx, target, first.Name, nil)
		if err != nil {
			t.Fatalf("pull the consumer of %s: %v", target, err)
		}
		msg, err := pull.Next(ctx)
		pull.Stop()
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
