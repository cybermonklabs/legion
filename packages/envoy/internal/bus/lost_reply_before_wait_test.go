package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	owner, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	const sessionID = "ses_lost_pull_before_wait"
	// No shared wait: the parent of ownWait, the create's and pull's deadline before the give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.AgentSubject(contracts.NoProject, sessionID)}, 0)
	if err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}
	pull, err := consumers.Pull(ctx, sessionID, start.Name)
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
			// The hook runs on Next's goroutine, not the test's, so its wait for the end of the
			// life the cut ends fails nothing itself (testwait.InHelper) and reports a give-up as
			// the test's error.
			if err := testwait.InHelper("the pull's beforeWait hook", "the end of the pull's connection life once the hold was cut", func() bool { return !lifeCurrent(pull.watch.life) }); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(hold.Restore)
	answered := make(chan error, 1)
	nextCtx := testwait.Context(t)
	go func() {
		_, err := pull.Next(nextCtx)
		answered <- err
	}()
	var at time.Time
	testwait.Until(t, "the pull to make its wait (its hook to cut the hold)", func() (struct{}, bool) {
		select {
		case at = <-dropped:
			return struct{}{}, true
		case err := <-answered:
			// A select chooses at random among the cases that are ready. The hook sends its signal
			// on Next's goroutine before the pull's wait, so an answer read once the signal was sent
			// came after that wait began, and is the next step's to read.
			select {
			case at = <-dropped:
				answered <- err
				return struct{}{}, true
			default:
			}
			t.Fatalf("the pull answered %v before it waited", err)
		default:
		}
		return struct{}{}, false
	})
	err = testwait.Receive(t, "the end of the pull whose connection dropped before its wait (want it ended at the drop)", answered)
	answeredAt := time.Now()
	took := answeredAt.Sub(at)
	if !errors.Is(err, ErrSessionPullReconnected) {
		t.Fatalf("the pull whose connection dropped before its wait ended %s after the drop with %v, want ErrSessionPullReconnected before it stalled", took, err)
	}
	// nats.go's own status: client.Connected's flag moves only on the connection's callbacks, which
	// can run after a loss answered at nats.go's report of the drop (natsReadsConnected).
	if natsReadsConnected(consumers.client) {
		t.Fatalf("the pull whose connection dropped before its wait ended %s after the drop only once the client was connected again, want it ended while the client was disconnected", took)
	}
	t.Logf("the pull whose connection dropped before its wait ended %s after the drop and %s after nats.go reported the drop, the client still disconnected: %v", took, report.since(t, answeredAt), err)
}
