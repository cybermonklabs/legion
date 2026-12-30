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

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	PostgresCancelRequestCode = 80877102
	postgresProtocolMajor3    = 3
)

const (
	passPostgresAnswers uint32 = iota
	dropPostgresCommitAnswer
	dropPostgresStatementAnswers
	dropPostgresAnswersAfterClose
)

type PostgresProxy struct {
	listener               net.Listener
	network, address       string
	keepBackend            atomic.Uint32
	armed                  atomic.Uint32
	commitAnswerDropped    chan struct{}
	statementArmed         atomic.Uint32
	statementText          []byte
	statementAnswerDropped chan struct{}
	closeArmed             atomic.Uint32
	closeAnswerDropped     chan struct{}
	mu                     sync.Mutex
	open                   []net.Conn
	served                 sync.WaitGroup
}

func NewPostgresProxy(t *testing.T, deps core.Deps) *PostgresProxy {
	t.Helper()
	config := deps.Store.Pool.Config().ConnConfig
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy to Postgres: %v", err)
	}
	proxy := &PostgresProxy{
		listener: listener, commitAnswerDropped: make(chan struct{}), statementAnswerDropped: make(chan struct{}), closeAnswerDropped: make(chan struct{}),
	}
	proxy.network, proxy.address = pgconn.NetworkAddress(config.Host, config.Port)
	proxy.served.Go(proxy.accept)
	testcleanup.Add(t, func() {
		_ = listener.Close()
		proxy.mu.Lock()
		for _, conn := range proxy.open {
			_ = conn.Close()
		}
		proxy.mu.Unlock()
		testwait.Returns(t, "every connection of the proxy to Postgres to end", proxy.served.Wait)
	})
	return proxy
}

func (p *PostgresProxy) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", p.listener.Addr().String())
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
	upstream, err := net.Dial(p.network, p.address)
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
	p.served.Go(func() {
		defer func() { _ = client.Close() }()
		p.answer(upstream, client, &pid, &dropping)
	})
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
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
		if message[0] == 'C' && backend != 0 && p.closeArmed.CompareAndSwap(backend, 0) {
			dropping.Store(dropPostgresAnswersAfterClose)
			close(p.closeAnswerDropped)
		}
		if _, err := upstream.Write(message); err != nil {
			return
		}
	}
}

func (p *PostgresProxy) answer(upstream, client net.Conn, pid, dropping *atomic.Uint32) {
	reader := bufio.NewReader(upstream)
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if message[0] == 'K' && len(message) >= 9 {
			pid.Store(binary.BigEndian.Uint32(message[5:9]))
		}
		switch dropping.Load() {
		case passPostgresAnswers:
			if _, err := client.Write(message); err != nil {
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
	if size < 4 {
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
	if size < 4 {
		return nil, fmt.Errorf("a message of %d bytes", size)
	}
	message := make([]byte, 1+size)
	copy(message, header[:])
	_, err := io.ReadFull(reader, message[5:])
	return message, err
}

func isCommitQuery(body []byte) bool {
	return bytes.EqualFold(bytes.TrimSpace(bytes.TrimRight(body, "\x00")), []byte("commit"))
}
