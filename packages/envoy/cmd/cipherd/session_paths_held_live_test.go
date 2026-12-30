//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldRead struct {
	statement []string
	process   chan int
	goOn      chan struct{}
}

type silence struct {
	begun atomic.Bool
	asked atomic.Int64
}

type silencer struct {
	statement string
	after     bool
	begun     chan struct{}
}

type databaseReads struct {
	trips atomic.Int64

	mu     sync.Mutex
	next   *heldRead
	open   map[*silence]bool
	silent bool
	ends   *silencer
}

func (d *databaseReads) opened() (silent *silence, ended func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.open == nil {
		d.open = map[*silence]bool{}
	}
	silent = &silence{}
	silent.begun.Store(d.silent)
	d.open[silent] = true
	return silent, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.open, silent)
	}
}

// goSilentAt takes every connection, each later one too, out of the conversation at the first message that
// holds statement, just before the server gets it or just after.
func (d *databaseReads) goSilentAt(statement string, after bool) (begun <-chan struct{}) {
	ends := &silencer{statement, after, make(chan struct{})}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ends = ends
	return ends.begun
}

func (d *databaseReads) goSilent() {
	d.mu.Lock()
	d.silent = true
	d.mu.Unlock()
	d.silenceEachOpenConnection()
}

// speak lets the connections that are opened from now on through. A connection that went silent stays so.
func (d *databaseReads) speak() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.silent = false
}

func (d *databaseReads) silencedBy(message []byte, after bool) {
	d.mu.Lock()
	ends := d.ends
	if ends == nil || ends.after != after || !bytes.Contains(message, []byte(ends.statement)) {
		d.mu.Unlock()
		return
	}
	d.ends = nil
	d.mu.Unlock()
	d.goSilent()
	close(ends.begun)
}

func (d *databaseReads) silenceEachOpenConnection() []*silence {
	d.mu.Lock()
	defer d.mu.Unlock()
	silenced := slices.Collect(maps.Keys(d.open))
	for _, silent := range silenced {
		silent.begun.Store(true)
	}
	return silenced
}

func (d *databaseReads) hold(statement ...string) *heldRead {
	held := &heldRead{statement: statement, process: make(chan int, 1), goOn: make(chan struct{})}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.next = held
	return held
}

func (d *databaseReads) take(statement string) *heldRead {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.next == nil {
		return nil
	}
	for _, word := range d.next.statement {
		if !strings.Contains(statement, word) {
			return nil
		}
	}
	held := d.next
	d.next = nil
	return held
}

func (d *databaseReads) relay(t *testing.T, databaseURL string, process int) string {
	t.Helper()
	address, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	database := address.Host
	address.Host = listener.Addr().String()
	query := address.Query()
	query.Set("sslmode", "disable")
	query.Del("connect_timeout")
	address.RawQuery = query.Encode()

	ctx, end := context.WithCancel(context.Background())
	var passing sync.WaitGroup
	passing.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			passing.Go(func() { d.pass(ctx, process, client, database) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		end()
		passing.Wait()
	})
	return address.String()
}

func (d *databaseReads) pass(ctx context.Context, process int, client net.Conn, database string) {
	defer client.Close()
	server, err := (&net.Dialer{}).DialContext(ctx, "tcp", database)
	if err != nil {
		return
	}
	defer server.Close()
	defer context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = server.Close()
	})()
	silent, ended := d.opened()
	defer ended()
	var held atomic.Pointer[heldRead]
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		defer server.Close()
		d.passQuestions(client, server, &held, silent)
		if silent.begun.Load() {
			<-ctx.Done()
		}
	}()
	d.passAnswers(ctx, process, server, client, &held, silent)
	if silent.begun.Load() {
		<-ctx.Done()
	}
	_ = client.Close()
	<-asked
}

func (d *databaseReads) passQuestions(client io.Reader, server io.Writer, held *atomic.Pointer[heldRead], silent *silence) {
	in := bufio.NewReader(client)
	message, err := postgresMessage(in, false)
	statements := map[string]string{}
	for ; err == nil; message, err = postgresMessage(in, true) {
		switch message[0] {
		case 'P':
			name, rest, _ := bytes.Cut(message[5:], []byte{0})
			statement, _, _ := bytes.Cut(rest, []byte{0})
			statements[string(name)] = string(statement)
		case 'B':
			_, rest, _ := bytes.Cut(message[5:], []byte{0})
			name, _, _ := bytes.Cut(rest, []byte{0})
			if read := d.take(statements[string(name)]); read != nil {
				held.Store(read)
			}
		}
		d.silencedBy(message, false)
		if silent.begun.Load() {
			if message[0] == 'S' || message[0] == 'Q' {
				silent.asked.Add(1)
			}
			continue
		}
		if _, err := server.Write(message); err != nil {
			return
		}
		d.silencedBy(message, true)
	}
}

