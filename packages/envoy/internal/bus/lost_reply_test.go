package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ownWaitSpare = testwait.Margin + 5*time.Second

func ownWait(t *testing.T) time.Duration { return testwait.Remaining(t, ownWaitSpare) }

func heldClient(t *testing.T) (*Client, *testnats.ReplyHold) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return client, hold
}

type flushes bool

const (
	withFlush flushes = true
	noFlush   flushes = false
)

func requireLostAtTheDrop(t *testing.T, hold *testnats.ReplyHold, client *Client, prefix string, flush flushes, send func(ctx context.Context) error) {
	t.Helper()
	report := watchDropReport(t, client.Connection())
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held := hold.Hold(prefix)
	answered := make(chan error, 1)
	go func() { answered <- send(own) }()
	waitFor := func(event <-chan struct{}, what string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the hold to have %s of a request on %s", what, prefix), func() (struct{}, bool) {
			select {
			case <-event:
				return struct{}{}, true
			case err := <-answered:
				t.Fatalf("the request on %s answered %v before the hold %s", prefix, err, what)
			default:
			}
			return struct{}{}, false
		})
	}
	waitFor(held.Withheld(), "withheld its reply")
	if flush {
		waitFor(held.Flushed(), "forwarded the PONG of its flush")
	}
	dropped := time.Now()
	hold.Cut()
	defer hold.Restore()
	err := testwait.Receive(t, fmt.Sprintf("an answer of the request on %s whose reply the drop lost (want it failed at the drop)", prefix), answered)
	answeredAt := time.Now()
	took := answeredAt.Sub(dropped)
	reconnected := natsReadsConnected(client)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the request on %s whose reply the drop lost answered %v %s after the drop, want ErrRequestLostWithConnection", prefix, err, took)
	}
	if own.Err() != nil {
		t.Fatalf("the request on %s whose reply the drop lost answered %v only once its own deadline had fired, want it failed at the drop", prefix, err)
	}
	if reconnected {
		t.Fatalf("the request on %s whose reply the drop lost answered %v only once the client was connected again, want it failed while the client was disconnected", prefix, err)
	}
	t.Logf("the request on %s whose reply the drop lost failed %s after the drop and %s after nats.go reported the drop, its own deadline still running and the client still disconnected: %v", prefix, took, report.since(t, answeredAt), err)
}

func natsReadsConnected(client *Client) bool {
	return client.Connection().Status() == nats.CONNECTED
}

func madeAgainOnceBack(ctx context.Context, call func() error) error {
	err := call()
	for RequestUnsent(err) && Reconnected(ctx, err) {
		err = call()
	}
	return err
}

// A request on a client's connection whose reply the connection's drop lost fails at the drop with
// ErrRequestLostWithConnection, before its own deadline fires, whatever shape of request it is: a
// core request on a reply inbox of its own (requestConfirmed, which carries every session consumer
// call and stream read, and RequestCore, the connection probe's), a forward's wait for the stream's
// acknowledgement, a JetStream API call through the client's JetStream context, and a KV read and
// write through a bucket handle opened on the client's connection. The request reaches the server,
// which answers it, and the hold keeps that answer from the client: what the client sees is a
// request whose reply its lost connection took. Each request's own deadline is the row's (ownWait):
// its context, the forward's timeout, and for the calls nats.go gives no context, the MaxWait of
// the JetStream context they go through.
//
// The control is the same rows with the binding taken out (connWatch.bound binding nothing), and at
// main a97cd59397 and 44a1f1fb97: nats.go clears no pending request when a dropped socket turns the
// connection to reconnecting (processOpErr), so each request waits for its own deadline and every
// row fails with the error that deadline gives.
func TestARequestWhoseReplyTheDropLostFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, prefix string
		flush        flushes
		prepare      func(*testing.T, *Client) func(context.Context) error
	}{
		{"core request", "$JS.API.STREAM.INFO.", withFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
				return err
			}
		}},
		{"core request on a channel inbox", "envoy.lostreply.probe", withFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := c.RequestCore(ctx, "envoy.lostreply.probe", nats.NewInbox(), nats.Header{ConnectionProbeHeader: []string{"1"}})
				return err
			}
		}},
		{"forward", contracts.AgentSubject(contracts.NoProject, "ses_lost_forward"), withFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			item := contracts.Envelope{Topic: contracts.AgentSubject(contracts.NoProject, "ses_lost_forward"), Source: "test", DedupeKey: "lost-reply"}
			return func(ctx context.Context) error {
				deadline, _ := ctx.Deadline()
				forward, err := c.StartRequestStoredTo(item.Topic, item, "lost-reply", time.Until(deadline), Keep{})
				if err != nil {
					return err
				}
				_, err = forward.Wait()
				return err
			}
		}},
		{"JetStream API call", "$JS.API.STREAM.INFO.", noFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := c.JS().StreamInfo(Stream, nats.Context(ctx))
				return err
			}
		}},
		{"KV read", "$JS.API.DIRECT.GET.KV_envoy_lost_reply", noFlush, func(t *testing.T, c *Client) func(context.Context) error {
			kv := lostReplyBucket(t, c)
			return func(ctx context.Context) error {
				_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
				return err
			}
		}},
		{"KV write", "$KV.envoy_lost_reply.", noFlush, func(t *testing.T, c *Client) func(context.Context) error {
			kv := lostReplyBucket(t, c)
			return func(ctx context.Context) error {
				_, _, err := BoundedOn(ctx, kv, func() (uint64, error) { return kv.Put("key", []byte("value")) })
				return err
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, hold := heldClient(t)
			requireLostAtTheDrop(t, hold, client, row.prefix, row.flush, row.prepare(t, client))
		})
	}
}

