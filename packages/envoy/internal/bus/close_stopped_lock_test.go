package bus

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// M10 (INFRA-8447, t-callers): the reconnect callback of a stopped client (closeStopped) reads
// nats.go's reconnect count (nats.Conn.Stats), which waits for nats.go's connection lock, with the
// client's own lock let go. nats.go holds its connection lock through a reconnect's dial and
// handshake, so a callback that waited for it holding the client's lock held every caller of that
// lock (Connection, JS, Close among them) for as long as the handshake was held. The row holds
// nats.go's connection lock itself (testnats.HandshakeHold.HoldWriteLockUnfrozen), as a held
// handshake does, runs closeStopped beside it, and waits until its goroutine is in nats.go's Stats,
// which the row reads off every goroutine's stack; the client's lock must then be free. It polls
// the lock until it takes it, and fails once the lock stays taken across three polls in a row,
// which no caller that holds it only briefly does.
//
// The control is closeStopped reading the count under the client's lock: the row finds that lock
// taken at every poll while closeStopped waits.
func TestAStoppedClientsReconnectCallbackLetsItsLockGoBeforeItReadsTheReconnectCount(t *testing.T) {
	// Not parallel: it reads back something the whole process shares, every goroutine's stack, to
	// find closeStopped waiting in nats.go's Stats.
	client, hold := heldHandshakeClient(t, WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	returned := make(chan struct{})
	go func() {
		client.closeStopped(conn)
		close(returned)
	}()
	testwait.Until(t, "closeStopped to wait for nats.go's connection lock in its read of the reconnect count (the last read is its goroutine)", func() (string, bool) {
		select {
		case <-returned:
			t.Fatal("closeStopped returned while the row held nats.go's connection lock")
		default:
		}
		// The traceback names nats.go's package path with its dot escaped (nats%2ego), so the frame
		// is matched by its method alone.
		goroutine := goroutineOf("(*Client).closeStopped")
		return goroutine, strings.Contains(goroutine, ".(*Conn).Stats(")
	})
	taken := 0
	testwait.UntilPolling(t, 5*time.Millisecond, "the client's lock to be free while closeStopped waits for nats.go's (the last read is across how many polls in a row it was taken)", func() (int, bool) {
		if client.mu.TryLock() {
			client.mu.Unlock()
			return taken, true
		}
		taken++
		if taken >= 3 {
			release()
			t.Fatalf("the client's lock stayed taken across %d polls while closeStopped waited for nats.go's connection lock in its read of the reconnect count, want it free", taken)
		}
		return taken, false
	})
	release()
	testwait.Receive(t, "closeStopped to return once the row let nats.go's connection lock go", returned)
}

// goroutineOf is the stack of the goroutine whose stack holds caller, read off every goroutine's
// stack, or "" when none does.
func goroutineOf(caller string) string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	for goroutine := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(goroutine, caller) {
			return goroutine
		}
	}
	return ""
}
