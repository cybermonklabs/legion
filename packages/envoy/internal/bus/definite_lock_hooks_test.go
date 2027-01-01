//go:build testhooks

package bus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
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
// the end, as a write to a server that stopped reading holds it. The responder answers only once that
// lock is held, and the reply comes in all the same, since nats.go reads messages without that lock.
// DefiniteOn must give that reply well before the end of its context. It catches an ask that reads the
// connection's last error before the reply, or unsubscribes its reply subject before it returns, and a
// DefiniteOn that waits for the connection's close: each waits for the lock, and DefiniteOn gives no
// answer, or the answer only at the caller's deadline.
func TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsReplyAtOnce(t *testing.T) {
	got := askWithTheLockHeldAfterItsFlush(t, "definite.held", true)
	if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" || got.took >= connectBudget/2 {
		t.Fatalf("the ask whose connection lock was held after its flush answered %v, %v after %s, want the reply within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

// TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsNoRespondersAnswerAtOnce asks on a
// connection of DefiniteOn's own whose nats.go connection lock a writer takes as the ask's flush returns
// and holds to the end. The responder answers with the no-responders status only once that lock is held,
// since the server's own no-responders answer comes before the answer to the flush's PING, and the
// answer comes in all the same. DefiniteOn must give nats.ErrNoResponders well before the end of its
// context. It catches an ask that waits for the connection's last error, which waits for the lock,
// before it gives that answer.
func TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsNoRespondersAnswerAtOnce(t *testing.T) {
	got := askWithTheLockHeldAfterItsFlush(t, "definite.nobody", false)
	if !errors.Is(got.err, nats.ErrNoResponders) || errors.Is(got.err, ErrNoDefiniteAnswer) || got.took >= connectBudget/2 {
		t.Fatalf("the ask of a subject nobody serves whose connection lock was held after its flush answered %v, %v after %s, want nats.ErrNoResponders within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

func askWithTheLockHeldAfterItsFlush(t *testing.T, subject string, served bool) definiteOutcome {
	t.Helper()
	_, url := testnats.Start(t)
	held := make(chan struct{})
	answer := &nats.Msg{Header: nats.Header{"Status": []string{"503"}}}
	if served {
		answer = &nats.Msg{Data: []byte("answered")}
	}
	serveAfter(t, url, subject, held, answer)
	return askOnWithTheLockHeldAfterItsFlush(t, url, subject, held)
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

func askOnWithTheLockHeldAfterItsFlush(t *testing.T, url, subject string, held chan<- struct{}, options ...nats.Option) definiteOutcome {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, url)
	var dialed atomic.Pointer[nats.Conn]
	taken := make(chan error, 1)
	var release func()
	lockTaken := make(chan struct{})
	answered := func(conn *nats.Conn) {
		if !dialedByDefiniteOn(&dialed, conn) {
			return
		}
		var err error
		release, err = hold.TakeWriteLock(conn)
		taken <- err
		close(held)
		close(lockTaken)
	}
	flushing := func(conn *nats.Conn) {
		if conn == nil || conn != dialed.Load() {
			return
		}
		select {
		case <-lockTaken:
		case <-time.After(connectBudget):
		}
	}
	definiteAskFlushAnswered.Store(&answered)
	definiteFlushStarting.Store(&flushing)
	t.Cleanup(func() {
		definiteAskFlushAnswered.Store(nil)
		definiteFlushStarting.Store(nil)
	})
	late := func(*nats.Conn) { time.Sleep(200 * time.Millisecond) }
	definiteAskFlushBegins.Store(&late)
	t.Cleanup(func() { definiteAskFlushBegins.Store(nil) })
	dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := nats.Connect(url, append(slices.Clip(options), settings)...)
		if err == nil {
			dialed.Store(nc)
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
	case <-time.After(connectBudget):
		t.Fatal("the ask's flush was answered on no connection of DefiniteOn's own")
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
	got := askOnWithTheLockHeldAfterItsFlush(t, url, "definite.denied", make(chan struct{}), testnats.SeedOption(t, seed))
	if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) || got.took >= connectBudget/2 {
		t.Fatalf("the ask of a refused publish whose connection lock was held after its flush answered %v, %v after %s, want ErrPublishDenied within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}

func dialedByDefiniteOn(dialed *atomic.Pointer[nats.Conn], conn *nats.Conn) bool {
	return conn != nil && dialed.CompareAndSwap(conn, nil)
}

// TestARefusedPublishIsTheAnswerWhereTheConnectionIsLostAfterTheFlushsAnswer asks on a connection of
// DefiniteOn's own whose user may not publish to the ask's subject, and cuts the connection right after
// the server's refusal of the publish: in one case after the answer to the PING behind the publish, in
// the other before it. Where the cut comes after that answer, nats.go's report of the refusal is held
// until the ask's flush has its answer, so that no flush of DefiniteOn's own can take the only answer.
// The ask's read of the connection's last error waits until nats.go has taken the loss, which replaces
// that last error. DefiniteOn must give ErrPublishDenied where the PING's answer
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
			var dialed atomic.Pointer[nats.Conn]
			lost := make(chan bool, 1)
			answered, ended := make(chan struct{}), make(chan struct{})
			flushed := func(conn *nats.Conn) {
				if !dialedByDefiniteOn(&dialed, conn) {
					return
				}
				close(answered)
				deadline := time.Now().Add(connectBudget / 2)
				for !conn.IsClosed() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				lost <- conn.IsClosed()
			}
			heard := func(_ *nats.Conn, err error) {
				if _, refused := publishRefusalOf(err); !refused || !tc.afterItsAnswer {
					return
				}
				select {
				case <-answered:
				case <-ended:
				}
			}
			definiteAskFlushAnswered.Store(&flushed)
			definiteRefusalHeard.Store(&heard)
			t.Cleanup(func() {
				definiteAskFlushAnswered.Store(nil)
				definiteRefusalHeard.Store(nil)
			})
			dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
				nc, err := definite(ctx, settings)
				if err == nil {
					dialed.Store(nc)
				}
				return nc, err
			}
			got := definiteWithin(t, connectBudget, dial, askFor("definite.denied"))
			close(ended)
			if !dialer.cut() {
				t.Fatalf("the connection was not cut at the refusal of the publish; the ask answered %v", got.err)
			}
			if !tc.afterItsAnswer {
				if !errors.Is(got.err, ErrNoDefiniteAnswer) || errors.Is(got.err, ErrPublishDenied) {
					t.Fatalf("the ask whose connection was lost before its flush's answer answered %v, %v, want no definite answer", got.reply, got.err)
				}
				return
			}
			lostBy(t, "the ask read its last error", lost)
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
// may not publish to, on a connection of DefiniteOn's own, and holds the ask before its flush until the
// connection is lost, so that the only flush that can be answered is one of DefiniteOn's own.
// DefiniteOn hears the refusal and sends that flush, whose PING goes out after the publish, and the
// connection is cut right after the answer to that PING; that flush reads the connection's last error
// only once nats.go has taken the loss, which replaces it. The ask's own flush then fails. DefiniteOn
// must give ErrPublishDenied. It catches a DefiniteOn whose own flush's answer confirms no refusal that
// the error callback reported, so that the refusal which that answer confirmed becomes no definite
// answer once the connection is lost.
func TestARefusedPublishIsTheAnswerWhereOnlyAFlushAfterTheRefusalIsAnswered(t *testing.T) {
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ publish: { deny: ["definite.denied"] } }`})
	dialer := &publishCutDialer{afterItsAnswer: true}
	var own atomic.Pointer[nats.Conn]
	lostBeforeTheAsksFlush, lostBeforeTheLastErrorRead := make(chan bool, 1), make(chan bool, 1)
	begins := func(conn *nats.Conn) { untilLost(&own, conn, lostBeforeTheAsksFlush) }
	flushed := func(conn *nats.Conn) { untilLost(&own, conn, lostBeforeTheLastErrorRead) }
	definiteAskFlushBegins.Store(&begins)
	definiteFlushed.Store(&flushed)
	t.Cleanup(func() {
		definiteAskFlushBegins.Store(nil)
		definiteFlushed.Store(nil)
	})
	got := definiteWithin(t, connectBudget, ownDial(&own, DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer))), askFor("definite.denied"))
	if !dialer.cut() {
		t.Fatalf("the connection was not cut at the answer to a flush after the refusal; the ask answered %v", got.err)
	}
	lostBy(t, "the ask sent its flush", lostBeforeTheAsksFlush)
	lostBy(t, "DefiniteOn's flush read the connection's last error", lostBeforeTheLastErrorRead)
	if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the ask whose connection was lost after the answer to DefiniteOn's flush answered %v, %v, want ErrPublishDenied", got.reply, got.err)
	}
}

// TestARefusedPublishIsTheAnswerWhereItsRefusalCameBeforeTheAskCountedItsPublish asks a subject that its
// user may not publish to, on a connection of DefiniteOn's own, and holds the ask right after its publish
// until the connection is lost. The refusal comes in meanwhile, and DefiniteOn sends a flush of its own,
// whose PING goes out after the publish; the connection is cut right after the answer to that PING, and
// that flush reads the connection's last error only once nats.go has taken the loss, which replaces it.
// DefiniteOn must give ErrPublishDenied. It catches a DefiniteOn whose flush counts behind it only the
// publishes that the ask had noted as sent when the flush began, and so confirms no refusal that came in
// before the ask noted its publish.
func TestARefusedPublishIsTheAnswerWhereItsRefusalCameBeforeTheAskCountedItsPublish(t *testing.T) {
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ publish: { deny: ["definite.denied"] } }`})
	dialer := &publishCutDialer{afterItsAnswer: true}
	var own atomic.Pointer[nats.Conn]
	lostAfterThePublish, lostBeforeTheLastErrorRead := make(chan bool, 1), make(chan bool, 1)
	published := func(conn *nats.Conn) { untilLost(&own, conn, lostAfterThePublish) }
	flushed := func(conn *nats.Conn) { untilLost(&own, conn, lostBeforeTheLastErrorRead) }
	definiteAskPublished.Store(&published)
	definiteFlushed.Store(&flushed)
	t.Cleanup(func() {
		definiteAskPublished.Store(nil)
		definiteFlushed.Store(nil)
	})
	got := definiteWithin(t, connectBudget, ownDial(&own, DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer))), askFor("definite.denied"))
	if !dialer.cut() {
		t.Fatalf("the connection was not cut at the answer to a flush after the refusal; the ask answered %v", got.err)
	}
	lostBy(t, "the ask went on past its publish", lostAfterThePublish)
	lostBy(t, "DefiniteOn's flush read the connection's last error", lostBeforeTheLastErrorRead)
	if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the ask whose publish was refused before it noted the publish answered %v, %v, want ErrPublishDenied", got.reply, got.err)
	}
}

// TestARefusedPublishIsTheAnswerWhereItsReplySubscriptionWasRefusedToo asks a subject that its user may
// not publish to, on a connection of DefiniteOn's own whose user may not subscribe to the ask's reply
// subject either. The connection is cut right after the answer to the ask's flush, the ask reads the
// connection's last error only once nats.go has taken the loss, which replaces it, and nats.go's report
// of the publish's refusal is held back behind the report of the subscription's. DefiniteOn must give
// ErrPublishDenied. It catches an ask that gives the refusal of its reply subscription once the
// connection is lost without first hearing every report that came in before the loss, among them the
// refusal of its publish, which the flush's answer confirmed.
func TestARefusedPublishIsTheAnswerWhereItsReplySubscriptionWasRefusedToo(t *testing.T) {
	seed, user := testnats.User(t)
	_, url := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: user, Permissions: `{ publish: { deny: ["definite.denied"] }, subscribe: { deny: ["_INBOX.>"] } }`})
	dialer := &publishCutDialer{afterItsAnswer: true}
	var own atomic.Pointer[nats.Conn]
	lost, held, answered := make(chan bool, 1), make(chan struct{}, 1), make(chan struct{})
	flushed := func(conn *nats.Conn) { untilLost(&own, conn, lost) }
	heard := func(conn *nats.Conn, err error) {
		if _, refused := publishRefusalOf(err); !refused || conn != own.Load() {
			return
		}
		select {
		case held <- struct{}{}:
		default:
		}
		select {
		case <-answered:
		case <-time.After(connectBudget / 4):
		}
	}
	definiteAskFlushAnswered.Store(&flushed)
	definiteRefusalHeard.Store(&heard)
	t.Cleanup(func() {
		definiteAskFlushAnswered.Store(nil)
		definiteRefusalHeard.Store(nil)
	})
	got := definiteWithin(t, connectBudget, ownDial(&own, DialWith(url, testnats.SeedOption(t, seed), nats.SetCustomDialer(dialer))), askFor("definite.denied"))
	close(answered)
	if !dialer.cut() {
		t.Fatalf("the connection was not cut at the answer to the ask's flush; the ask answered %v", got.err)
	}
	lostBy(t, "the ask read the connection's last error", lost)
	select {
	case <-held:
	case <-time.After(connectBudget):
		t.Fatal("nats.go reported no refusal of the publish")
	}
	if !errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, ErrNoDefiniteAnswer) {
		t.Fatalf("the ask whose reply subscription and publish were both refused answered %v, %v, want ErrPublishDenied", got.reply, got.err)
	}
}

