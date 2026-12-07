package bus

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A life ends at the drop while nats.go's callback goroutine is held: the life's own status
// listener, which the request's watch reads (connWatch.life), is sent the drop nats.go reports, so
// a request in flight on that life answers ErrRequestLostWithConnection at the drop, though the
// disconnect callback, which the row holds, has not run. nats.go queues every callback on one
// goroutine, so a slow callback holds the disconnect's behind it.
//
// The control is this row with the life's own listener taken out of the request's watch: nothing
// ends the life at the drop, and the request gives no answer within the row's wait.
func TestALifeEndsAtTheDropWhileNatsGosCallbacksAreHeld(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	disconnected := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
		<-release
		if disconnected != nil {
			disconnected(nc, err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	started := make(chan struct{})
	answered := make(chan error, 1)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(bound context.Context) (struct{}, error) {
			close(started)
			<-bound.Done()
			return struct{}{}, context.Cause(bound)
		})
		answered <- err
	}()
	select {
	case <-started:
	case err := <-answered:
		t.Fatalf("the request answered %v before it was sent", err)
	}
	proxy.Cut()
	err = testwait.Receive(t, "an answer of the request in flight at the drop with nats.go's disconnect callback held (none comes if its life did not end at the drop)", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the request in flight at the drop answered %v, want ErrRequestLostWithConnection", err)
	}
}
