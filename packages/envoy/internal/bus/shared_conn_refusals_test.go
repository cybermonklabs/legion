package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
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
// nats.go calls that handler within the connection's close. DefiniteOn must give the call's answer at
// once, well before the end of its context. It catches a DefiniteOn that waits for the close of the
// connection, outside the context or within it: a wait within it holds the answer until the caller's
// deadline, and a caller such as the log reader's Open then has no time left for its next request.
func TestADefiniteCallWhoseCloseStallsGivesItsAnswerWithItsContext(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	release := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	answer := &nats.Msg{Subject: "definite.close"}
	got := definiteWithin(t, connectBudget, DialWith(url), func(_ context.Context, nc *nats.Conn) (*nats.Msg, error) {
		sub, err := nc.SubscribeSync("definite.close")
		if err != nil {
			return nil, err
		}
		sub.SetClosedHandler(func(string) { <-release })
		return answer, nil
	})
	if got.err != nil || got.reply != answer || got.took >= connectBudget/2 {
		t.Fatalf("the call whose close stalls answered %v, %v after %s, want its own answer within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

type pingCutDialer struct {
	mu   sync.Mutex
	conn *pingCutConn
}

func (d *pingCutDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *pingCutDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	cut := &pingCutConn{Conn: conn}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conn = cut
	return cut, nil
}

func (d *pingCutDialer) cutAtTheNextPing() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn != nil {
		d.conn.armed.Store(true)
	}
}

type pingCutConn struct {
	net.Conn
	armed atomic.Bool
	cut   atomic.Bool
}

func (c *pingCutConn) Read(p []byte) (int, error) {
	if c.cut.Load() {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	if c.cut.Load() {
		return 0, io.EOF
	}
	return n, err
}

func (c *pingCutConn) Write(p []byte) (int, error) {
	if c.armed.Load() && bytes.Contains(p, []byte("PING\r\n")) {
		c.cut.Store(true)
	}
	return c.Conn.Write(p)
}

// TestARefusedReplySubscriptionStaysTheAnswerWhereTheConnectionIsLostAfterIt asks on a connection whose
// user may not subscribe to its inbox, and cuts the connection at the next PING once the ask returned the
// refusal of its reply subscription. DefiniteOn must give that refusal. It catches a DefiniteOn that
// sends a flush after such a refusal and, with the connection lost, answers nothing.
func TestARefusedReplySubscriptionStaysTheAnswerWhereTheConnectionIsLostAfterIt(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { deny: ["_INBOX.>"] } }`})
	dialer := &pingCutDialer{}
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer)), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		reply, err := AskDefinitely(ctx, nc, &nats.Msg{Subject: "definite.refusedreply"})
		dialer.cutAtTheNextPing()
		return reply, err
	})
	if !errors.Is(got.err, nats.ErrPermissionViolation) || errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the ask whose reply subscription was refused answered %v, want that refusal", got.err)
	}
}

type refusalCutDialer struct {
	mu   sync.Mutex
	conn *refusalCutConn
}

func (d *refusalCutDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *refusalCutDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	cut := &refusalCutConn{Conn: conn}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conn = cut
	return cut, nil
}

func (d *refusalCutDialer) cut() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conn != nil && d.conn.cut.Load()
}

type refusalCutConn struct {
	net.Conn
	line []byte
	cut  atomic.Bool
}

func (c *refusalCutConn) Read(p []byte) (int, error) {
	if c.cut.Load() {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	for i, b := range p[:n] {
		c.line = append(c.line, b)
		if b != '\n' {
			continue
		}
		if bytes.Contains(c.line, []byte("Permissions Violation for Subscription to ")) {
			c.cut.Store(true)
			return i + 1, nil
		}
		c.line = c.line[:0]
	}
	return n, err
}

// TestARefusedReplySubscriptionIsTheAnswerWhereTheConnectionIsLostBeforeTheFlushsAnswer asks on a
// connection whose user may not subscribe to its inbox, and cuts the connection right after the server's
// refusal of the reply subscription, so that the answer to the PING behind the publish never comes.
// DefiniteOn must give that refusal. It catches an ask that returns the error of its flush or its publish
// on the lost connection and drops the refusal that came before it.
func TestARefusedReplySubscriptionIsTheAnswerWhereTheConnectionIsLostBeforeTheFlushsAnswer(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { deny: ["_INBOX.>"] } }`})
	dialer := &refusalCutDialer{}
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer)), askFor("definite.refusedreply"))
	if !dialer.cut() {
		t.Fatalf("the connection was not cut at the refusal of the reply subscription; the ask answered %v", got.err)
	}
	if !errors.Is(got.err, nats.ErrPermissionViolation) || errors.Is(got.err, ErrNoDefiniteAnswer) || !strings.Contains(got.err.Error(), `Subscription to "_INBOX.`) {
		t.Fatalf("the ask whose connection was lost after the refusal of its reply subscription answered %v, %v, want that refusal", got.reply, got.err)
	}
}

