package bus

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file read how a generic watched call (watchedBy) answers when its connection
// drops around it, in the orders a late goroutine gives: the watch beside the call reads the
// connection only after the call began, and nats.go's report of a drop ends the life a call took
// (connLife.drain) only after another reader has seen the connection reconnecting.

// lossEpochBucket is the KV bucket the rows look up. No row's lookup reaches the server.
const lossEpochBucket = "LOSS_EPOCH"

// lossWindow is how long a row waits, its call still held, for an answer that must not come: a
// watch that follows a life or an epoch that has already ended answers the loss as soon as it is
// taken, which takes far less.
const lossWindow = 2 * time.Second

// withBesideWatchBegins sets the client's besideWatchBegins hook.
func withBesideWatchBegins(begins func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.besideWatchBegins = begins })
}

// gatedLookups is a legacy JetStream context whose bucket lookup waits until gate closes before
// nats.go makes it: a call that answers after the watch beside it was taken, as a call whose
// goroutine runs late does.
type gatedLookups struct {
	nats.JetStreamContext
	gate <-chan struct{}
}

func (g gatedLookups) KeyValue(bucket string) (nats.KeyValue, error) {
	<-g.gate
	return g.JetStreamContext.KeyValue(bucket)
}

// watchRig is a client of a row's own, connected to url, a proxy or a relay of the row's own, so
// the row drops its connection alone. It waits an hour between rounds of reconnect attempts
// (WithReconnectWait), so once its connection drops no attempt, and no report of one, comes while
// the row runs. The watch beside the first generic watched call the row arms it for
// (armNextWatch) waits before it reads the connection until the row lets it go (releaseWatch).
type watchRig struct {
	client *Client
	conn   *nats.Conn

	armed        atomic.Bool
	reached      chan struct{}
	release      chan struct{}
	releaseWatch func()
}

