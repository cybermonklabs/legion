package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func statusContextConnection(t testing.TB) (*nats.Conn, func()) {
	t.Helper()
	server, err := natsserver.NewServer(&natsserver.Options{
		DontListen: true, NoSigs: true, NoLog: true,
		PingInterval: time.Hour, DisableShortFirstPing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	shutdown := func() {
		server.Shutdown()
		server.WaitForShutdown()
	}
	conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect(), nats.Name(t.Name()), nats.PingInterval(time.Hour))
	if err != nil {
		shutdown()
		t.Fatal(err)
	}
	return conn, func() {
		conn.Close()
		shutdown()
	}
}

func holdStatusContextLock(t testing.TB, conn *nats.Conn) func() {
	t.Helper()
	synctest.Wait()
	lock := testnats.ConnLock(t, conn)
	if !lock.TryLock() {
		t.Fatal("the settled connection's write lock was not available")
	}
	return sync.OnceFunc(lock.Unlock)
}

func requireNoStatusReaderFrom(t testing.TB, caller uint64, what string) {
	t.Helper()
	for _, reader := range goroutinetest.Running("(*Conn).Status(") {
		trace, live := goroutinetest.Trace(reader)
		if live && strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", caller)) {
			t.Errorf("%s left an actual Status reader behind:\n%s", what, trace)
		}
	}
}

func TestEndedStatusAdmissionKeepsTheConnectedErrorIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func() (context.Context, context.CancelFunc)
		want error
	}{
		{"canceled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, context.Canceled},
		{"expired", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, context.DeadlineExceeded},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				conn, closeConn := statusContextConnection(t)
				defer closeConn()
				ctx, cancel := row.end()
				defer cancel()
				status, answered := readStatusWithin(ctx, conn)
				if !answered || status != nats.CONNECTED {
					t.Fatalf("the ended caller read %v, %t, want actual CONNECTED", status, answered)
				}
				if err := endedUnsent(ctx, conn); err != row.want {
					t.Errorf("connected unsent admission returned %v, want the original %v", err, row.want)
				}
				if err := namedOn(ctx, conn, row.want); err != row.want {
					t.Errorf("connected error classification returned %v, want the original %v", err, row.want)
				}
				if err := awaitConnected(ctx, conn); err != nil {
					t.Errorf("connected connection wait returned %v, want nil", err)
				}
			})
		})
	}
}

func TestLiveStatusClassificationWaitsPastTheReadFloor(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		conn, closeConn := statusContextConnection(t)
		defer closeConn()
		release := holdStatusContextLock(t, conn)
		defer release()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		refusal := errors.New("the request was refused")
		answer := make(chan error, 1)
		go func() { answer <- namedOn(ctx, conn, refusal) }()
		testwait.Idle(t, 2*ConnLockWait, "a live status read must not use readFloor as its complete deadline; any such ConnLockWait timer would have ended classification inside this span")
		select {
		case err := <-answer:
			t.Fatalf("live classification returned %v while the writer stayed held past the floor", err)
		default:
		}
		testnats.RequireLockHeld(t, conn)
		release()
		if err := testwait.Receive(t, "the classification to use the writer's actual connected snapshot", answer); err != refusal {
			t.Fatalf("classification after writer release returned %v, want the original refusal", err)
		}
	})
}

