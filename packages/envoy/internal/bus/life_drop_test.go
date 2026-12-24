package bus

import (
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
	var armed atomic.Bool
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

func TestTheFirstWatchedCallOnAConnectionWhoseWatchIsReadOnceItDroppedIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		bucket    string
		forgotten bool
		follows   uint64
		why       string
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
			var armed atomic.Bool
			var reconnecting chan nats.Status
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

func followsOf(conn *nats.Conn) uint64 {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	if life := connLives.of[conn]; life != nil {
		return life.follows
	}
	return 0
}

func forgetLife(conn *nats.Conn) {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	delete(connLives.of, conn)
}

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
