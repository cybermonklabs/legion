package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type forwardStartAnswer struct {
	forward *PendingForward
	err     error
}

type forwardStartRig struct {
	t         *testing.T
	client    *Client
	hold      *testnats.HandshakeHold
	watcher   *nats.Subscription
	calls     sync.WaitGroup
	mu        sync.Mutex
	releases  []func()
	subs      []*nats.Subscription
	workers   atomic.Int64
	finished  atomic.Int64
	publishes atomic.Int64
	hook      func(string, *nats.Msg, *nats.Subscription)
}

func newForwardStartRig(t *testing.T) *forwardStartRig {
	t.Helper()
	uri := testnats.URL(t)
	hold := testnats.StartHandshakeHold(t, uri)
	client, err := ConnectOwningStream([]string{hold.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	watch := testnats.Connect(t, uri)
	watcher, err := watch.SubscribeSync("notifications.agent.native-startup")
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.Flush(); err != nil {
		t.Fatal(err)
	}
	r := &forwardStartRig{t: t, client: client, hold: hold, watcher: watcher}
	client.forwardStep = func(stage string, msg *nats.Msg, replies *nats.Subscription) {
		switch stage {
		case "worker":
			r.workers.Add(1)
		case "done":
			r.finished.Add(1)
		case "publish":
			r.publishes.Add(1)
		case "subscribed":
			r.mu.Lock()
			r.subs = append(r.subs, replies)
			r.mu.Unlock()
		}
		if r.hook != nil {
			r.hook(stage, msg, replies)
		}
	}
	t.Cleanup(func() {
		r.mu.Lock()
		releases := append([]func(){}, r.releases...)
		r.mu.Unlock()
		for _, release := range releases {
			release()
		}
		r.calls.Wait()
		testwait.Eventually(t, "all stored-forward startup workers to join", func() bool { return r.finished.Load() >= r.workers.Load() })
		r.mu.Lock()
		subs := append([]*nats.Subscription{}, r.subs...)
		r.mu.Unlock()
		for _, sub := range subs {
			endReplies(sub, false)
			testwait.Eventually(t, "the startup reply inbox to close", func() bool { return !sub.IsValid() })
		}
	})
	return r
}

func (r *forwardStartRig) releaseOnCleanup(release func()) func() {
	release = sync.OnceFunc(release)
	r.mu.Lock()
	r.releases = append(r.releases, release)
	r.mu.Unlock()
	return release
}

func (r *forwardStartRig) start(id string) (<-chan forwardStartAnswer, context.CancelFunc) {
	r.t.Helper()
	return r.startTo(id, "notifications.agent.native-startup")
}

func (r *forwardStartRig) startTo(id, subject string) (<-chan forwardStartAnswer, context.CancelFunc) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(r.t))
	r.t.Cleanup(cancel)
	answer := make(chan forwardStartAnswer, 1)
	r.calls.Add(1)
	go func() {
		defer r.calls.Done()
		forward, err := r.client.StartRequestStoredWithin(ctx, subject, contracts.Envelope{EventID: id, DedupeKey: id}, id)
		answer <- forwardStartAnswer{forward, err}
	}()
	return answer, cancel
}

// The observer's deadline guards a missing return, not the duration of a native call.
// The native call stays held until the assertion has taken the caller's result.
func startupAnswer(t *testing.T, row string, answers <-chan forwardStartAnswer) forwardStartAnswer {
	t.Helper()
	observer, stop := context.WithTimeout(testwait.Context(t), time.Second)
	defer stop()
	select {
	case answer := <-answers:
		return answer
	case <-observer.Done():
		t.Fatalf("%s: caller did not return before native release", row)
		return forwardStartAnswer{}
	}
}

func (r *forwardStartRig) joined(row string, count int64) {
	r.t.Helper()
	testwait.Eventually(r.t, row+": startup worker to join", func() bool { return r.finished.Load() == count })
	r.mu.Lock()
	subs := append([]*nats.Subscription{}, r.subs...)
	r.mu.Unlock()
	for _, sub := range subs {
		testwait.Eventually(r.t, row+": abandoned reply inbox to close", func() bool { return !sub.IsValid() })
	}
}

