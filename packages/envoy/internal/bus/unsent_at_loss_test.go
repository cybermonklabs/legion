package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A call that nats.go refuses once it has reported its connection reconnecting is not lost at that
// drop, however late the drain of the connection's lives is to end the life the call took. The row
// holds the drain at nats.go's report of the drop, takes the call's life and nats.go's count of
// accepted publishes with the connection already reading RECONNECTING, as watchedBy does before
// its send, and only then lets the drain end the life.
//
// The control is the life the call took: the drop ends it, so the watch does see a loss.
func TestACallRefusedAfterAReportedDropIsNotLostAtIt(t *testing.T) {
	t.Parallel()
	h := newHeldDrain(t)
	h.cut(t)
	life, before := followedLife(h.conn), h.conn.Stats()
	h.letDrainGo()
	testwait.Receive(t, "control: the drain to end the life the call took", life)

	watch := callWatch(h.conn, life, before, true)
	if !watch.unsentAtLoss() {
		t.Fatal("a call made once nats.go had reported its connection reconnecting is lost at that drop, want its own answer to decide: nats.go refuses it and counts nothing")
	}
	if watch.life == life || !lifeCurrent(watch.life) {
		t.Fatal("the watch of a call the drop cut nothing off follows the ended life, want the connection's next one")
	}
}

// A call whose send nats.go accepted before the drop is lost at it: the server may hold the
// request, and nothing else ends the wait for its answer before its own bound. The row takes the
// call's life and count on the live connection, sends as the call does, and cuts the connection.
//
// The control is the count: nats.go counted the call's send.
func TestACallSentBeforeTheDropIsLostAtIt(t *testing.T) {
	t.Parallel()
	h := newHeldDrain(t)
	life, before := followedLife(h.conn), h.conn.Stats()
	if err := h.conn.Publish("unsent.at.loss", nil); err != nil {
		t.Fatalf("the call's send: %v", err)
	}
	if h.conn.Stats().OutMsgs == before.OutMsgs {
		t.Fatal("control: nats.go did not count the call's send")
	}
	h.cut(t)
	h.letDrainGo()
	testwait.Receive(t, "the drain to end the life the call took", life)

	if watch := callWatch(h.conn, life, before, true); watch.unsentAtLoss() {
		t.Fatal("a call whose send nats.go accepted before the drop is kept past it, want it lost at the drop: its answer may never come")
	}
}

// A call made while nats.go reconnects is not lost at a reconnect attempt that fails after its
// dial, which nats.go reports RECONNECTING again (nats.go@v1.55.0 doReconnect) although it sent
// nothing. The client waits an hour between its rounds of reconnect attempts, so ForceReconnect
// makes the row's one attempt, which the cut proxy accepts and closes.
//
// The control is the attempt: the drain takes its report, after the drop's, and that report ends
// the life the call took once the drop's report had ended the one before.
func TestACallMadeWhileReconnectingIsNotLostAtAFailedAttempt(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := Connect([]string{proxy.URL()}, WithName(t.Name()), WithReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	taken := make(chan struct{}, 8)
	count := func() { taken <- struct{}{} }
	lives := lifeOf(conn)
	lives.reportTaken.Store(&count)
	dropped := lives.current()
	proxy.Cut()
	testwait.Receive(t, "the drop's report to end the connection's life", dropped)
	testwait.Receive(t, "the drain's count of nats.go's report of the drop", taken)
	testwait.Until(t, "nats.go to read the cut connection reconnecting", func() (string, bool) {
		status := conn.Status()
		return status.String(), status == nats.RECONNECTING
	})
	life, before := lifeOf(conn).current(), conn.Stats()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force a reconnect attempt: %v", err)
	}
	testwait.Receive(t, "control: the drain to take nats.go's report of the failed attempt", taken)
	testwait.Receive(t, "control: the failed attempt's report to end the life the call took", life)

	if watch := callWatch(conn, life, before, true); !watch.unsentAtLoss() {
		t.Fatal("a call made while nats.go reconnects is lost at a reconnect attempt that failed, want its own answer to decide: nothing was sent")
	}
}

