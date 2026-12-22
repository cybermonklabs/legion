package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
)

// writeLoadPlan writes steps as the plan load-card-corpus reads, one JSON object a line.
func writeLoadPlan(t *testing.T, steps []any) string {
	t.Helper()
	var plan bytes.Buffer
	encoder := json.NewEncoder(&plan)
	for _, step := range steps {
		if err := encoder.Encode(step); err != nil {
			t.Fatalf("encode a plan step: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), "load-plan.jsonl")
	if err := os.WriteFile(path, plan.Bytes(), 0o600); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	return path
}

// loadPlanDocument is the plan's statements that make document id under issue <project>-1: its
// project, its issue and its row.
func loadPlanDocument(project, id string) []any {
	return []any{
		map[string]string{"sql": `insert into projects (key, name, default_assignee) values ('` + project + `', 'Card', 'card-questions@example.test')`},
		map[string]string{"sql": `insert into issues (key, project_key, number, title, created_by, rank)
			values ('` + project + `-1', '` + project + `', 1, 'The pager', '{"kind":"user","id":"alice"}', 'U')`},
		map[string]string{"sql": `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('` + id + `', '` + project + `-1', '` + project + `', 'spec-md', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')`},
	}
}

// loseReplyTo starts a proxy to the Postgres server databaseURL names and answers the URL that
// reaches the server through it. The proxy passes each connection through, but once a client sends
// statement in a Parse message, as load-card-corpus sends a plan's statement, it drops what the
// server sends from then on and, once the server is ready for the next query, so the statement has
// run, closes the client's connection: the statement takes effect in the server, and its reply is
// lost.
func loseReplyTo(t *testing.T, databaseURL, statement string) string {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil || target.Host == "" {
		t.Fatalf("the test database's URL names no host to proxy: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go passLosingReply(client, target.Host, statement)
		}
	}()
	proxied := *target
	proxied.Host = listener.Addr().String()
	query := proxied.Query()
	// The proxy reads the protocol's messages, which TLS would hide.
	query.Set("sslmode", "disable")
	proxied.RawQuery = query.Encode()
	return proxied.String()
}

// passLosingReply carries one connection of loseReplyTo's proxy between client and the server at
// address.
func passLosingReply(client net.Conn, address, statement string) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	var losing atomic.Bool
	answered := make(chan struct{})
	go func() {
		// Closing the client once the server's side ends lets a client waiting for the server to
		// hang up, as pgconn's cancel request does for up to 15 s, see it at once.
		defer func() {
			_ = client.Close()
			close(answered)
		}()
		reader := bufio.NewReader(server)
		for {
			message, err := readPostgresMessage(reader, true)
			if err != nil {
				return
			}
			if losing.Load() {
				if message[0] == 'Z' {
					return
				}
				continue
			}
			if _, err := client.Write(message); err != nil {
				return
			}
		}
	}()
	reader := bufio.NewReader(client)
	startup, err := readPostgresMessage(reader, false)
	if err != nil {
		return
	}
	if _, err := server.Write(startup); err != nil {
		return
	}
	for {
		message, err := readPostgresMessage(reader, true)
		if err != nil {
			return
		}
		if message[0] == 'P' {
			// A Parse message's body is the statement's name and its text, each ended by a zero byte.
			parts := bytes.SplitN(message[5:], []byte{0}, 3)
			if len(parts) == 3 && string(parts[1]) == statement {
				losing.Store(true)
			}
		}
		if _, err := server.Write(message); err != nil {
			return
		}
		if losing.Load() && message[0] == 'S' {
			<-answered
			return
		}
	}
}

// readPostgresMessage reads one message of the Postgres protocol: a type byte, where typed, then a
// length that counts itself, then the body. Only the startup message has no type byte.
func readPostgresMessage(reader *bufio.Reader, typed bool) ([]byte, error) {
	head := 4
	if typed {
		head = 5
	}
	message := make([]byte, head)
	if _, err := io.ReadFull(reader, message); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(message[head-4:])
	if length < 4 {
		return nil, fmt.Errorf("a message whose length is %d", length)
	}
	body := make([]byte, length-4)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}
	return append(message, body...), nil
}

func quotedOrNull(text *string) string {
	if text == nil {
		return "null"
	}
	return strconv.Quote(*text)
}
