//go:build testhooks

package apitest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	PostgresCancelRequestCode = 80877102
	postgresProtocolMajor3    = 3
	proxyMaxStartupBytes      = 1 << 20
	proxyMaxMessageBytes      = 64 << 20
)

const (
	passPostgresAnswers uint32 = iota
	dropPostgresCommitAnswer
	dropPostgresStatementAnswers
	dropPostgresAnswersAfterClose
)

type PostgresProxy struct {
	listener               net.Listener
	postgres               *testdb.PlaintextEndpoint
	keepBackend            atomic.Uint32
	armed                  atomic.Uint32
	commitAnswerDropped    chan struct{}
	statementArmed         atomic.Uint32
	statementText          []byte
	statementAnswerDropped chan struct{}
	holdArmed              atomic.Bool
	holdText               []byte
	messageHeld            chan struct{}
	heldReleased           chan struct{}
	readyArmed             atomic.Bool
	readyText              []byte
	readyHeld              chan struct{}
	readyReleased          chan struct{}
	stopped                chan struct{}
	closeArmed             atomic.Uint32
	closeAnswerDropped     chan struct{}
	mu                     sync.Mutex
	open                   []net.Conn
	served                 sync.WaitGroup
}

func NewPostgresProxy(t *testing.T, database *store.Store) *PostgresProxy {
	t.Helper()
	config := database.Pool.Config().ConnConfig
	config.DialFunc = nil
	postgres, err := testdb.PlaintextObserverEndpoint(t.Context(), &config.Config)
	if err != nil {
		t.Fatalf("approve the test's Postgres for the proxy: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy to Postgres: %v", err)
	}
	proxy := &PostgresProxy{
		listener: listener, postgres: postgres, commitAnswerDropped: make(chan struct{}), statementAnswerDropped: make(chan struct{}), closeAnswerDropped: make(chan struct{}),
		messageHeld: make(chan struct{}), heldReleased: make(chan struct{}), readyHeld: make(chan struct{}), readyReleased: make(chan struct{}),
		stopped: make(chan struct{}),
	}
	proxy.served.Go(proxy.accept)
	testcleanup.Add(t, func() {
		_ = listener.Close()
		close(proxy.stopped)
		proxy.Cut()
		testwait.Returns(t, "every connection of the proxy to Postgres to end", proxy.served.Wait)
	})
	return proxy
}

func (p *PostgresProxy) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", p.listener.Addr().String())
}

func (p *PostgresProxy) DialPostgres(ctx context.Context, _, _ string) (net.Conn, error) {
	conn, _, err := p.postgres.Dial(ctx)
	return conn, err
}

func (p *PostgresProxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.open {
		_ = conn.Close()
	}
}

func (p *PostgresProxy) KeepBackend(pid uint32) { p.keepBackend.Store(pid) }

func (p *PostgresProxy) DropNextCommitAnswerOf(pid uint32) { p.armed.Store(pid) }

func (p *PostgresProxy) CommitAnswerDropped() <-chan struct{} { return p.commitAnswerDropped }

func (p *PostgresProxy) DropAnswersFromStatementOf(pid uint32, text string) {
	p.statementText = []byte(text)
	p.statementArmed.Store(pid)
}

func (p *PostgresProxy) StatementAnswerDropped() <-chan struct{} { return p.statementAnswerDropped }

func (p *PostgresProxy) DropAnswersAfterCloseOf(pid uint32) { p.closeArmed.Store(pid) }

func (p *PostgresProxy) CloseAnswerDropped() <-chan struct{} { return p.closeAnswerDropped }

func (p *PostgresProxy) Addr() string { return p.listener.Addr().String() }

func (p *PostgresProxy) HoldMessageAfterStatement(text string) {
	p.holdText = []byte(text)
	p.holdArmed.Store(true)
}

func (p *PostgresProxy) MessageHeld() <-chan struct{} { return p.messageHeld }

func (p *PostgresProxy) ReleaseHeldMessage() { close(p.heldReleased) }

func (p *PostgresProxy) HoldReadyAfterErrorOf(text string) {
	p.readyText = []byte(text)
	p.readyArmed.Store(true)
}

func (p *PostgresProxy) ReadyHeld() <-chan struct{} { return p.readyHeld }

func (p *PostgresProxy) ReleaseReady() { close(p.readyReleased) }

func (p *PostgresProxy) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.track(client)
		p.served.Go(func() { p.serve(client) })
	}
}

func (p *PostgresProxy) track(conn net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = append(p.open, conn)
}

