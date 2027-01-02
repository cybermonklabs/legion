package ompsessions

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// sslRequestCode is PostgreSQL's SSLRequest, the legacy negotiation's first message.
const sslRequestCode = 80877103

// helloRecord is what a listener saw of one connection: the negotiation the client used, and the
// server_name of its TLS ClientHello exactly as the bytes gave it.
type helloRecord struct {
	negotiation, serverName string
	err                     error
}

// helloListener records the ClientHello of each connection to it and then closes it. It parses
// the ClientHello by hand, because Go's TLS server refuses a server_name with a final dot
// (RFC 6066, section 3) before any callback can see it.
type helloListener struct {
	ln   net.Listener
	mu   sync.Mutex
	seen []helloRecord
	raw  [][]byte
}

func newHelloListener(t *testing.T) *helloListener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &helloListener{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				record, raw := readHello(conn)
				l.mu.Lock()
				l.seen = append(l.seen, record)
				l.raw = append(l.raw, raw)
				l.mu.Unlock()
			}()
		}
	}()
	return l
}

func (l *helloListener) port() int { return l.ln.Addr().(*net.TCPAddr).Port }

func (l *helloListener) take() []helloRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := l.seen
	l.seen = nil
	return seen
}

// readHello answers an SSLRequest with 'S', then reads one TLS handshake message and returns the
// negotiation and the ClientHello's server_name, with the raw handshake message.
func readHello(conn net.Conn) (helloRecord, []byte) {
	record := helloRecord{negotiation: "direct"}
	first := make([]byte, 1)
	if _, err := io.ReadFull(conn, first); err != nil {
		record.err = err
		return record, nil
	}
	if first[0] != 0x16 {
		rest := make([]byte, 7)
		if _, err := io.ReadFull(conn, rest); err != nil {
			record.err = err
			return record, nil
		}
		message := append(first, rest...)
		if binary.BigEndian.Uint32(message[0:4]) != 8 || binary.BigEndian.Uint32(message[4:8]) != sslRequestCode {
			record.err = fmt.Errorf("the first message %x is no SSLRequest and no TLS record", message)
			return record, nil
		}
		record.negotiation = "postgres"
		if _, err := conn.Write([]byte{'S'}); err != nil {
			record.err = err
			return record, nil
		}
		first = first[:0]
	}
	var message []byte
	for need := 4; len(message) < need; {
		header := make([]byte, 5)
		copy(header, first)
		if _, err := io.ReadFull(conn, header[len(first):]); err != nil {
			record.err = err
			return record, message
		}
		first = nil
		if header[0] != 0x16 {
			record.err = fmt.Errorf("a TLS record of type %d, not a handshake", header[0])
			return record, message
		}
		body := make([]byte, binary.BigEndian.Uint16(header[3:5]))
		if _, err := io.ReadFull(conn, body); err != nil {
			record.err = err
			return record, message
		}
		message = append(message, body...)
		if len(message) >= 4 {
			need = 4 + int(message[1])<<16 | int(message[2])<<8 | int(message[3])
		}
	}
	record.serverName, record.err = helloServerName(message)
	return record, message
}

// helloServerName is the server_name of a ClientHello handshake message, "" when it has none.
func helloServerName(message []byte) (string, error) {
	if len(message) < 4 || message[0] != 1 {
		return "", errors.New("no ClientHello")
	}
	hello := message[4:]
	short := errors.New("a ClientHello cut short")
	at := 2 + 32
	if len(hello) <= at {
		return "", short
	}
	at += 1 + int(hello[at])
	if len(hello) < at+2 {
		return "", short
	}
	at += 2 + int(binary.BigEndian.Uint16(hello[at:]))
	if len(hello) <= at {
		return "", short
	}
	at += 1 + int(hello[at])
	if len(hello) == at {
		return "", nil
	}
	if len(hello) < at+2 {
		return "", short
	}
	end := at + 2 + int(binary.BigEndian.Uint16(hello[at:]))
	for at += 2; at+4 <= end && end <= len(hello); {
		kind, length := binary.BigEndian.Uint16(hello[at:]), int(binary.BigEndian.Uint16(hello[at+2:]))
		at += 4
		if kind == 0 {
			if length < 5 || at+length > len(hello) || hello[at+2] != 0 {
				return "", errors.New("a server_name extension of another shape")
			}
			n := int(binary.BigEndian.Uint16(hello[at+3:]))
			if 5+n > length {
				return "", short
			}
			return string(hello[at+5 : at+5+n]), nil
		}
		at += length
	}
	return "", nil
}