func requireStartupCancellation(t *testing.T, row string, answer forwardStartAnswer, notSent bool) {
	t.Helper()
	if answer.forward != nil || !errors.Is(answer.err, context.Canceled) || errors.Is(answer.err, ErrNotSent) != notSent {
		t.Fatalf("%s: cancellation provenance = (%v, %v), want cancellation with ErrNotSent=%t", row, answer.forward, answer.err, notSent)
	}
}

func TestAStoredForwardStartupEndsAtItsContextWhileNATSHoldsTheLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stage string
		notSent     bool
	}{
		{"reply-subscription", "subscribe", true},
		{"entered-publish", "publish", false},
		{"held-flush", "flush", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newForwardStartRig(t)
			at, resume := make(chan struct{}), make(chan struct{})
			resumeOnce := r.releaseOnCleanup(func() { close(resume) })
			var once sync.Once
			r.hook = func(stage string, _ *nats.Msg, _ *nats.Subscription) {
				if stage == row.stage {
					once.Do(func() { close(at); <-resume })
				}
			}
			answer, cancel := r.start(row.name)
			testwait.Receive(t, row.name+": native operation to reach its gate", at)
			release := r.releaseOnCleanup(r.hold.HoldWriteLockUnfrozen(t, r.client.Conn))
			resumeOnce()
			cancel()
			requireStartupCancellation(t, row.name, startupAnswer(t, row.name, answer), row.notSent)
			release()
			r.joined(row.name, 1)
			if row.notSent && r.publishes.Load() != 0 {
				t.Fatalf("%s: abandoned subscription published a delayed forward", row.name)
			}
		})
	}

	t.Run("orphan-order", func(t *testing.T) {
		r := newForwardStartRig(t)
		entered, releasePublish := make(chan struct{}), make(chan struct{})
		release := r.releaseOnCleanup(func() { close(releasePublish) })
		next := make(chan string, 8)
		r.hook = func(stage string, msg *nats.Msg, _ *nats.Subscription) {
			if stage == "publish" && msg.Header.Get(nats.MsgIdHdr) == "orphan" {
				close(entered)
				<-releasePublish
			}
			if stage == "admission-wait" || (stage == "subscribe" && msg.Header.Get(nats.MsgIdHdr) == "waiter") {
				next <- stage
			}
		}
		orphan, cancel := r.start("orphan")
		testwait.Receive(t, "orphan-order: first publish to enter", entered)
		cancel()
		requireStartupCancellation(t, "orphan-order", startupAnswer(t, "orphan-order", orphan), false)
		waiter, cancelWaiter := r.start("waiter")
		stage := testwait.Receive(t, "orphan-order: next start to reach admission", next)
		cancelWaiter()
		if stage != "admission-wait" {
			t.Fatalf("orphan-order: admission waiter started a native operation before the orphan returned")
		}
		requireStartupCancellation(t, "orphan-order", startupAnswer(t, "orphan-order", waiter), true)
		if got := r.workers.Load(); got != 1 {
			t.Fatalf("orphan-order: admission waiter started %d workers, want only the orphan's one", got)
		}
		survivor, _ := r.start("survivor")
		testwait.Receive(t, "orphan-order: surviving next start to wait", next)
		release()
		answer := startupAnswer(t, "orphan-order", survivor)
		if answer.err != nil {
			t.Fatalf("orphan-order: surviving startup: %v", answer.err)
		}
		if _, err := answer.forward.Wait(); err != nil {
			t.Fatalf("orphan-order: surviving Wait: %v", err)
		}
		for i, want := range []string{"orphan", "survivor"} {
			msg, err := r.watcher.NextMsgWithContext(testwait.Context(t))
			if err != nil || msg.Header.Get(nats.MsgIdHdr) != want {
				t.Fatalf("orphan-order: wire publish %d = %v (%v), want %s", i, msg, err, want)
			}
		}
		r.joined("orphan-order", 2)
	})

	t.Run("stored-acknowledgement", func(t *testing.T) {
		r := newForwardStartRig(t)
		answers, _ := r.start("stored")
		answer := startupAnswer(t, "stored-acknowledgement", answers)
		if answer.err != nil {
			t.Fatalf("stored-acknowledgement: startup: %v", answer.err)
		}
		ack, err := answer.forward.Wait()
		if err != nil || ack.Sequence == 0 || ack.Duplicate {
			t.Fatalf("stored-acknowledgement: Wait = %+v (%v), want one stored copy", ack, err)
		}
		if got := r.publishes.Load(); got != 1 {
			t.Fatalf("stored-acknowledgement: native publishes = %d, want one", got)
		}
		r.joined("stored-acknowledgement", 1)
	})

	t.Run("pending-claim", func(t *testing.T) {
		r := newForwardStartRig(t)
		at, resume := make(chan struct{}), make(chan struct{})
		release := r.releaseOnCleanup(func() { close(resume) })
		r.hook = func(stage string, _ *nats.Msg, _ *nats.Subscription) {
			if stage == "claim" {
				close(at)
				<-resume
			}
		}
		answers, cancel := r.start("pending")
		testwait.Receive(t, "pending-claim: worker to reach its atomic publish claim", at)
		cancel()
		requireStartupCancellation(t, "pending-claim", startupAnswer(t, "pending-claim", answers), true)
		release()
		r.joined("pending-claim", 1)
		if got := r.publishes.Load(); got != 0 {
			t.Fatalf("pending-claim: abandoned pending worker made %d delayed native publishes", got)
		}
	})

	t.Run("completed-result", func(t *testing.T) {
		r := newForwardStartRig(t)
		completed, releaseCaller := make(chan struct{}), make(chan struct{})
		release := r.releaseOnCleanup(func() { close(releaseCaller) })
		r.hook = func(stage string, _ *nats.Msg, _ *nats.Subscription) {
			if stage == "await" {
				<-releaseCaller
			}
			if stage == "completed" {
				close(completed)
			}
		}
		answers, cancel := r.start("completed")
		testwait.Receive(t, "completed-result: worker to complete before cancellation", completed)
		cancel()
		release()
		answer := startupAnswer(t, "completed-result", answers)
		if answer.err != nil || answer.forward == nil {
			t.Fatalf("completed-result: cancellation discarded a completed startup: %v", answer.err)
		}
		testwait.Eventually(t, "completed-result: stored acknowledgement to reach its sole inbox", func() bool { n, _, err := answer.forward.replies.Pending(); return err == nil && n > 0 })
		if _, err := answer.forward.Wait(); err != nil {
			t.Fatalf("completed-result: completed inbox was not transferred exactly once: %v", err)
		}
		r.joined("completed-result", 1)
	})

	t.Run("parallel-starts", func(t *testing.T) {
		r := newForwardStartRig(t)
		flushing, releaseFlush := make(chan struct{}), make(chan struct{})
		release := r.releaseOnCleanup(func() { close(releaseFlush) })
		var held atomic.Bool
		r.hook = func(stage string, _ *nats.Msg, _ *nats.Subscription) {
			if stage == "flush" && held.CompareAndSwap(false, true) {
				close(flushing)
				<-releaseFlush
			}
		}
		first, _ := r.start("first")
		testwait.Receive(t, "parallel-starts: first normal forward to wait in flush", flushing)
		second, _ := r.startTo("second", "notifications.agent.other-startup")
		answer := startupAnswer(t, "parallel-starts", second)
		if answer.err != nil {
			t.Fatalf("parallel-starts: second startup: %v", answer.err)
		}
		if _, err := answer.forward.Wait(); err != nil {
			t.Fatalf("parallel-starts: second Wait: %v", err)
		}
		release()
		answer = startupAnswer(t, "parallel-starts", first)
		if answer.err != nil {
			t.Fatalf("parallel-starts: first startup: %v", answer.err)
		}
		if _, err := answer.forward.Wait(); err != nil {
			t.Fatalf("parallel-starts: first Wait: %v", err)
		}
		r.joined("parallel-starts", 2)
	})
}
