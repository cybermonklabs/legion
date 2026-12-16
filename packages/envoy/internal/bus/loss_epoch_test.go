package bus

import (
	"errors"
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

// watchRig is a client of a row's own, connected through a proxy of its own, so the row drops its
// connection alone. It waits an hour between rounds of reconnect attempts (WithReconnectWait), so
// once its connection drops no attempt, and no report of one, comes while the row runs. The watch
// beside the first generic watched call the row arms it for (armNextWatch) waits before it reads
// the connection until the row lets it go (releaseWatch).
type watchRig struct {
	client *Client
	conn   *nats.Conn
	proxy  *testnats.Proxy

	armed        atomic.Bool
	reached      chan struct{}
	release      chan struct{}
	releaseWatch func()
}

func newWatchRig(t *testing.T) *watchRig {
	t.Helper()
	rig := &watchRig{proxy: testnats.StartProxy(t, testnats.URL(t)), reached: make(chan struct{}), release: make(chan struct{})}
	rig.releaseWatch = sync.OnceFunc(func() { close(rig.release) })
	begins := func() {
		if rig.armed.CompareAndSwap(true, false) {
			close(rig.reached)
			<-rig.release
		}
	}
	client, err := Connect([]string{rig.proxy.URL()}, answered(t, WithName(t.Name()), WithReconnectWait(time.Hour), withBesideWatchBegins(begins))...)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	t.Cleanup(rig.releaseWatch)
	rig.client, rig.conn = client, client.Connection()
	return rig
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
	rig := newWatchRig(t)
	followed := lifeOf(rig.conn)
	life := followed.current()
	taken, release := make(chan struct{}), make(chan struct{})
	tookReport, releaseDrain := sync.OnceFunc(func() { close(taken) }), sync.OnceFunc(func() { close(release) })
	hold := func() {
		tookReport()
		<-release
	}
	followed.reportTaken.Store(&hold)
	t.Cleanup(func() {
		followed.reportTaken.Store(nil)
		releaseDrain()
	})

	rig.proxy.Cut()
	testwait.Receive(t, "the drain to take nats.go's report of the drop, held before it ends the life", taken)
	if status := rig.conn.Status(); status != nats.RECONNECTING {
		t.Fatalf("the connection read %v once the drain took the drop's report, want %v", status, nats.RECONNECTING)
	}
	if !lifeCurrent(life) {
		t.Fatal("precondition: the life ended while the drain was held")
	}

	gate := make(chan struct{})
	openGate := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(openGate)
	answers := rig.lookUp(t, gate)
	releaseDrain()
	testwait.Receive(t, "the drain to end the life the lookup took", life)
	rig.releaseWatch()
	requireRefusedOnceMade(t, answers, openGate)
}
