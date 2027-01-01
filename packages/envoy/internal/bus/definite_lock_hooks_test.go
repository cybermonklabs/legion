//go:build testhooks

package bus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsReplyAtOnce asks on a connection of
// DefiniteOn's own whose nats.go connection lock a writer takes as the ask's flush returns and holds to
// the end, as a write to a server that stopped reading holds it. The reply comes in all the same, since
// nats.go reads messages without that lock. DefiniteOn must give that reply well before the end of its
// context. It catches an ask that reads the connection's last error before the reply, or unsubscribes
// its reply subject before it returns, and a DefiniteOn that waits for the connection's close: each
// waits for the lock, and DefiniteOn gives no answer, or the answer only at the caller's deadline.
func TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsReplyAtOnce(t *testing.T) {
	got := askWithTheLockHeldAfterItsFlush(t, "definite.held", true)
	if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" || got.took >= connectBudget/2 {
		t.Fatalf("the ask whose connection lock was held after its flush answered %v, %v after %s, want the reply within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

// TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsNoRespondersAnswerAtOnce asks a subject
// that nobody serves on a connection of DefiniteOn's own whose nats.go connection lock a writer takes as
// the ask's flush returns and holds to the end. The server's no-responders answer comes in all the same.
// DefiniteOn must give nats.ErrNoResponders well before the end of its context. It catches an ask that
// waits for the connection's last error, which waits for the lock, before it gives that answer.
func TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsNoRespondersAnswerAtOnce(t *testing.T) {
	got := askWithTheLockHeldAfterItsFlush(t, "definite.nobody", false)
	if !errors.Is(got.err, nats.ErrNoResponders) || errors.Is(got.err, ErrNoDefiniteAnswer) || got.took >= connectBudget/2 {
		t.Fatalf("the ask of a subject nobody serves whose connection lock was held after its flush answered %v, %v after %s, want nats.ErrNoResponders within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

func askWithTheLockHeldAfterItsFlush(t *testing.T, subject string, served bool) definiteOutcome {
	t.Helper()
	_, url := testnats.Start(t)
	if served {
		serveAnswered(t, url, subject)
	}
	return askOnWithTheLockHeldAfterItsFlush(t, url, subject)
}

func serveAnswered(t *testing.T, url, subject string) {
	t.Helper()
	responder := testnats.Connect(t, url)
	if _, err := responder.Subscribe(subject, func(m *nats.Msg) { _ = m.Respond([]byte("answered")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
}

func askOnWithTheLockHeldAfterItsFlush(t *testing.T, url, subject string, options ...nats.Option) definiteOutcome {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, url)
	dialed := make(chan *nats.Conn, 1)
	taken := make(chan error, 1)
	var release func()
	flushed := func(conn *nats.Conn) {
		if !ownConn(dialed, conn) {
			return
		}
		var err error
		release, err = hold.TakeWriteLock(conn)
		taken <- err
	}
	definiteAskFlushed.Store(&flushed)
	t.Cleanup(func() { definiteAskFlushed.Store(nil) })
	dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := nats.Connect(url, append(slices.Clip(options), settings)...)
		if err == nil {
			dialed <- nc
		}
		return nc, err
	}
	got := definiteWithin(t, connectBudget, dial, askFor(subject))
	select {
	case err := <-taken:
		if err != nil {
			t.Fatalf("take the ask's connection lock after its flush: %v", err)
		}
		t.Cleanup(release)
	default:
		t.Fatal("the ask's flush returned on no connection of DefiniteOn's own")
	}
	return got
}

// TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsPublishRefusalAtOnce asks a subject
// that its user may not publish to, on a connection of DefiniteOn's own whose nats.go connection lock a
// writer takes as the ask's flush returns and holds to the end. The server's refusal came before the
// answer to the flush's PING, and nats.go's error callback reports it without that lock. DefiniteOn must
// give ErrPublishDenied well before the end of its context. It catches an ask that waits for the
// connection's last error, or for a flush of DefiniteOn's own, before it gives a refusal that the PING's
// answer confirmed: each waits for the lock, and the refusal comes only at the caller's deadline.
func TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsPublishRefusalAtOnce(t *testing.T) {
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ publish: { deny: ["definite.denied"] } }`})
	got := askOnWithTheLockHeldAfterItsFlush(t, url, "definite.denied", testnats.SeedOption(t, seed))
	if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) || got.took >= connectBudget/2 {
		t.Fatalf("the ask of a refused publish whose connection lock was held after its flush answered %v, %v after %s, want ErrPublishDenied within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

func ownConn(dialed chan *nats.Conn, conn *nats.Conn) bool {
	select {
	case own := <-dialed:
		if own != conn {
			dialed <- own
			return false
		}
		return true
	default:
		return false
	}
}

// TestARefusedPublishIsTheAnswerWhereTheConnectionIsLostAfterTheFlushsAnswer asks on a connection of
// DefiniteOn's own whose user may not publish to the ask's subject, and cuts the connection right after
// the server's refusal of the publish: in one case after the answer to the PING behind the publish, in
// the other before it. The ask's read of the connection's last error waits until nats.go has taken the
// loss, which replaces that last error. DefiniteOn must give ErrPublishDenied where the PING's answer
// came, and no definite answer where it did not. It catches an ask that drops a refusal the PING's
// answer confirmed once the connection is lost, and one that takes a refusal as the publish's own with
// no PING's answer behind it.
func TestARefusedPublishIsTheAnswerWhereTheConnectionIsLostAfterTheFlushsAnswer(t *testing.T) {
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ publish: { deny: ["definite.denied"] } }`})
	for _, tc := range []struct {
		name           string
		afterItsAnswer bool
	}{
		{name: "after the flush's answer", afterItsAnswer: true},
		{name: "before the flush's answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialer := &publishCutDialer{afterItsAnswer: tc.afterItsAnswer}
			definite := DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer))
			dialed := make(chan *nats.Conn, 1)
			lost := make(chan bool, 1)
			flushed := func(conn *nats.Conn) {
				if !ownConn(dialed, conn) {
					return
				}
				deadline := time.Now().Add(connectBudget / 2)
				for !conn.IsClosed() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				lost <- conn.IsClosed()
			}
			definiteAskFlushed.Store(&flushed)
			t.Cleanup(func() { definiteAskFlushed.Store(nil) })
			dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
				nc, err := definite(ctx, settings)
				if err == nil {
					dialed <- nc
				}
				return nc, err
			}
			got := definiteWithin(t, connectBudget, dial, askFor("definite.denied"))
			if !dialer.cut() {
				t.Fatalf("the connection was not cut at the refusal of the publish; the ask answered %v", got.err)
			}
			if !tc.afterItsAnswer {
				if !errors.Is(got.err, ErrNoDefiniteAnswer) || errors.Is(got.err, ErrPublishDenied) {
					t.Fatalf("the ask whose connection was lost before its flush's answer answered %v, %v, want no definite answer", got.reply, got.err)
				}
				return
			}
			select {
			case closed := <-lost:
				if !closed {
					t.Fatal("nats.go had not taken the loss of the connection when the ask read its last error")
				}
			default:
				t.Fatal("the ask's flush returned on no connection of DefiniteOn's own")
			}
			if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) {
				t.Fatalf("the ask whose connection was lost after its flush's answer answered %v, %v, want ErrPublishDenied", got.reply, got.err)
			}
		})
	}
}

