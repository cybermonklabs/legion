//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTwoSendsFlushOneAtATimeOnASendingConnection(t *testing.T) {
	var armed atomic.Bool
	entered := make(chan struct{}, 8)
	r := newSendingRig(t, testnats.AnswerCapped, catchup.Hooks{FlushHeld: func(context.Context, string) {
		if armed.Load() {
			entered <- struct{}{}
		}
	}}, nil)
	old := r.sender(t)
	sent := make(chan error, 2)
	for _, suffix := range []string{"serial-1", "serial-2"} {
		go func() {
			sent <- catchup.SendOnForTest(testwait.Context(t), r.p.service, old, bus.SubjectWrite{Subject: queuedReplies + "." + suffix, Data: []byte(suffix)})
		}()
	}
	for range 2 {
		if err := testwait.Receive(t, "a concurrent send", sent); err != nil {
			t.Fatal(err)
		}
	}
	pinged, release := r.wire.holdPongs()
	defer release()
	armed.Store(true)
	first := make(chan error, 1)
	go func() { first <- catchup.FlushSendingForTest(testwait.Context(t), r.p.service) }()
	testwait.Receive(t, "the first flush hook", entered)
	testwait.Receive(t, "the first flush PING", pinged)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	second := make(chan error, 1)
	go func() { second <- catchup.FlushSendingForTest(ctx, r.p.service) }()
	if err := testwait.Receive(t, "the canceled concurrent flush", second); !errors.Is(err, context.Canceled) {
		t.Errorf("concurrent flush answered %v, want context.Canceled", err)
	}
	select {
	case <-entered:
		t.Error("the second flush entered while the first PONG was held")
	default:
	}
	release()
	if err := testwait.Receive(t, "the first flush after concurrent cancellation", first); err == nil {
		t.Error("the canceled concurrent flush left the first flush running")
	}
	if old.Connected() {
		t.Error("the canceled concurrent flush left its connection open")
	}
}

// A queued request's flush of the sending connections before its answer, which holds the sending
// connection's turn when Stop begins, goes on to its PONG: the stop ends the run but not the flush
// it began, so it severs no connection, and a stored read admitted before the stop, whose answer
// waits for that turn, is answered on the connection once the flush lets it go, while the run
// hands its request back.
func TestAFlushAtAStopLeavesTheSenderToAStoredReadAdmittedBeforeIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	unconfirmedRegistration(t, r, c)
	h := r.writer.Head(c.sid, c.ctx)
	r.writer.Confirm(c.sid, c.ctx, *h.Value, h.Revision, r.writer.Landed(c.sid, c.ctx, h.Revision))
	var flushArmed, sendArmed atomic.Bool
	flushing, release := make(chan struct{}, 1), make(chan struct{})
	waiting := make(chan struct{}, 1)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		FlushHeld: func(ctx context.Context, _ string) {
			if flushArmed.CompareAndSwap(true, false) {
				flushing <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		},
		SendHeld: func(context.Context, bus.SubjectWrite) {
			if sendArmed.CompareAndSwap(true, false) {
				waiting <- struct{}{}
			}
		},
	}})
	r.cover(a)
	flushArmed.Store(true)
	r.queue(rigSession, newContext(), own(newRequestID(), 0))
	testwait.Receive(t, "the queued request's flush before its answer to take the sending connection's turn", flushing)
	sendArmed.Store(true)
	read := askAsync[listenerwire.CatchupStoredReadAnswer](c, listenerwire.CatchupVerbRead, encode(t, readSince(alphaTopic, time.Now().Add(-time.Hour), 1)))
	testwait.Receive(t, "the stored read's answer to wait for the sending connection", waiting)
	stopped := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		stopped <- a.service.Stop(ctx)
	}()
	testwait.Until(t, "the replica to begin its stop", func() (listenerwire.Health, bool) {
		health := a.service.Health()
		return health, health.Status == listenerwire.HealthDegraded && health.Error == "the catch-up service is stopping"
	})
	close(release)
	answer, answered := testwait.Within(read, 5*time.Second)
	if !answered {
		t.Fatal("the stored read admitted before the stop went unanswered: the flush the stop ended severed the sending connection its answer waited for")
	}
	if answer.err != nil {
		t.Fatalf("the stored read admitted before the stop: %v", answer.err)
	}
	if answer.answer.Result == nil && answer.answer.Refusal == nil {
		t.Errorf("the stored read admitted before the stop was answered %+v, want a result or a refusal", answer.answer)
	}
	if err := testwait.Receive(t, "the stop", stopped); err != nil {
		t.Errorf("the stop: %v", err)
	}
}
