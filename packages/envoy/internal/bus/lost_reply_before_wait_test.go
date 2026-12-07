//go:build infra8447pending

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A pull whose connection drops in the moment between its read of the connection's life and its
// wait still ends at the drop with ErrSessionPullReconnected, before it stalls: the wait it then
// makes is on that life, which has ended. The row forces that moment (beforeWait): the drop is made
// there and the hook returns only once the life has ended, so the wait begins on a life already
// over.
//
// The control is the same row at 2b8a5d7cbb with the hook placed in that moment: that take read
// the life a second time after its loss check, found it ended, took that for a stopped client's and
// waited on nothing, so the pull heard of the loss only when it stalled, at twice
// sessionPullHeartbeat (30 s).
func TestAPullWhoseConnectionDropsBeforeItsWaitStillEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	owner, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	const sessionID = "ses_lost_pull_before_wait"
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if _, err := consumers.Ensure(ctx, sessionID, []string{contracts.AgentSubject(contracts.NoProject, sessionID)}, 0); err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}
	pull, err := consumers.Pull(ctx, sessionID)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	t.Cleanup(pull.Stop)
	report := watchDropReport(t, consumers.client.Connection())
	dropped := make(chan time.Time, 1)
	var once sync.Once
	pull.beforeWait = func() {
		once.Do(func() {
			dropped <- time.Now()
			hold.Cut()
			for pull.life.Err() == nil && testnats.Remaining(t) > 0 {
				time.Sleep(time.Millisecond)
			}
		})
	}
	t.Cleanup(hold.Restore)
	answered := make(chan error, 1)
	go func() {
		_, err := pull.Next(context.Background())
		answered <- err
	}()
	var at time.Time
	select {
	case at = <-dropped:
	case err := <-answered:
		t.Fatalf("the pull answered %v before it waited", err)
	case <-time.After(testnats.Remaining(t)):
		t.Fatal("the pull made no wait by the test's deadline")
	}
	select {
	case err := <-answered:
		answeredAt := time.Now()
		took := answeredAt.Sub(at)
		if !errors.Is(err, ErrSessionPullReconnected) {
			t.Fatalf("the pull whose connection dropped before its wait ended %s after the drop with %v, want ErrSessionPullReconnected before it stalled", took, err)
		}
		if consumers.client.Connected() {
			t.Fatalf("the pull whose connection dropped before its wait ended %s after the drop only once the client was connected again, want it ended while the client was disconnected", took)
		}
		t.Logf("the pull whose connection dropped before its wait ended %s after the drop and %s after nats.go reported the drop, the client still disconnected: %v", took, report.since(t, answeredAt), err)
	case <-time.After(testnats.Remaining(t)):
		t.Fatal("the pull whose connection dropped before its wait was still waiting at the test's deadline, want it ended at the drop")
	}
}
