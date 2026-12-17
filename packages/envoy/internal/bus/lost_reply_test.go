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

// What these rows decide is an order, not a time: a request whose reply the connection's drop
// lost fails at the drop, while the client is still disconnected and before its own deadline
// fires, where nats.go alone leaves it to fail at that deadline (processOpErr clears no pending
// request). The hold cuts the connection and refuses every reconnect (testnats.ReplyHold.Cut) until
// the row has its answer, so a request that fails only at the reconnect cannot pass. A row gives
// its request a deadline of its own that ends just short of the test binary's (ownWait), and sees
// the order through the error, that deadline and the connection: the answer is
// ErrRequestLostWithConnection, which connWatch.bound gives only to a request whose own context is
// still running; the request's own context has not fired when it comes; and the client is not
// connected when it comes. Every wait is bounded by the test's deadline alone (testwait's give-up).
// So a loaded or starved box can make a row slow, never fail it; a request that waits for its own
// deadline, or for the reconnect, fails it. Each row logs its answer's time after the cut and after
// nats.go's own report of the drop (dropReport), for a check that bounds the bus's part; the rows
// themselves bound neither.

// ownWaitSpare is what the deadline a row gives the request it holds (ownWait) leaves of the test
// binary's deadline: testwait.Margin, the span before that deadline at which every wait of the row
// gives up, and five seconds more. So the request's own deadline, the binary's deadline less Margin
// and 5 s, comes 5 s before the row's give-up, the binary's deadline less Margin, whatever Margin
// is: the order holds by construction.
const ownWaitSpare = testwait.Margin + 5*time.Second

// ownWait is the deadline a row gives the request it holds: what the test binary's deadline leaves
// less ownWaitSpare (testwait.Remaining), so the request's own deadline fires, and fails the row
// with its own error, five seconds before the row's wait for it gives up.
func ownWait(t *testing.T) time.Duration { return testwait.Remaining(t, ownWaitSpare) }

// heldClient is a client of its own on a server of its own, connected through a hold
// (testnats.ReplyHold), owning the stream so the stream's requests have a stream to answer for.
// While the test's give-up is still ahead, its request wait (WithRequestWait) and start hang guard
// are the time left to that give-up (answered); each request a row holds carries the row's own
// deadline (ownWait).
func heldClient(t *testing.T) (*Client, *testnats.ReplyHold) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return client, hold
}

// flushes says whether a request sends a flush behind its publish (publishConfirmed) and so is
// waiting for its reply only once that flush's PONG has reached it (testnats.HeldReplies.Flushed),
// or sends none and is waiting from the moment its reply is withheld.
type flushes bool

const (
	withFlush flushes = true
	noFlush   flushes = false
)

