package testdb

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const faultMetBound = 10 * time.Second

// Cut is how a fault breaks the client's connection at the COMMIT it meets.
type Cut int

const (
	CutBeforeCommit Cut = iota + 1
	CutAfterCommit
	CutAfterCommitRefusing
)

// CommitFaults is dsn through a TCP proxy on 127.0.0.1 that passes the Postgres protocol unchanged
// until a fault is armed.
//
// An armed fault applies once, to the next Query message whose text, trimmed and in lower case, is
// `commit`, on a connection whose transaction has sent SQL containing the fault's match since its
// last Query message starting with `begin`; an empty match matches any transaction. A Query
// message and a Parse message send their SQL, and so does a Bind message, through the SQL the
// connection's Parse gave the prepared statement it names, because pgx runs a statement it has
// cached with a Bind alone. The channel a fault answers closes once the fault has met its COMMIT,
// and a test waits on it only through Met or PassAgainAfter. Arming a fault while another is
// still pending fails the test.
//
// The URL comes from listenProxy, whose refusals print no value of the DSN.
// Every connection through the proxy closes when the test's context ends, before any cleanup
// runs, and the close drops any bytes a fault holds, so a hold of an hour never holds the test's
// end, even where a cleanup waits for the connection a held Commit has (a pool's Close). The
// proxy's own cleanup waits for its goroutines before the database is dropped (Database's cleanup
// is registered first, so it runs after this one).
func CommitFaults(t testing.TB, dsn string) (string, *CommitFault) {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the commit fault proxy", false)
	fault := &CommitFault{t: t, listener: listener, upstream: upstream, links: map[*link]struct{}{}}
	fault.wg.Add(1)
	go fault.serve()
	context.AfterFunc(t.Context(), fault.close)
	t.Cleanup(fault.close)
	return through, fault
}

// CommitFault is CommitFaults' proxy: the fault armed on it, whether it refuses connections, and
// the links open through it, closed with it.
type CommitFault struct {
	t        testing.TB
	listener net.Listener
	upstream string

	mu      sync.Mutex
	closed  bool
	refused bool
	armed   *armedFault
	links   map[*link]struct{}
	wg      sync.WaitGroup
}

type armedFault struct {
	match string
	meet  func(l *link, commit []byte, fired chan<- struct{})
	fired chan struct{}
}

// HoldReply arms a fault that writes its COMMIT to the server, closes its channel, and from then
// on holds the server's bytes to that client for hold.
func (f *CommitFault) HoldReply(match string, hold time.Duration) <-chan struct{} {
	f.t.Helper()
	return f.arm(match, func(l *link, commit []byte, fired chan<- struct{}) {
		l.mu.Lock()
		l.heldUntil = time.Now().Add(hold)
		l.mu.Unlock()
		_, _ = l.server.Write(commit)
		close(fired)
	})
}

// Cut arms a fault that breaks the client's connection at its COMMIT, as cut says, and closes its
// channel once the client's connection is closed.
func (f *CommitFault) Cut(match string, cut Cut) <-chan struct{} {
	f.t.Helper()
	switch cut {
	case CutBeforeCommit:
		return f.arm(match, func(l *link, _ []byte, fired chan<- struct{}) {
			f.untrack(l)
			close(fired)
		})
	case CutAfterCommit:
		return f.arm(match, func(l *link, commit []byte, fired chan<- struct{}) {
			l.dropReply(func() {
				f.untrack(l)
				close(fired)
			})
			_, _ = l.server.Write(commit)
		})
	case CutAfterCommitRefusing:
		return f.arm(match, func(l *link, commit []byte, fired chan<- struct{}) {
			l.dropReply(func() {
				f.Refuse(true)
				close(fired)
			})
			_, _ = l.server.Write(commit)
		})
	}
	f.t.Fatalf("testdb: Cut %d is none of CutBeforeCommit, CutAfterCommit and CutAfterCommitRefusing", cut)
	return nil
}

// Refuse(true) closes every open connection through the proxy and closes each new one at once.
// Refuse(false) passes new connections again.
func (f *CommitFault) Refuse(refused bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused = refused
	if refused {
		for l := range f.links {
			l.end()
		}
		clear(f.links)
	}
}

// PassAgainAfter passes new connections again, as Refuse(false) does, two seconds after fired
// closes, or thirty seconds after the call if fired never closes. Fired is the channel of a fault
// that refuses (CutAfterCommitRefusing): for two seconds the caller it refused fails to read its
// commit's outcome, and it still waits inside its bound when the store answers again.
func (f *CommitFault) PassAgainAfter(fired <-chan struct{}) {
	go func() {
		select {
		case <-fired:
			time.Sleep(2 * time.Second)
		case <-time.After(30 * time.Second):
		}
		f.Refuse(false)
	}()
}

// Met waits for fired, the channel of an armed fault, for at most testwait.Bounded(t,
// faultMetBound, time.Second), and fails the test if the fault met no COMMIT by then.
func Met(t *testing.T, fired <-chan struct{}) {
	t.Helper()
	bound := testwait.Bounded(t, faultMetBound, time.Second)
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-fired:
		return
	case <-timer.C:
	}
	select {
	case <-fired:
	default:
		t.Fatalf("the armed fault met no COMMIT within %s: its match names no SQL that transaction sent", bound)
	}
}

func (f *CommitFault) arm(match string, meet func(l *link, commit []byte, fired chan<- struct{})) <-chan struct{} {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.armed != nil {
		f.t.Fatalf("testdb: a fault is armed while another still waits for its COMMIT, the one matching %q", f.armed.match)
	}
	f.armed = &armedFault{match: match, meet: meet, fired: make(chan struct{})}
	return f.armed.fired
}

