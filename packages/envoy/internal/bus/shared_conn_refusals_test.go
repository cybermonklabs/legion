package bus

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stallBudget   = 300 * time.Millisecond
	connectBudget = 3 * time.Second
	definiteSlack = 5 * time.Second
)

type definiteOutcome struct {
	reply *nats.Msg
	err   error
	took  time.Duration
}

func definiteWithin(t *testing.T, budget time.Duration, dial DefiniteDial, call func(context.Context, *nats.Conn) (*nats.Msg, error)) definiteOutcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), budget)
	t.Cleanup(cancel)
	done := make(chan definiteOutcome, 1)
	began := time.Now()
	go func() {
		reply, err := DefiniteOn(ctx, dial, call)
		done <- definiteOutcome{reply: reply, err: err, took: time.Since(began)}
	}()
	select {
	case got := <-done:
		return got
	case <-time.After(budget + definiteSlack):
		t.Fatalf("DefiniteOn had not returned %s after it began, %s past the end of its context", time.Since(began).Round(time.Millisecond), definiteSlack)
		return definiteOutcome{}
	}
}

func askFor(subject string) func(context.Context, *nats.Conn) (*nats.Msg, error) {
	return func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return AskDefinitely(ctx, nc, &nats.Msg{Subject: subject})
	}
}

func closedWithin(t *testing.T, what string, conn net.Conn) {
	t.Helper()
	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, conn)
		if err == nil {
			err = io.EOF
		}
		ended <- err
	}()
	testwait.Receive(t, what+" to close", ended)
}

type stalledDialer struct {
	release chan struct{}
	dialed  chan net.Conn
	ended   chan struct{}
	end     func()
}

func newStalledDialer() *stalledDialer {
	d := &stalledDialer{release: make(chan struct{}), dialed: make(chan net.Conn, 4), ended: make(chan struct{})}
	d.end = sync.OnceFunc(func() { close(d.ended) })
	return d
}

func (d *stalledDialer) Dial(string, string) (net.Conn, error) {
	<-d.release
	near, far := net.Pipe()
	d.dialed <- far
	return near, nil
}

type stalledContextDialer struct{ *stalledDialer }

func (d stalledContextDialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	<-ctx.Done()
	d.end()
	return nil, ctx.Err()
}

// TestADefiniteDialThatStallsEndsWithItsContext gives DialWith a dialer that never returns while
// DefiniteOn's context lives. DefiniteOn must return ErrNoDefiniteAnswer when its context ends, and a
// socket that the dialer gives after that must close. It catches a dial that waits for its dialer
// past the caller's deadline, or leaves the socket of a late dial open.
func TestADefiniteDialThatStallsEndsWithItsContext(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	t.Run("a dialer with no DialContext", func(t *testing.T) {
		t.Parallel()
		dialer := newStalledDialer()
		release := sync.OnceFunc(func() { close(dialer.release) })
		t.Cleanup(release)
		got := definiteWithin(t, stallBudget, DialWith(url, nats.SetCustomDialer(dialer)), askFor("definite.stalled"))
		if !errors.Is(got.err, ErrNoDefiniteAnswer) {
			t.Fatalf("the stalled dial answered %v, want ErrNoDefiniteAnswer", got.err)
		}
		release()
		closedWithin(t, "the socket that the dialer gave after the dial ended", testwait.Receive(t, "the late socket", dialer.dialed))
	})
	t.Run("a dialer with DialContext", func(t *testing.T) {
		t.Parallel()
		dialer := stalledContextDialer{newStalledDialer()}
		t.Cleanup(sync.OnceFunc(func() { close(dialer.release) }))
		got := definiteWithin(t, stallBudget, DialWith(url, nats.SetCustomDialer(dialer)), askFor("definite.stalled"))
		if !errors.Is(got.err, ErrNoDefiniteAnswer) {
			t.Fatalf("the stalled dial answered %v, want ErrNoDefiniteAnswer", got.err)
		}
		testwait.Receive(t, "the dialer's DialContext to see its context end", dialer.ended)
	})
}

// TestADefiniteDialWhoseServerNeverGreetsEndsWithItsContext dials a server that accepts the socket
// and never sends its INFO, with a connect timeout far past DefiniteOn's context. DefiniteOn must
// return ErrNoDefiniteAnswer when its context ends and close the socket. It catches a dial whose
// handshake waits for nats.go's own timeout.
func TestADefiniteDialWhoseServerNeverGreetsEndsWithItsContext(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	got := definiteWithin(t, stallBudget, DialWith("nats://"+listener.Addr().String(), nats.Timeout(time.Hour)), askFor("definite.silent"))
	if !errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the dial of a silent server answered %v, want ErrNoDefiniteAnswer", got.err)
	}
	conn := testwait.Receive(t, "the silent server to accept the dial", accepted)
	t.Cleanup(func() { _ = conn.Close() })
	closedWithin(t, "the socket of the silent server's dial", conn)
}

