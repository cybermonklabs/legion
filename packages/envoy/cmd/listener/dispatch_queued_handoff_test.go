package main

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func stoppedAgentWhoseDaemonAnswers(t *testing.T, harness *listenerDeliveryHarness, target string) legionagents.Entry {
	t.Helper()
	ctx := testwait.Context(t)
	agents, err := legionagents.Open(t.Context(), harness.client.Conn, append(handoffRegistryOptions(t), legionagents.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	entry := legionagents.Entry{
		SessionID: target, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
		Harness: "omp", StartedAt: "2026-10-26T03:00:00Z",
	}
	entry.RoleToken, entry.Title = legionclaim.RoleToken("infra", entry.Issue, entry.Role), "Legion implementer · INFRA-204"
	if _, err := agents.Put(ctx, entry); err != nil {
		t.Fatalf("record the stopped implementer %s: %v", target, err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	cfg := &harness.config
	cfg.unplaceableRetryWindow = aloneWindow
	cfg.handoff = &legionHandoff{
		client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
		agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs),
		clock: heldToTheGiveUp(t),
	}
	cfg.handoffGiveUpClock = heldToTheGiveUp(t)
	return entry
}

func TestDispatchsQueuedCopyForAStoppedLegionAgentIsHandedToItsDaemonAtTheGiveUp(t *testing.T) {
	t.Parallel()
	harness := unplaceableHarness(t)
	const target = "ses_dispatch_queued_impl"
	queued := loadDispatchFrames(t).QueuedMessage
	if queued.TargetSession != target {
		t.Fatalf("%s queues a copy for %q, want %s", dispatchFramesFile, queued.TargetSession, target)
	}
	entry := stoppedAgentWhoseDaemonAnswers(t, &harness, target)

	item := contracts.AgentSendEnvelope(target, queued.IdempotencyKey, contracts.Message{
		Source: queued.Source, Text: queued.Text, Payload: queued.Payload, Urgency: queued.Urgency, ExpectsReply: queued.ExpectsReply,
	})
	if err := item.Validate(); err != nil {
		t.Fatalf("Dispatch's queued copy does not validate: %v", err)
	}
	if item.Topic != contracts.LegacyAgentSubject(target) || item.Source != "dispatch" ||
		item.DedupeKey != contracts.AgentSendDedupeKey(target, queued.IdempotencyKey) || item.ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("the queued copy = %#v, want Dispatch's send on %s's own subject under its send's key, inviting a reply", item, target)
	}

	wakes := subscribeWakes(t, harness.client.Conn)
	acks := watchHarnessAcks(t)
	var inFlight atomic.Int64
	handler := jetStreamDeliveryHandler(harness.config)
	run := startEnvelopeDeliveryThrough(t, harness, func(ctx context.Context, msg *natsgo.Msg) {
		inFlight.Add(1)
		defer inFlight.Add(-1)
		handler(ctx, msg)
	}, target, item)

	testwait.Until(t, "the queued copy to be handed to "+target+"'s daemon", func() (uint64, bool) {
		count, _ := handoffs(t, harness.client, target)
		return count, count == 1
	})
	testwait.Until(t, "the handler to return from the delivery that handed the queued copy off", func() (int64, bool) {
		held := inFlight.Load()
		return held, held == 0
	})
	_, data := handoffs(t, harness.client, target)
	wire := decodeHandoff(t, data)
	if wire.TargetSession != target || wire.OriginalTopic != item.Topic || wire.Project != "infra" || wire.RoleToken != entry.RoleToken {
		t.Fatalf("the stored hand-off is %+v, want the queued copy's topic handed to %s under the project infra", wire, target)
	}
	var handed contracts.Envelope
	if err := json.Unmarshal(wire.Envelope, &handed); err != nil {
		t.Fatalf("decode the handed-off envelope %s: %v", wire.Envelope, err)
	}
	if handed.EventID != item.EventID || handed.DedupeKey != item.DedupeKey || handed.Source != "dispatch" ||
		handed.PayloadSummary != item.PayloadSummary || handed.Payload != item.Payload {
		t.Fatalf("the handed-off envelope = %#v, want Dispatch's queued copy %#v whole", handed, item)
	}

	logs := harness.logs.String()
	if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != 1 {
		t.Fatalf("%s = %d, want 1: the one wait's send-back before the hand-off, and no other:\n%s", nakedCounter, got, logs)
	}
	if handedOff := recordsFor(deliveryRecords(t, logs, "listener agent handed off to its legion daemon"), target); len(handedOff) != 1 || handedOff[0].EventID != item.EventID {
		t.Fatalf("want one hand-off line for the queued copy %s, got %#v:\n%s", item.EventID, handedOff, logs)
	}
	if reports := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), target); len(reports) != 0 {
		t.Fatalf("the queued copy's wake was reported as well as the copy handed off:\n%s", logs)
	}
	if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
		t.Fatalf("the handler sent %s, want an acknowledgement: that delivery handed the queued copy off, and the delivery that hands the copy to the daemon must acknowledge it", second)
	}
	awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
	requireNoException(t, run)
	requireNoWake(t, newTestWakeReporter(t, harness.client), wakes, wakeKindAgent, target)
}

func TestAnEventForwardedToARolesHolderThatThenWentIsNotHandedToItsDaemon(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		item   contracts.Envelope
		handed uint64
	}{
		{"an event", passEvent(passRole), 0},
		{"a comment", passPost(passRole), 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			const holder = "ses_forwarded_then_gone"
			stoppedAgentWhoseDaemonAnswers(t, &harness, holder)
			wakes := subscribeWakes(t, harness.client.Conn)
			forward := row.item
			forward.DedupeKey = contracts.RoleForwardDedupeKey(row.item, holder)
			run := startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(harness.config), holder, contracts.LegacyAgentSubject(holder), forward, nil)
			awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
			if count, data := handoffs(t, harness.client, holder); count != row.handed {
				t.Fatalf("the daemon was handed %d copies, the last %s, want %d", count, data, row.handed)
			}
			if row.handed == 0 {
				awaitWake(t, wakes, wakeKindAgent, holder)
			}
		})
	}
}