// A watched call that sent nothing is kept past the end of the life it took, and the watch then
// follows the connection's next life, so the call is lost at the next drop once nats.go accepted
// a send. The call goes through watchedRequest, as a legacy JetStream context's request does, and
// is let go only as the row ends. The row holds nats.go's callbacks, and with them the client's
// event of each drop, so each life's end is the one loss the watch can see (bound's case of the
// life).
//
// The controls: the client's event channel, taken before the drop, is still open when the watch
// keeps the call, and the call is still unanswered when the row drops the connection again.
func TestAWatchedCallThatSentNothingIsKeptPastTheEndOfItsLife(t *testing.T) {
	t.Parallel()
	h := newHeldDrain(t)
	h.letDrainGo()
	holdCallbacks(t, h.conn)
	events := h.client.ConnectionChanged()
	answered, _ := h.heldCall(t, watchedRequestAt(h.conn), func() error { return nil })
	h.proxy.Cut()
	h.awaitKept(t, answered, "the end of the life it took")
	select {
	case <-events:
		t.Fatal("control: the client's event of the drop came with nats.go's callbacks held, so the life's end was not the one loss the watch read")
	default:
	}

	h.proxy.Restore()
	if err := h.conn.ForceReconnect(); err != nil {
		t.Fatalf("redial the restored connection: %v", err)
	}
	testwait.Until(t, "nats.go to accept a send on the connection that came back", func() (error, bool) {
		err := h.conn.Publish("unsent.at.loss", nil)
		return err, err == nil
	})
	select {
	case err := <-answered:
		t.Fatalf("control: the kept call answered %v before the next drop, want it still waiting", err)
	default:
	}
	h.proxy.Cut()
	if err := testwait.Receive(t, "the call's answer at the drop after nats.go accepted a send", answered); !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("a kept call answered %v at a drop after nats.go accepted a send, want ErrRequestLostWithConnection: the watch follows the connection's next life", err)
	}
}

// A watched call that sent nothing is kept past a client's connection event that finds its
// connection lost (bound's case of the event, lostAtEvent), and answers nats.go's refusal of its
// send. The call goes through watchedRequest, as a legacy JetStream context's request does. The
// row holds the drain at nats.go's report of the drop, so the life the call took stays current
// and the event is the one loss the watch can see. Once the watch has kept the call, the call
// sends on the reconnecting connection, which nats.go refuses.
//
// The control is the life the call took: it is still current once the watch has kept the call.
func TestAWatchedCallThatSentNothingIsKeptPastAConnectionEventOfTheDrop(t *testing.T) {
	t.Parallel()
	h := newHeldDrain(t)
	answered, letGo := h.heldCall(t, watchedRequestAt(h.conn), func() error { return h.conn.Publish("unsent.at.loss", nil) })
	h.cut(t)
	h.awaitKept(t, answered, "the client's event of the drop")
	if !lifeCurrent(h.before) {
		t.Fatal("control: the life the call took ended while the drain held nats.go's report of the drop, so the event was not the one loss the watch read")
	}

	letGo()
	if err := testwait.Receive(t, "the answer of the call nats.go refused", answered); !errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("a kept call that nats.go refused answered %v, want nats.go's refusal (nats.ErrReconnectBufExceeded)", err)
	}
}

// A KV call made inside BoundedOn or BoundedOnConnection that nats.go refuses after the drop
// answers that refusal, `bus: NATS is reconnecting`, not the loss: the wrapper's own watch, which
// ends the wrapper's wait, counts nats.go's accepted publishes before the call, as a watched
// request's does (connWatch.unsentAtLoss). The row waits for the wrapper's watch to read the drop
// and keep the call, and only then lets the call make its KV read, while nats.go reconnects.
//
// The control is the wrapper's watch: it reads the drop (lossKept) before the call sends anything.
func TestAKeyValueCallInsideABoundedWaitThatNATSRefusesAfterTheDropFailsByName(t *testing.T) {
	t.Parallel()
	for _, place := range []struct {
		name, bucket string
		send         func(client *Client, kv KeyValue) func(ctx context.Context, call func() error) error
	}{
		{"BoundedOn", "envoy_unsent_bounded_on", func(_ *Client, kv KeyValue) func(context.Context, func() error) error {
			return func(ctx context.Context, call func() error) error {
				_, _, err := BoundedOn(ctx, kv, func() (struct{}, error) { return struct{}{}, call() })
				return err
			}
		}},
		{"BoundedOnConnection", "envoy_unsent_bounded_on_connection", func(client *Client, _ KeyValue) func(context.Context, func() error) error {
			return func(ctx context.Context, call func() error) error {
				_, _, err := BoundedOnConnection(ctx, client, func() (struct{}, error) { return struct{}{}, call() })
				return err
			}
		}},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldDrain(t)
			h.letDrainGo()
			kv := h.bucket(t, place.bucket)
			answered, letGo := h.heldCall(t, place.send(h.client, kv), func() error {
				_, err := kv.Get("key")
				return err
			})
			h.proxy.Cut()
			h.awaitKept(t, answered, "the drop")
			testwait.Until(t, "nats.go to read the cut connection reconnecting", func() (string, bool) {
				status := h.conn.Status()
				return status.String(), status == nats.RECONNECTING
			})

			letGo()
			if err := testwait.Receive(t, "the answer of the KV call nats.go refused", answered); !errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("a KV call inside %s that nats.go refused after the drop answered %v, want ErrReconnecting", place.name, err)
			}
		})
	}
}