// requireLostAtTheDrop holds the replies to the requests on prefix, runs send with a context of
// the request's own (ownWait), waits until the hold has withheld its reply and, for a request that
// flushes, forwarded that flush's PONG, so the request is past its publish and its flush and
// waiting for its reply, then cuts the connection (testnats.ReplyHold.Cut). It requires send to
// fail with ErrRequestLostWithConnection while its own context is still running and while nats.go
// still reads client's connection down (natsReadsConnected), and only then restores the hold, so the
// client reconnects for what the row does next. It logs the answer's time after the cut and after
// nats.go's own report of the drop (dropReport). Every wait is bounded by the test's deadline
// alone.
func requireLostAtTheDrop(t *testing.T, hold *testnats.ReplyHold, client *Client, prefix string, flush flushes, send func(ctx context.Context) error) {
	t.Helper()
	report := watchDropReport(t, client.Connection())
	// No shared wait: own is the request's own deadline, which the row proves unspent at the answer.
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
	// nats.go's own status: client.Connected's flag moves only on the connection's callbacks, which
	// can run after a loss answered at nats.go's report of the drop (natsReadsConnected).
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

// natsReadsConnected reports whether nats.go reads client's connection connected now: the check a
// row makes that the client is still disconnected when its request or pull answers the loss, and
// the wait a row makes for the connection to be back once the hold is restored. It reads nats.go's
// own status rather than client.Connected, whose flag only the connection's callbacks move
// (noteConnection), on nats.go's callback goroutine and after nats.go's report of the drop: a
// request answers the loss at that report (connWatch.life), so the disconnect callback can run
// after the answer, and Connected would still read the connection up although nothing has
// reconnected it; a wait on Connected for the connection to be back can end there, before nats.go
// has reconnected anything. The read waits for nats.go's connection lock no longer than one
// reconnect attempt: one the cut hold refuses, or the handshake through the restored one.
func natsReadsConnected(client *Client) bool {
	return client.Connection().Status() == nats.CONNECTED
}

// madeAgainOnceBack makes call, and makes it again each time it answers a loss that sent nothing
// (RequestUnsent) and the connection is back within ctx (Reconnected), as a caller that holds
// nothing across that wait does, and returns the last answer. A call a row makes once nats.go reads
// the connection back can still read it down, on a loaded machine: the client reads it within
// ConnLockWait (connForRequest), and a read that waits longer for nats.go's connection lock reads
// down.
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
		// prepare makes what the row's request needs before anything is held, and returns the
		// request, which it makes under the context it is given, its own.
		prepare func(*testing.T, *Client) func(context.Context) error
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
		// An agent subject, which the stream stores, so the withheld reply is the stream's
		// acknowledgement of the forward.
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

// lostReplyBucket opens the bucket the KV rows hold their requests on, on c's connection, as the
// listener opens its buckets (EnsureKeyValue through a JetStream context of the connection with a
// MaxWait of its own, as session.OpenSessionRegistry opens the session bucket). The handle's calls
// take no context, so their own deadline is that context's MaxWait, which is the row's (ownWait),
// and a row that bounds a call by the loss of its connection makes it through BoundedOn. The open
// itself waits to the test's give-up (testwait.Context).
func lostReplyBucket(t *testing.T, c *Client) KeyValue {
	t.Helper()
	js, err := c.Conn.JetStream(nats.MaxWait(ownWait(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(testwait.Context(t), c.Conn, js, &nats.KeyValueConfig{Bucket: "envoy_lost_reply", Storage: nats.MemoryStorage})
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
	owner, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	requireLostAtTheDrop(t, hold, consumers.client, "$JS.API.STREAM.INFO."+Stream, withFlush, func(ctx context.Context) error {
		_, err := consumers.StreamID(ctx)
		return err
	})
	ctx := testwait.Context(t)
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
	owner, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	waits := newNextWaits()
	consumers.pullClock = waits
	const sessionID = "ses_lost_pull"
	ctx := testwait.Context(t)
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
		// No shared wait: Next's own end, the drop or its stall, is what the row's error tells apart.
		_, err := pull.Next(context.Background())
		answered <- err
	}()
	// The pull request is out and the stream holds nothing for it: Next waits. The row waits for
	// both, read rather than slept for: the server holds the pull request (the consumer's waiting
	// requests, read on a connection of the row's own), and Next is in its wait for the server
	// (nextWaits).
	server, err := testnats.Connect(t, testnats.URL(t)).JetStream(testnats.MaxWait(t))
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
	// nats.go's own status: client.Connected's flag moves only on the connection's callbacks, which
	// can run after a loss answered at nats.go's report of the drop (natsReadsConnected).
	if natsReadsConnected(consumers.client) {
		t.Fatalf("the pull whose connection dropped ended %s after the drop only once the client was connected again, want it ended while the client was disconnected", took)
	}
	t.Logf("the pull whose connection dropped ended %s after the drop and %s after nats.go reported the drop, the client still disconnected: %v", took, report.since(t, answeredAt), err)
}

// nextWaits is the pull clock (SessionConsumers.pullClock) of a row that must see its pull's Next
// waiting for the server: the real clock, but each timer it arms closes waiting the first time its
// channel is read. Next arms its stall's timer on its pull's clock and reads that timer's channel as
// its select begins to wait (SessionPull.take), so the close says Next is in that wait. The timers
// are the real clock's, so a pull that hears nothing still stalls at twice its heartbeat.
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

// readReported is a timer that calls read each time its channel is read.
type readReported struct {
	clock.Timer
	read func()
}

func (r readReported) C() <-chan time.Time {
	r.read()
	return r.Timer.C()
}

// dropReport is when nats.go reported a connection's drop to a status listener the row registered
// before the cut (watchDropReport), as a goroutine parked on that listener reads it. A row logs its
// answer's time after that report as well as after the cut: nats.go reports the drop as its read
// loop sees the close, which is where the bus can first act on it, and a close packet the loopback
// lost reaches that read loop only at TCP's retransmit, 200 ms or more after the cut. The time
// after the report leaves that delivery out and counts the bus's own part.
type dropReport struct {
	at <-chan time.Time
}

// watchDropReport registers a status listener on conn and starts the goroutine that stamps its
// first report of a drop (reconnecting, disconnected or closed). The listener is removed at the
// test's end.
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

// since is how long after nats.go's report of the drop answeredAt was, negative when the answer's
// goroutine was read first. It fails the test when nats.go reported no drop by the test's deadline.
func (r dropReport) since(t *testing.T, answeredAt time.Time) time.Duration {
	t.Helper()
	reported := testwait.Receive(t, "nats.go's report of the connection's drop", r.at)
	return answeredAt.Sub(reported)
}
