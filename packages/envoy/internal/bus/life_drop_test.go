package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
	client, err := Connect([]string{proxy.URL()}, answered(t)...)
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
	// The keeper's passes run on the test's clock, which nothing moves before the give-up, and the
	// deployed stream's subjects are read again only after an hour, so no background call of the
	// client's takes the row's gate.
	fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1), WithReconnectWait(10*time.Millisecond),
		WithClock(fake), WithKeepClock(fake), WithStreamSubjectsRefresh(time.Hour), clientOption(func(o *connectOpts) {
			o.watchRead = func(take func() connWatch) connWatch {
				if !armed.CompareAndSwap(true, false) {
					return take()
				}
				<-reported
				watch := take()
				readDone()
				return watch
			}
		}))...)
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

// A bucket read that is the first watched call on its connection, whose watch is read only once
// nats.go reads the connection reconnecting, is lost at the drop: it answers
// ErrRequestLostWithConnection while the connection is still down. The read takes its
// connection's life before its send (watchedBy), and its watch, read once the connection has
// dropped, follows that life, which the drop ends. Each row reaches one of the two ways the read
// takes it:
//   - the client's install follows the connection: a client follows each connection it installs
//     (followStatus), one its dial returned connected before its constructor returns, so the read
//     takes the life that follow made on the caller's goroutine (followedLife). The row refuses to
//     go on if anything but that install followed the connection before its read (followsOf).
//   - nothing follows the connection yet, as before the install of a background dial or of a
//     replacement has registered the connection's life: the row forgets the life the install made
//     (forgetLife), and the read's own goroutine follows the connection and takes its life right
//     before the send. The row refuses to go on if anything follows the connection before its read.
//
// Each row builds its bucket and its handle through nats.go's own JetStream calls on the client's
// connection, which the bus does not watch. The client's clock stands still, so the read's own
// bound never ends it.
//
// The control for both rows is a read that takes no life before its send: its watch, read once
// nats.go reads the connection reconnecting, follows nothing, and the row gives up. A read whose
// own goroutine takes no life when nothing follows its connection fails only the second row.
func TestTheFirstWatchedCallOnAConnectionWhoseWatchIsReadOnceItDroppedIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		bucket string
		// forgotten forgets the life the client's install followed the connection with (forgetLife).
		forgotten bool
		// follows is how many calls the row requires to have followed the connection before its
		// read (followsOf), and why says why.
		follows uint64
		why     string
	}{
		{"the client's install follows the connection", "envoy_first_watched_call_followed", false,
			1, "the client's own install of it (followStatus), so that the read is the first call to take the life that install made"},
		{"nothing follows the connection yet", "envoy_first_watched_call_forgotten", true,
			0, "the row forgot the install's, and with a follow the read takes its life on the caller's goroutine (followedLife), not on its own right before its send"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			ended := make(chan struct{})
			t.Cleanup(func() { close(ended) })
			// armed hands the next watch read, the row's own, to the gate: it reads once nats.go
			// has reported the connection reconnecting, through a status listener of nats.go's
			// own, which follows nothing for the bus.
			var armed atomic.Bool
			var reconnecting chan nats.Status
			// The keeper's passes run on the test's clock, which nothing moves before the give-up,
			// and the deployed stream's subjects are read again only after an hour, so no
			// background call of the client's follows the connection or takes the row's gate.
			fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1), WithReconnectWait(10*time.Millisecond),
				WithClock(fake), WithKeepClock(fake), WithStreamSubjectsRefresh(time.Hour), clientOption(func(o *connectOpts) {
					o.watchRead = func(take func() connWatch) connWatch {
						if !armed.CompareAndSwap(true, false) {
							return take()
						}
						select {
						case <-reconnecting:
						case <-ended:
						}
						return take()
					}
				}))...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open a JetStream context of nats.go's own on the client's connection: %v", err)
			}
			legacy, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: row.bucket, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("create the bucket: %v", err)
			}
			streams, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open a jetstream context on the client's connection: %v", err)
			}
			watch, err := streams.KeyValue(testwait.Context(t), row.bucket)
			if err != nil {
				t.Fatalf("open the bucket's jetstream handle: %v", err)
			}
			kv := NewKeyValue(legacy, watch, streams)
			if row.forgotten {
				forgetLife(conn)
			}
			if follows := followsOf(conn); follows != row.follows {
				t.Fatalf("the client's connection was followed %d times before the row's read, want %d: %s", follows, row.follows, row.why)
			}
			reconnecting = conn.StatusChanged(nats.RECONNECTING)
			t.Cleanup(func() { conn.RemoveStatusListener(reconnecting) })
			armed.Store(true)
			lostWhileCut(t, hold, client, "the first watched call on the connection, a read of the bucket's stream whose watch was read once the connection dropped",
				heldNow(hold, jsAPI("STREAM.INFO", "KV_"+row.bucket)), noFlush, runHeld(func() error {
					_, err := kv.ReadStreamState(testwait.Context(t))
					return err
				}))
		})
	}
}