func askPastItsReplyRefusal(ctx context.Context, nc *nats.Conn, subject string, then func() error) (*nats.Msg, error) {
	refusals := askRefusalsOf(nc)
	return askAdmitted(ctx, nc, &nats.Msg{Subject: subject}, nil, func() (func(), error) {
		if err := nc.FlushWithContext(ctx); err != nil {
			return nil, err
		}
		for refusals.ofAsked() == nil {
			select {
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			case <-time.After(time.Millisecond):
			}
		}
		return nil, then()
	}, func() {})
}

// TestADefiniteCallEndedByItsContextGivesTheRefusalOfItsAsksReplySubject asks on a connection whose user may
// not subscribe to its inbox, and holds the ask after the server's refusal of its reply subscription came in
// and before it publishes, as a flush held by the connection's lock would. DefiniteOn must give that refusal
// when its context ends. It catches a DefiniteOn that at the end of its context reads only what its call
// returned, and gives no answer for a refusal that its connection already holds.
func TestADefiniteCallEndedByItsContextGivesTheRefusalOfItsAsksReplySubject(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { deny: ["_INBOX.>"] } }`})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	held := make(chan struct{}, 1)
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed)), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return askPastItsReplyRefusal(ctx, nc, "definite.heldask", func() error {
			held <- struct{}{}
			<-release
			return errors.New("the held ask was let go")
		})
	})
	select {
	case <-held:
	default:
		t.Fatalf("the ask was not held after the refusal of its reply subscription came in; DefiniteOn answered %v", got.err)
	}
	if !errors.Is(got.err, nats.ErrPermissionViolation) || errors.Is(got.err, ErrNoDefiniteAnswer) || !strings.Contains(got.err.Error(), `Subscription to "_INBOX.`) {
		t.Fatalf("the definite call held past its context answered %v, %v, want the refusal of its ask's reply subscription", got.reply, got.err)
	}
}

// TestADefiniteAskThatEndsUnansweredAfterItsReplySubscriptionWasRefusedGivesThatRefusal asks on a
// connection whose user may not subscribe to its inbox, and ends the ask before it publishes, once the
// server's refusal of its reply subscription came in, with the error of an ended caller, as an ask whose
// deadline passed there does. DefiniteOn must give that refusal. It catches a DefiniteOn that reads the
// refusals its connection holds only when its own context ends, and answers nothing where the call's
// outcome and the flush after it gave no verdict first.
func TestADefiniteAskThatEndsUnansweredAfterItsReplySubscriptionWasRefusedGivesThatRefusal(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { deny: ["_INBOX.>"] } }`})
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed)), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return askPastItsReplyRefusal(ctx, nc, "definite.endedask", func() error { return context.Canceled })
	})
	if !errors.Is(got.err, nats.ErrPermissionViolation) || errors.Is(got.err, ErrNoDefiniteAnswer) || !strings.Contains(got.err.Error(), `Subscription to "_INBOX.`) {
		t.Fatalf("the ask ended unanswered after the refusal of its reply subscription answered %v, %v, want that refusal", got.reply, got.err)
	}
}

