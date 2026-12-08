package main

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A call that lost its connection under a session's lock releases the lock, waits for the
// connection, and takes the lock again, all inside its own budget (relockAfterReconnect): a
// registration of the session that takes the lock while the call waits for the connection, and
// keeps it past that budget, leaves the relock answering no retry at the budget's end, holding
// nothing, rather than waiting for that holder.
//
// What the row decides is an order, not a time: the budget is a context the row ends itself, once
// it has seen the relock waiting on the other holder (the lock's second user), and the relock must
// then answer no retry while that holder still holds. Every wait is bounded by the test's deadline
// alone (testwait's give-up).
//
// The control is the same row at 2b8a5d7cbb: the relock took the lock with no bound once the
// connection was back, so it went on waiting for the other holder after its budget had ended, and
// the row fails at the test's deadline.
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

	// The loss is a request in flight that the drop cut off: main's request helper waits for a
	// connection that is down rather than answering the loss of a request made then, so the
	// request is sent first and the cut ends it (bus.RequestOnConnection).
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
	// The other holder takes the lock the moment the relock releases it, and keeps it to the end;
	// this returns once the relock has released it.
	other := m.locks.lock(sessionID)
	t.Cleanup(other)
	proxy.Restore()
	// Once the connection is back the relock waits for the lock: it is the lock's second user.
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
	// The release the caller makes on its way out releases nothing: the other holder still holds.
	unlock()
	if users := lockUsers(&m.locks, sessionID); users != 1 {
		t.Fatalf("%d callers hold or wait for the lock after the caller's release, want the other holder alone", users)
	}
}
