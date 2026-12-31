package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// On three servers whose stream replicates three times, a lost relay's request that asked for more
// than one message takes a session's message while other sessions' messages are stored beside it,
// so the consumer passes over them and reports as its last stream sequence one past its delivery.
// The adopting restart keeps the consumer for the capture's copy of that delivery, and its pull
// hands the copy on. Trials repeat until a restart reads a last stream sequence past the delivery.
func TestAnAdoptingRestartKeepsAConsumerThatPassedOverOtherSessionsMessages(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	owner, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	connect := func() *bus.SessionConsumers {
		consumers, err := bus.ConnectSessionConsumers(cluster.URLs(), 0, nil)
		if err != nil {
			t.Fatalf("connect session consumers: %v", err)
		}
		t.Cleanup(consumers.Close)
		return consumers
	}
	consumers, lost := connect(), connect()
	c := runningCapture(t, consumers, clock.Real())
	const trials = 20
	for trial := range trials {
		sessionID := fmt.Sprintf("ses_passed_over_%d", trial)
		filters := []string{contracts.LegacyAgentSubject(sessionID)}
		ensured, err := consumers.Ensure(ctx, sessionID, filters, 0)
		if err != nil {
			t.Fatalf("ensure %s: %v", sessionID, err)
		}
		c.want(ensured.Name, true)
		inbox, _ := c.inbox(ensured.Name, time.Now())
		lostPull, err := lost.Pull(ctx, sessionID, ensured.Name, bus.PullInbox(inbox), bus.PullRequeued(8))
		if err != nil {
			t.Fatalf("pull as the lost relay: %v", err)
		}
		waitForWaitingRequest(t, consumers, sessionID)
		mine, err := owner.JS().PublishAsync(filters[0], []byte("mine"))
		if err != nil {
			t.Fatalf("publish the session's message: %v", err)
		}
		for other := range 5 {
			if _, err := owner.JS().PublishAsync(contracts.LegacyAgentSubject(fmt.Sprintf("ses_passed_over_other_%d", other)), []byte("other")); err != nil {
				t.Fatalf("publish another session's message: %v", err)
			}
		}
		var ack *natsgo.PubAck
		select {
		case ack = <-mine.Ok():
		case err := <-mine.Err():
			t.Fatalf("the session's message was not stored: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("the session's message was neither stored nor refused within 10 s")
		}
		if msg, err := lostPull.Next(ctx); err != nil || msg.StreamSeq != ack.Sequence {
			t.Fatalf("the lost relay's pull took %d (%v), want the session's message at %d", msg.StreamSeq, err, ack.Sequence)
		}
		lostPull.Stop()

		m := &sessionRelays{delivery: &sessionDelivery{consumers: consumers}}
		adoption, err := m.adoptPull(ctx, sessionID, ensured.Name, inbox, true)
		if err != nil {
			t.Fatalf("subscribe the adopting pull: %v", err)
		}
		var read bus.PendingDeliveries
		start, err := consumers.RestartAtFloorDroppingRequests(ctx, sessionID, filters, bus.RestartAdopting(func(ctx context.Context, pending bus.PendingDeliveries) bool {
			read = pending
			var held bool
			adoption.copies, held = c.copiesOf(ctx, ensured.Name, pending)
			return held
		}))
		if err != nil {
			adoption.stop()
			t.Fatalf("restart %s: %v", sessionID, err)
		}
		if read.LastStream <= ack.Sequence {
			adoption.stop()
			t.Logf("trial %d: the restart read last stream sequence %d, not past the delivery at %d", trial, read.LastStream, ack.Sequence)
			continue
		}
		if start.Created || start.HeldThrough != 1 {
			adoption.stop()
			t.Fatalf("the restart that read %+v, past the delivery at %d, answered created %v, held through %d; want the consumer kept for the copy", read, ack.Sequence, start.Created, start.HeldThrough)
		}
		pull, err := adoption.begin(ctx, start)
		if err != nil || pull == nil {
			t.Fatalf("begin the adopted pull: %v, %v", pull, err)
		}
		t.Cleanup(pull.Stop)
		if msg, err := pull.Next(ctx); err != nil || msg.StreamSeq != ack.Sequence {
			t.Fatalf("the adopted pull handed on %d (%v), want the copy of %d", msg.StreamSeq, err, ack.Sequence)
		}
		t.Logf("trial %d: the restart read last stream sequence %d past the delivery at %d and kept the consumer", trial, read.LastStream, ack.Sequence)
		return
	}
	t.Fatalf("UNKNOWN: in %d trials no restart read a last stream sequence past the delivery", trials)
}

func waitForWaitingRequest(t *testing.T, consumers *bus.SessionConsumers, sessionID string) {
	t.Helper()
	testwait.Until(t, "a pull request of "+sessionID+" to wait", func() (string, bool) {
		info, err := consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("NumWaiting %d", info.NumWaiting), info.NumWaiting > 0
	})
}
