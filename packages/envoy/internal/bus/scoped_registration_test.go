package bus

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // HoldWriteLock and goroutine stack inspection observe connection registration under a held writer.
func TestStreamExistsReturnsWhenConnectionWriterBlocksRegistration(t *testing.T) {
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	client := connectForStreamRead(t, hold.URL(), WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	releaseLock := hold.HoldWriteLock(t, conn)
	defer releaseLock()
	if t.Failed() {
		return
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type result struct {
		exists bool
		err    error
	}
	answers := make(chan result, 1)
	invocations := make(chan uint64, 1)
	returned := make(chan struct{})
	var owner duty.Work
	if !owner.Go(func() {
		defer close(returned)
		RetainRequests(ctx, func(ctx context.Context) {
			invocations <- goroutinetest.ID()
			exists, err := client.StreamExists(ctx)
			answers <- result{exists, err}
		})
	}) {
		t.Fatal("the fresh owner refused the stream read invocation")
	}
	t.Cleanup(func() {
		cancel()
		releaseLock()
		owner.Stop()
		testwait.ReceiveInCleanup(t, "the retained stream read to return after cleanup releases the writer", returned)
		_, idle := callExitClose(t, owner.Wait)
		testwait.ReceiveInCleanup(t, "the stream read owner to finish after releasing the writer", idle)
	})
	caller := testwait.Receive(t, "the retained stream read to start", invocations)
	creator := fmt.Sprintf(" in goroutine %d\n", caller)
	testwait.Until(t, "streamReadWatch to wait on status-listener registration behind the held writer", func() (string, bool) {
		select {
		case got := <-answers:
			t.Fatalf("StreamExists answered (%t, %v) before cancellation while the writer stayed held", got.exists, got.err)
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			header, _, _ := strings.Cut(trace, "\n")
			waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			if waiting && strings.Contains(trace, creator) && strings.Contains(trace, "(*Client).streamReadWatch(") &&
				(strings.Contains(trace, "(*Conn).StatusChangedWithContext(") || strings.Contains(trace, "(*Conn).StatusChanged(")) {
				return trace, true
			}
		}
		return "no streamReadWatch waiting on registration", false
	})
	testnats.RequireLockHeld(t, conn)
	cancel()
	got, answered := testwait.Within(answers, time.Second)
	if !answered {
		t.Fatal("StreamExists did not answer within one second after cancellation while the writer blocked registration")
	}
	if got.exists || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("StreamExists returned (%t, %v), want (false, context.Canceled)", got.exists, got.err)
	}
	owner.Stop()
	_, waited := callExitClose(t, owner.Wait)
	t.Cleanup(func() {
		releaseLock()
		testwait.ReceiveInCleanup(t, "the stream read owner Wait to return after cleanup releases the writer", waited)
	})
	if _, idle := testwait.Within(waited, time.Second); !idle {
		t.Fatalf("the canonical owner Wait stayed busy after StreamExists answered while the writer blocked registration:\n%s", tracesCreatedBy(caller))
	}
	testnats.RequireLockHeld(t, conn)
}

//nolint:paralleltest // It holds package-wide connLives.mu briefly to isolate the post-read first-use registration window.
func TestFollowStatusWithinReturnsWhenConnectionWriterBlocksFirstRegistration(t *testing.T) {
	conn, closeConn := statusContextConnection(t)
	t.Cleanup(closeConn)
	if followed(conn) != nil {
		t.Fatal("fresh test connection already had a registered connLife")
	}

	connLives.mu.Lock()
	unlockLives := sync.OnceFunc(connLives.mu.Unlock)
	defer unlockLives()

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	invocations := make(chan uint64, 1)
	answered := make(chan struct{})
	returned := make(chan struct{})
	var owner duty.Work
	if !owner.Go(func() {
		defer close(returned)
		RetainRequests(ctx, func(ctx context.Context) {
			invocations <- goroutinetest.ID()
			followStatusWithin(ctx, conn)
			close(answered)
		})
	}) {
		t.Fatal("the fresh owner refused the status follow invocation")
	}
	lock := testnats.ConnLock(t, conn)
	var unlockConn func()
	t.Cleanup(func() {
		cancel()
		unlockLives()
		if unlockConn != nil {
			unlockConn()
		}
		owner.Stop()
		testwait.ReceiveInCleanup(t, "the retained status follow to return after cleanup", returned)
		_, idle := callExitClose(t, owner.Wait)
		testwait.ReceiveInCleanup(t, "the status follow owner to finish after cleanup", idle)
	})

	caller := testwait.Receive(t, "the retained status follow to start", invocations)
	awaitStatusFollowFrame(t, caller, answered, "bus.existingLife(", "bus.lifeOf(")
	if !lock.TryLock() {
		t.Fatal("the connection write lock was not free after the initial status read")
	}
	unlockConn = sync.OnceFunc(lock.Unlock)
	unlockLives()

	awaitStatusFollowFrame(t, caller, answered, "(*Conn).StatusChangedWithContext(", "(*Conn).StatusChanged(")
	testnats.RequireLockHeld(t, conn)
	cancel()

	if _, ok := testwait.Within(answered, time.Second); !ok {
		t.Fatal("followStatusWithin did not answer within one second after cancellation while the writer blocked first registration")
	}
	owner.Stop()
	_, waited := callExitClose(t, owner.Wait)
	t.Cleanup(func() {
		unlockConn()
		testwait.ReceiveInCleanup(t, "the status follow owner Wait to return after cleanup", waited)
	})
	if _, idle := testwait.Within(waited, time.Second); !idle {
		t.Fatalf("the canonical owner Wait stayed busy after followStatusWithin answered while the writer blocked first registration:\n%s", tracesCreatedBy(caller))
	}
	if followed(conn) != nil {
		t.Fatal("a canceled first-use status follow registered a connLife while the writer stayed held")
	}
	testnats.RequireLockHeld(t, conn)
}

type lockOnErrContext struct {
	context.Context
	target   string
	lockOnce sync.Once
	onErr    func()
}

func (c *lockOnErrContext) Err() error {
	if err := c.Context.Err(); err != nil {
		return err
	}
	if pc, _, _, ok := runtime.Caller(1); ok {
		if fn := runtime.FuncForPC(pc); fn != nil && strings.Contains(fn.Name(), c.target) {
			c.lockOnce.Do(c.onErr)
		}
	}
	return c.Context.Err()
}

//nolint:paralleltest // It inspects goroutine stacks to verify post-read registration under a held connection writer.
func TestWaitWhileConnectingReturnsWhenConnectionWriterBlocksRegistration(t *testing.T) {
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn, err := nats.Connect(hold.URL(), nats.Name(t.Name()), nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect test client: %v", err)
	}
	t.Cleanup(conn.Close)
	reconnecting := conn.StatusChanged(nats.RECONNECTING)
	defer conn.RemoveStatusListener(reconnecting)
	hold.Cut()
	t.Cleanup(hold.Restore)
	if conn.Status() != nats.RECONNECTING {
		testwait.Receive(t, "the test connection to enter RECONNECTING", reconnecting)
	}

	lock := testnats.ConnLock(t, conn)
	locked := make(chan struct{})
	var lockMu sync.Mutex
	var lockHeld, cleanupStarted bool
	unlockConn := func() {
		lockMu.Lock()
		cleanupStarted = true
		if lockHeld {
			lockHeld = false
			lock.Unlock()
		}
		lockMu.Unlock()
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	wrapped := &lockOnErrContext{
		Context: ctx,
		target:  "waitWhileConnecting",
		onErr: func() {
			lockMu.Lock()
			if cleanupStarted {
				lockMu.Unlock()
				return
			}
			lock.Lock()
			lockHeld = true
			lockMu.Unlock()
			close(locked)
		},
	}

	invocations := make(chan uint64, 1)
	answers := make(chan error, 1)
	returned := make(chan struct{})
	var owner duty.Work
	if !owner.Go(func() {
		defer close(returned)
		RetainRequests(wrapped, func(ctx context.Context) {
			invocations <- goroutinetest.ID()
			answers <- awaitConnected(ctx, conn)
		})
	}) {
		t.Fatal("the fresh owner refused the connection wait invocation")
	}
	t.Cleanup(func() {
		cancel()
		unlockConn()
		owner.Stop()
		testwait.ReceiveInCleanup(t, "the retained connection wait to return after cleanup", returned)
		_, idle := callExitClose(t, owner.Wait)
		testwait.ReceiveInCleanup(t, "the connection wait owner to finish after cleanup", idle)
	})

	caller := testwait.Receive(t, "the retained connection wait to start", invocations)
	testwait.Receive(t, "the post-read context check to acquire the connection write lock before registration", locked)
	creator := fmt.Sprintf(" in goroutine %d\n", caller)
	testwait.Until(t, "waitWhileConnecting to wait on registration behind the held writer", func() (string, bool) {
		select {
		case err := <-answers:
			t.Fatalf("awaitConnected answered %v before cancellation while the writer blocked registration", err)
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			header, _, _ := strings.Cut(trace, "\n")
			waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			if waiting && strings.Contains(trace, creator) && strings.Contains(trace, "bus.waitWhileConnecting(") &&
				(strings.Contains(trace, "(*Conn).StatusChangedWithContext(") || strings.Contains(trace, "(*Conn).StatusChanged(")) {
				return trace, true
			}
		}
		return "no waitWhileConnecting waiting on registration", false
	})
	testnats.RequireLockHeld(t, conn)
	cancel()

	got, answered := testwait.Within(answers, time.Second)
	if !answered {
		t.Fatal("awaitConnected did not answer within one second after cancellation while the writer blocked registration")
	}
	if !errors.Is(got, ErrReconnecting) || !errors.Is(got, context.Canceled) {
		t.Fatalf("awaitConnected returned %v, want reconnecting carrying context.Canceled", got)
	}
	owner.Stop()
	_, waited := callExitClose(t, owner.Wait)
	t.Cleanup(func() {
		unlockConn()
		testwait.ReceiveInCleanup(t, "the connection wait owner Wait to return after cleanup", waited)
	})
	if _, idle := testwait.Within(waited, time.Second); !idle {
		t.Fatalf("the canonical owner Wait stayed busy after awaitConnected answered while the writer blocked registration:\n%s", tracesCreatedBy(caller))
	}
	testnats.RequireLockHeld(t, conn)
}
