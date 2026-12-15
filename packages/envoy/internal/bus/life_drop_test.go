package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	holdCallbacks(t, conn)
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

// A read of a bucket's stream whose watch is read only once its connection has dropped, while the
// drain of the connection's lives still holds nats.go's report of that drop (connLife.drain), is
// lost at the drop: it answers ErrRequestLostWithConnection once the drain ends the life the read
// took before its send, while the connection is still down. nats.go marks the connection
// reconnecting in the same hold of its lock in which it hands the report over, so the watch reads
// it reconnecting while that life is still current (watchedBy). The watch reads the connection on
// a goroutine of its own beside the call, which a loaded machine can run only after the drop. The
// client's clock stands still, so the read's own bound never ends it.
//
// The control is this row with a watch that follows nothing when it reads the connection
// reconnecting while that life is current, which took the read for one made while the connection
// was down: nothing ends the read once the drain ends the life, and the row gives up.
func TestABucketReadWhoseWatchIsReadOnceItsConnectionDroppedIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_watch_read_once_dropped"
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	reported := make(chan struct{})
	report := sync.OnceFunc(func() { close(reported) })
	read := make(chan struct{})
	readDone := sync.OnceFunc(func() { close(read) })
	t.Cleanup(report)
	t.Cleanup(readDone)
	// armed hands the next watch read, the row's own, to the gate: it waits for the drain to take
	// the drop's report, reads, and only then lets the drain end the life at that report.
	var armed atomic.Bool
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithReconnectWait(10*time.Millisecond),
		WithClock(clocktest.New(time.Now())), clientOption(func(o *connectOpts) {
			o.watchRead = func(take func() connWatch) connWatch {
				if !armed.CompareAndSwap(true, false) {
					return take()
				}
				<-reported
				watch := take()
				readDone()
				return watch
			}
		}))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv := heldBucket(t, client, bucket)
	held := func() { report(); <-read }
	lifeOf(client.Connection()).reportTaken.Store(&held)
	armed.Store(true)
	lostWhileCut(t, hold, client, "a read of the bucket's stream whose watch was read once its connection dropped",
		heldNow(hold, jsAPI("STREAM.INFO", "KV_"+bucket)), noFlush, runHeld(func() error {
			_, err := kv.ReadStreamState(testwait.Context(t))
			return err
		}))
}
