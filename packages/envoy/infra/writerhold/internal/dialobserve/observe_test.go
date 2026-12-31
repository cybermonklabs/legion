package dialobserve

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
)

func TestObserverOptionsRequireDeclaredLiteralTCPURLs(t *testing.T) {
	for _, raw := range []string{"nats://localhost:4222", "tls://127.0.0.1:4222", "ws://127.0.0.1:4222", "nats://127.0.0.1:4333", "nats://u:p@127.0.0.1:4222", "nats://127.0.0.1:4222/", "nats://127.0.0.1:4222?x=y", "nats://[fe80::1%lo]:4222"} {
		t.Run(raw, func(t *testing.T) {
			starts, ends := 0, 0
			o := &Observer{Addresses: map[string]struct{}{"127.0.0.1:4222": {}}, Start: func(a Attempt) func(Result) {
				starts++
				if a.Unattributed == "" {
					t.Fatal("unsupported URL was observed")
				}
				return func(r Result) {
					ends++
					if r.Unattributed == "" {
						t.Fatal("unobserved connection was attributed")
					}
				}
			}}
			d, options := o.Options(OperatorInitial, []string{"nats://127.0.0.1:4222", raw}, 10*time.Second)
			if d != nil || len(options) != 0 || starts != 1 || ends != 1 {
				t.Fatalf("unobserved constructor: %v, %d options, starts=%d ends=%d", d, len(options), starts, ends)
			}
		})
	}
	o := &Observer{Addresses: map[string]struct{}{"127.0.0.1:4222": {}, "[::1]:4222": {}}}
	for _, timeout := range []time.Duration{10 * time.Second, 3 * time.Second} {
		d, options := o.Options(OperatorInitial, []string{"nats://127.0.0.1:4222", "nats://[::1]:4222"}, timeout)
		if d == nil {
			t.Fatal("declared literal topology was not observed")
		}
		opts := nats.GetDefaultOptions()
		if err := nats.Timeout(timeout)(&opts); err != nil {
			t.Fatal(err)
		}
		for _, option := range options {
			if err := option(&opts); err != nil {
				t.Fatal(err)
			}
		}
		if d.timeout != opts.Timeout || opts.AllowMultipathTCP != nil || opts.SkipHostLookup || opts.IgnoreDiscoveredServers {
			t.Fatal("observer changed timeout, MPTCP or server pool settings")
		}
	}
}

type protocolConn struct {
	read     io.Reader
	written  bytes.Buffer
	writeErr error
	closeErr error
}

func (c *protocolConn) Read(p []byte) (int, error) { return c.read.Read(p) }
func (c *protocolConn) Write(p []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.written.Write(p)
}
func (c *protocolConn) Close() error                   { return c.closeErr }
func (*protocolConn) LocalAddr() net.Addr              { return nil }
func (*protocolConn) RemoteAddr() net.Addr             { return nil }
func (*protocolConn) SetDeadline(time.Time) error      { return nil }
func (*protocolConn) SetReadDeadline(time.Time) error  { return nil }
func (*protocolConn) SetWriteDeadline(time.Time) error { return nil }

func TestAuthorizationWindowEndsOnSplitServerAnswer(t *testing.T) {
	for _, answer := range []string{"PONG\r\n", "-ERR 'Authorization Violation'\r\n"} {
		t.Run(strings.TrimSpace(answer), func(t *testing.T) {
			var results []Result
			raw := &protocolConn{read: strings.NewReader("INFO {}\r\n" + answer)}
			c := &observedConn{Conn: raw, window: &window{end: func(r Result) { results = append(results, r) }}}
			info := make([]byte, len("INFO {}\r\n"))
			if _, err := io.ReadFull(c, info); err != nil {
				t.Fatal(err)
			}
			if len(results) != 0 {
				t.Fatal("INFO ended authorization before CONNECT")
			}
			for _, part := range []string{"CON", "NECT {\"pass\":\"not-recorded\"}", "\r\nPING\r\n"} {
				if _, err := c.Write([]byte(part)); err != nil {
					t.Fatal(err)
				}
			}
			buf := make([]byte, 2)
			for len(results) == 0 {
				if _, err := c.Read(buf); err != nil {
					t.Fatal(err)
				}
			}
			if len(results) != 1 || results[0].Unattributed != "" || results[0].Answer != strings.Fields(answer)[0] {
				t.Fatalf("answer: %+v", results)
			}
			want := ""
			if strings.HasPrefix(answer, AnswerError) {
				want = "server refused CONNECT: " + strings.TrimSpace(answer)
			}
			if results[0].Error != want {
				t.Fatalf("the handshake's error is %q, want %q", results[0].Error, want)
			}
			if raw.written.String() != "CONNECT {\"pass\":\"not-recorded\"}\r\nPING\r\n" {
				t.Fatal("wrapper changed CONNECT bytes")
			}
			c.Close()
			if len(results) != 1 {
				t.Fatal("close ended the same window twice")
			}
		})
	}
}