// TestADefiniteAskCountsItsFlushBehindTheSubjectItSentWhereItsCallerReusesItsMessage asks on a
// connection of DefiniteOn's own and holds the ask's flush as the answer to its PING comes in, until the
// reply has come in, the ask has returned, and DefiniteOn's call has given the message that it asked with
// another subject. The connection must count that flush behind the subject that the ask sent, and never
// behind the new one. It catches an ask whose flush reads the caller's message after the ask returned.
func TestADefiniteAskCountsItsFlushBehindTheSubjectItSentWhereItsCallerReusesItsMessage(t *testing.T) {
	_, url := testnats.Start(t)
	serveAnswered(t, url, "definite.asked")
	var own atomic.Pointer[nats.Conn]
	reused := make(chan struct{})
	flushed := func(conn *nats.Conn) {
		if conn == own.Load() {
			<-reused
		}
	}
	definiteAskFlushAnswered.Store(&flushed)
	t.Cleanup(func() { definiteAskFlushAnswered.Store(nil) })
	counted := make(chan []string, 1)
	got := definiteWithin(t, connectBudget, ownDial(&own, DialWith(url)), func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		refusals := askRefusalsOf(nc)
		msg := &nats.Msg{Subject: "definite.asked"}
		reply, err := AskDefinitely(ctx, nc, msg)
		msg.Subject = "definite.other"
		close(reused)
		counted <- flushedOn(ctx, refusals)
		return reply, err
	})
	var subjects []string
	select {
	case subjects = <-counted:
	case <-time.After(connectBudget):
		t.Fatal("DefiniteOn's call did not return")
	}
	if got.err != nil || got.reply == nil || !slices.Equal(subjects, []string{"definite.asked"}) {
		t.Fatalf("the ask whose caller gave its message another subject once it returned answered %v, %v, and its connection counted a flush behind %v, want the reply and a flush behind [definite.asked]", got.reply, got.err, subjects)
	}
}