// TestDefiniteCallsOfOneDialWithAClientDialerKeepEachOthersConnections runs a definite call within
// another, both through one DialWith whose options hold a natsconn.ClientDialer, and asks on the outer
// call's connection once the inner call ended. The outer call must get its answer. It catches a DialWith
// that dials through the ClientDialer itself, whose dial closes the socket of the dial before it, so that
// the inner call's dial cuts the outer call's connection.
func TestDefiniteCallsOfOneDialWithAClientDialerKeepEachOthersConnections(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	responder := testnats.Connect(t, url)
	if _, err := responder.Subscribe("definite.kept", func(msg *nats.Msg) { _ = msg.Respond([]byte("kept")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	dial := DialWith(url, nats.SetCustomDialer(natsconn.NewClientDialer((&net.Dialer{}).DialContext)))
	got := definiteWithin(t, connectBudget, dial, func(ctx context.Context, outer *nats.Conn) (*nats.Msg, error) {
		if _, err := DefiniteOn(ctx, dial, askFor("definite.kept")); err != nil {
			return nil, fmt.Errorf("the inner call: %w", err)
		}
		return AskDefinitely(ctx, outer, &nats.Msg{Subject: "definite.kept"})
	})
	if got.err != nil || got.reply == nil || string(got.reply.Data) != "kept" {
		t.Fatalf("the outer call after an inner call of the same DialWith answered %v, %v, want its answer", got.reply, got.err)
	}
}

// TestADefiniteAskTakesAReplySubjectThatAGrantOfRequestRepliesAdmits asks on a connection whose user may
// subscribe to _INBOX.*.* alone of the inbox, the form of nats.go's request replies. A request of that
// user gets its answer, and so must the ask. It catches an ask whose reply subject is a bare inbox,
// whose subscription that grant refuses, so that the repeat of a request that the user may send ends as
// refused.
func TestADefiniteAskTakesAReplySubjectThatAGrantOfRequestRepliesAdmits(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { allow: ["_INBOX.*.*", "definite.shape"] } }`})
	responder, err := natsconn.Connect(url, testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe("definite.shape", func(msg *nats.Msg) { _ = msg.Respond([]byte("shaped")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	if reply, err := responder.Request("definite.shape", nil, connectBudget); err != nil || string(reply.Data) != "shaped" {
		t.Fatalf("a request of the user answered %v, %v, want its answer, so the test proves nothing", reply, err)
	}
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed)), askFor("definite.shape"))
	if got.err != nil || got.reply == nil || string(got.reply.Data) != "shaped" {
		t.Fatalf("the definite ask of the user answered %v, %v, want its answer", got.reply, got.err)
	}
}

// TestADefiniteAskOnAConnectionOfOldStyleRequestsTakesTheirReplySubject asks on a connection that sends
// requests of the old style (nats.UseOldRequestStyle), whose user may subscribe to _INBOX.* alone of the
// inbox, the form of those requests' replies. A request of that user gets its answer, and so must the
// ask. It catches an ask whose reply subject has the form of a new style request's reply, whose
// subscription that grant refuses.
func TestADefiniteAskOnAConnectionOfOldStyleRequestsTakesTheirReplySubject(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { allow: ["_INBOX.*", "definite.old"] } }`})
	responder, err := natsconn.Connect(url, testnats.SeedOption(t, seed), nats.UseOldRequestStyle())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe("definite.old", func(msg *nats.Msg) { _ = msg.Respond([]byte("old")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	if reply, err := responder.Request("definite.old", nil, connectBudget); err != nil || string(reply.Data) != "old" {
		t.Fatalf("an old style request of the user answered %v, %v, want its answer, so the test proves nothing", reply, err)
	}
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed), nats.UseOldRequestStyle()), askFor("definite.old"))
	if got.err != nil || got.reply == nil || string(got.reply.Data) != "old" {
		t.Fatalf("the definite ask of the user answered %v, %v, want its answer", got.reply, got.err)
	}
}

