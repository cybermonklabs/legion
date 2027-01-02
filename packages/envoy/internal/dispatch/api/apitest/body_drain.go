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
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type HeldBackBody struct {
	t          *testing.T
	Connection net.Conn
	Reader     *bufio.Reader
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
	fmt.Fprintf(&head, "%s %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n%s: %s\r\n", method, target, address, size, testcall.Header, testcall.Value)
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
	return &HeldBackBody{t: t, Connection: connection, Reader: bufio.NewReader(connection), Sent: head.Len() + len(first)}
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
	response, err := http.ReadResponse(b.Reader, nil)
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
	_, err := b.Reader.ReadByte()
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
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