func flushedOn(ctx context.Context, refusals *askRefusals) []string {
	if refusals == nil {
		return nil
	}
	for {
		refusals.mu.Lock()
		subjects := slices.Sorted(maps.Keys(refusals.flushed))
		refusals.mu.Unlock()
		if len(subjects) > 0 || ctx.Err() != nil {
			return subjects
		}
		time.Sleep(time.Millisecond)
	}
}

func ownDial(own *atomic.Pointer[nats.Conn], dial DefiniteDial) DefiniteDial {
	return func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := dial(ctx, settings)
		if err == nil {
			own.Store(nc)
		}
		return nc, err
	}
}

func untilLost(own *atomic.Pointer[nats.Conn], conn *nats.Conn, lost chan<- bool) {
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

func lostBy(t *testing.T, what string, seen <-chan bool) {
	t.Helper()
	select {
	case closed := <-seen:
		if !closed {
			t.Fatalf("nats.go had not taken the loss of the connection when %s", what)
		}
	case <-time.After(connectBudget):
		t.Fatalf("no call on DefiniteOn's own connection came to where %s", what)
	}
}

// TestADefiniteAskGivesTheAnswerThatCameInBeforeItsConnectionWasLost asks on a connection of
// DefiniteOn's own and cuts the connection right after the answer to the ask comes in: in one case a
// reply, which the responder sends only once the PING behind the publish is answered, so that the ask
// goes on to read it only once nats.go has taken the loss, and in the other the no-responders answer,
// which comes before the PING's answer, where the ask is held before its flush until nats.go has taken
// the loss, so that its flush fails. DefiniteOn must give the reply, and nats.ErrNoResponders. It
// catches an ask that reads its answer from a queue that nats.go empties when the connection closes, or
// that reads no answer where its flush failed: each gives no definite answer though the server answered.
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
			flushAnswered := make(chan struct{})
			if tc.served {
				serveAfter(t, url, "definite.lost", flushAnswered, &nats.Msg{Data: []byte("answered")})
			}
			dialer := &replyCutDialer{}
			var own atomic.Pointer[nats.Conn]
			lost := make(chan bool, 1)
			var answeredOnce sync.Once
			flushed := func(conn *nats.Conn) {
				if conn != own.Load() {
					return
				}
				answeredOnce.Do(func() { close(flushAnswered) })
				untilLost(&own, conn, lost)
			}
			begins := func(conn *nats.Conn) { untilLost(&own, conn, lost) }
			if tc.served {
				definiteAskFlushed.Store(&flushed)
			} else {
				definiteAskFlushBegins.Store(&begins)
			}
			t.Cleanup(func() {
				definiteAskFlushed.Store(nil)
				definiteAskFlushBegins.Store(nil)
			})
			got := definiteWithin(t, connectBudget, ownDial(&own, DialWith(url, nats.SetCustomDialer(dialer))), askFor("definite.lost"))
			if !dialer.cut() {
				t.Fatalf("the connection was not cut at the answer to the ask; the ask answered %v, %v", got.reply, got.err)
			}
			if !tc.served {
				lostBy(t, "the ask sent its flush", lost)
				if !errors.Is(got.err, nats.ErrNoResponders) || errors.Is(got.err, ErrNoDefiniteAnswer) {
					t.Fatalf("the ask whose connection was lost after the no-responders answer answered %v, %v, want nats.ErrNoResponders", got.reply, got.err)
				}
				return
			}
			lostBy(t, "the ask went on to read its reply", lost)
			if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" {
				t.Fatalf("the ask whose connection was lost after its reply came in answered %v, %v, want the reply", got.reply, got.err)
			}
		})
	}
}