func TestCanceledStatusClassificationKeepsItsRemainingReadFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		cancelAt time.Duration
	}{
		{"already_ended", 0},
		{"ended_during_read", ConnLockWait / 4},
		{"ended_after_floor", 2 * ConnLockWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				conn, closeConn := statusContextConnection(t)
				defer closeConn()
				release := holdStatusContextLock(t, conn)
				defer release()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if row.cancelAt == 0 {
					cancel()
				}
				answer := make(chan error, 1)
				invocation := make(chan uint64, 1)
				began := time.Now()
				go func() {
					invocation <- goroutinetest.ID()
					answer <- namedOn(ctx, conn, context.Canceled)
				}()
				caller := testwait.Receive(t, "the status classification to start", invocation)
				synctest.Wait()
				if row.cancelAt > 0 {
					testwait.Idle(t, row.cancelAt, "the caller remains live during this span; a status read bounded by readFloor rather than caller cancellation would incorrectly end inside it")
					select {
					case err := <-answer:
						t.Fatalf("the live read returned %v before caller cancellation", err)
					default:
					}
					cancel()
					synctest.Wait()
				}
				if left := ConnLockWait - time.Since(began); left > 0 {
					testwait.Idle(t, left-time.Nanosecond, "the canceled status read still owes the minimum ConnLockWait opportunity from entry; a shorter cancellation timer would finish before this span ends")
					select {
					case err := <-answer:
						t.Fatalf("classification returned %v after %s, before the minimum read opportunity", err, time.Since(began))
					default:
					}
				}
				err := testwait.Receive(t, "the canceled classification to answer while the write lock stays held", answer)
				if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.Canceled) {
					t.Fatalf("the unanswered status classified as %v, want reconnecting carrying context.Canceled", err)
				}
				if want := max(ConnLockWait, row.cancelAt); time.Since(began) != want {
					t.Errorf("classification ended after %s, want %s from entry", time.Since(began), want)
				}
				synctest.Wait()
				requireNoStatusReaderFrom(t, caller, "the returned classification")
				testnats.RequireLockHeld(t, conn)
			})
		})
	}
}

func TestEndedStatusAdmissionAcceptsWriterPublicationWithinTheFloor(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		conn, closeConn := statusContextConnection(t)
		defer closeConn()
		release := holdStatusContextLock(t, conn)
		defer release()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		answer := make(chan error, 1)
		go func() { answer <- endedUnsent(ctx, conn) }()
		testwait.Idle(t, ConnLockWait/2, "the ended caller still has half of its minimum read opportunity; no floor deadline should classify the connection as reconnecting yet")
		select {
		case err := <-answer:
			t.Fatalf("admission returned %v before the writer could publish within the floor", err)
		default:
		}
		release()
		if err := testwait.Receive(t, "the ended admission to observe the connected writer publication before its floor", answer); err != context.Canceled {
			t.Fatalf("admission returned %v after the connected publication, want the original cancellation", err)
		}
	})
}

func TestConnectionUpWaitsOnlyForItsStatusReadOpportunity(t *testing.T) {
	t.Parallel()
	for _, publish := range []bool{true, false} {
		t.Run(fmt.Sprintf("writer_publishes_%t", publish), func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				conn, closeConn := statusContextConnection(t)
				defer closeConn()
				release := holdStatusContextLock(t, conn)
				defer release()
				answer := make(chan bool, 1)
				began := time.Now()
				go func() { answer <- ConnectionUp(conn) }()
				testwait.Idle(t, ConnLockWait/2, "ConnectionUp owes a ConnLockWait read before treating an unowned held connection as down; no earlier timeout may return a classification")
				select {
				case up := <-answer:
					t.Fatalf("ConnectionUp returned %t before the read opportunity ended or the writer published", up)
				default:
				}
				if publish {
					release()
				}
				if up := testwait.Receive(t, "ConnectionUp to classify the actual status or exhaust its read opportunity", answer); up != publish {
					t.Fatalf("ConnectionUp returned %t with writer publication %t", up, publish)
				}
				want := ConnLockWait
				if publish {
					want /= 2
				}
				if elapsed := time.Since(began); elapsed != want {
					t.Errorf("ConnectionUp answered after %s, want %s", elapsed, want)
				}
				if !publish {
					testnats.RequireLockHeld(t, conn)
				}
			})
		})
	}
}

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestRetainedStatusAdmissionReturnsWhileTransportWriterIsHeld(t *testing.T) {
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
			answer := make(chan error, 1)
			returned := make(chan struct{})
			if !owner.Go(func() {
				defer close(returned)
				RetainRequests(ctx, func(ctx context.Context) {
					invocation <- goroutinetest.ID()
					answer <- client.ensureConnWithContext(ctx)
				})
			}) {
				t.Fatal("the fresh owner refused its admission invocation")
			}
			t.Cleanup(func() {
				cancel()
				release()
				owner.Stop()
				testwait.ReceiveInCleanup(t, "the retained admission to return after cleanup releases the writer", returned)
				_, idle := callExitClose(t, owner.Wait)
				testwait.ReceiveInCleanup(t, "the admission owner to finish after releasing the writer", idle)
			})
			caller := testwait.Receive(t, "the actual retained admission to begin", invocation)
			if !alreadyEnded {
				awaitExitCloseFrame(t, caller, "(*Client).ensureConnWithContext(", returned)
				cancel()
			}
			err, answered := testwait.Within(answer, time.Second)
			if !answered {
				t.Fatal("the admission did not answer within one second after cancellation while the transport writer stayed held")
			}
			if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("admission returned %v, want reconnecting carrying context.Canceled without a connection-loss identity", err)
			}
			testnats.RequireLockHeld(t, conn)
			requireNoStatusReaderFrom(t, caller, "the returned admission")
			owner.Stop()
			_, waited := callExitClose(t, owner.Wait)
			t.Cleanup(func() {
				release()
				testwait.ReceiveInCleanup(t, "the canonical admission owner Wait to return after cleanup releases the writer", waited)
			})
			if _, idle := testwait.Within(waited, time.Second); !idle {
				t.Fatal("the canonical owner Wait stayed busy after admission answered while the real transport writer remained held; a retained status reader did not return")
			}
			testnats.RequireLockHeld(t, conn)
		})
	}
}

