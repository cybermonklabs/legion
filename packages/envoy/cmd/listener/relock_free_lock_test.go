package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestARelockWhoseBudgetEndedBeforeItTookTheFreeLockAnswersNoRetry(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	m := &sessionDelivery{}
	const sessionID = "ses_relock_free_lock"
	unlock := m.locks.lock(sessionID)

	sent := make(chan struct{})
	answered := make(chan error, 1)
	go func() {
		_, err := bus.RequestOnConnection(context.Background(), client, func(bound context.Context) (struct{}, error) {
			close(sent)
			<-bound.Done()
			return struct{}{}, context.Cause(bound)
		})
		answered <- err
	}()
	testwait.Receive(t, "the request to be sent before the cut", sent)
	proxy.Cut()
	lost := testwait.Receive(t, "the answer of the request the cut cut off", answered)
	if !errors.Is(lost, bus.ErrRequestLostWithConnection) {
		t.Fatalf("a request the cut cut off answered %v, want ErrRequestLostWithConnection", lost)
	}

	budget, end := context.WithCancel(context.Background())
	defer end()
	ids := make(chan uint64, 1)
	retried := make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		retried <- m.relockAfterReconnect(budget, sessionID, &unlock, lost)
	}()
	id := testwait.Receive(t, "the relock's goroutine to start", ids)
	awaitLockUsers(t, &m.locks, sessionID, 0)
	m.locks.mu.Lock()
	proxy.Restore()
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", id)
	testwait.Until(t, "the relock to wait for the session locks' table to take the lock again once the connection is back", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*sessionLocks).join(") {
				return trace, true
			}
		}
		return "the relock is not waiting for the session locks' table in join", false
	})
	end()
	m.locks.mu.Unlock()

	if again := testwait.Receive(t, "the relock's answer once its budget had ended", retried); again {
		t.Fatal("the relock reported a retry once its budget had ended, holding the session's lock")
	}
	if users := lockUsers(&m.locks, sessionID); users != 0 {
		t.Fatalf("%d callers hold or wait for the lock after a relock whose budget had ended, want none", users)
	}
	unlock()
}