func serveAfter(t *testing.T, url, subject string, gate <-chan struct{}, answer *nats.Msg) {
	t.Helper()
	responder := testnats.Connect(t, url)
	if _, err := responder.Subscribe(subject, func(m *nats.Msg) {
		select {
		case <-gate:
		case <-time.After(connectBudget):
		}
		_ = m.RespondMsg(&nats.Msg{Header: answer.Header, Data: answer.Data})
	}); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
}

// TestADefiniteAskGivesTheAnswerThatCameInWhileTheAnswerToItsFlushIsWithheld asks on a connection of
// DefiniteOn's own whose reads lose every answer to a PING after the connection's handshake, so that
// the ask's flush is never answered, and hold each message back until the first such answer is lost, so
// that the answer to the ask comes in after it: in one case a reply, in the other the no-responders
// answer. DefiniteOn must give that answer well before the end of its context.
// It catches an ask that reads its answer only once its flush returns, which here is at the end of the
// context, where DefiniteOn can end before the ask gives the answer that it holds.
func TestADefiniteAskGivesTheAnswerThatCameInWhileTheAnswerToItsFlushIsWithheld(t *testing.T) {
	for _, tc := range []struct {
		name   string
		served bool
	}{
		{name: "a reply", served: true},
		{name: "the no-responders answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			if tc.served {
				serveAnswered(t, url, "definite.unflushed")
			}
			dialer := &pongLossDialer{lost: make(chan struct{})}
			got := definiteWithin(t, connectBudget, DialWith(url, nats.SetCustomDialer(dialer)), askFor("definite.unflushed"))
			select {
			case <-dialer.lost:
			case <-time.After(connectBudget):
				t.Fatalf("no answer to a PING after the handshake was lost; the ask answered %v, %v", got.reply, got.err)
			}
			if !tc.served {
				if !errors.Is(got.err, nats.ErrNoResponders) || errors.Is(got.err, ErrNoDefiniteAnswer) || got.took >= connectBudget/2 {
					t.Fatalf("the ask whose flush went unanswered answered %v, %v after %s, want nats.ErrNoResponders within %s", got.reply, got.err, got.took, connectBudget/2)
				}
				return
			}
			if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" || got.took >= connectBudget/2 {
				t.Fatalf("the ask whose flush went unanswered answered %v, %v after %s, want the reply within %s", got.reply, got.err, got.took, connectBudget/2)
			}
		})
	}
}