func (f *CommitFault) take(l *link) *armedFault {
	f.mu.Lock()
	defer f.mu.Unlock()
	fault := f.armed
	if fault == nil || !l.sentHolds(fault.match) {
		return nil
	}
	f.armed = nil
	return fault
}

func (f *CommitFault) serve() {
	defer f.wg.Done()
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", f.upstream)
		if err != nil {
			_ = client.Close()
			continue
		}
		l := &link{client: client, server: server, ended: make(chan struct{}), statements: map[string]string{}}
		if !f.track(l) {
			continue
		}
		f.wg.Add(2)
		go func() {
			defer f.wg.Done()
			l.answer()
			f.untrack(l)
		}()
		go func() {
			defer f.wg.Done()
			f.relay(l)
			f.untrack(l)
		}()
	}
}

func (f *CommitFault) track(l *link) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.refused {
		l.end()
		return false
	}
	f.links[l] = struct{}{}
	return true
}

func (f *CommitFault) untrack(l *link) {
	f.mu.Lock()
	delete(f.links, l)
	f.mu.Unlock()
	l.end()
}

func (f *CommitFault) close() {
	f.mu.Lock()
	f.closed = true
	_ = f.listener.Close()
	for l := range f.links {
		l.end()
	}
	clear(f.links)
	f.mu.Unlock()
	f.wg.Wait()
}

func (f *CommitFault) relay(l *link) {
	in := bufio.NewReader(l.client)
	out := bufio.NewWriter(l.server)
	untyped := true
	for {
		message, err := nextMessage(in, untyped)
		if err != nil {
			return
		}
		if untyped {
			untyped = negotiates(message)
		} else if l.read(message) {
			if fault := f.take(l); fault != nil {
				if out.Flush() != nil {
					return
				}
				fault.meet(l, message, fault.fired)
				continue
			}
		}
		if _, err := out.Write(message); err != nil {
			return
		}
		if in.Buffered() == 0 {
			if err := out.Flush(); err != nil {
				return
			}
		}
	}
}

const maxStartupLength = 10000

func nextMessage(in *bufio.Reader, untyped bool) ([]byte, error) {
	header := 5
	if untyped {
		header = 4
	}
	head, err := in.Peek(header)
	if err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint32(head[header-4:]))
	if length < 4 || untyped && (length < 8 || length > maxStartupLength) {
		return nil, fmt.Errorf("a message of length %d is none the server reads", length)
	}
	message := make([]byte, header-4+length)
	if _, err := io.ReadFull(in, message); err != nil {
		return nil, err
	}
	return message, nil
}

func negotiates(message []byte) bool {
	const sslRequest, gssEncRequest = 80877103, 80877104
	code := binary.BigEndian.Uint32(message[4:8])
	return code == sslRequest || code == gssEncRequest
}

type link struct {
	client, server net.Conn
	ended          chan struct{}
	endOnce        sync.Once

	statements map[string]string
	sent       []string

	mu        sync.Mutex
	heldUntil time.Time
	onReply   func()
}

func (l *link) read(message []byte) bool {
	body := message[5:]
	switch message[0] {
	case 'Q':
		sql, _ := cString(body)
		switch text := strings.ToLower(strings.TrimSpace(sql)); {
		case text == "commit":
			return true
		case strings.HasPrefix(text, "begin"):
			l.sent = l.sent[:0]
		default:
			l.sent = append(l.sent, sql)
		}
	case 'P':
		name, rest := cString(body)
		sql, _ := cString(rest)
		l.statements[name] = sql
		l.sent = append(l.sent, sql)
	case 'B':
		_, rest := cString(body)
		statement, _ := cString(rest)
		if sql, ok := l.statements[statement]; ok {
			l.sent = append(l.sent, sql)
		}
	}
	return false
}

func (l *link) sentHolds(match string) bool {
	if match == "" {
		return true
	}
	for _, sql := range l.sent {
		if strings.Contains(sql, match) {
			return true
		}
	}
	return false
}

func (l *link) dropReply(reply func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onReply = reply
}

func (l *link) answer() {
	buffer := make([]byte, 64<<10)
	var dropped []byte
	for {
		n, err := l.server.Read(buffer)
		if n > 0 {
			l.mu.Lock()
			heldUntil, reply := l.heldUntil, l.onReply
			l.mu.Unlock()
			if reply != nil {
				dropped = append(dropped, buffer[:n]...)
				if readyForQuery(dropped) {
					reply()
					return
				}
			} else {
				if !l.waitUntil(heldUntil) {
					return
				}
				if _, err := l.client.Write(buffer[:n]); err != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (l *link) waitUntil(held time.Time) bool {
	wait := time.Until(held)
	if wait <= 0 {
		return true
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-l.ended:
		return false
	}
}

func (l *link) end() {
	l.endOnce.Do(func() {
		_ = l.client.Close()
		_ = l.server.Close()
		close(l.ended)
	})
}

func readyForQuery(answer []byte) bool {
	for len(answer) >= 5 {
		length := int(binary.BigEndian.Uint32(answer[1:5]))
		if len(answer) < 1+length {
			return false
		}
		if answer[0] == 'Z' {
			return true
		}
		answer = answer[1+length:]
	}
	return false
}

func cString(b []byte) (string, []byte) {
	end := bytes.IndexByte(b, 0)
	if end < 0 {
		return string(b), nil
	}
	return string(b[:end]), b[end+1:]
}
