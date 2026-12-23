package bus

import (
	"fmt"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAClientsOwnerIsFoundWhileAnotherClientHoldsItsLock(t *testing.T) {
	t.Parallel()
	first := sharedServerClient(t)
	secondClock := clocktest.Held()
	second := sharedServerClient(t, WithClock(secondClock), WithWindowClock(secondClock))
	firstConn, secondConn := first.Connection(), second.Connection()

	first.mu.Lock()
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

func TestTheOwnerOfAReplacedConnectionIsTheClientThatDialledIt(t *testing.T) {
	t.Parallel()
	client := sharedServerClient(t)
	first := client.Connection()
	if owner := clientOwning(first); owner != client {
		t.Fatalf("control: clientOwning of the client's first connection = %p, want the client %p", owner, client)
	}
	first.Close()
	// The wait's reading says what it read of the connection rather than holding the connection: a
	// wait that gives up prints its reading's fields without nats.go's lock, which the connection's
	// own goroutines write as it closes (testwait: a reading must be a snapshot).
	var replacement *nats.Conn
	testwait.Until(t, "the client to dial a connection in place of the one the row closed", func() (string, bool) {
		conn := client.Connection()
		switch conn {
		case nil:
			return "no connection", false
		case first:
			return "the connection the row closed", false
		}
		replacement = conn
		connected := conn.IsConnected()
		return fmt.Sprintf("a connection in its place, connected %t", connected), connected
	})
	if owner := clientOwning(replacement); owner != client {
		t.Errorf("clientOwning of the connection the client dialled in place of a closed one = %p, want the client %p", owner, client)
	}
	if owner := clientOwning(first); owner != nil {
		t.Errorf("clientOwning of the connection the client replaced = %p, want no client", owner)
	}
}
