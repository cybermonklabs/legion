package bus

import (
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The lookup of the client that owns a connection (clientOwning) waits for no client's own lock
// (c.mu), which a client can hold while it waits for nats.go's connection lock (Close, the
// reconnect callback). Two clients share an account of the row's own on the shared server. While
// the row holds the first client's lock, the lookup of the first client's connection returns the
// first client, the lookup of the second client's connection returns the second client, and the
// first window pin of the second client ends with no error. That pin is the first to follow the
// second client's connection (lifeOf), which looks up the clock of the client that owns it
// (clockOwning). The row waits for each of the three through testwait, so one that waits for the
// held lock fails at the give-up naming it rather than hanging the test binary. The second client's
// windows run on a clock nothing moves (clocktest.Held), so only the pin ends its wait for a
// connection.
func TestAClientsOwnerIsFoundWhileAnotherClientHoldsItsLock(t *testing.T) {
	t.Parallel()
	first := sharedServerClient(t)
	second := sharedServerClient(t, WithWindowClock(clocktest.Held()))
	firstConn, secondConn := first.Connection(), second.Connection()
	connLives.mu.Lock()
	_, followed := connLives.of[secondConn]
	connLives.mu.Unlock()
	if followed {
		t.Fatal("control: the second client's connection is followed before its first window pin, so that pin would not look up its clock")
	}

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
	w := second.WindowUntil(nil).(*window)
	var pinned error
	testwait.Returns(t, "the first window pin of the second client, which follows its connection (lifeOf), while the row holds the first client's lock", func() {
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
	replacement := testwait.Until(t, "the client to dial a connection in place of the one the row closed", func() (*nats.Conn, bool) {
		conn := client.Connection()
		return conn, conn != first && conn != nil && conn.IsConnected()
	})
	if owner := clientOwning(replacement); owner != client {
		t.Errorf("clientOwning of the connection the client dialled in place of a closed one = %p, want the client %p", owner, client)
	}
	if owner := clientOwning(first); owner != nil {
		t.Errorf("clientOwning of the connection the client replaced = %p, want no client", owner)
	}
}