type stallingProxy struct {
	listener net.Listener
	target   string
	stalled  chan struct{}
	stall    func()
	ended    chan struct{}
}

func startStallingProxy(t *testing.T, target string) *stallingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &stallingProxy{listener: listener, target: strings.TrimPrefix(target, "nats://"), stalled: make(chan struct{}), ended: make(chan struct{})}
	p.stall = sync.OnceFunc(func() { close(p.stalled) })
	t.Cleanup(func() {
		close(p.ended)
		_ = listener.Close()
	})
	go p.serve()
	return p
}

func (p *stallingProxy) url() string { return "nats://" + p.listener.Addr().String() }

func (p *stallingProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		go func() {
			<-p.ended
			_ = client.Close()
			_ = server.Close()
		}()
		go func() { _, _ = io.Copy(client, server) }()
		go func() {
			buf := make([]byte, 32<<10)
			for {
				select {
				case <-p.stalled:
					return
				default:
				}
				n, err := client.Read(buf)
				if n > 0 {
					if _, err := server.Write(buf[:n]); err != nil {
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

// TestADefiniteCallWhoseWritesStallEndsWithItsContext runs a call whose publishes and flush block in
// their writes, since the server reads nothing more from the connection: nats.go then holds the
// connection's lock. DefiniteOn must return ErrNoDefiniteAnswer when its context ends. It catches a
// DefiniteOn that waits to close the connection, which waits for that lock.
func TestADefiniteCallWhoseWritesStallEndsWithItsContext(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := startStallingProxy(t, url)
	payload := make([]byte, 512<<10)
	wrote := make(chan struct{})
	got := definiteWithin(t, connectBudget, DialWith(proxy.url()), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		proxy.stall()
		defer close(wrote)
		for range 256 {
			if err := nc.Publish("definite.stalled", payload); err != nil {
				return nil, err
			}
		}
		return nil, nc.FlushWithContext(ctx)
	})
	if !errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the call whose writes stall answered %v after %s, want ErrNoDefiniteAnswer", got.err, got.took)
	}
	testwait.Receive(t, "the stalled call to end once its connection closed", wrote)
}

// TestARepeatThatLosesItsConnectionAnswersNothing runs a call whose connection the server loses
// before any answer, and which then reports an error of its own. The repeat gave no verdict, so
// DefiniteOn must give ErrNoDefiniteAnswer and never the call's error, which a caller would take in
// place of the first send's uncertain outcome.
func TestARepeatThatLosesItsConnectionAnswersNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	own := errors.New("the call's own reading of its lost connection")
	ran := make(chan struct{})
	got := definiteWithin(t, connectBudget, DialWith(hold.URL()), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		close(ran)
		if err := nc.Publish("definite.lost", nil); err != nil {
			return nil, err
		}
		hold.Drop()
		for nc.IsConnected() && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		return nil, own
	})
	select {
	case <-ran:
	default:
		t.Fatalf("the call never ran (DefiniteOn answered %v), so the test proves nothing", got.err)
	}
	if !errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the repeat that lost its connection answered %v, want ErrNoDefiniteAnswer", got.err)
	}
}

// TestADefiniteDialWhoseLoginStallsEndsWithItsContext gives DialWith a login whose token callback does
// not return while DefiniteOn's context lives: nats.go calls it within the dial, where no socket that
// the context closes can end it. DefiniteOn must return ErrNoDefiniteAnswer when its context ends. It
// catches a DefiniteOn that waits for its dial outside the context.
func TestADefiniteDialWhoseLoginStallsEndsWithItsContext(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	asked := make(chan struct{}, 1)
	token := nats.TokenHandler(func() string {
		select {
		case asked <- struct{}{}:
		default:
		}
		<-release
		return "the-token"
	})
	got := definiteWithin(t, stallBudget, DialWith(url, token), askFor("definite.login"))
	if !errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the dial whose login stalls answered %v, want ErrNoDefiniteAnswer", got.err)
	}
	testwait.Receive(t, "the dial to ask for its token", asked)
}

// TestADefiniteCallWhoseCloseStallsGivesItsAnswerWithItsContext runs a call that answers and leaves a
// synchronous subscription whose closed handler does not return while DefiniteOn's context lives:
// nats.go calls that handler within the connection's close. DefiniteOn must give the call's answer
// by the end of its context. It catches a DefiniteOn that waits for the close of the connection outside
// the context.
func TestADefiniteCallWhoseCloseStallsGivesItsAnswerWithItsContext(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	answer := &nats.Msg{Subject: "definite.close"}
	got := definiteWithin(t, stallBudget, DialWith(url), func(_ context.Context, nc *nats.Conn) (*nats.Msg, error) {
		sub, err := nc.SubscribeSync("definite.close")
		if err != nil {
			return nil, err
		}
		sub.SetClosedHandler(func(string) { <-release })
		return answer, nil
	})
	if got.err != nil || got.reply != answer {
		t.Fatalf("the call whose close stalls answered %v, %v after %s, want its own answer", got.reply, got.err, got.took)
	}
}
