package main

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

func TestARestartWhoseSettleLostItsConnectionReturnsForTheWaitHoldingNothing(t *testing.T) {
	t.Parallel()
	rig, hold, url, client := heldReplyListener(t)
	met := metrics.New()
	rig.deps.consumers.consumerCounts = newSessionConsumerCounts(met)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	relays.looksAsHolder()
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	relays.eventsMu.Lock()
	relays.term = endlessTerm()
	relays.eventsMu.Unlock()
	const sessionID = "ses_lost_settle"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	log, lines := newTestRelayLog(t)
	relays.setLog(log)
	unanswered, err := rig.consumers.Pull(testwait.Context(t), sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	if _, err := client.JS().Publish(contracts.LegacyAgentSubject(sessionID), []byte("{}")); err != nil {
		t.Fatalf("store a message for the session: %v", err)
	}
	if _, err := unanswered.Next(testwait.Context(t)); err != nil {
		t.Fatalf("take a message with no answer: %v", err)
	}
	unanswered.Stop()
	leavePullWaiting(t, testnats.Connect(t, url), sessionID)
	replaced, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil || replaced.NumAckPending != 1 {
		t.Fatalf("the plant did not take: the consumer holds %+v (%v), want one message with no answer", replaced, err)
	}

	var held atomic.Pointer[testnats.HeldReplies]
	var armed atomic.Bool
	rig.deps.consumers.afterStoredRowRead = func() {
		if armed.CompareAndSwap(false, true) {
			held.Store(hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + "."))
		}
	}
	run := &relayRun{id: "run-lost-settle", sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
	relays.relayFor(sessionID, nil, run, relayStartRegistration)
	type answer struct {
		pull    *bus.SessionPull
		outcome relayOutcome
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		_, pull, outcome := relays.restart(ctx, run)
		answered <- answer{pull, outcome}
	}()
	testwait.Until(t, "the restart to read a row (the last read is whether it had)", func() (bool, bool) {
		read := held.Load() != nil
		return read, read
	})
	testwait.Receive(t, "the restart's settle to read a row (the hold to withhold its reply)", held.Load().Withheld())
	dropped := time.Now()
	hold.Cut()
	got := testwait.Receive(t, "the return of the restart whose settle lost its connection", answered)
	if client.Connection().IsConnected() {
		t.Fatalf("the restart returned %s after the drop only once the listener was connected again", time.Since(dropped))
	}
	const settleLost, pullLost = "session relay lost its NATS connection to settle the session's filter", "session relay lost its NATS connection to pull the session's consumer"
	logs := rig.harness.logs.String()
	if got.pull != nil || got.outcome != relayReconnected || !errors.Is(run.connLost, bus.ErrRequestLostWithConnection) ||
		!strings.Contains(logs, settleLost) || strings.Contains(logs, pullLost) {
		t.Fatalf("the restart returned outcome %d, pull %t, lost %v %s after the drop; want relayReconnected for the settle's loss (%q in the listener log, and not %q)",
			got.outcome, got.pull != nil, run.connLost, time.Since(dropped), settleLost, pullLost)
	}
	t.Logf("the restart returned relayReconnected for its settle's loss %s after the drop, the listener still disconnected", time.Since(dropped))
	if held := len(relays.restarts); held != 0 {
		t.Fatalf("the returned restart holds %d turn(s), want 0 before reconnect", held)
	}
	testwait.Returns(t, "the session lock to be free before the settle's connection returns", func() {
		rig.deps.consumers.locks.lock(sessionID)()
	})

	requireCounts(t, met, outcomeCounts{consumerRestartsMetric + `{reason="` + consumerRestartRedeliver + `"}`: 1})
	rig.deps.consumers.afterStoredRowRead = nil
	hold.Restore()
	for {
		if !bus.Reconnected(ctx, run.connLost) {
			t.Fatalf("the connection the restart lost (%v) was not back by the test's deadline", run.connLost)
		}
		run.connLost = nil
		start, pull, outcome := relays.restart(ctx, run)
		if pull != nil {
			pull.Stop()
			relays.framesMu.Lock()
			judged := run.relay.move
			relays.framesMu.Unlock()
			if start.Created || !judged.consumerCreated.Equal(replaced.Created) || judged.consumerDelivered != 1 {
				t.Errorf("the next start = %+v, judged by %+v, want the created consumer kept, judged by what the one before, created at %s, had sent", start, judged, replaced.Created)
			}
			requireCounts(t, met, outcomeCounts{consumerRestartsMetric + `{reason="` + consumerRestartRedeliver + `"}`: 1})
			if wrote := relayRecordsIn(lines.String(), relayEventConsumerRecreated, map[string]any{"session_id": sessionID}); len(wrote) != 1 {
				t.Errorf("the recreation wrote %d consumer_recreated records, want one: %v", len(wrote), wrote)
			}
			return
		}
		if outcome != relayReconnected {
			t.Fatalf("the restart once the connection was back did not pull the session's consumer (outcome %d)", outcome)
		}
	}
}
