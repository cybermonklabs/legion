package main

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARelockPastItsBudgetGivesUpRatherThanWaitForAnotherHolder(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	m := &sessionDelivery{}
	const sessionID = "ses_relock_budget"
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
	testwait.Until(t, "the client to read its connection down once the proxy was cut (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	lost := testwait.Receive(t, "the answer of the request the cut cut off", answered)
	if !errors.Is(lost, bus.ErrRequestLostWithConnection) {
		t.Fatalf("a request the cut cut off answered %v, want ErrRequestLostWithConnection", lost)
	}

	budget, end := context.WithCancel(context.Background())
	defer end()
	retried := make(chan bool, 1)
	go func() { retried <- m.relockAfterReconnect(budget, sessionID, &unlock, lost) }()
	other := m.locks.lock(sessionID)
	t.Cleanup(other)
	proxy.Restore()
	testwait.Until(t, "the relock to wait for the lock as its second user (the last read is the lock's users)", func() (int, bool) {
		users := lockUsers(&m.locks, sessionID)
		if users < 2 {
			select {
			case again := <-retried:
				t.Fatalf("the relock answered %t before it waited for the lock", again)
			default:
			}
		}
		return users, users >= 2
	})
	end()

	if again := testwait.Receive(t, "the relock's answer once its budget had ended, another holder keeping the lock", retried); again {
		t.Fatal("the relock reported a retry once its budget had ended, with another holder keeping the lock")
	}
	unlock()
	if users := lockUsers(&m.locks, sessionID); users != 1 {
		t.Fatalf("%d callers hold or wait for the lock after the caller's release, want the other holder alone", users)
	}
}
