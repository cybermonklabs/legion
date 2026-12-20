package main

import (
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A relay restart whose consumer call a close of the session consumers' connection cut off, the
// client still running, restarts with no backoff (restartFailed): the close is the loss of the
// call's connection, bus.ErrRequestLostWithConnection, which says nothing of the session or its
// consumer, so the restart logs it at INFO and returns relayReconnected, on which the relay waits
// for that connection holding nothing and restarts once it is back, at once where it already is.
// The hold withholds the reply of the restart's consumer read under the session's lock
// (RestartAtFloorAfter's info). The row holds that lock until the restart waits for it, which the
// restart does only after its fence call's reads (bus.SessionConsumers.Fence), and arms the hold
// then. It closes the connection (bus.SessionConsumers.CloseConnection) only once that read's
// publish has reached the server and the PONG of its flush has been sent on to the client
// (testnats.HeldReplies' Withheld and Flushed): the read then waits for its reply, or, in the
// instant before the client reads that PONG, for its flush. nats.go answers either wait
// nats.ErrConnectionClosed at the close, and the bus names that answer the loss on a running
// client (lossOf, publishConfirmedOn). Every wait is bounded by the test's deadline alone
// (testwait's give-up).
//
// The control is the row at d127ba0e2, before a running client's close was the loss: the read
// answered nats.ErrConnectionClosed, and the restart logged "session relay could not restart the
// session's consumer; retrying" at WARN and returned relayRetry, which waits out the retry backoff.
func TestARelayRestartWhoseConsumerCallAConnectionCloseCutOffRestartsAtOnce(t *testing.T) {
	t.Parallel()
	rig, hold, _, _ := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	const sessionID = "ses_closed_restart"
	// Registered while the listener holds no durable binding, so no relay restarts the session's
	// consumer but the row's own restart.
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s names no consumer", sessionID)
	}
	locks := &rig.deps.consumers.locks
	unlock := sync.OnceFunc(locks.lock(sessionID))
	t.Cleanup(unlock)
	run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
	answered := make(chan relayOutcome, 1)
	ctx := testwait.Context(t)
	go func() {
		_, pull, outcome := relays.restart(ctx, run)
		if pull != nil {
			pull.Stop()
		}
		answered <- outcome
	}()
	awaitLockUsers(t, locks, sessionID, 2)
	held := hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + name)
	unlock()
	testwait.Receive(t, "the restart's consumer read (the hold to withhold its reply)", held.Withheld())
	testwait.Receive(t, "the PONG of the restart's consumer read's flush to reach the client", held.Flushed())
	rig.deps.consumers.consumers.CloseConnection()
	outcome := testwait.Receive(t, "the return of the restart whose consumer read the close cut off", answered)
	hold.Release()

	const lost, retried = "session relay lost its NATS connection to restart the session's consumer", "session relay could not restart the session's consumer; retrying"
	logs := rig.harness.logs.String()
	if outcome != relayReconnected || !strings.Contains(logs, lost) || strings.Contains(logs, retried) {
		t.Fatalf("the restart whose consumer read a close of its connection cut off returned outcome %d; want relayReconnected (%d), with %q in the listener log and not %q:\n%s",
			outcome, relayReconnected, lost, retried, logs)
	}
}