// The pooler's host in an actor's session-store login ends in a dot, so that verify-full names
// the certificate's host as an absolute name (staging's is
// 10p60ugg7adkg.3ox1wqqol43du.global.sql-psa.goog.:6432), while the actor's EgressPolicy names it
// with no dot, and the egress gateway passes a connection through by the server_name of its
// ClientHello. Every Legion client in an actor dials the store through ConnectURL (the launcher's
// Claude Code saves and resumes, the shim's session evidence, the Oh My Pi conversation reader and
// `legion sessions`). For a host with a final dot and one with none, with sslnegotiation direct
// and postgres, each ClientHello names the host with no final dot. The control is the listener's
// own parse: a ClientHello whose server_name ends in a dot reads back with the dot.
func TestTheSessionStoreClientNamesThePoolerWithNoFinalDot(t *testing.T) {
	t.Parallel()
	l := newHelloListener(t)
	for _, host := range []string{"localhost.", "localhost"} {
		for _, negotiation := range []string{"direct", "postgres"} {
			t.Run(host+" "+negotiation, func(t *testing.T) {
				dsn := fmt.Sprintf("postgres://legion_actor:pw@%s:%d/legion_sessions?sslmode=verify-full&sslnegotiation=%s&connect_timeout=5",
					host, l.port(), negotiation)
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				if conn, err := ConnectURL(ctx, dsn); err == nil {
					_ = conn.Close(ctx)
					t.Fatal("ConnectURL to a listener that ends each connection after its ClientHello connected")
				}
				seen := l.take()
				if len(seen) == 0 {
					t.Fatalf("ConnectURL(host %s, sslnegotiation %s) sent the listener no ClientHello", host, negotiation)
				}
				for _, record := range seen {
					switch {
					case record.err != nil:
						t.Errorf("ConnectURL(host %s): the listener read %v", host, record.err)
					case record.negotiation != negotiation:
						t.Errorf("ConnectURL(host %s, sslnegotiation %s) negotiated %s", host, negotiation, record.negotiation)
					case record.serverName != "localhost":
						t.Errorf("ConnectURL(host %s, sslnegotiation %s) sent server_name %q, want %q with no final dot",
							host, negotiation, record.serverName, "localhost")
					}
				}
			})
		}
	}
	t.Run("control: a server_name with a final dot reads back with it", func(t *testing.T) {
		conn, err := net.Dial("tcp", l.ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = tls.Client(conn, &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS12}).Handshake()
		_ = conn.Close()
		var raw []byte
		for deadline := time.Now().Add(5 * time.Second); raw == nil && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			l.mu.Lock()
			if len(l.raw) > 0 {
				raw = l.raw[len(l.raw)-1]
			}
			l.mu.Unlock()
		}
		if got, err := helloServerName(raw); err != nil || got != "localhost" {
			t.Fatalf("the listener read server_name %q, %v from Go's ClientHello for localhost", got, err)
		}
		dotted := bytes.Replace(raw, []byte("localhost"), []byte("localhos."), 1)
		if got, err := helloServerName(dotted); err != nil || got != "localhos." {
			t.Fatalf("the listener read server_name %q, %v from a ClientHello that names localhos., want the final dot", got, err)
		}
	})
}