// TestADefinitePullTakesTheReplySubjectOfAFetch pulls on a connection whose user may subscribe to
// _INBOX.*.* alone of the inbox, which refuses the reply subscription of a JetStream fetch (an inbox of two
// tokens). The pull ends with the refusal of its reply subscription. It catches a pull whose reply subject
// the grant admits where it refuses a fetch's, so that a probe of a fetch that the grant refuses finds no
// refusal.
func TestADefinitePullTakesTheReplySubjectOfAFetch(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { allow: ["_INBOX.*.*", "definite.pull"] } }`})
	responder, err := natsconn.Connect(url, testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe("definite.pull", func(msg *nats.Msg) { _ = msg.Respond([]byte("pulled")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	got := definiteWithin(t, connectBudget, DialWith(url, testnats.SeedOption(t, seed)), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return PullDefinitely(ctx, nc, &nats.Msg{Subject: "definite.pull"})
	})
	if !errors.Is(got.err, nats.ErrPermissionViolation) || errors.Is(got.err, ErrNoDefiniteAnswer) || !strings.Contains(got.err.Error(), `Subscription to "_INBOX.`) {
		t.Fatalf("the definite pull of the user answered %v, %v, want the refusal of its reply subscription", got.reply, got.err)
	}
}

// TestADefiniteAskThroughAPlainDialGetsTheRefusalOfItsReplySubscription dials with plain nats.Connect
// and DefiniteOn's settings last, as a DefiniteDial may, and asks on a grant that admits the request's
// publish and refuses its reply subscription. The ask ends with that refusal. It catches DefiniteOn
// settings that do not hear the refusals of the connection's subscriptions themselves, so that the ask
// through a dial that hears none waits out its whole budget and answers nothing.
func TestADefiniteAskThroughAPlainDialGetsTheRefusalOfItsReplySubscription(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ subscribe: { allow: ["definite.ask"] } }`})
	responder, err := natsconn.Connect(url, testnats.SeedOption(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe("definite.ask", func(msg *nats.Msg) { _ = msg.Respond([]byte("answered")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	plain := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		return nats.Connect(url, testnats.SeedOption(t, seed), settings)
	}
	got := definiteWithin(t, connectBudget, plain, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return AskDefinitely(ctx, nc, &nats.Msg{Subject: "definite.ask"})
	})
	if !errors.Is(got.err, nats.ErrPermissionViolation) || errors.Is(got.err, ErrNoDefiniteAnswer) || !strings.Contains(got.err.Error(), `Subscription to "_INBOX.`) {
		t.Fatalf("the definite ask through a plain dial answered %v, %v, want the refusal of its reply subscription", got.reply, got.err)
	}
}

