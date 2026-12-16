package bus

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	shared "github.com/sjawhar/envoy/testwait"
)

// The lookup of the client that owns a connection (clientOwning) waits for no client's own lock
// (c.mu), which a client can hold while it waits for nats.go's connection lock (Close, the
// reconnect callback). Two clients share an account of the row's own on the shared server. While
// the row holds the first client's lock, each connection lookup returns its own client, the clock
// lookup returns the second client's own clock, and its first window pin ends with no error.
// Startup may already follow that connection (lifeOf), so the clock lookup is exercised directly
// (clockOwning), not left to a pin that can reuse the life. Each call runs through testwait while
// the first client's lock is held, so one that waits for it fails naming that call. The second
// client's windows run on a clock nothing moves (clocktest.Held), so only the pin ends its wait.
func TestAClientsOwnerIsFoundWhileAnotherClientHoldsItsLock(t *testing.T) {
	t.Parallel()
	first := sharedServerClient(t)
	secondClock := clocktest.Held()
	second := sharedServerClient(t, WithClock(secondClock), WithWindowClock(secondClock))
	firstConn, secondConn := first.Connection(), second.Connection()

	first.mu.Lock()
	// The row lets the lock go once the three have ended. When a wait gives up, this cleanup lets
	// it go instead, before the clients close (closeClient), since Close takes the lock.
	release := sync.OnceFunc(first.mu.Unlock)
	t.Cleanup(release)

	var firstOwner, secondOwner *Client
	testwait.Returns(t, "clientOwning of the first client's connection while the row holds the first client's lock", func() {
		firstOwner = clientOwning(firstConn)
	})
	if firstOwner != first {
		t.Errorf("clientOwning of the first client's connection = %p, want the first client %p", firstOwner, first)
	}
	testwait.Returns(t, "clientOwning of the second client's connection while the row holds the first client's lock", func() {
		secondOwner = clientOwning(secondConn)
	})
	if secondOwner != second {
		t.Errorf("clientOwning of the second client's connection = %p, want the second client %p", secondOwner, second)
	}
	testwait.Returns(t, "clockOwning of the second client's connection while the row holds the first client's lock", func() {
		if got := clockOwning(secondConn); got != secondClock {
			t.Errorf("clockOwning of the second client's connection = %v, want its own clock %v", got, secondClock)
		}
	})
	w := second.WindowUntil(nil).(*window)
	var pinned error
	testwait.Returns(t, "the first window pin of the second client while the row holds the first client's lock", func() {
		pinned = w.pinToSend()
	})
	if pinned != nil {
		t.Errorf("the first window pin of the second client answered %v, want nil", pinned)
	}
	release()
}

// The lookup of the client that owns a connection finds a client by the connection it holds now,
// the one it dialled in place of a closed one included (ensureConnWithContext), and finds no client
// for the connection it closed: each write of the client's connection updates the copy the lookup
// reads (Client.severable). The row closes the client's first connection and waits, through
// testwait, for the client to hold a connected replacement, then looks both connections up.
func TestTheOwnerOfAReplacedConnectionIsTheClientThatDialledIt(t *testing.T) {
	t.Parallel()
	client := sharedServerClient(t)
	first := client.Connection()
	if owner := clientOwning(first); owner != client {
		t.Fatalf("control: clientOwning of the client's first connection = %p, want the client %p", owner, client)
	}
	first.Close()
	replacement := awaitConnectionAfter(t, "the client to dial a connection in place of the one the row closed",
		first, connectedReplacement, client.Connection)
	if owner := clientOwning(replacement); owner != client {
		t.Errorf("clientOwning of the connection the client dialled in place of a closed one = %p, want the client %p", owner, client)
	}
	if owner := clientOwning(first); owner != nil {
		t.Errorf("clientOwning of the connection the client replaced = %p, want no client", owner)
	}
}

// connReading is what a wait for the connection a client holds reads: the connection itself, which
// the wait returns, and the facts the wait turns on, read as the reading is taken. Each wait here
// reads this rather than the *nats.Conn alone, because a reading that is the connection is printed
// field by field when the wait gives up (testwait.Describe prints a pointer to a struct at the top
// of a reading as & and the struct), and nats.go writes those fields from its own goroutines: that
// print read the connection's status-listener map while (*nats.Conn).RemoveStatusListener wrote it,
// which the race detector reported and which failed two tests of this package in
// cybermonklabs/legion run 49690496515 (job 153075802873). Below the top of a reading the
// connection is printed as its address, which nothing writes.
type connReading struct {
	Conn      *nats.Conn
	Connected bool
}

// connectedReplacement and anyReplacement are the two shapes of replacement a wait below waits
// for: one the client has connected, and one it merely holds.
const (
	connectedReplacement = true
	anyReplacement       = false
)

// awaitConnectionAfter waits for read to report a connection other than replaced, connected too
// where connected is connectedReplacement, and returns it. what names the wait, as every testwait
// wait names what it waited for.
func awaitConnectionAfter(t *testing.T, what string, replaced *nats.Conn, connected bool, read func() *nats.Conn) *nats.Conn {
	t.Helper()
	return testwait.Until(t, what, func() (connReading, bool) {
		conn := read()
		reading := connReading{Conn: conn, Connected: conn != nil && conn.IsConnected()}
		return reading, conn != nil && conn != replaced && (!connected || reading.Connected)
	}).Conn
}

// A give-up of a wait for a replacement connection prints the connection as an address and reads
// no field of it, while nats.go adds and removes status listeners on that connection from
// goroutines of its own: the describer's walk of such a connection's own fields is the data race
// above. The row describes the reading of a live client's connection while another goroutine
// registers and removes status listeners on it, as bus's own connection watch does (lifeOf), and
// requires the text to name the connection by address alone.
func TestAConnectionReadingPrintsItsConnectionAsAnAddress(t *testing.T) {
	t.Parallel()
	client := sharedServerClient(t)
	conn := client.Connection()
	listeners := make(chan struct{})
	var churn sync.WaitGroup
	churn.Add(1)
	go func() {
		defer churn.Done()
		for {
			select {
			case <-listeners:
				return
			default:
			}
			conn.RemoveStatusListener(conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED))
		}
	}()
	t.Cleanup(func() {
		close(listeners)
		churn.Wait()
	})
	address := fmt.Sprintf("%p", conn)
	for range 200 {
		text := shared.Describe(connReading{Conn: conn, Connected: conn.IsConnected()})
		if want := "{Conn:" + address + " Connected:"; !strings.HasPrefix(text, want) {
			t.Fatalf("the reading of a client's connection prints as %q; want it to begin %q, the connection by its address", text, want)
		}
	}
}