type pongLossDialer struct {
	lost     chan struct{}
	lostOnce sync.Once
}

func (d *pongLossDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d *pongLossDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &pongLossConn{Conn: conn, dialer: d, buf: make([]byte, 32*1024)}, nil
}

type pongLossConn struct {
	net.Conn
	dialer   *pongLossDialer
	buf      []byte
	line     []byte
	ready    []byte
	held     []byte
	greeted  bool
	withheld bool
	readErr  error
}

func (c *pongLossConn) Read(p []byte) (int, error) {
	for len(c.ready) == 0 {
		if c.readErr != nil {
			return 0, c.readErr
		}
		n, err := c.Conn.Read(c.buf)
		for _, b := range c.buf[:n] {
			c.line = append(c.line, b)
			if b == '\n' {
				c.take(c.line)
				c.line = c.line[:0]
			}
		}
		c.readErr = err
	}
	n := copy(p, c.ready)
	c.ready = c.ready[n:]
	return n, nil
}

func (c *pongLossConn) take(line []byte) {
	pong := bytes.Equal(line, []byte("PONG\r\n"))
	switch {
	case pong && c.greeted:
		c.dialer.lostOnce.Do(func() { close(c.dialer.lost) })
		c.ready = append(c.ready, c.held...)
		c.held, c.withheld = nil, true
	case pong:
		c.greeted = true
		c.ready = append(c.ready, line...)
	case c.greeted && !c.withheld && (len(c.held) > 0 || bytes.HasPrefix(line, []byte("MSG ")) || bytes.HasPrefix(line, []byte("HMSG "))):
		c.held = append(c.held, line...)
	default:
		c.ready = append(c.ready, line...)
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

// TestARefusedReplySubscriptionOfTheDefiniteRepeatLeavesTheSendUncertain repeats an uncertain send on a
// connection of its own whose user may publish to the send's subject but may not subscribe to the reply
// subject of the repeat. The server's refusal of that subscription says nothing of what became of the
// first send, which may be stored. The send must keep its uncertainty. It catches a repeat that gives
// the refusal of its reply subscription as the send's answer, which would take a stored publish's
// uncertainty from its caller.
func TestARefusedReplySubscriptionOfTheDefiniteRepeatLeavesTheSendUncertain(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant("_INBOX.>"))
	const subject = "notifications.replies-refused"
	sent := func() *nats.Msg { return &nats.Msg{Subject: subject, Data: []byte("{}")} }
	admitted := func() (func(), error) { return func() {}, nil }
	for _, row := range []struct {
		name   string
		repeat func(context.Context, *nats.Conn) (any, error)
	}{
		{"stored publish", func(ctx context.Context, nc *nats.Conn) (any, error) {
			ack, err := publishDefinitely(ctx, nc, sent())
			return ack, err
		}},
		{"request", func(ctx context.Context, nc *nats.Conn) (any, error) {
			reply, err := askDefinitely(ctx, nc, sent(), nil)
			return reply, err
		}},
		{"window send", func(ctx context.Context, nc *nats.Conn) (any, error) {
			reply, err := askAdmitted(ctx, nc, sent(), nil, admitted)
			return reply, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refused atomic.Pointer[error]
			repeat := func(ctx context.Context, nc *nats.Conn) (any, error) {
				answer, err := row.repeat(ctx, nc)
				refused.Store(&err)
				return answer, err
			}
			_, err := answeredDefinitely(testnats.Context(t), client, any(nil), probeUncertainty(subject), repeat)
			seen := refused.Load()
			if seen == nil {
				t.Fatalf("the %s's repeat never ran", row.name)
			}
			if !errors.Is(*seen, nats.ErrPermissionViolation) || errors.Is(*seen, ErrPublishDenied) || !strings.Contains((*seen).Error(), "Subscription") {
				t.Fatalf("the %s's repeat ended with %v, want the refusal of its reply subscription alone, so the row tested no such refusal", row.name, *seen)
			}
			if !errors.Is(err, ErrPublishUncertain) || strings.Contains(err.Error(), "Subscription") {
				t.Fatalf("the %s whose repeat only had its reply subscription refused = %v, want the send's uncertainty", row.name, err)
			}
		})
	}
}
