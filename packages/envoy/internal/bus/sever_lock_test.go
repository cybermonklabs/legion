package bus

import (
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Sever does not wait for the client's own lock. A caller can hold that lock while it waits for
// nats.go's: ResendRefusedCore reads its connection's status under it, and Close closes the
// connection under it. Connected does not: it is one atomic load (Client.ConnectedConn). A
// Sever that took the client's lock to find the connection would wait behind such a caller for as
// long as a write holds nats.go's lock, and once the link moves, the publish waiting behind the
// write would go out before the sever. Two subtests: with no such caller (the control), and with a
// ResendRefusedCore left waiting for nats.go's lock, which the row waits for until the client's
// lock stays taken. Each requires that Sever returns while the write still holds the lock, and that
// the publish that waited behind the write never reaches the server: once the client has a
// connection of its own again, a second marker published and flushed on it is the first the
// subscriber receives.
func TestASeverDoesNotWaitForACallerHoldingTheClientsLock(t *testing.T) {
	// Not parallel: it reads back something the whole process shares, every goroutine's stack,
	// which HoldStalledWrite reads to find its stalled write.
	testnats.RequireSocketQueues(t)
	const subject = "testbus.sever.locked-marker"
	for _, withRead := range []bool{false, true} {
		name := "no read of the connection waits"
		if withRead {
			name = "a read holding the client's lock waits for nats.go's lock"
		}
		t.Run(name, func(t *testing.T) {
			client, hold := heldHandshakeClient(t)
			subscriber := testnats.Connect(t, testnats.URL(t))
			received := make(chan *nats.Msg, 16)
			if _, err := subscriber.ChanSubscribe(subject, received); err != nil {
				t.Fatalf("subscribe to the marker: %v", err)
			}
			if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the marker's subscription: %v", err)
			}
			conn := client.Connection()
			thaw := hold.HoldStalledWrite(t, conn)
			go func() { _ = conn.Publish(subject, []byte("before")) }()
			testnats.RequireLockHeld(t, conn)
			if withRead {
				read := make(chan struct{})
				go func() {
					_ = client.ResendRefusedCore()
					close(read)
				}()
				// The read holds the client's lock while it waits for nats.go's. The row waits
				// until the lock is taken at every look across 15 ms, which no caller that holds
				// it only briefly does, so Sever runs once the read holds it.
				var takenSince time.Time
				testwait.Until(t, "the read holding the client's lock (the last read is how long every look found it taken)", func() (time.Duration, bool) {
					select {
					case <-read:
						t.Fatal("control: the read under the client's lock answered while a write held nats.go's lock")
					default:
					}
					if client.mu.TryLock() {
						client.mu.Unlock()
						takenSince = time.Time{}
						return 0, false
					}
					if takenSince.IsZero() {
						takenSince = time.Now()
					}
					taken := time.Since(takenSince)
					return taken, taken >= 15*time.Millisecond
				})
			}
			severed := make(chan struct{})
			go func() {
				client.Sever()
				close(severed)
			}()
			// A Sever that waits for the client's lock waits until the write is thawed, which only
			// the test's end does (HoldStalledWrite's cleanup), so the wait names it.
			testwait.Receive(t, "Sever to return while the write holds nats.go's lock", severed)
			thaw()
			testwait.Until(t, "the client's connection of its own after the sever", func() (bool, bool) {
				own := client.Connected() && client.Connection() != conn
				return own, own
			})
			replacement := client.Connection()
			if err := replacement.Publish(subject, []byte("after")); err != nil {
				t.Fatalf("publish the second marker on the replacement connection: %v", err)
			}
			if err := replacement.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the replacement connection: %v", err)
			}
			if msg := testwait.Receive(t, "control: the second marker to reach the subscriber", received); string(msg.Data) != "after" {
				t.Fatalf("the subscriber received %q before the second marker: the severed connection sent the publish that waited behind the held write", msg.Data)
			}
		})
	}
}

// A socket nats.go drops without closing it -- as it drops the socket of a reconnect whose
// handshake failed, which a refused credential makes on every attempt -- is not kept open by the
// bus's dialer: the garbage collector's finalizer closes it, and its peer reads the end of the
// stream. A dialer that kept every socket until nats.go closed it kept these for the life of the
// process, one descriptor per refused attempt.
func TestASeverableDialerKeepsNoSocketItsConnectionDropped(t *testing.T) {
	// Not parallel: it runs the whole process's garbage collector (runtime.GC) at each look of
	// its wait until the finalizers of its dropped sockets have closed them.
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	const dropped = 8
	accepted := make(chan net.Conn, dropped)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	dialer := newSeverableDialer((&net.Dialer{}).DialContext)
	dialAndDrop := func() {
		if _, err := dialer.Dial("tcp", listener.Addr().String()); err != nil {
			t.Fatalf("dial: %v", err)
		}
	}
	for range dropped {
		dialAndDrop()
	}
	peers := make([]net.Conn, 0, dropped)
	for range dropped {
		conn := testwait.Receive(t, "control: the listener to accept every dial", accepted)
		t.Cleanup(func() { _ = conn.Close() })
		peers = append(peers, conn)
	}
	ended := make([]bool, dropped)
	testwait.Until(t, "every dropped socket closed by the garbage collector (the last read is which peers had read the end)", func() ([]bool, bool) {
		runtime.GC()
		all := true
		for i, peer := range peers {
			if ended[i] {
				continue
			}
			// No shared wait: one look's read span; a closed peer reads its end at once.
			_ = peer.SetReadDeadline(time.Now().Add(5 * time.Millisecond))
			_, err := peer.Read(make([]byte, 1))
			switch {
			case errors.Is(err, io.EOF):
				ended[i] = true
			case errors.Is(err, os.ErrDeadlineExceeded):
				all = false
			default:
				t.Fatalf("read the peer of a dropped socket: %v", err)
			}
		}
		return ended, all
	})
	// The connection keeps its dialer for its whole life (nats.Options.CustomDialer), so the row
	// keeps it too: a dialer the collector frees takes everything it holds with it.
	runtime.KeepAlive(dialer)
}
