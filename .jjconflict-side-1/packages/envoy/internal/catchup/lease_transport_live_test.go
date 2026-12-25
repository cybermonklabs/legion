//go:build natslive

package catchup_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
)

type leasePublish struct {
	name, user, subject string
	at                  time.Time
}

type leaseWire struct {
	listener  net.Listener
	target    string
	closed    chan struct{}
	url       string
	mu        sync.Mutex
	sockets   map[net.Conn]struct{}
	pongHold  <-chan struct{}
	pinged    chan struct{}
	publishes []leasePublish
}

func newLeaseWire(t *testing.T, target string) *leaseWire {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	wire := &leaseWire{listener: listener, target: parsed.Host, sockets: make(map[net.Conn]struct{}), closed: make(chan struct{})}
	parsed.Host = listener.Addr().String()
	wire.url = parsed.String()
	t.Cleanup(func() {
		close(wire.closed)
		_ = listener.Close()
		wire.mu.Lock()
		defer wire.mu.Unlock()
		for conn := range wire.sockets {
			_ = conn.Close()
		}
	})
	go wire.accept()
	return wire
}

func (w *leaseWire) accept() {
	for {
		client, err := w.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", w.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		w.mu.Lock()
		w.sockets[client], w.sockets[server] = struct{}{}, struct{}{}
		w.mu.Unlock()
		go w.relay(client, server, false)
		go w.relay(server, client, true)
	}
}

func (w *leaseWire) relay(from, to net.Conn, fromServer bool) {
	defer func() {
		_ = from.Close()
		_ = to.Close()
		w.mu.Lock()
		delete(w.sockets, from)
		delete(w.sockets, to)
		w.mu.Unlock()
	}()
	reader := bufio.NewReader(from)
	name, user := "", ""
	for {
		with := []string{"PUB", "HPUB"}
		if fromServer {
			with = []string{"MSG", "HMSG"}
		}
		line, payload, fields, err := testnats.ReadMessage(reader, with...)
		if err != nil {
			return
		}
		w.mu.Lock()
		hold := w.pongHold
		if !fromServer && len(fields) > 0 {
			switch strings.ToUpper(fields[0]) {
			case "CONNECT":
				var connect struct {
					Name string `json:"name"`
					User string `json:"user"`
				}
				if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(string(line), fields[0]))), &connect) == nil {
					name, user = connect.Name, connect.User
				}
			case "PUB", "HPUB":
				if len(fields) > 1 {
					w.publishes = append(w.publishes, leasePublish{name, user, fields[1], time.Now()})
				}
			case "PING":
				if w.pinged != nil {
					select {
					case w.pinged <- struct{}{}:
					default:
					}
				}
			}
		}
		w.mu.Unlock()
		if fromServer && len(fields) > 0 && strings.EqualFold(fields[0], "PONG") && hold != nil {
			select {
			case <-hold:
			case <-w.closed:
				return
			}
		}
		if _, err := to.Write(line); err != nil {
			return
		}
		if len(payload) > 0 {
			if _, err := to.Write(payload); err != nil {
				return
			}
		}
	}
}

func (w *leaseWire) holdPongs() (<-chan struct{}, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	held := make(chan struct{})
	pinged := make(chan struct{}, 8)
	w.pongHold, w.pinged = held, pinged
	return pinged, sync.OnceFunc(func() { w.mu.Lock(); w.pongHold, w.pinged = nil, nil; w.mu.Unlock(); close(held) })
}

func (w *leaseWire) sent() []leasePublish {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]leasePublish(nil), w.publishes...)
}

func leaseReadLine(ctx context.Context, conn net.Conn, reader *bufio.Reader) (string, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	line, err := reader.ReadString('\n')
	return strings.TrimSpace(line), err
}

func leaseRawConnect(ctx context.Context, target, token, name string) (net.Conn, *bufio.Reader, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", parsed.Host)
	if err != nil {
		return nil, nil, err
	}
	reader := bufio.NewReader(conn)
	if line, err := leaseReadLine(ctx, conn, reader); err != nil || !strings.HasPrefix(line, "INFO ") {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("first INFO %q: %w", line, err)
	}
	connect, err := json.Marshal(map[string]any{"user": "catchup-answer", "pass": token, "name": name, "verbose": false, "pedantic": true, "headers": true, "protocol": 1})
	if err == nil {
		_, err = fmt.Fprintf(conn, "CONNECT %s\r\nPING\r\n", connect)
	}
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	for {
		line, err := leaseReadLine(ctx, conn, reader)
		if err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
		if line == "PONG" {
			return conn, reader, nil
		}
		if strings.HasPrefix(line, "-ERR") {
			_ = conn.Close()
			return nil, nil, errors.New(line)
		}
	}
}

func leaseReadExpiryClose(ctx context.Context, conn net.Conn, reader *bufio.Reader) (string, error) {
	for {
		line, err := leaseReadLine(ctx, conn, reader)
		if err != nil {
			return line, err
		}
		if strings.HasPrefix(line, "-ERR") {
			return line, nil
		}
		if line == "PING" {
			if _, err := io.WriteString(conn, "PONG\r\n"); err != nil {
				return "", err
			}
		}
	}
}