func watchedRequestAt(conn *nats.Conn) func(ctx context.Context, call func() error) error {
	return func(ctx context.Context, call func() error) error {
		_, err := watchedRequest(namedRequests{conn: conn}, ctx, func() (struct{}, error) { return struct{}{}, call() })
		return err
	}
}

// heldCall starts send, which makes a call at the place under test on h's connection, and returns
// once the place's wait follows the watch it took beside the call (watchBound): from then on that
// watch sees each loss of the connection. An earlier call's watch taken after its wait ended runs
// no bound, so it cannot stand in for this call's. The call does its work, do, only once letGo has
// run, which the row's end runs too; answered gets send's answer.
func (h *heldDrain) heldCall(t *testing.T, send func(ctx context.Context, call func() error) error, do func() error) (answered <-chan error, letGo func()) {
	t.Helper()
	for _, signal := range []chan struct{}{h.followed, h.kept} {
		select {
		case <-signal:
		default:
		}
	}
	release := make(chan struct{})
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	answers := make(chan error, 1)
	go func() {
		answers <- send(t.Context(), func() error {
			<-release
			return do()
		})
	}()
	select {
	case <-h.followed:
	case err := <-answers:
		t.Fatalf("the call answered %v before its wait followed its watch", err)
	case <-testwait.Context(t).Done():
		t.Fatal("gave up waiting for the call's wait to follow its watch")
	}
	return answers, letGo
}

func (h *heldDrain) awaitKept(t *testing.T, answered <-chan error, loss string) {
	t.Helper()
	select {
	case <-h.kept:
	case err := <-answered:
		t.Fatalf("the watch ended a call that sent nothing at %s (%v), want it kept for its own answer", loss, err)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for the watch to read %s", loss)
	}
}

// bucket opens the bucket named name on h's connection, as the listener opens its buckets
// (lostReplyBucket).
func (h *heldDrain) bucket(t *testing.T, name string) KeyValue {
	t.Helper()
	js, err := h.conn.JetStream(nats.MaxWait(ownWait(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), h.conn, js, &nats.KeyValueConfig{Bucket: name, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return kv
}

// signalTo is a hook that runs on the goroutine of a watch or a wait, so it never blocks it.
func signalTo(ch chan struct{}) func() {
	return func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// heldDrain is a client through a proxy of its own whose connection's lives are followed (lifeOf),
// with the drain of those lives held at the first report of nats.go's it takes until letDrainGo.
// The client waits an hour between its rounds of reconnect attempts, so once the proxy cuts the
// connection nats.go stays RECONNECTING and reports nothing more while the row runs. Its read of
// the stream's subjects comes once an hour too, so once the client has started no request of its
// own begins a wait (watchBound) or keeps a call past a loss (lossKept) while the row runs.
type heldDrain struct {
	client *Client
	conn   *nats.Conn
	proxy  *testnats.Proxy
	// before is the connection's life when the row began, the life the drop ends.
	before <-chan struct{}
	// taken is closed once the drain has taken its first report and holds it.
	taken      chan struct{}
	letDrainGo func()
	// followed and kept get a value, when none waits there, as a wait begins to follow a watch
	// (watchBound) and as a watch keeps its call past a loss (lossKept).
	followed, kept chan struct{}
}

func newHeldDrain(t *testing.T) *heldDrain {
	t.Helper()
	h := &heldDrain{proxy: testnats.StartProxy(t, testnats.URL(t)), taken: make(chan struct{}), followed: make(chan struct{}, 1), kept: make(chan struct{}, 1)}
	client, err := Connect([]string{h.proxy.URL()}, WithName(t.Name()), WithReconnectWait(time.Hour), WithStreamSubjectsRefresh(time.Hour), clientOption(func(o *connectOpts) {
		o.watchBound, o.lossKept = signalTo(h.followed), signalTo(h.kept)
	}))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	h.client, h.conn = client, client.Connection()
	life := lifeOf(h.conn)
	h.before = life.current()
	release := make(chan struct{})
	h.letDrainGo = sync.OnceFunc(func() { close(release) })
	// The cleanup runs before the client's close, whose report the drain must take.
	t.Cleanup(h.letDrainGo)
	var first sync.Once
	hold := func() {
		first.Do(func() {
			close(h.taken)
			<-release
		})
	}
	life.reportTaken.Store(&hold)
	return h
}

// cut drops the connection and returns once the drain holds nats.go's report of the drop and
// nats.go reads the connection RECONNECTING, with the life the drop ends still current.
func (h *heldDrain) cut(t *testing.T) {
	t.Helper()
	h.proxy.Cut()
	testwait.Receive(t, "the drain to take nats.go's report of the drop", h.taken)
	testwait.Until(t, "nats.go to read the cut connection reconnecting", func() (string, bool) {
		status := h.conn.Status()
		return status.String(), status == nats.RECONNECTING
	})
	if !lifeCurrent(h.before) {
		t.Fatal("control: the life the drop ends ended while the drain held nats.go's report of the drop")
	}
}
