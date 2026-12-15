//go:build eventstorelive

package main

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
)

// replicaRelay is the one address a writer process reaches a replica by. A compose start gives a
// container a new published port, and CLICKHOUSE_URLS must name one address for the replica's
// whole life, so the relay listens on a port of its own and passes each connection to wherever the
// replica listens now. It passes bytes and nothing else: every answer, X-ClickHouse-Server-Display-
// Name and exception codes included, is the replica's own. While the replica is stopped a
// connection is closed at once, as a stopped server's port refuses it.
type replicaRelay struct {
	listener net.Listener
	mu       sync.Mutex
	target   string
	conns    map[net.Conn]struct{}
}

func newReplicaRelay() (*replicaRelay, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &replicaRelay{listener: listener, conns: map[net.Conn]struct{}{}}
	go p.accept()
	return p, nil
}

func (p *replicaRelay) url() string { return "http://" + p.listener.Addr().String() }

// retarget sends new connections to target (host:port), or refuses them for "". It cuts every
// connection open now, which a stop or a kill of the replica has already cut on the far side.
func (p *replicaRelay) retarget(target string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.target = target
	for conn := range p.conns {
		_ = conn.Close()
	}
	clear(p.conns)
}

func (p *replicaRelay) close() {
	_ = p.listener.Close()
	p.retarget("")
}

func (p *replicaRelay) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.pass(client)
	}
}

func (p *replicaRelay) pass(client net.Conn) {
	p.mu.Lock()
	target := p.target
	p.mu.Unlock()
	if target == "" {
		_ = client.Close()
		return
	}
	server, err := net.Dial("tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	p.mu.Lock()
	if p.target != target {
		p.mu.Unlock()
		_ = client.Close()
		_ = server.Close()
		return
	}
	p.conns[client], p.conns[server] = struct{}{}, struct{}{}
	p.mu.Unlock()
	var once sync.Once
	cut := func() {
		once.Do(func() {
			_ = client.Close()
			_ = server.Close()
			p.mu.Lock()
			delete(p.conns, client)
			delete(p.conns, server)
			p.mu.Unlock()
		})
	}
	go func() { _, _ = io.Copy(server, client); cut() }()
	_, _ = io.Copy(client, server)
	cut()
}

// lineLog is a writer process's output: its file in the case's log directory, and the text kept
// here so the case can wait for a line the process writes. Write never fails, so no process
// blocks on a full pipe.
type lineLog struct {
	mu   sync.Mutex
	file *os.File
	text strings.Builder
}

// keptText caps the text a lineLog keeps in memory; the file keeps everything.
const keptText = 64 << 20

func newLineLog(path string) (*lineLog, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &lineLog{file: file}, nil
}

func (l *lineLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_, _ = l.file.Write(data)
	}
	if l.text.Len() < keptText {
		l.text.Write(data)
	}
	return len(data), nil
}

func (l *lineLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (l *lineLog) has(text string) bool { return strings.Contains(l.String(), text) }

func (l *lineLog) count(text string) int { return strings.Count(l.String(), text) }

func (l *lineLog) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return errors.New("closed twice")
	}
	err := l.file.Close()
	l.file = nil
	return err
}