func (p *PostgresProxy) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	reader := bufio.NewReader(client)
	startup, err := readStartupPacket(reader)
	if err != nil || len(startup) < 8 {
		return
	}
	code := binary.BigEndian.Uint32(startup[4:8])
	if code == PostgresCancelRequestCode || code>>16 != postgresProtocolMajor3 {
		return
	}
	upstream, _, err := p.postgres.Dial(context.Background())
	if err != nil {
		return
	}
	p.track(upstream)
	var pid atomic.Uint32
	defer func() {
		if backend := pid.Load(); backend == 0 || backend != p.keepBackend.Load() {
			_ = upstream.Close()
		}
	}()
	if _, err := upstream.Write(startup); err != nil {
		return
	}
	var dropping atomic.Uint32
	var splitting atomic.Bool
	p.served.Go(func() {
		p.answer(upstream, client, &pid, &dropping, &splitting)
		if dropping.Load() == passPostgresAnswers {
			_ = client.Close()
		}
	})
	holdNext := false
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if holdNext {
			holdNext = false
			close(p.messageHeld)
			select {
			case <-p.heldReleased:
			case <-p.stopped:
				return
			}
		}
		backend := pid.Load()
		if message[0] == 'X' && backend != 0 && backend == p.keepBackend.Load() {
			return
		}
		if message[0] == 'Q' && isCommitQuery(message[5:]) && backend != 0 && p.armed.CompareAndSwap(backend, 0) {
			dropping.Store(dropPostgresCommitAnswer)
		}
		if (message[0] == 'Q' || message[0] == 'P') && backend != 0 && p.statementArmed.Load() == backend &&
			bytes.Contains(message[5:], p.statementText) && p.statementArmed.CompareAndSwap(backend, 0) {
			dropping.Store(dropPostgresStatementAnswers)
			close(p.statementAnswerDropped)
		}
		if (message[0] == 'Q' || message[0] == 'P') && p.holdArmed.Load() && bytes.Contains(message[5:], p.holdText) &&
			p.holdArmed.CompareAndSwap(true, false) {
			holdNext = true
		}
		if (message[0] == 'Q' || message[0] == 'P') && p.readyArmed.Load() && bytes.Contains(message[5:], p.readyText) &&
			p.readyArmed.CompareAndSwap(true, false) {
			splitting.Store(true)
		}
		if message[0] == 'C' && backend != 0 && p.closeArmed.CompareAndSwap(backend, 0) {
			dropping.Store(dropPostgresAnswersAfterClose)
			close(p.closeAnswerDropped)
		}
		if _, err := upstream.Write(message); err != nil || message[0] == 'X' {
			return
		}
	}
}

type flushingReader struct {
	from io.Reader
	to   *bufio.Writer
}

func (r flushingReader) Read(b []byte) (int, error) {
	if err := r.to.Flush(); err != nil {
		return 0, err
	}
	return r.from.Read(b)
}

func (p *PostgresProxy) answer(upstream, client net.Conn, pid, dropping *atomic.Uint32, splitting *atomic.Bool) {
	forward := bufio.NewWriter(client)
	reader := bufio.NewReader(flushingReader{upstream, forward})
	errored := false
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if message[0] == 'K' && len(message) >= 9 {
			pid.Store(binary.BigEndian.Uint32(message[5:9]))
		}
		if splitting.Load() {
			switch message[0] {
			case 'E':
				errored = true
			case 'Z':
				splitting.Store(false)
				if errored {
					errored = false
					if err := forward.Flush(); err != nil {
						return
					}
					close(p.readyHeld)
					select {
					case <-p.readyReleased:
					case <-p.stopped:
						return
					}
				}
			}
		}
		switch dropping.Load() {
		case passPostgresAnswers:
			if _, err := forward.Write(message); err != nil {
				return
			}
		case dropPostgresCommitAnswer:
			if message[0] == 'C' && bytes.Equal(message[5:], []byte("COMMIT\x00")) {
				close(p.commitAnswerDropped)
			}
		}
	}
}

func readStartupPacket(reader *bufio.Reader) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 4 || size > proxyMaxStartupBytes {
		return nil, fmt.Errorf("a startup packet of %d bytes", size)
	}
	packet := make([]byte, size)
	copy(packet, length[:])
	_, err := io.ReadFull(reader, packet[4:])
	return packet, err
}

func readTypedMessage(reader *bufio.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size < 4 || size > proxyMaxMessageBytes {
		return nil, fmt.Errorf("a message of %d bytes", size)
	}
	message := make([]byte, 1+int(size))
	copy(message, header[:])
	_, err := io.ReadFull(reader, message[5:])
	return message, err
}

func isCommitQuery(body []byte) bool {
	return bytes.EqualFold(bytes.TrimSpace(bytes.TrimRight(body, "\x00")), []byte("commit"))
}
