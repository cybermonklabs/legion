package main

import (
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARelayRestartWhoseConsumerCallAConnectionCloseCutOffRestartsAtOnce(t *testing.T) {
	t.Parallel()
	rig, hold, _, _ := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	const sessionID = "ses_closed_restart"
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