func (d *databaseReads) passAnswers(ctx context.Context, process int, server io.Reader, client io.Writer, held *atomic.Pointer[heldRead], silent *silence) {
	const readyForQuery = 'Z'
	out := bufio.NewReader(server)
	var answer []byte
	for {
		message, err := postgresMessage(out, true)
		if err != nil {
			return
		}
		answer = append(answer, message...)
		if message[0] == readyForQuery {
			d.trips.Add(1)
		}
		if read := held.Load(); read != nil {
			if message[0] != readyForQuery {
				continue
			}
			held.Store(nil)
			read.process <- process
			select {
			case <-read.goOn:
			case <-ctx.Done():
				return
			}
		}
		if !silent.begun.Load() {
			if _, err := client.Write(answer); err != nil {
				return
			}
		}
		answer = answer[:0]
	}
}

func postgresMessage(in io.Reader, typed bool) ([]byte, error) {
	length := 4
	if typed {
		length = 5
	}
	header := make([]byte, length)
	if _, err := io.ReadFull(in, header); err != nil {
		return nil, err
	}
	size := int(binary.BigEndian.Uint32(header[length-4:])) - 4
	if size < 0 {
		return nil, errors.New("a message of PostgreSQL's protocol is shorter than its length")
	}
	message := append(header, make([]byte, size)...)
	_, err := io.ReadFull(in, message[length:])
	return message, err
}

type loginWire struct {
	user testnats.StaticUser
	seed string

	mu       sync.Mutex
	requests []*nats.Msg
	answers  map[string]*nats.Msg
}

func newLoginWire(t *testing.T) *loginWire {
	t.Helper()
	seed, key := testnats.User(t)
	return &loginWire{seed: seed, answers: map[string]*nats.Msg{}, user: testnats.StaticUser{
		NKey: key, Publish: []string{"login.wire.publishes.nothing"}, Subscribe: []string{"$SYS.REQ.USER.AUTH", "$SYS._INBOX.>"},
	}}
}

