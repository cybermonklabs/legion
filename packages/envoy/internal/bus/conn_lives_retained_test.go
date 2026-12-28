package bus

import (
	"context"
	"fmt"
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

func awaitStatusFollowFrame(t *testing.T, caller uint64, returned <-chan struct{}, frames ...string) {
	t.Helper()
	own := fmt.Sprintf("goroutine %d [", caller)
	creator := fmt.Sprintf(" in goroutine %d\n", caller)
	testwait.Until(t, "the retained status follow to wait in "+strings.Join(frames, " or "), func() (string, bool) {
		select {
		case <-returned:
			t.Fatal("the retained status follow returned before reaching its read barrier")
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			header, _, _ := strings.Cut(trace, "\n")
			waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			retained := strings.HasPrefix(trace, own) || strings.Contains(trace, creator)
			if !waiting || !retained || !strings.Contains(trace, "bus.followStatusWithin") {
				continue
			}
			for _, frame := range frames {
				if strings.Contains(trace, frame) {
					return trace, true
				}
			}
		}
		return "no waiting status follow in the retained invocation", false
	})
}

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestRetainedStatusFollowReturnsWhileTransportWriterIsHeld(t *testing.T) {
	testnats.RequireSocketQueues(t)
	for _, alreadyEnded := range []bool{true, false} {
		t.Run(fmt.Sprintf("already_ended_%t", alreadyEnded), func(t *testing.T) {
			client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
			conn := client.Connection()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			if alreadyEnded {
				cancel()
			}
			release := hold.HoldStalledWrite(t, conn)
			defer release()
			if t.Failed() {
				return
			}
			var owner duty.Work
			invocation := make(chan uint64, 1)
			answered := make(chan struct{})
			returned := make(chan struct{})
			if !owner.Go(func() {
				defer close(returned)
				RetainRequests(ctx, func(ctx context.Context) {
					invocation <- goroutinetest.ID()
					followStatusWithin(ctx, conn)
					close(answered)
				})
			}) {
				t.Fatal("the fresh owner refused its status follow invocation")
			}
			t.Cleanup(func() {
				cancel()
				release()
				owner.Stop()
				testwait.ReceiveInCleanup(t, "the retained status follow to return after cleanup releases the writer", returned)
				_, idle := callExitClose(t, owner.Wait)
				testwait.ReceiveInCleanup(t, "the status follow owner to finish after releasing the writer", idle)
			})
			caller := testwait.Receive(t, "the actual retained status follow to begin", invocation)
			if !alreadyEnded {
				awaitStatusFollowFrame(t, caller, answered, "(*Conn).StatusWithContext(", "(*Conn).IsClosed(", "(*Conn).Status(")
				testnats.RequireLockHeld(t, conn)
				cancel()
			}
			if _, ok := testwait.Within(answered, time.Second); !ok {
				t.Fatal("the status follow did not answer within one second after cancellation while the transport writer stayed held")
			}
			testnats.RequireLockHeld(t, conn)
			owner.Stop()
			_, waited := callExitClose(t, owner.Wait)
			t.Cleanup(func() {
				release()
				testwait.ReceiveInCleanup(t, "the canonical status follow owner Wait to return after cleanup releases the writer", waited)
			})
			if _, idle := testwait.Within(waited, time.Second); !idle {
				actualReturned := false
				select {
				case <-returned:
					actualReturned = true
				default:
				}
				t.Fatalf("the canonical owner Wait stayed busy after the status follow answered while the real transport writer remained held (actual retained invocation returned: %t); the retained invocation's goroutines:\n%s", actualReturned, tracesCreatedBy(caller))
			}
			select {
			case <-returned:
			default:
				t.Fatal("the canonical owner Wait returned before the actual retained status follow invocation")
			}
			testnats.RequireLockHeld(t, conn)
		})
	}
}

func TestStatusFollowWithinKeepsLiveAndClosedInitialization(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		closed, ended bool
	}{
		{"live", false, false},
		{"live_after_cancellation", false, true},
		{"closed", true, false},
		{"closed_after_cancellation", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				conn, closeConn := statusContextConnection(t)
				defer closeConn()
				if row.closed {
					conn.Close()
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if row.ended {
					cancel()
				}
				RetainRequests(ctx, func(ctx context.Context) { followStatusWithin(ctx, conn) })
				life := followed(conn)
				if row.closed {
					if life != nil {
						t.Fatal("the status follow registered a life for an already-closed connection")
					}
					return
				}
				if life == nil || !life.reportsUp() {
					t.Fatal("the status follow did not initialize the live connection's connected status")
				}
				connLives.mu.Lock()
				follows := life.follows
				connLives.mu.Unlock()
				if follows != 1 {
					t.Fatalf("the status follow registered %d follows, want one", follows)
				}
			})
		})
	}
}

func TestStatusFollowWithinKeepsReportsAcrossItsLiveRead(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled_%t", canceled), func(t *testing.T) {
			t.Parallel()
			conn, closeConn := statusContextConnection(t)
			defer closeConn()
			followStatus(conn)
			life := followed(conn)
			life.mu.Lock()
			unlockLife := sync.OnceFunc(life.mu.Unlock)
			defer unlockLife()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			invocation := make(chan uint64, 1)
			returned := make(chan struct{})
			go func() {
				RetainRequests(ctx, func(ctx context.Context) {
					invocation <- goroutinetest.ID()
					followStatusWithin(ctx, conn)
				})
				close(returned)
			}()
			t.Cleanup(func() {
				cancel()
				unlockLife()
				testwait.ReceiveInCleanup(t, "the retained status follow to return after cleanup releases its read barriers", returned)
			})
			caller := testwait.Receive(t, "the retained status follow to start before its report mark", invocation)
			awaitStatusFollowFrame(t, caller, returned, "(*connLife).statusMark(")
			lock := testnats.ConnLock(t, conn)
			lock.Lock()
			release := sync.OnceFunc(lock.Unlock)
			defer release()
			unlockLife()
			awaitStatusFollowFrame(t, caller, returned, "(*Conn).StatusWithContext(", "(*Conn).Status(")
			if canceled {
				cancel()
				if _, ok := testwait.Within(returned, time.Second); !ok {
					t.Fatal("the actual retained status follow stayed behind the held writer after its second read was canceled")
				}
				testnats.RequireLockHeld(t, conn)
				if !life.reportsUp() {
					t.Fatal("the unanswered status read changed the connection's connected report")
				}
				return
			}
			life.states <- nats.RECONNECTING
			release()
			testwait.Receive(t, "the status follow to return after the writer publishes its connected snapshot", returned)
			if life.reportsUp() {
				t.Fatal("the status follow's connected snapshot overwrote a report newer than its read mark")
			}
			life.mu.Lock()
			status, sure := life.status, life.sure
			life.mu.Unlock()
			if status != nats.RECONNECTING || !sure {
				t.Fatalf("the status follow kept %v, sure %t, want the newer RECONNECTING report", status, sure)
			}
		})
	}
}
