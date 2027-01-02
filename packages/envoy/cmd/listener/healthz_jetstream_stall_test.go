package main

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type subjectStallRelay struct {
	listener net.Listener
	target   string
	relayed  string

	swallowed testwait.Stream[string]
	dropped   testwait.Stream[droppedRequest]

	mu       sync.Mutex
	prefixes []string
	conns    []net.Conn
	limited  bool
	left     int
	passes   string
}

type droppedRequest struct {
	subject string
	reply   string
}

func replyOf(fields []string) string {
	if (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) || (strings.EqualFold(fields[0], "HPUB") && len(fields) == 5) {
		return fields[2]
	}
	return ""
}

func startSubjectStallRelay(t *testing.T, uri string) *subjectStallRelay {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse NATS URL %q: %v", uri, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	relay := &subjectStallRelay{listener: listener, target: server.Host, relayed: relayed.String()}
	t.Cleanup(relay.close)
	go relay.serve()
	return relay
}

func (r *subjectStallRelay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *subjectStallRelay) relay(client net.Conn) {
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		_ = client.Close()
		return
	}
	r.mu.Lock()
	r.conns = append(r.conns, client, server)
	r.mu.Unlock()
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	lines := bufio.NewReader(client)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(string(line))
		var payload []byte
		if len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB")) {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, size+len("\r\n"))
			if _, err := io.ReadFull(lines, payload); err != nil {
				return
			}
			if r.stalls(fields[1], payload) {
				r.swallowed.Add(fields[1])
				r.dropped.Add(droppedRequest{subject: fields[1], reply: replyOf(fields)})
				continue
			}
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func (r *subjectStallRelay) stalls(subject string, payload []byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passes != "" && bytes.Contains(payload, []byte(r.passes)) {
		return false
	}
	if !slices.ContainsFunc(r.prefixes, func(prefix string) bool { return strings.HasPrefix(subject, prefix) }) {
		return false
	}
	if r.limited {
		if r.left == 0 {
			return false
		}
		r.left--
	}
	return true
}

func (r *subjectStallRelay) stall(prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
	r.limited = false
}

func (r *subjectStallRelay) close() {
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}