func (w *loginWire) listen(t *testing.T, hub string) {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, hub, w.seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	for subject, hear := range map[string]func(*nats.Msg){
		"$SYS.REQ.USER.AUTH": func(msg *nats.Msg) { w.requests = append(w.requests, msg) },
		"$SYS._INBOX.>":      func(msg *nats.Msg) { w.answers[msg.Subject] = msg },
	} {
		if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			w.mu.Lock()
			defer w.mu.Unlock()
			hear(msg)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

type signedLogin struct{ asked, ends time.Time }

func (w *loginWire) login(t *testing.T, s *pathStand, session string, number int) signedLogin {
	t.Helper()
	key, err := nkeys.FromSeed([]byte(s.keys.XKeySeed))
	if err != nil {
		t.Fatal(err)
	}
	return testwait.Until(t, fmt.Sprintf("the hub to get login %d of %s", number, session), func() ([]signedLogin, bool) {
		logins := w.signed(t, key, session)
		return logins, len(logins) >= number
	})[number-1]
}

func (w *loginWire) signed(t *testing.T, key nkeys.KeyPair, session string) []signedLogin {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var logins []signedLogin
	for _, msg := range w.requests {
		answer := w.answers[msg.Reply]
		if answer == nil {
			continue
		}
		open := func(data []byte) string {
			opened, err := key.Open(data, msg.Header.Get("Nats-Server-Xkey"))
			if err != nil {
				t.Fatalf("a message between the hub and an auth process does not open: %v", err)
			}
			return string(opened)
		}
		request, err := jwt.DecodeAuthorizationRequestClaims(open(msg.Data))
		if err != nil {
			t.Fatal(err)
		}
		response, err := jwt.DecodeAuthorizationResponseClaims(open(answer.Data))
		if err != nil {
			t.Fatal(err)
		}
		if response.Jwt == "" {
			continue
		}
		user, err := jwt.DecodeUserClaims(response.Jwt)
		if err != nil {
			t.Fatal(err)
		}
		if user.Name == "session/"+session {
			logins = append(logins, signedLogin{time.Unix(request.IssuedAt, 0), time.Unix(user.Expires, 0)})
		}
	}
	return logins
}

func awaitEndOfSecond(t *testing.T) time.Time {
	t.Helper()
	return testwait.UntilPolling(t, time.Millisecond, "the last part of a second", func() (time.Time, bool) {
		now := time.Now()
		next := now.Truncate(time.Second).Add(time.Second)
		left := next.Sub(now)
		return next, left > 100*time.Millisecond && left < 130*time.Millisecond
	})
}

func awaitTime(t *testing.T, at time.Time) {
	t.Helper()
	testwait.UntilPolling(t, time.Millisecond, "the time "+at.Format(time.RFC3339Nano), func() (time.Time, bool) {
		now := time.Now()
		return now, !now.Before(at)
	})
}

func (p pathSession) admittedInTime(t *testing.T, in signedIn, unread float64) bool {
	t.Helper()
	if in.err == nil {
		t.Cleanup(in.conn.Close)
		return true
	}
	limit := time.Second
	if p.refusedUnread(t, unread) {
		limit = hubPathLimit
	}
	if in.took < limit {
		t.Fatalf("the held sign-in ended after %s with %v, want a login: the auth service waits for %s", in.took, in.err, limit)
	}
	t.Logf("the held sign-in took %s and got no login (%v): once more with a new session", in.took, in.err)
	return false
}

// The login of this test's build lasts 5 s and so does the path before a change: nothing is in reserve.
func TestAHeldSignInsLoginEndsInTime(t *testing.T) {
	t.Parallel()
	const life = 5 * time.Second
	wire := newLoginWire(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild(life.String()), wire.user)
	wire.listen(t, s.hub)
	reads := &databaseReads{}
	s.start(t, []string{offersNative, "BROKER_DATABASE_URL=" + reads.relay(t, s.databaseURL, 0)},
		[]string{offersNative, "BROKER_DATABASE_URL=" + reads.relay(t, s.databaseURL, 1)})
	sessions := 0
	begun := func(t *testing.T) (p pathSession, token string, unread float64) {
		t.Helper()
		sessions++
		p = s.session(t, fmt.Sprintf("ses_held_%d", sessions))
		token, _, _ = p.token(t, s.brokers[0])
		p.admitted(t, token, "legacy").Close()
		return p, token, p.unreadPaths(t)
	}

	t.Run("a change is made after the sign-in read the path", func(t *testing.T) {
		testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held over a change and is admitted", func() (string, bool) {
			p, token, unread := begun(t)
			read := reads.hold("session_paths", "for share")
			awaitEndOfSecond(t)
			signing := p.signInMeanwhile(token)
			process := testwait.Receive(t, "the sign-in to read the path", read.process)
			status, answer := s.askOf(t, s.brokers[1-process], p.name, pathAsked{Transfer: moveID(sessions), From: "legacy", To: "native"})
			text, _ := answer["from_path_ends"].(string)
			fromPathEnds, err := time.Parse(time.RFC3339Nano, text)
			if status != http.StatusOK || err != nil {
				t.Fatalf("the change of %s = %d %v, want 200 with from_path_ends (%v)", p.name, status, answer, err)
			}
			awaitTime(t, fromPathEnds.Add(-life).Truncate(time.Second).Add(time.Second))
			close(read.goOn)
			in := testwait.Receive(t, "the end of the held sign-in", signing)
			if !p.admittedInTime(t, in, unread) {
				return "the sign-in was held too long", false
			}
			if got, err := pathOf(in.conn, p.name); err != nil || got != "legacy" {
				t.Fatalf("the held sign-in has the rights of %q (%v), want the path that it read, legacy", got, err)
			}
			if login := wire.login(t, s, p.name, 2); login.ends.After(fromPathEnds) {
				t.Errorf("the login that was judged by the path before the change ends at %s, after from_path_ends at %s", login.ends.UTC(), fromPathEnds)
			}
			return "", true
		})
	})

	t.Run("the auth process's clock is in the next second when it fixes the end", func(t *testing.T) {
		testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held into the second after its request", func() (string, bool) {
			p, token, unread := begun(t)
			read := reads.hold("a.active from oauth_access_tokens a")
			next := awaitEndOfSecond(t)
			signing := p.signInMeanwhile(token)
			testwait.Receive(t, "the sign-in to read its token", read.process)
			awaitTime(t, next)
			close(read.goOn)
			if in := testwait.Receive(t, "the end of the held sign-in", signing); !p.admittedInTime(t, in, unread) {
				return "the sign-in was held too long", false
			}
			login := wire.login(t, s, p.name, 2)
			if !login.asked.Before(next) {
				return "the hub asked in the second in which the sign-in went on", false
			}
			if want := login.asked.Add(life); !login.ends.Equal(want) {
				t.Errorf("the login ends at %s, want %s: %s after the hub's request, whatever the auth process's clock says", login.ends.UTC(), want.UTC(), life)
			}
			return "", true
		})
	})
}
