//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ensuredForStop(t *testing.T, consumers *SessionConsumers, session string) {
	t.Helper()
	if _, err := consumers.Ensure(testwait.Context(t), session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
		t.Fatalf("ensure %s: %v", session, err)
	}
}

func TestStopPullsAnswersWhileAReconnectHoldsNatsLock(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, uri)
	_, consumers := sessionConsumersThrough(t, uri, hold.URL())
	const session = "ses_stop_pulls_reconnect"
	ensuredForStop(t, consumers, session)
	pull := pullSession(t, consumers, session)
	conn := consumers.client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)
	t.Cleanup(hold.Release)
	call := startHeldCall(func() error {
		if stopped := consumers.StopPulls(); stopped != 1 {
			return fmt.Errorf("StopPulls stopped %d pulls, want 1", stopped)
		}
		return nil
	})
	if err := answeredWhileHeld(t, conn, "StopPulls, a reconnect holding nats.go's connection lock,", call); err != nil {
		t.Error(err)
	}
	hold.Release()
	testwait.Until(t, "control: the stopped pull's inbox subscription to end once the reconnect lets nats.go's lock go", func() (string, bool) {
		if pull.sub.IsValid() {
			return "the subscription still valid", false
		}
		return "the subscription ended", true
	})
}

func TestStopPullsAnswersWhileItsLinkIsFrozen(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, uri)
	_, consumers := sessionConsumersThrough(t, uri, hold.URL())
	const session = "ses_stop_pulls_frozen"
	ensuredForStop(t, consumers, session)
	pullSession(t, consumers, session)
	conn := consumers.client.Connection()
	hold.Freeze()
	t.Cleanup(hold.Restore)
	began := time.Now()
	stopped := consumers.StopPulls()
	took := time.Since(began)
	if !conn.IsConnected() {
		t.Fatalf("nats.go no longer counted the frozen link as connected after StopPulls (%s), so the row did not test a link it still counts", took)
	}
	if bound := sessionPullStopFlush / 2; stopped != 1 || took >= bound {
		t.Errorf("StopPulls stopped %d pulls in %s on a frozen link that nats.go still counts as connected; want 1 within %s", stopped, took, bound)
	}
}

func TestAStoppedPullTakesNoDeliveryThatReachesIt(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name    string
		stop    func(*SessionConsumers, *SessionPull)
		running bool
	}{
		{name: "control: a pull that runs", stop: func(*SessionConsumers, *SessionPull) {}, running: true},
		{name: "a pull StopPulls stopped", stop: func(c *SessionConsumers, _ *SessionPull) { c.StopPulls() }},
		{name: "a pull its Stop stopped", stop: func(_ *SessionConsumers, p *SessionPull) { p.Stop() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, consumers := sessionConsumersOnStream(t)
			session := fmt.Sprintf("ses_stopped_takes_none_%d", i)
			ensuredForStop(t, consumers, session)
			pull := pullSession(t, consumers, session, PullDeferred())
			row.stop(consumers, pull)
			pull.receive(&nats.Msg{Subject: pull.inbox, Reply: fmt.Sprintf("$JS.ACK.%s.%s.1.1.1.%d.0", Stream, fixedName(t, session), time.Now().UnixNano()), Sub: pull.sub})
			if held := pull.holdsDelivery(); held != row.running {
				t.Errorf("%s holds the delivery that reached it: %t, want %t", row.name, held, row.running)
			}
		})
	}
}

func TestAPullsFlushEndsWithItsCancelWhileNatsLockHoldsIt(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name    string
		prepare func(t *testing.T, consumers *SessionConsumers, session string) func(context.Context) error
	}{
		{name: "a deferred Pull", prepare: func(t *testing.T, consumers *SessionConsumers, session string) func(context.Context) error {
			return func(ctx context.Context) error {
				pull, err := consumers.Pull(ctx, session, fixedName(t, session), PullDeferred())
				if err == nil {
					pull.Stop()
					return errors.New("the deferred Pull answered the flush that the hold withheld")
				}
				return err
			}
		}},
		{name: "an adoption's read of what reached its connection", prepare: func(t *testing.T, consumers *SessionConsumers, session string) func(context.Context) error {
			return pullSession(t, consumers, session, PullDeferred()).readQueued
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			replies := testnats.StartReplyHold(t, uri)
			hold := testnats.StartHandshakeHold(t, replies.URL())
			_, consumers := sessionConsumersThrough(t, uri, hold.URL())
			session := fmt.Sprintf("ses_flush_held_%d", i)
			ensuredForStop(t, consumers, session)
			conn := consumers.client.Connection()
			flushes := row.prepare(t, consumers, session)
			flush := replies.HoldFlush("lock-held.flush.")
			if err := conn.Publish("lock-held.flush."+session, nil); err != nil {
				t.Fatalf("publish the mark that the hold keys the next flush on: %v", err)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			call := startHeldCall(func() error { return flushes(ctx) })
			testwait.Receive(t, "the hold to withhold the PONG of "+row.name+"'s flush", flush.Withheld())
			release := hold.HoldWriteLockUnfrozen(t, conn)
			cancel()
			err := answeredWhileHeld(t, conn, row.name+", nats.go's lock taken while its flush was open,", call)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s answered %v, want its caller's cancel", row.name, err)
			}
			release()
		})
	}
}