func TestAuthorizationWindowKeepsIncompleteAndFailedIOUnattributed(t *testing.T) {
	for _, afterConnect := range []bool{false, true} {
		var results []Result
		fault := errors.New("connection lost")
		raw := &protocolConn{read: strings.NewReader(""), closeErr: fault}
		c := &observedConn{Conn: raw, window: &window{end: func(r Result) { results = append(results, r) }}}
		if afterConnect {
			c.Write([]byte("CONNECT {}\r\n"))
		}
		_, err := c.Read(make([]byte, 1))
		if !errors.Is(err, io.EOF) || len(results) != 1 || results[0].Error == "" || (!afterConnect && results[0].Unattributed == "") {
			t.Fatalf("read error: %v, %+v", err, results)
		}
		if err := c.Close(); !errors.Is(err, fault) {
			t.Fatal("wrapper replaced Close result")
		}
		if len(results) != 1 {
			t.Fatal("duplicate completion")
		}
	}
	var got Result
	raw := &protocolConn{read: strings.NewReader(""), writeErr: io.ErrClosedPipe}
	c := &observedConn{Conn: raw, window: &window{end: func(r Result) { got = r }}}
	if _, err := c.Write([]byte("CONNECT {}\r\n")); !errors.Is(err, io.ErrClosedPipe) || got.Unattributed == "" {
		t.Fatalf("write error: %v, %+v", err, got)
	}
	for _, closeErr := range []error{nil, io.ErrClosedPipe} {
		t.Run(fmt.Sprint(closeErr), func(t *testing.T) {
			var result Result
			raw := &protocolConn{closeErr: closeErr}
			c := &observedConn{Conn: raw, window: &window{end: func(r Result) { result = r }}}
			if err := c.Close(); err != closeErr {
				t.Fatalf("Close result=%v want=%v", err, closeErr)
			}
			wantError := ""
			if closeErr != nil {
				wantError = closeErr.Error()
			}
			if result.Error != wantError || result.Unattributed != ReasonClosedBeforeAnswer || result.Answer != "" {
				t.Fatalf("Close completion=%+v want error=%q and an unmatched authorization", result, wantError)
			}
		})
	}
}

func TestAuthorizationWindowCompletionTimerReleasesOnlyOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ends := 0
		w := &window{end: func(r Result) {
			ends++
			if r.Unattributed != ReasonCompletionTimeout {
				t.Fatalf("completion reason=%q want=%q", r.Unattributed, ReasonCompletionTimeout)
			}
		}}
		w.arm(time.Second)
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if ends != 1 {
			t.Fatalf("completion timer ended %d windows", ends)
		}
		w.finish(Result{Answer: AnswerPONG})
		if ends != 1 {
			t.Fatal("late PONG ended a timed-out window twice")
		}
	})
}

// An Observer without Start still dials. The next dial and Close each end a
// window that has no Start result to deliver.
func TestReconnectDialWithoutStartStillDials(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()
	o := &Observer{Addresses: map[string]struct{}{addr: {}}}
	d, _ := o.Options(OperatorInitial, []string{"nats://" + addr}, 10*time.Second)
	if d == nil {
		t.Fatal("declared literal topology was not observed")
	}
	dial := func() *observedConn {
		t.Helper()
		conn, err := d.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer accepted.Close()
		if accepted.RemoteAddr().String() != conn.LocalAddr().String() {
			t.Fatalf("dial from %s, server accepted %s", conn.LocalAddr(), accepted.RemoteAddr())
		}
		observed, ok := conn.(*observedConn)
		if !ok {
			t.Fatalf("declared dial returned %T, not an observed connection", conn)
		}
		return observed
	}
	initial := dial()
	d.Connected(nil)
	reconnect := dial()
	if !initial.window.done.Load() {
		t.Fatal("reconnect dial left the initial window open")
	}
	if err := reconnect.Close(); err != nil || !reconnect.window.done.Load() {
		t.Fatalf("reconnect Close: %v, window ended=%t", err, reconnect.window.done.Load())
	}
	initial.Close()
}
