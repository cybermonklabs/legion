package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNameRequestErrorPreservesItsRequestError(t *testing.T) {
	// Not parallel: readFloor is shared by every readWithin in the process.
	floor := readFloor.Swap(int64(testwait.UntilGiveUp(t)))
	t.Cleanup(func() { readFloor.Store(floor) })
	uri := testnats.URL(t)
	connected := testnats.Connect(t, uri)
	t.Cleanup(connected.Close)
	closed := testnats.Connect(t, uri)
	closed.Close()

	draining, err := testnats.ConnectSeed(t, uri, "", nats.DrainTimeout(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(draining.Close)
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	if _, err := draining.Subscribe("name-request-error.drain", func(*nats.Msg) {
		close(entered)
		<-released
	}); err != nil {
		t.Fatal(err)
	}
	if err := draining.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := draining.Publish("name-request-error.drain", nil); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the subscription to hold the connection in its drain", entered)
	if err := draining.Drain(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the connection to enter DRAINING_SUBS", func() (nats.Status, bool) {
		status := draining.Status()
		return status, status == nats.DRAINING_SUBS
	})

	cancelled, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	t.Cleanup(stop)
	original := errors.New("the request's original error")
	refused := fmt.Errorf("the request's grant refusal: %w", ErrPublishDenied)
	named := fmt.Errorf("the already named request: %w", reconnectingSend{refusal: original})
	for _, row := range []struct {
		name string
		ctx  context.Context
		conn *nats.Conn
		err  error
	}{
		{"connected", testwait.Context(t), connected, original},
		{"connected cancellation", cancelled, connected, context.Canceled},
		{"connected deadline", expired, connected, context.DeadlineExceeded},
		{"connected refusal", cancelled, connected, refused},
		{"draining", cancelled, draining, original},
		{"closed", cancelled, closed, original},
		{"nil connection", cancelled, nil, original},
		{"nil error", cancelled, connected, nil},
		{"already named", cancelled, connected, named},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := NameRequestError(row.ctx, row.conn, row.err)
			if got != row.err || errors.Is(got, ErrReconnecting) != errors.Is(row.err, ErrReconnecting) {
				t.Fatalf("readable request error changed: got %v, want the original %v with no added reconnect name", got, row.err)
			}
		})
	}

	t.Run("nil connection with an explicit reconnect refusal", func(t *testing.T) {
		got := NameRequestError(cancelled, nil, nats.ErrConnectionReconnecting)
		if !errors.Is(got, nats.ErrConnectionReconnecting) || !errors.Is(got, ErrReconnecting) {
			t.Fatalf("the explicit reconnect refusal lost its cause or name: %v", got)
		}
		if again := NameRequestError(cancelled, nil, got); again != got {
			t.Fatalf("the already named refusal changed: %v, want %v", again, got)
		}
	})
}
