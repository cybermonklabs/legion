package bus

import (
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

// heldDrain is a client through a proxy of its own whose connection's lives are followed (lifeOf),
// with the drain of those lives held at the first report of nats.go's it takes until letDrainGo.
// The client waits an hour between its rounds of reconnect attempts, so once the proxy cuts the
// connection nats.go stays RECONNECTING and reports nothing more while the row runs.
type heldDrain struct {
	conn  *nats.Conn
	proxy *testnats.Proxy
	// before is the connection's life when the row began, the life the drop ends.
	before <-chan struct{}
	// taken is closed once the drain has taken its first report and holds it.
	taken      chan struct{}
	letDrainGo func()
}

func newHeldDrain(t *testing.T) *heldDrain {
	t.Helper()
	h := &heldDrain{proxy: testnats.StartProxy(t, testnats.URL(t)), taken: make(chan struct{})}
	client, err := Connect([]string{h.proxy.URL()}, WithName(t.Name()), WithReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	h.conn = client.Connection()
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
