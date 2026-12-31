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

type Cut int

const (
	CutBeforeCommit Cut = iota + 1
	CutAfterCommit
	CutAfterCommitRefusing
)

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
	// statement, where it is set, is the text of the message the fault holds; else it holds the
	// transaction's COMMIT.
	statement string
	meet      func(l *link, commit []byte, fired chan<- struct{})
	fired     chan struct{}
}

func (f *CommitFault) HoldReply(match string, hold time.Duration) <-chan struct{} {
	f.t.Helper()
	return f.arm(match, "", func(l *link, commit []byte, fired chan<- struct{}) {
		l.mu.Lock()
		l.heldUntil = time.Now().Add(hold)
		l.mu.Unlock()
		_, _ = l.server.Write(commit)
		close(fired)
	})
}

// HoldCommit keeps the COMMIT of the transaction that sent match from the server until release
// runs, and closes held when that COMMIT arrives: the test acts after the transaction's last
// statement and before its commit. The test's end releases it too.
func (f *CommitFault) HoldCommit(match string) (held <-chan struct{}, release func()) {
	f.t.Helper()
	released := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(released) }) }
	f.t.Cleanup(release)
	return f.arm(match, "", func(l *link, commit []byte, fired chan<- struct{}) {
		close(fired)
		select {
		case <-released:
			_, _ = l.server.Write(commit)
		case <-l.ended:
		}
	}), release
}

// HoldStatement keeps the first message whose SQL holds statement, of the transaction that sent
// match, from the server until release runs, and closes held when that message arrives: the test
// acts between the statements before it and that one. The test's end releases it too.
func (f *CommitFault) HoldStatement(match, statement string) (held <-chan struct{}, release func()) {
	f.t.Helper()
	released := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(released) }) }
	f.t.Cleanup(release)
	return f.arm(match, statement, func(l *link, message []byte, fired chan<- struct{}) {
		close(fired)
		select {
		case <-released:
			_, _ = l.server.Write(message)
		case <-l.ended:
		}
	}), release
}

func (f *CommitFault) Cut(match string, cut Cut) <-chan struct{} {
	f.t.Helper()
	switch cut {
	case CutBeforeCommit:
		return f.arm(match, "", func(l *link, _ []byte, fired chan<- struct{}) {
			f.untrack(l)
			close(fired)
		})
	case CutAfterCommit:
		return f.arm(match, "", func(l *link, commit []byte, fired chan<- struct{}) {
			l.dropReply(func() {
				f.untrack(l)
				close(fired)
			})
			_, _ = l.server.Write(commit)
		})
	case CutAfterCommitRefusing:
		return f.arm(match, "", func(l *link, commit []byte, fired chan<- struct{}) {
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

func (f *CommitFault) arm(match, statement string, meet func(l *link, commit []byte, fired chan<- struct{})) <-chan struct{} {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.armed != nil {
		f.t.Fatalf("testdb: a fault is armed while another still waits for its COMMIT, the one matching %q", f.armed.match)
	}
	f.armed = &armedFault{match: match, statement: statement, meet: meet, fired: make(chan struct{})}
	return f.armed.fired
}

func (f *CommitFault) take(l *link, commit bool, message []byte) *armedFault {
	f.mu.Lock()
	defer f.mu.Unlock()
	fault := f.armed
	if fault == nil || !l.sentHolds(fault.match) {
		return nil
	}
	if fault.statement == "" && !commit || fault.statement != "" && !strings.Contains(sqlOf(message), fault.statement) {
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
		} else if commit := l.read(message); commit || f.holdsStatement() {
			if fault := f.take(l, commit, message); fault != nil {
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

// holdsStatement says whether the armed fault holds a statement, not a COMMIT.
func (f *CommitFault) holdsStatement() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.armed != nil && f.armed.statement != ""
}

// sqlOf is the SQL of a simple query or of a Parse message, and "" for any other message.
func sqlOf(message []byte) string {
	body := message[5:]
	switch message[0] {
	case 'Q':
		sql, _ := cString(body)
		return sql
	case 'P':
		_, rest := cString(body)
		sql, _ := cString(rest)
		return sql
	}
	return ""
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