// TestACreateDefinitelySendsNothingToAServerBefore210UnderAnyAPIPrefix sends a consumer create with the
// action "create" through CreateDefinitely, as the log reader repeats its create, to a server that
// reports 2.9.25: under $JS.API., under a domain's prefix, under the prefix of a domain named API, and
// under an import's prefix with no API token, where only the subject names the consumer. Such a server
// reads no action, so a second copy could update the consumer. CreateDefinitely must give no definite
// answer and send nothing. An ordinary message with the same fields in its body still goes through
// AskDefinitely. It catches a check that reads the create from the subject or the body, which holds under
// no prefix it does not know, and one that stops an ordinary message.
func TestACreateDefinitelySendsNothingToAServerBefore210UnderAnyAPIPrefix(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartAnnouncing(t, "2.9.25")
	const stream, name = "ACTION_READ", "created-once"
	named, err := consumerActionBody(stream, &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy}, "create")
	if err != nil {
		t.Fatalf("encode the create of %s: %v", name, err)
	}
	unnamed := []byte(`{"stream_name":"` + stream + `","action":"create","config":{"ack_policy":"none"}}`)
	ask := func(t *testing.T, msg *nats.Msg, send func(context.Context, *nats.Conn, *nats.Msg) (*nats.Msg, error)) (uint64, error) {
		t.Helper()
		var sent atomic.Uint64
		_, err := DefiniteOn(testnats.Context(t), DialWith(uri), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
			reply, err := send(ctx, nc, msg)
			sent.Store(nc.Stats().OutMsgs)
			return reply, err
		})
		return sent.Load(), err
	}
	for _, row := range []struct {
		subject string
		data    []byte
	}{
		{"$JS.API.CONSUMER.CREATE." + stream + "." + name, named},
		{"$JS.hub.API.CONSUMER.DURABLE.CREATE." + stream + "." + name, named},
		{"$JS.API.API.CONSUMER.CREATE." + stream + "." + name, named},
		{"tenant.jetstream.CONSUMER.CREATE." + stream + ".reader", unnamed},
	} {
		t.Run(row.subject, func(t *testing.T) {
			t.Parallel()
			sent, err := ask(t, &nats.Msg{Subject: row.subject, Data: row.data}, CreateDefinitely)
			if !errors.Is(err, ErrNoDefiniteAnswer) || !errors.Is(err, errCreateActionUnread) || sent != 0 {
				t.Fatalf("the create on %s to a server that reports 2.9.25 = %v after %d messages; want no definite answer, as a server before 2.10 reads no action, and no message sent", row.subject, err, sent)
			}
		})
	}
	t.Run("an ordinary message with a create's fields", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"action":"create","config":{"name":"build"}}`)
		sent, err := ask(t, &nats.Msg{Subject: "notifications.build", Data: body}, AskDefinitely)
		if errors.Is(err, errCreateActionUnread) || sent == 0 {
			t.Fatalf("the ordinary message %s to a server that reports 2.9.25 = %v after %d messages, want it sent", body, err, sent)
		}
	})
}

// TestAnAskThatNatsGoRefusesBeforeItsSendGivesNoDefiniteAnswer asks through AskDefinitely with an empty
// subject, which nats.go refuses before it sends anything, with nats.ErrBadSubject. That error says
// nothing of an answer, and endedUnanswered does not list it, so only the ask's own rule that an error
// of nats.go's is no answer makes the outcome match ErrNoDefiniteAnswer. It catches an ask that gives
// such an error as its answer.
func TestAnAskThatNatsGoRefusesBeforeItsSendGivesNoDefiniteAnswer(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	var sent atomic.Uint64
	_, err := DefiniteOn(testnats.Context(t), DialWith(uri), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		reply, err := AskDefinitely(ctx, nc, &nats.Msg{Subject: ""})
		sent.Store(nc.Stats().OutMsgs)
		return reply, err
	})
	if !errors.Is(err, nats.ErrBadSubject) || sent.Load() != 0 {
		t.Fatalf("the ask with an empty subject = %v after %d messages, want nats.ErrBadSubject from nats.go and no message sent, so the row tested no error of nats.go's", err, sent.Load())
	}
	if !errors.Is(err, ErrNoDefiniteAnswer) {
		t.Fatalf("the ask that nats.go refused before its send = %v, want no definite answer, as nats.go's error says nothing of an answer", err)
	}
}

// TestTheRecordOfAnAsksRefusalsReadsTheConnectionWithinItsContext holds nats.go's lock of a
// connection, as nats.go holds it through a reconnect's dial and handshake, and reads the record of
// an ask's refusals under a deadline of 200ms. The read of whether the connection is up waits for
// that lock, so it ends with the context and the record answers then. It catches a read of the
// record that waits for the lock past its caller's deadline, which holds the answer of an ask whose
// connection went down while its caller still had time.
func TestTheRecordOfAnAsksRefusalsReadsTheConnectionWithinItsContext(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	nc := testnats.Connect(t, uri)
	release := (&testnats.HandshakeHold{}).HoldWriteLockUnfrozen(t, nc)
	defer release()
	ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	took := make(chan time.Duration, 1)
	began := time.Now()
	go func() {
		newAskRefusals().heardAll(ctx, nc)
		took <- time.Since(began)
	}()
	waited, ended := testwait.Within(took, 5*time.Second)
	testnats.RequireLockHeld(t, nc)
	if !ended || waited > time.Second {
		t.Fatalf("the record of an ask's refusals read the held connection for %s (ended within 5s: %t), want it to end with its context after 200ms", waited, ended)
	}
}