func lostReplyBucket(t *testing.T, c *Client) KeyValue {
	t.Helper()
	js, err := c.Conn.JetStream(nats.MaxWait(ownWait(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), c.Conn, js, &nats.KeyValueConfig{Bucket: "envoy_lost_reply", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return kv
}

// The shared read of the stream's state (SessionConsumers.streamState), which every session
// consumer call waits on, gives up a read whose reply the connection's drop lost at the drop, before
// that read's own deadline (sessionStreamReadWait) fires, and the read made once the connection is
// back is answered: a session registration after a reconnect, which waits on that read before its
// consumer call, no longer waits behind the one the drop cut off (the held-reconnect harness: 7 of
// 30 registrations answered 503 at main).
//
// The control is the same row with the binding taken out, and at main a97cd59397: the read cut off
// waits out its own sessionStreamReadWait (5 s) and answers that deadline's error, not
// ErrRequestLostWithConnection.
func TestAStreamReadTheDropCutOffReleasesTheCallsWaitingOnIt(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	owner, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	requireLostAtTheDrop(t, hold, consumers.client, "$JS.API.STREAM.INFO."+Stream, withFlush, func(ctx context.Context) error {
		_, err := consumers.StreamID(ctx)
		return err
	})
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	testwait.Until(t, "the session consumers' connection to be back (the last read is whether nats.go read it connected)", func() (bool, bool) {
		connected := natsReadsConnected(consumers.client)
		return connected, connected
	})
	var id string
	err = madeAgainOnceBack(ctx, func() (err error) {
		id, err = consumers.StreamID(ctx)
		return err
	})
	if err != nil || id == "" {
		t.Fatalf("the stream read made once the connection was back answered %q, %v; want the stream's id", id, err)
	}
}

// A session consumer's pull whose connection drops ends at the drop with ErrSessionPullReconnected:
// the pull request standing at the server went with the connection, and the relay restarts the
// consumer on the new connection rather than waiting to hear nothing for twice the pull's heartbeat
// (ErrSessionPullStalled). That stall is the pull's own end, so the order is seen through the
// error: ErrSessionPullReconnected, which only the end of the connection's life gives it.
//
// The control is the same row at main a97cd59397: Next goes on waiting for the server that will
// never send on the lost pull, until it stalls at twice sessionPullHeartbeat (30 s).
func TestAPullWhoseConnectionDropsEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	owner, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	waits := newNextWaits()
	consumers.pullClock = waits
	const sessionID = "ses_lost_pull"
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.AgentSubject(contracts.NoProject, sessionID)}, 0)
	if err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}
	pull, err := consumers.Pull(ctx, sessionID, start.Name)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	t.Cleanup(pull.Stop)
	report := watchDropReport(t, consumers.client.Connection())
	answered := make(chan error, 1)
	go func() {
		_, err := pull.Next(context.Background())
		answered <- err
	}()
	server, err := testnats.Connect(t, testnats.URL(t)).JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	testwait.Until(t, "the server to hold the pull request and Next to wait for it", func() (string, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the pull of an empty consumer answered %v before the drop", err)
		default:
		}
		info, err := server.ConsumerInfo(Stream, pull.name)
		if err != nil {
			return fmt.Sprintf("the consumer's info: %v", err), false
		}
		select {
		case <-waits.waiting:
			return fmt.Sprintf("the server holds %d pull requests and Next waits", info.NumWaiting), info.NumWaiting > 0
		default:
			return fmt.Sprintf("the server holds %d pull requests and Next does not wait yet", info.NumWaiting), false
		}
	})
	dropped := time.Now()
	hold.Cut()
	defer hold.Restore()
	err = testwait.Receive(t, "the end of the pull whose connection dropped (want it ended at the drop)", answered)
	answeredAt := time.Now()
	took := answeredAt.Sub(dropped)
	if !errors.Is(err, ErrSessionPullReconnected) {
		t.Fatalf("the pull whose connection dropped ended %s after the drop with %v, want ErrSessionPullReconnected before it stalled", took, err)
	}
	if natsReadsConnected(consumers.client) {
		t.Fatalf("the pull whose connection dropped ended %s after the drop only once the client was connected again, want it ended while the client was disconnected", took)
	}
	t.Logf("the pull whose connection dropped ended %s after the drop and %s after nats.go reported the drop, the client still disconnected: %v", took, report.since(t, answeredAt), err)
}

type nextWaits struct {
	clock.Clock
	waiting chan struct{}
	once    *sync.Once
}

func newNextWaits() nextWaits {
	return nextWaits{Clock: clock.Real(), waiting: make(chan struct{}), once: new(sync.Once)}
}

func (c nextWaits) NewTimer(d time.Duration) clock.Timer {
	return readReported{Timer: c.Clock.NewTimer(d), read: func() { c.once.Do(func() { close(c.waiting) }) }}
}

type readReported struct {
	clock.Timer
	read func()
}

func (r readReported) C() <-chan time.Time {
	r.read()
	return r.Timer.C()
}

type dropReport struct {
	at <-chan time.Time
}

func watchDropReport(t *testing.T, conn *nats.Conn) dropReport {
	t.Helper()
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	at := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			at <- time.Now()
		}
	}()
	return dropReport{at: at}
}

func (r dropReport) since(t *testing.T, answeredAt time.Time) time.Duration {
	t.Helper()
	reported := testwait.Receive(t, "nats.go's report of the connection's drop", r.at)
	return answeredAt.Sub(reported)
}
