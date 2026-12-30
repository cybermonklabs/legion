//go:build testhooks

package apitest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type HeldBackBody struct {
	t          *testing.T
	Connection net.Conn
	reader     *bufio.Reader
	Sent       int
}

func SendPartOfBody(t *testing.T, address, method, target string, header http.Header, size int, first []byte) *HeldBackBody {
	t.Helper()
	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial %s: %v", address, err)
	}
	testcleanup.Add(t, func() { connection.Close() })
	bound, _ := testwait.Context(t).Deadline()
	if err := connection.SetDeadline(bound); err != nil {
		t.Fatal(err)
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "%s %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n", method, target, address, size)
	if err := header.Write(&head); err != nil {
		t.Fatal(err)
	}
	head.WriteString("\r\n")
	if _, err := connection.Write(head.Bytes()); err != nil {
		t.Fatalf("send the request's head: %v", err)
	}
	if _, err := connection.Write(first); err != nil {
		t.Fatalf("send %d bytes of the %d-byte body before reading the answer: %v", len(first), size, err)
	}
	return &HeldBackBody{t: t, Connection: connection, reader: bufio.NewReader(connection), Sent: head.Len() + len(first)}
}

func (b *HeldBackBody) Finish(rest []byte) (*http.Response, []byte) {
	b.t.Helper()
	if _, err := b.Connection.Write(rest); err != nil {
		b.t.Fatalf("send the rest of the body: %v", err)
	}
	return b.Answer()
}

func (b *HeldBackBody) Answer() (*http.Response, []byte) {
	b.t.Helper()
	response, err := http.ReadResponse(b.reader, nil)
	if err != nil {
		b.t.Fatalf("read the answer: %v", err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		b.t.Fatalf("read the answer's body: %v", err)
	}
	return response, answer
}

func (b *HeldBackBody) ClosedByServer() bool {
	b.t.Helper()
	bound, _ := testwait.Context(b.t).Deadline()
	if err := b.Connection.SetReadDeadline(bound); err != nil {
		b.t.Fatal(err)
	}
	_, err := b.reader.ReadByte()
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
}

type DeadlineListener struct {
	net.Listener
	mu    sync.Mutex
	conns map[string]*DeadlineConn
}

func (l *DeadlineListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	recorded := &DeadlineConn{Conn: conn}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conns == nil {
		l.conns = map[string]*DeadlineConn{}
	}
	l.conns[conn.RemoteAddr().String()] = recorded
	return recorded, nil
}

func (l *DeadlineListener) Of(t *testing.T, local net.Addr) *DeadlineConn {
	t.Helper()
	return testwait.Until(t, "the server to accept the connection from "+local.String(), func() (*DeadlineConn, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		conn, accepted := l.conns[local.String()]
		return conn, accepted
	})
}

var netHTTPAbort = time.Unix(1, 0)

type DeadlineConn struct {
	net.Conn
	mu            sync.Mutex
	deadline      time.Time
	ended         []time.Time
	read, written int
	reading       bool
	reached       bool
}

func (c *DeadlineConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	c.reading = true
	c.mu.Unlock()
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reading = false
	c.read += n
	if errors.Is(err, os.ErrDeadlineExceeded) {
		c.ended = append(c.ended, c.deadline)
	}
	return n, err
}

func (c *DeadlineConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.written += len(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *DeadlineConn) SetReadDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = at
	return c.Conn.SetReadDeadline(c.onSocketLocked())
}

func (c *DeadlineConn) SetDeadline(at time.Time) error {
	if err := c.SetReadDeadline(at); err != nil {
		return err
	}
	return c.Conn.SetWriteDeadline(at)
}

// CloseWrite half-closes the socket, as net/http does a connection it closes after answering a
// request whose body it left unread (closeWriteAndWait, before its pause of rstAvoidanceDelay):
// the client reads the connection's end at once. A connection without CloseWrite is closed only
// after that pause, 500 ms of wall clock.
func (c *DeadlineConn) CloseWrite() error {
	return c.Conn.(*net.TCPConn).CloseWrite()
}

func (c *DeadlineConn) onSocketLocked() time.Time {
	switch {
	case c.deadline.IsZero() || c.deadline.Equal(netHTTPAbort):
		return c.deadline
	case c.reached:
		return netHTTPAbort
	default:
		return time.Time{}
	}
}

func (c *DeadlineConn) Reach() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reached = true
	_ = c.Conn.SetReadDeadline(c.onSocketLocked())
}

func (c *DeadlineConn) AwaitWaitingAt(t *testing.T, want time.Time, sent int) {
	t.Helper()
	testwait.Until(t, "the server to wait for the stalled body under the read deadline "+DeadlineStamp(want), func() (string, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.written > 0 {
			t.Fatalf("the server began its answer (%d bytes) before the test reached the drain's deadline %s, having read %d of the %d bytes the client sent",
				c.written, DeadlineStamp(want), c.read, sent)
		}
		waiting := c.reading && c.read >= sent
		if waiting && !c.deadline.IsZero() && !c.deadline.Equal(want) {
			t.Fatalf("the server waits for the stalled body under the read deadline %s, want the drain's %s",
				DeadlineStamp(c.deadline), DeadlineStamp(want))
		}
		return fmt.Sprintf("the server read %d of the %d bytes sent, a read of its own waiting: %t, read deadline %s",
			c.read, sent, c.reading, DeadlineStamp(c.deadline)), waiting && c.deadline.Equal(want)
	})
}

func (c *DeadlineConn) Judge(want time.Time) string {
	c.mu.Lock()
	ended := slices.Clone(c.ended)
	c.mu.Unlock()
	drained := 0
	for _, at := range ended {
		switch {
		case at.IsZero() || at.Equal(netHTTPAbort):
		case at.Equal(want):
			drained++
		default:
			return fmt.Sprintf("a read ended under the deadline %s, which the drain did not set (it set %s)",
				DeadlineStamp(at), DeadlineStamp(want))
		}
	}
	if drained == 0 {
		return fmt.Sprintf("no read ended under the drain's deadline %s: %d reads ended at a deadline",
			DeadlineStamp(want), len(ended))
	}
	return ""
}

func DeadlineStamp(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func RefusalCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code
}

func EndlessBody(n int64) *CountingBody {
	return &CountingBody{Reader: io.LimitReader(RepeatedByte('a'), n)}
}

type RepeatedByte byte

func (b RepeatedByte) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = byte(b)
	}
	return len(p), nil
}

func HoldKeyInFlight(t *testing.T, database *store.Store, login, key, path, digest string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ($1, $2, $3, 'POST', $4)
	`, login, key, digest, path); err != nil {
		t.Fatalf("hold the key %s in flight: %v", key, err)
	}
}

type KeyedAnswered struct {
	Status int
	Body   string
	Err    error
}