func awaitConnectionWaitRead(t *testing.T, caller uint64, returned <-chan struct{}) {
	t.Helper()
	creator := fmt.Sprintf(" in goroutine %d\n", caller)
	testwait.Until(t, "the retained connection wait's status read to wait behind the held writer", func() (string, bool) {
		select {
		case <-returned:
			t.Fatal("the retained connection wait returned before its status read waited")
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			header, _, _ := strings.Cut(trace, "\n")
			waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			if waiting && strings.Contains(trace, creator) && strings.Contains(trace, "bus.waitWhileConnecting(") {
				return trace, true
			}
		}
		return "no waiting status read created by the retained invocation", false
	})
}

func tracesCreatedBy(caller uint64) string {
	creator := fmt.Sprintf(" in goroutine %d\n", caller)
	var created []string
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, creator) {
			created = append(created, trace)
		}
	}
	return strings.Join(created, "\n\n")
}

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestRetainedConnectionWaitReturnsWhileTransportWriterIsHeld(t *testing.T) {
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
			answer := make(chan error, 1)
			returned := make(chan struct{})
			if !owner.Go(func() {
				defer close(returned)
				RetainRequests(ctx, func(ctx context.Context) {
					invocation <- goroutinetest.ID()
					answer <- awaitConnected(ctx, conn)
				})
			}) {
				t.Fatal("the fresh owner refused its connection wait invocation")
			}
			t.Cleanup(func() {
				cancel()
				release()
				owner.Stop()
				testwait.ReceiveInCleanup(t, "the retained connection wait to return after cleanup releases the writer", returned)
				_, idle := callExitClose(t, owner.Wait)
				testwait.ReceiveInCleanup(t, "the connection wait owner to finish after releasing the writer", idle)
			})
			caller := testwait.Receive(t, "the actual retained connection wait to begin", invocation)
			if !alreadyEnded {
				awaitConnectionWaitRead(t, caller, returned)
				testnats.RequireLockHeld(t, conn)
				cancel()
			}
			err, answered := testwait.Within(answer, time.Second)
			if !answered {
				t.Fatal("the connection wait did not answer within one second after cancellation while the transport writer stayed held")
			}
			if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("the connection wait returned %v, want reconnecting carrying context.Canceled without a connection-loss identity", err)
			}
			testnats.RequireLockHeld(t, conn)
			owner.Stop()
			_, waited := callExitClose(t, owner.Wait)
			t.Cleanup(func() {
				release()
				testwait.ReceiveInCleanup(t, "the canonical connection wait owner Wait to return after cleanup releases the writer", waited)
			})
			if _, idle := testwait.Within(waited, time.Second); !idle {
				t.Fatalf("the canonical owner Wait stayed busy after the connection wait answered while the real transport writer remained held; the retained invocation's goroutines:\n%s", tracesCreatedBy(caller))
			}
			testnats.RequireLockHeld(t, conn)
		})
	}
}