// followsOf is how many calls have followed conn through the life that follows it now
// (connLife.follows), and 0 when nothing follows it.
func followsOf(conn *nats.Conn) uint64 {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	if life := connLives.of[conn]; life != nil {
		return life.follows
	}
	return 0
}

// forgetLife forgets the life that follows conn, so nothing follows conn for the bus until a call
// follows it again (lifeOf), as before a client's install has registered the life of a connection
// a background dial or a replacement gave it (followStatus). The forgotten life keeps its
// listeners and its goroutines until conn closes, and its end at the close finds no entry of its
// own and removes nothing (connLife.end), so the bus reads only the life that follows conn
// afterwards.
func forgetLife(conn *nats.Conn) {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	delete(connLives.of, conn)
}

// A call made while its connection is down, which nothing tells from a call the drop cut off, is
// waited for beside the life it took before its send (watchedBy): it answers nats.go's refusal of
// its send when that refusal comes first, and the loss when that life ends first. The drain holds
// nats.go's report of the drop (reportTaken), so the call takes the life the drop ended while it is
// still current, as a call does in the drain's lag after a drop. The row's call stands in for the
// send and answers nats.go's refusal of a send while it reconnects when the row lets it. The row
// lets the stand-in answer, or lets the drain end the life, only once the call's watch has been
// read (watchRead), so in both cases the watch reads the connection reconnecting with that life
// current. Neither answer waits for the reconnect, which the hold refuses until the row ends.
//
// The control for the life that ends first is a watch that follows nothing when it reads the
// connection reconnecting while the life is current: the call is left to its own bound, and the
// row gives up.
func TestACallMadeWhileItsConnectionIsDownAnswersItsRefusalOrTheLossWhicheverComesFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		lifeFirst bool
	}{{"its refusal comes first", false}, {"its life ends first", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			fake := movedAtTheGiveUp(t, clocktest.New(time.Now()))
			// armed hands the next watch read, the call's own, to the gate, which closes watched
			// once the watch has been read.
			var armed atomic.Bool
			watched := make(chan struct{})
			watchRead := sync.OnceFunc(func() { close(watched) })
			client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1), WithReconnectWait(10*time.Millisecond),
				WithClock(fake), WithKeepClock(fake), WithStreamSubjectsRefresh(time.Hour), clientOption(func(o *connectOpts) {
					o.watchRead = func(take func() connWatch) connWatch {
						if !armed.CompareAndSwap(true, false) {
							return take()
						}
						watch := take()
						watchRead()
						return watch
					}
				}))...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			reported := make(chan struct{})
			report := sync.OnceFunc(func() { close(reported) })
			release := make(chan struct{})
			endLife := sync.OnceFunc(func() { close(release) })
			t.Cleanup(endLife)
			held := func() { report(); <-release }
			lifeOf(conn).reportTaken.Store(&held)
			hold.Cut()
			testwait.Receive(t, "the drain to take nats.go's report of the drop", reported)
			if life := followedLife(conn); life == nil || !lifeCurrent(life) || !connecting(conn) {
				t.Fatal("the connection does not read reconnecting with the life the drop ended still current: the row proves nothing")
			}
			refuse := make(chan struct{})
			started := make(chan struct{})
			answers := make(chan error, 1)
			armed.Store(true)
			go func() {
				_, err := watchedBy(namedRequests{conn: conn}, testwait.Context(t), client, func() (struct{}, error) {
					close(started)
					<-refuse
					return struct{}{}, nats.ErrReconnectBufExceeded
				})
				answers <- err
			}()
			testwait.Receive(t, "the call to start", started)
			testwait.Receive(t, "the call's watch to be read", watched)
			var err2 error
			if row.lifeFirst {
				endLife()
				err2 = testwait.Receive(t, "the call whose life ended before its refusal", answers)
				close(refuse)
				if !errors.Is(err2, ErrRequestLostWithConnection) {
					t.Fatalf("the call whose life ended before its refusal answered %v, want ErrRequestLostWithConnection", err2)
				}
			} else {
				close(refuse)
				err2 = testwait.Receive(t, "the call refused before its life ended", answers)
				endLife()
				if !errors.Is(err2, nats.ErrReconnectBufExceeded) || errors.Is(err2, ErrRequestLostWithConnection) {
					t.Fatalf("the call refused before its life ended answered %v, want nats.go's refusal and not the loss", err2)
				}
			}
			if natsReadsConnected(client) {
				t.Fatalf("the call answered %v only once the client was connected again", err2)
			}
		})
	}
}
