// Package transport carries the worker stream's existing byte protocol over secure WebSockets.
package transport

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/legion/daemon/internal/clock"
)

const (
	Path         = "/stream"
	CAFileEnv    = "LEGION_WORKER_STREAM_CA_FILE"
	pingInterval = 4 * time.Minute
)

// ValidateAddress accepts only the TLS endpoint; it cannot carry credentials or change the path.
func ValidateAddress(value string) error {
	u, err := url.Parse(value)
	if err == nil && strings.HasPrefix(value, "wss://") && u.User == nil &&
		u.Hostname() != "" && u.EscapedPath() == Path && !strings.ContainsAny(value, "?#") {
		if port, err := strconv.ParseUint(u.Port(), 10, 16); err == nil && port != 0 {
			return nil
		}
	}
	return errors.New("worker stream address must be wss://<host>:<port>" + Path + " without credentials, query or fragment")
}

// Dial opens a new connection to an address on the transport chosen at startup.
type Dial func(context.Context, string) (net.Conn, error)

func NewDial(network, caFile string) (Dial, error) {
	if network == "wss" {
		d, err := newWSSDialer(caFile)
		if err != nil {
			return nil, err
		}
		return d.DialContext, nil
	}
	var raw net.Dialer
	return func(ctx context.Context, address string) (net.Conn, error) {
		return raw.DialContext(ctx, network, address)
	}, nil
}

// wssDialer trusts the configured worker-stream authority, not the system trust store or a proxy.
type wssDialer struct {
	tls   *tls.Config
	clock clock.Clock
}

func newWSSDialer(caFile string) (*wssDialer, error) {
	if caFile == "" {
		return nil, fmt.Errorf("a WSS worker stream needs %s", CAFileEnv)
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", CAFileEnv, err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s contains no certificates", CAFileEnv)
	}
	return &wssDialer{tls: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, clock: clock.Real()}, nil
}

func (d *wssDialer) DialContext(ctx context.Context, address string) (net.Conn, error) {
	if err := ValidateAddress(address); err != nil {
		return nil, err
	}
	var raw *writeBound
	dial := websocket.Dialer{
		TLSClientConfig:  d.tls,
		HandshakeTimeout: 15 * time.Second,
		NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			nc, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			raw = &writeBound{Conn: nc}
			return raw, nil
		},
	}
	ws, resp, err := dial.DialContext(ctx, address, nil)
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	return wrap(ws, raw, d.clock), nil
}

func Upgrade(w http.ResponseWriter, r *http.Request, clk clock.Clock) (net.Conn, error) {
	if r.TLS == nil {
		http.Error(w, "worker stream requires TLS", http.StatusUpgradeRequired)
		return nil, errors.New("worker stream requires TLS")
	}
	u := websocket.Upgrader{HandshakeTimeout: 15 * time.Second}
	h := &hijacker{ResponseWriter: w}
	ws, err := u.Upgrade(h, r, nil)
	if err != nil {
		return nil, err
	}
	return wrap(ws, h.raw, clk), nil
}

// Hijack keeps net/http's TLS connection and its buffered input. The wrapper keeps WebSocket
// framing from overriding an earlier worker RPC deadline on the socket.
type hijacker struct {
	http.ResponseWriter
	raw *writeBound
}

func (h *hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	nc, rw, err := http.NewResponseController(h.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	h.raw = &writeBound{Conn: nc}
	return h.raw, rw, nil
}

type writeBound struct {
	net.Conn
	mu         sync.Mutex
	frame, rpc time.Time
	writing    bool
}

func (b *writeBound) setWriting(writing bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writing = writing
	if writing && !b.rpc.IsZero() {
		// A data write can wait behind an in-flight control frame in Gorilla.
		_ = b.apply()
	}
}

func (b *writeBound) setRPCDeadline(t time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rpc = t
	if b.writing {
		return b.apply()
	}
	return nil
}

func (b *writeBound) SetWriteDeadline(t time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.frame = t
	return b.apply()
}

func (b *writeBound) apply() error {
	end := b.frame
	if b.writing && !b.rpc.IsZero() && (end.IsZero() || b.rpc.Before(end)) {
		end = b.rpc
	}
	return b.Conn.SetWriteDeadline(end)
}

type conn struct {
	ws     *websocket.Conn
	raw    *writeBound
	reader io.Reader
	done   chan struct{}
	close  sync.Once
}

var _ net.Conn = (*conn)(nil)

func wrap(ws *websocket.Conn, raw *writeBound, clk clock.Clock) *conn {
	c := &conn{ws: ws, raw: raw, done: make(chan struct{})}
	go c.ping(clk)
	return c
}

func (c *conn) ping(clk clock.Clock) {
	t := clk.NewTimer(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C():
			// Gorilla also uses this deadline to wait for a data write already in progress.
			if err := c.ws.WriteControl(websocket.PingMessage, nil, time.Time{}); err != nil {
				c.Close()
				return
			}
			t.Reset(pingInterval)
		}
	}
}

// Gorilla's temporary network error wrapper drops the cause net.Conn promises for deadlines.
func deadlineError(err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() && !errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("%w: %w", os.ErrDeadlineExceeded, err)
	}
	return err
}

func (c *conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c.reader == nil {
			kind, reader, err := c.ws.NextReader()
			if err != nil {
				return 0, deadlineError(err)
			}
			if kind != websocket.BinaryMessage {
				return 0, errors.New("worker stream needs binary WebSocket messages")
			}
			c.reader = reader
		}
		n, err := c.reader.Read(p)
		if err == nil {
			return n, nil
		}
		if err != io.EOF {
			return n, deadlineError(err)
		}
		c.reader = nil
		if n != 0 {
			return n, nil
		}
	}
}

func (c *conn) Write(p []byte) (int, error) {
	c.raw.setWriting(true)
	err := c.ws.WriteMessage(websocket.BinaryMessage, p)
	c.raw.setWriting(false)
	if err != nil {
		return 0, deadlineError(err)
	}
	return len(p), nil
}

func (c *conn) Close() (err error) {
	c.close.Do(func() {
		close(c.done)
		err = c.ws.Close()
	})
	return err
}

func (c *conn) LocalAddr() net.Addr               { return c.ws.LocalAddr() }
func (c *conn) RemoteAddr() net.Addr              { return c.ws.RemoteAddr() }
func (c *conn) SetReadDeadline(t time.Time) error { return c.ws.SetReadDeadline(t) }
func (c *conn) SetWriteDeadline(t time.Time) error {
	return c.raw.setRPCDeadline(t)
}
func (c *conn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}