func newWatchRig(t *testing.T, url string) *watchRig {
	t.Helper()
	rig := &watchRig{reached: make(chan struct{}), release: make(chan struct{})}
	rig.releaseWatch = sync.OnceFunc(func() { close(rig.release) })
	begins := func() {
		if rig.armed.CompareAndSwap(true, false) {
			close(rig.reached)
			<-rig.release
		}
	}
	client, err := Connect([]string{url}, answered(t, WithName(t.Name()), WithReconnectWait(time.Hour), withBesideWatchBegins(begins))...)
	if err != nil {
		t.Fatalf("connect to %s: %v", url, err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	t.Cleanup(rig.releaseWatch)
	rig.client, rig.conn = client, client.Connection()
	return rig
}

// awaitStatus waits until the rig's connection reads want (nats.Conn.Status, which waits for
// nats.go's connection lock, so a drop's close of its socket has been made by then).
func (r *watchRig) awaitStatus(t *testing.T, want nats.Status, what string) {
	t.Helper()
	testwait.Until(t, what, func() (nats.Status, bool) {
		status := r.conn.Status()
		return status, status == want
	})
}

// armNextWatch has the watch beside the next generic watched call of the client wait before it
// reads the connection.
func (r *watchRig) armNextWatch() { r.armed.Store(true) }

// awaitWatchHeld waits until the armed watch is held before its read of the connection.
func (r *watchRig) awaitWatchHeld(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the watch beside the call to begin, held before it reads the connection", r.reached)
}

// lookUp starts a bucket lookup on the rig's connection through a legacy JetStream context of the
// bus's (namedRequests) whose nats.go lookup waits until gate closes, and returns once the watch
// beside it is held before its read of the connection, with the channel its answer comes on.
func (r *watchRig) lookUp(t *testing.T, gate <-chan struct{}) <-chan error {
	t.Helper()
	raw, err := r.conn.JetStream()
	if err != nil {
		t.Fatalf("build the connection's JetStream context: %v", err)
	}
	js := namedRequests{JetStreamContext: gatedLookups{JetStreamContext: raw, gate: gate}, conn: r.conn}
	r.armNextWatch()
	answers := make(chan error, 1)
	go func() {
		_, err := js.KeyValue(lossEpochBucket)
		answers <- err
	}()
	r.awaitWatchHeld(t)
	return answers
}

// requireRefusedOnceMade requires the lookup whose answers come on answers, and whose nats.go
// lookup waits on the gate openGate opens, to answer nothing within lossWindow while it is held,
// and nats.go's refusal of a call made while it reconnects, named ErrReconnecting, once it is made.
func requireRefusedOnceMade(t *testing.T, answers <-chan error, openGate func()) {
	t.Helper()
	select {
	case got := <-answers:
		t.Fatalf("the lookup made while its connection was down answered %v before nats.go made it; want nats.go's refusal, named %v, once it is made: nothing of it was sent", got, ErrReconnecting)
	case <-time.After(lossWindow):
	}
	openGate()
	got := testwait.Receive(t, "the lookup's answer once nats.go makes it", answers)
	if errors.Is(got, ErrRequestLostWithConnection) || !errors.Is(got, ErrReconnecting) {
		t.Fatalf("the lookup made while its connection was down answered %v; want nats.go's refusal, named %v: nothing of it was sent", got, ErrReconnecting)
	}
}

// A bucket lookup made after its connection dropped answers nats.go's refusal, named
// ErrReconnecting, when the connection's life ends only after the call took it and before the
// watch beside the call reads the connection down. nats.go refuses a lookup while it reconnects
// before it sends anything (it reads no server version then), so nothing of the call was sent. The
// life ends when the drain of nats.go's status reports takes the drop's report (connLife.drain),
// which can come after another reader has seen the connection reconnecting: the known-session
// store's open (internal/session, TestAKnownBucketOpenWhileNATSReconnectsFailsByName) once answered
// `bus: a JetStream call: bus: the request was lost with its NATS connection` in CI that way.
//
// The row follows the connection, as a client that has made a watched call does (lifeOf), and
// holds the drain once it has taken nats.go's report of the drop (reportTaken), so the life is
// still current when the lookup takes it. It holds the watch beside the lookup before its read of
// the connection, lets the drain end the life, and then lets the watch go. The lookup's nats.go
// call waits on a gate the row opens only after lossWindow, so a watch that takes the ended life
// for the call's loss answers first.
func TestALookupMadeAfterTheDropAnswersTheRefusalThoughItsLifeEndsLate(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	rig := newWatchRig(t, proxy.URL())
	followed := lifeOf(rig.conn)
	life := followed.current()
	taken, releaseDrain := holdDrain(t, followed)

	proxy.Cut()
	testwait.Receive(t, "the drain to take nats.go's report of the drop, held before it ends the life", taken)
	if status := rig.conn.Status(); status != nats.RECONNECTING {
		t.Fatalf("the connection read %v once the drain took the drop's report, want %v", status, nats.RECONNECTING)
	}
	if !lifeCurrent(life) {
		t.Fatal("precondition: the life ended while the drain was held")
	}

	gate, openGate := newGate(t)
	answers := rig.lookUp(t, gate)
	releaseDrain()
	testwait.Receive(t, "the drain to end the life the lookup took", life)
	rig.releaseWatch()
	requireRefusedOnceMade(t, answers, openGate)
}

// newGate is a gate a row opens once (open), which the test's end opens if the row did not.
func newGate(t *testing.T) (gate <-chan struct{}, open func()) {
	ch := make(chan struct{})
	open = sync.OnceFunc(func() { close(ch) })
	t.Cleanup(open)
	return ch, open
}

// holdDrain holds the drain of followed's reports (connLife.drain) each time it has taken a report
// of nats.go's, before it ends the life at it (reportTaken), until release; taken closes when it
// first does. The test's end releases it.
func holdDrain(t *testing.T, followed *connLife) (taken <-chan struct{}, release func()) {
	took, released := make(chan struct{}), make(chan struct{})
	tookOnce := sync.OnceFunc(func() { close(took) })
	release = sync.OnceFunc(func() { close(released) })
	hold := func() {
		tookOnce()
		<-released
	}
	followed.reportTaken.Store(&hold)
	t.Cleanup(func() {
		followed.reportTaken.Store(nil)
		release()
	})
	return took, release
}

// lostWithin is the own deadline of a call a row requires to be lost with its connection: the
// loss comes at once once the watch beside the call is taken, far inside it.
const lostWithin = 10 * time.Second

// requireLostInFlight requires the call whose answer comes on answers, made under ctx, to answer
// ErrRequestLostWithConnection while ctx is live and conn is still reconnecting.
func requireLostInFlight(t *testing.T, ctx context.Context, answers <-chan error, conn *nats.Conn) {
	t.Helper()
	var got error
	select {
	case got = <-answers:
	case <-ctx.Done():
		got = testwait.Receive(t, "the call's answer once its own deadline ended", answers)
		t.Fatalf("the call answered nothing until its own deadline ended (%v); want %v as soon as its watch read the connection down: the connection dropped after the call began", got, ErrRequestLostWithConnection)
	}
	if ctx.Err() != nil || !errors.Is(got, ErrRequestLostWithConnection) {
		t.Fatalf("the call answered %v (its own deadline ended: %t); want %v, its deadline live", got, ctx.Err() != nil, ErrRequestLostWithConnection)
	}
	if status := conn.Status(); status != nats.RECONNECTING {
		t.Fatalf("the connection read %v once the call answered, want %v: the loss must come while it is still down", status, nats.RECONNECTING)
	}
}

// A request whose connection drops after it was sent, and whose watch reads the connection only
// once nats.go reports it reconnecting, is lost with the connection: it answers
// ErrRequestLostWithConnection at once rather than waiting out its own deadline. The server may
// have taken it, and its reply would come on a socket nothing reads.
//
// The row follows the connection first, as a client that has made a watched call does (lifeOf),
// and sends a stream read through a relay that never passes it to the server
// (testnats.UnansweredRelay), the watch beside the read held before its read of the connection.
// Once the relay has counted the read's send, the row cuts the link, waits for the connection to
// read RECONNECTING and for the life the read took to end, and lets the watch go.
func TestARequestWhoseConnectionDropsAfterItsSendIsLostThoughItsWatchReadsItDown(t *testing.T) {
	t.Parallel()
	const stream = "LOSS_EPOCH_SENT"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+stream)
	rig := newWatchRig(t, relay.URL())
	life := lifeOf(rig.conn).current()
	ctx, cancel := context.WithTimeout(context.Background(), lostWithin)
	t.Cleanup(cancel)

	relay.Arm(1)
	rig.armNextWatch()
	answers := make(chan error, 1)
	go func() {
		_, err := rig.client.JS().StreamInfo(stream, nats.Context(ctx))
		answers <- err
	}()
	rig.awaitWatchHeld(t)
	testwait.Until(t, "the relay to count the stream read's send", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	relay.Drop()
	rig.awaitStatus(t, nats.RECONNECTING, "the connection to read the cut link")
	testwait.Receive(t, "the end of the life the stream read took", life)
	rig.releaseWatch()
	requireLostInFlight(t, ctx, answers, rig.conn)
}

// errShortWrite is the error of a write the row makes short (socketWriteShort): the write of a
// socket that broke part way, which nats.go answers by closing that socket while it keeps it as its
// connection's socket (natsWriter.flush, nats.go v1.55.0:2392-2394).
var errShortWrite = errors.New("bus test: the socket broke part way through the write")

// A request nats.go takes into the buffer of a socket it has already closed, and that the
// connection's read loop then retires, is lost with the connection at the retirement, while the
// connection is still down. nats.go closes a socket whose write broke part way and keeps it as its
// connection's socket, reporting nothing (natsWriter.flush, nats.go v1.55.0:2392-2394): it goes on
// taking sends into its buffer, which nothing will write, until the read loop's processOpErr
// reports RECONNECTING and closes the same socket again (:3659-3667).
//
// The row makes one write of the established socket short (socketWriteShort), and holds the read
// loop's failed read before nats.go sees the error (socketReadFails), so processOpErr cannot run.
// While held it starts a stream read, the watch beside it held before its read of the connection,
// and waits until nats.go has taken the read into its buffer (Stats().OutMsgs). It lets the read
// loop go and waits for RECONNECTING. It holds the drain of nats.go's status reports once it has
// taken that report, before it ends the life the read took (reportTaken), and lets the watch go:
// the watch reads the connection down while that life is still current, as when the drain runs
// late, so the loss can come only from the socket's closes. The row picks out the sockets of its
// own proxy.
func TestARequestTakenIntoAClosedSocketsBufferIsLostAtItsRetirement(t *testing.T) {
	// Not parallel: it sets socketWriteShort and socketReadFails, which every socket the bus dials reads.
	const stream = "LOSS_EPOCH_RETIRED"
	proxy := testnats.StartProxy(t, testnats.URL(t))
	proxied, err := url.Parse(proxy.URL())
	if err != nil {
		t.Fatalf("read the proxy's URL: %v", err)
	}
	rig := newWatchRig(t, proxy.URL())
	followed := lifeOf(rig.conn)
	life := followed.current()
	drainHeld, _ := holdDrain(t, followed)

	ours := func(c *severableConn) bool { return c.RemoteAddr().String() == proxied.Host }
	var writeArmed atomic.Bool
	var short atomic.Pointer[severableConn]
	written, readHeld := make(chan struct{}), make(chan struct{})
	readGate, releaseRead := newGate(t)
	var heldOnce sync.Once
	shortWrite := func(c *severableConn, b []byte) (int, bool, error) {
		if !ours(c) || !writeArmed.CompareAndSwap(true, false) {
			return 0, false, nil
		}
		short.Store(c)
		close(written)
		return max(1, len(b)/2), true, errShortWrite
	}
	readFails := func(c *severableConn) {
		if c != short.Load() {
			return
		}
		held := false
		heldOnce.Do(func() { held = true })
		if held {
			close(readHeld)
			<-readGate
		}
	}
	socketWriteShort.Store(&shortWrite)
	socketReadFails.Store(&readFails)
	t.Cleanup(func() {
		socketWriteShort.Store(nil)
		socketReadFails.Store(nil)
		releaseRead()
	})

	writeArmed.Store(true)
	if err := rig.conn.Publish("loss.epoch.short", []byte("short")); err != nil {
		t.Fatalf("publish the write the seam makes short: %v", err)
	}
	testwait.Receive(t, "the established socket's write the seam makes short", written)
	testwait.Receive(t, "the read loop's failed read of the socket nats.go closed at the short write, held before nats.go sees it", readHeld)

	ctx, cancel := context.WithTimeout(context.Background(), lostWithin)
	t.Cleanup(cancel)
	sent := rig.conn.Stats().OutMsgs
	rig.armNextWatch()
	answers := make(chan error, 1)
	go func() {
		_, err := rig.client.JS().StreamInfo(stream, nats.Context(ctx))
		answers <- err
	}()
	rig.awaitWatchHeld(t)
	if taken := testwait.Until(t, "nats.go to take the stream read into the closed socket's buffer (Stats().OutMsgs)", func() (uint64, bool) {
		got := rig.conn.Stats().OutMsgs
		return got, got > sent
	}); taken != sent+1 {
		t.Fatalf("nats.go counted %d messages sent once the stream read was taken, want %d: one, the read's", taken, sent+1)
	}

	releaseRead()
	rig.awaitStatus(t, nats.RECONNECTING, "the read loop to retire the socket and report RECONNECTING")
	testwait.Receive(t, "the drain to take the retirement's report, held before it ends the life", drainHeld)
	if !lifeCurrent(life) {
		t.Fatal("precondition: the life the read took ended while the drain was held")
	}
	rig.releaseWatch()
	requireLostInFlight(t, ctx, answers, rig.conn)
}

// The credential probe's own connection, which natscred's probe dials where the client's
// connection connects, through the bus's dialer, and then closes, ends no call of the client: it
// dials through the dialer's probe view (ForProbe), whose sockets' closes move nothing a call
// follows. The row cuts the client's link, waits for the connection to read RECONNECTING, and
// restores the link, so the server is reachable for a probe while nats.go waits out its hour before
// the next attempt. A bucket lookup begins, the watch beside it held before its read of the
// connection; a connection dialed through the probe view connects and closes; then the watch reads
// the connection down. The lookup must answer nothing while it is held and nats.go's refusal once
// it is made, as a lookup beside no probe does.
func TestAProbeConnectionsCloseEndsNoCallOfTheClient(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	rig := newWatchRig(t, proxy.URL())
	viewed, ok := rig.conn.Opts.CustomDialer.(interface{ ForProbe() nats.CustomDialer })
	if !ok {
		t.Fatalf("the client's connection dials through a %T, which has no probe view (ForProbe) for the credential probe to dial through", rig.conn.Opts.CustomDialer)
	}
	proxy.Cut()
	rig.awaitStatus(t, nats.RECONNECTING, "the connection to read the cut link")
	proxy.Restore()

	gate, openGate := newGate(t)
	answers := rig.lookUp(t, gate)
	probed, err := nats.Connect(proxy.URL(), nats.SetCustomDialer(viewed.ForProbe()), nats.NoReconnect())
	if err != nil {
		t.Fatalf("connect through the probe view: %v", err)
	}
	probed.Close()
	rig.releaseWatch()
	requireRefusedOnceMade(t, answers, openGate)
}
