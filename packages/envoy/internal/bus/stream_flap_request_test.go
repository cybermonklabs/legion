package bus

import (
	"bytes"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The other half of the flap TestAFlapRunsTheSecondDisconnectHookAtOnce makes: the second outage
// lands after the reconnect hook's ensure has read the server version, while its first stream
// request is on the wire and unanswered. The hooks ran on nats.go's one callback goroutine, and so
// does every disconnect callback (AddDisconnectHook, the KV caches' among them), so an ensure that
// waited for that request's answer held the second disconnect's callback for the request's whole
// wait (the JetStream context's MaxWait, 10 s) while the connection was already down. The run is
// now off that goroutine (bus.Client.onReconnect, which queueReconnect hands it to) and under a
// context its connection's loss ends (whileConnected).
//
// Seen on the real surface at 3be3907a48: an Envoy listener behind a proxy that dropped its "envoy"
// connection the moment a reconnect completed logged that second disconnect 10 s after the drop,
// beside "envoy nats reconnect hook failed … stall_ms=10004" and "stream request unanswered …
// STREAM.INFO … context deadline exceeded" (in 1 of 3 flaps; in the other 2 the drop beat the
// version read, the case the other test pins). This test makes that order exact with a proxy in
// front of the test server: after the first outage it lets the reconnect through and closes the
// connection when the client's first $JS.API.STREAM request reaches it, unanswered.
//
// The proof is by order. Nothing but the run's own context ends the dropped request within the row
// (flapClientOptions), so a run of the hooks on nats.go's callback goroutine that waits for that
// request's answer holds the goroutine, and the second disconnect's callback queued behind it, for
// the rest of the row: the row's wait for the second disconnect hook, after the drop, gives up
// naming it. Either half of the fix ends that hold by itself: a run off the goroutine leaves it
// free, and a run under whileConnected ends its request at the drop.
func TestAFlapDuringTheEnsuresRequestRunsTheSecondDisconnectHookAtOnce(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, flapClientOptions(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	disconnects := make(chan struct{}, 8)
	client.AddDisconnectHook(func() { disconnects <- struct{}{} })

	proxy.cutAndArm()
	testwait.Receive(t, "the first disconnect hook to run after the first outage", disconnects)
	testwait.Receive(t, "a stream request of the reconnect's ensure to reach the proxy", proxy.dropped)
	testwait.Receive(t, "the second disconnect hook to run once the proxy dropped the ensure's stream request: a run of the reconnect hooks on nats.go's callback goroutine holds that goroutine, and the second disconnect's callback queued behind it, on its unanswered stream request", disconnects)
}

// flapClientOptions are the options of a client a flap row connects through flapProxy, through
// answered: its start sends stream requests the row needs answered before the flap. The row's own
// WithRequestWait(untilGiveUp(t)) comes after answered and wins, since the row needs a request the
// proxy dropped held for longer than the row can run, so that only the run's context ends it; under
// -timeout 0 answered passes no wait, and that is why the row names its own. Its own clock, which
// the stream ensure's read limits and hang guard run on, is a clocktest.Fake nobody moves before the
// test's give-up (WithClock), so within the row only the run's context (whileConnected) ends a
// request the proxy dropped: a run that waits for that request's answer waits for the rest of the
// row. At the give-up movedAtTheGiveUp fails a row still running and moves that clock past every
// bound armed on it, so a start that never ends there ends with its hang guard's error, the give-up
// that answered gives it, and not at the test binary's -timeout. It redials every few milliseconds
// (WithReconnectWait), which no verdict reads, and its keeper's period runs on a clock nobody moves
// (keptOnFake), so no keeper pass sends the stream request the proxy drops.
func flapClientOptions(t *testing.T) []ConnectOption {
	return answered(t,
		WithName(t.Name()), WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))), WithRequestWait(untilGiveUp(t)),
		WithReconnectWait(5*time.Millisecond), keptOnFake(),
	)
}

// flapProxy forwards every connection to upstream. cutAndArm closes every open connection and arms
// the drop: a connection is then forwarded until the client writes a $JS.API.STREAM request, which
// is not forwarded: both sides are closed there, the drop is disarmed and dropped receives. It
// refuses no connection, so each outage lasts until nats.go redials, and no verdict reads how long
// that took.
type flapProxy struct {
	ln       net.Listener
	upstream string
	dropped  chan struct{}

	mu    sync.Mutex
	open  map[net.Conn]net.Conn
	armed bool
}

func newFlapProxy(t *testing.T, upstream string) *flapProxy {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &flapProxy{ln: ln, upstream: upstream, dropped: make(chan struct{}, 1), open: map[net.Conn]net.Conn{}}
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for c, u := range p.open {
			_ = c.Close()
			_ = u.Close()
		}
	})
	go p.accept()
	return p
}

func (p *flapProxy) addr() string { return p.ln.Addr().String() }

func (p *flapProxy) cutAndArm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, u := range p.open {
		_ = c.Close()
		_ = u.Close()
		delete(p.open, c)
	}
	p.armed = true
}

func (p *flapProxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		u, err := net.Dial("tcp", p.upstream)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		p.open[c] = u
		p.mu.Unlock()
		go func() { _, _ = io.Copy(c, u); _ = c.Close() }()
		go p.forward(c, u)
	}
}

func (p *flapProxy) forward(c, u net.Conn) {
	defer func() {
		_ = c.Close()
		_ = u.Close()
		p.mu.Lock()
		delete(p.open, c)
		p.mu.Unlock()
	}()
	buf := make([]byte, 64*1024)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			p.mu.Lock()
			drop := p.armed && (bytes.Contains(chunk, []byte("PUB $JS.API.STREAM.")) || bytes.Contains(chunk, []byte("HPUB $JS.API.STREAM.")))
			if drop {
				p.armed = false
			}
			p.mu.Unlock()
			if drop {
				p.dropped <- struct{}{}
				return
			}
			if _, werr := u.Write(chunk); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