type publishCutDialer struct {
	afterItsAnswer bool
	mu             sync.Mutex
	conn           *publishCutConn
}

func (d *publishCutDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *publishCutDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	cut := &publishCutConn{Conn: conn, afterItsAnswer: d.afterItsAnswer}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conn = cut
	return cut, nil
}

func (d *publishCutDialer) cut() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conn != nil && d.conn.cut.Load()
}

type publishCutConn struct {
	net.Conn
	afterItsAnswer bool
	refused        bool
	line           []byte
	cut            atomic.Bool
}

func (c *publishCutConn) Read(p []byte) (int, error) {
	if c.cut.Load() {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	for i, b := range p[:n] {
		c.line = append(c.line, b)
		if b != '\n' {
			continue
		}
		refusal := bytes.Contains(c.line, []byte("Permissions Violation for Publish to "))
		answer := c.refused && bytes.Equal(c.line, []byte("PONG\r\n"))
		c.line = c.line[:0]
		if (refusal && !c.afterItsAnswer) || answer {
			c.cut.Store(true)
			return i + 1, nil
		}
		if refusal {
			c.refused = true
		}
	}
	return n, err
}

// TestARefusedPublishIsTheAnswerWhereOnlyAFlushAfterTheRefusalIsAnswered asks a subject that its user
// may not publish to, on a connection of DefiniteOn's own, and holds the ask's flush until the
// connection is lost. DefiniteOn hears the refusal and sends a flush of its own, whose PING goes out
// after the publish, and the connection is cut right after the answer to that PING; that flush reads
// the connection's last error only once nats.go has taken the loss, which replaces it. The ask's own
// flush then fails. DefiniteOn must give ErrPublishDenied. It catches a DefiniteOn whose own flush's
// answer confirms no refusal that the error callback reported, so that the refusal which that answer
// confirmed becomes no definite answer once the connection is lost.
func TestARefusedPublishIsTheAnswerWhereOnlyAFlushAfterTheRefusalIsAnswered(t *testing.T) {
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ publish: { deny: ["definite.denied"] } }`})
	dialer := &publishCutDialer{afterItsAnswer: true}
	definite := DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer))
	var own atomic.Pointer[nats.Conn]
	lostBeforeTheAsksFlush, lostBeforeTheLastErrorRead := make(chan bool, 1), make(chan bool, 1)
	untilLost := func(conn *nats.Conn, lost chan<- bool) {
		if conn != own.Load() {
			return
		}
		deadline := time.Now().Add(connectBudget / 2)
		for !conn.IsClosed() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		select {
		case lost <- conn.IsClosed():
		default:
		}
	}
	begins := func(conn *nats.Conn) { untilLost(conn, lostBeforeTheAsksFlush) }
	flushed := func(conn *nats.Conn) { untilLost(conn, lostBeforeTheLastErrorRead) }
	definiteAskFlushBegins.Store(&begins)
	definiteFlushed.Store(&flushed)
	t.Cleanup(func() {
		definiteAskFlushBegins.Store(nil)
		definiteFlushed.Store(nil)
	})
	dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := definite(ctx, settings)
		if err == nil {
			own.Store(nc)
		}
		return nc, err
	}
	got := definiteWithin(t, connectBudget, dial, askFor("definite.denied"))
	if !dialer.cut() {
		t.Fatalf("the connection was not cut at the answer to a flush after the refusal; the ask answered %v", got.err)
	}
	for _, lost := range []struct {
		what string
		seen chan bool
	}{
		{what: "the ask sent its flush", seen: lostBeforeTheAsksFlush},
		{what: "DefiniteOn's flush read the connection's last error", seen: lostBeforeTheLastErrorRead},
	} {
		select {
		case closed := <-lost.seen:
			if !closed {
				t.Fatalf("nats.go had not taken the loss of the connection when %s", lost.what)
			}
		default:
			t.Fatalf("no flush of DefiniteOn's own connection came to where %s", lost.what)
		}
	}
	if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the ask whose connection was lost after the answer to DefiniteOn's flush answered %v, %v, want ErrPublishDenied", got.reply, got.err)
	}
}

// TestADefiniteAskGivesTheAnswerThatCameInBeforeItsConnectionWasLost asks on a connection of
// DefiniteOn's own and cuts the connection right after the answer to the ask comes in: in one case a
// reply, which comes after the answer to the PING behind the publish, so that the ask goes on to read it
// only once nats.go has taken the loss, and in the other the no-responders answer, which comes before the
// PING's answer, so that the ask's flush fails. DefiniteOn must give the reply, and
// nats.ErrNoResponders. It catches an ask that reads its answer from a queue that nats.go empties when
// the connection closes, or that reads no answer where its flush failed: each gives no definite answer
// though the server answered.
func TestADefiniteAskGivesTheAnswerThatCameInBeforeItsConnectionWasLost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		served bool
	}{
		{name: "a reply after the flush's answer", served: true},
		{name: "the no-responders answer before the flush's answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			if tc.served {
				serveAnswered(t, url, "definite.lost")
			}
			dialer := &replyCutDialer{}
			definite := DialWith(url, nats.SetCustomDialer(dialer))
			var own atomic.Pointer[nats.Conn]
			lost := make(chan bool, 1)
			flushed := func(conn *nats.Conn) {
				if conn != own.Load() {
					return
				}
				deadline := time.Now().Add(connectBudget / 2)
				for !conn.IsClosed() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				lost <- conn.IsClosed()
			}
			definiteAskFlushed.Store(&flushed)
			t.Cleanup(func() { definiteAskFlushed.Store(nil) })
			dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
				nc, err := definite(ctx, settings)
				if err == nil {
					own.Store(nc)
				}
				return nc, err
			}
			got := definiteWithin(t, connectBudget, dial, askFor("definite.lost"))
			if !dialer.cut() {
				t.Fatalf("the connection was not cut at the answer to the ask; the ask answered %v, %v", got.reply, got.err)
			}
			var closed, answered bool
			select {
			case closed = <-lost:
				answered = true
			default:
			}
			if answered && !closed {
				t.Fatal("nats.go had not taken the loss of the connection when the ask went on to read its answer")
			}
			if !tc.served {
				if answered {
					t.Fatal("the ask's flush was answered, though the no-responders answer comes before the PING's answer and the connection was cut there")
				}
				if !errors.Is(got.err, nats.ErrNoResponders) || errors.Is(got.err, ErrNoDefiniteAnswer) {
					t.Fatalf("the ask whose connection was lost after the no-responders answer answered %v, %v, want nats.ErrNoResponders", got.reply, got.err)
				}
				return
			}
			if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" {
				t.Fatalf("the ask whose connection was lost after its reply came in answered %v, %v, want the reply", got.reply, got.err)
			}
		})
	}
}

type replyCutDialer struct {
	mu   sync.Mutex
	conn *replyCutConn
}

func (d *replyCutDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *replyCutDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	cut := &replyCutConn{Conn: conn}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conn = cut
	return cut, nil
}

func (d *replyCutDialer) cut() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conn != nil && d.conn.cut.Load()
}

type replyCutConn struct {
	net.Conn
	line []byte
	left int
	cut  atomic.Bool
}

func (c *replyCutConn) Read(p []byte) (int, error) {
	if c.cut.Load() {
		return 0, io.EOF
	}
	n, err := c.Conn.Read(p)
	for i, b := range p[:n] {
		if c.left > 0 {
			c.left--
			if c.left == 0 {
				c.cut.Store(true)
				return i + 1, nil
			}
			continue
		}
		c.line = append(c.line, b)
		if b != '\n' {
			continue
		}
		fields := strings.Fields(string(c.line))
		c.line = c.line[:0]
		if len(fields) < 4 || (fields[0] != "MSG" && fields[0] != "HMSG") || !strings.HasPrefix(fields[1], nats.InboxPrefix) {
			continue
		}
		size, convErr := strconv.Atoi(fields[len(fields)-1])
		if convErr != nil {
			continue
		}
		c.left = size + len("\r\n")
	}
	return n, err
}
