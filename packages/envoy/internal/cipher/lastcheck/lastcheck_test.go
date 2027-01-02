package lastcheck_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/lastcheck"
)

var errMoved = errors.New("the policy moved")

// upstream is a TLS server that counts the requests it gets, over HTTP/2 where multiplexed is true.
func upstream(t *testing.T, multiplexed bool) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var got atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		_, _ = io.WriteString(w, r.Proto)
	}))
	server.EnableHTTP2 = multiplexed
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, &got
}

func send(t *testing.T, server *httptest.Server, ask func(context.Context) error) (string, *lastcheck.Check, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// A body longer than the Transport's write buffer, so a request let past the check reaches the
	// connection before its headers are done.
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(strings.Repeat("x", 64<<10)))
	if err != nil {
		t.Fatal(err)
	}
	armed, check := lastcheck.Arm(request, ask)
	response, err := server.Client().Do(armed)
	if err != nil {
		return "", check, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return string(body), check, err
}

// TestARefusedRequestNeverReachesItsUpstream: a request whose check refuses it sends nothing, on a
// new connection and on one kept open, and leaves the client able to send the next one. The request
// that passes is the control: it is asked once and arrives.
func TestARefusedRequestNeverReachesItsUpstream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		proto       string
		multiplexed bool
	}{{"HTTP/1.1", false}, {"HTTP/2.0", true}} {
		t.Run(row.proto, func(t *testing.T) {
			t.Parallel()
			server, got := upstream(t, row.multiplexed)
			refuse := func(context.Context) error { return errMoved }
			for _, kept := range []string{"a new connection", "a connection kept open"} {
				before := got.Load()
				_, check, err := send(t, server, refuse)
				if err == nil {
					t.Fatalf("on %s, the refused request was answered; want an error", kept)
				}
				if refusal, sent := check.Refusal(); !errors.Is(refusal, errMoved) || sent {
					t.Fatalf("on %s, Refusal = %v, %t; want the check's own error and nothing sent", kept, refusal, sent)
				}
				if arrived := got.Load() - before; arrived != 0 {
					t.Fatalf("on %s, the upstream got %d refused requests; want none", kept, arrived)
				}

				asked := 0
				proto, check, err := send(t, server, func(context.Context) error { asked++; return nil })
				if err != nil || proto != row.proto {
					t.Fatalf("the request after it, which passes = %q, %v; want an answer over %s", proto, err, row.proto)
				}
				if refusal, sent := check.Refusal(); refusal != nil || !sent || asked != 1 {
					t.Fatalf("the request that passes: Refusal = %v, %t after %d questions; want nil, sent, after one", refusal, sent, asked)
				}
			}
		})
	}
}

// http2Conn is an HTTP/2 connection as the Transport hands it to a trace, which fails t if it is closed:
// it carries other requests.
type http2Conn struct {
	net.Conn
	t *testing.T
}

func (http2Conn) ConnectionState() tls.ConnectionState {
	return tls.ConnectionState{NegotiatedProtocol: "h2"}
}

func (c http2Conn) Close() error {
	c.t.Error("the check closed an HTTP/2 connection, which carries other requests")
	return nil
}

// TestARetryIsUnsentUnlessItsPeerMayHaveReadIt drives the hooks as the Transport does when it writes a
// request's headers and then has a second connection for it, where the question refuses it. The
// Transport comes to that on HTTP/2 only for a request its peer did not take up, and on HTTP/1 only for
// one it wrote nothing of or one that HTTP lets a client repeat. Only the last may have been read, so
// only its caller is told so: whoever decides it again can then say that a first copy may have arrived.
func TestARetryIsUnsentUnlessItsPeerMayHaveReadIt(t *testing.T) {
	t.Parallel()
	http1 := func() net.Conn { conn, _ := net.Pipe(); return conn }
	http2 := func() net.Conn { return http2Conn{t: t} }
	for _, row := range []struct {
		name   string
		method string
		header string
		tries  []func() net.Conn
		sent   bool
	}{
		{"HTTP/2, a GET", http.MethodGet, "", []func() net.Conn{http2, http2}, false},
		{"HTTP/2, a POST", http.MethodPost, "", []func() net.Conn{http2, http2}, false},
		{"HTTP/1, a POST", http.MethodPost, "", []func() net.Conn{http1, http1}, false},
		{"HTTP/1, a GET", http.MethodGet, "", []func() net.Conn{http1, http1}, true},
		{"HTTP/1, a POST with an idempotency key", http.MethodPost, "Idempotency-Key", []func() net.Conn{http1, http1}, true},
		{"HTTP/1 and then HTTP/2 twice, a GET", http.MethodGet, "", []func() net.Conn{http1, http2, http2}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request, err := http.NewRequestWithContext(t.Context(), row.method, "https://upstream.example", nil)
			if err != nil {
				t.Fatal(err)
			}
			if row.header != "" {
				request.Header.Set(row.header, "a key")
			}
			asked := 0
			armed, check := lastcheck.Arm(request, func(context.Context) error {
				if asked++; asked == len(row.tries) {
					return errMoved
				}
				return nil
			})
			hooks := httptrace.ContextClientTrace(armed.Context())
			for try, dial := range row.tries {
				conn := dial()
				hooks.GotConn(httptrace.GotConnInfo{Conn: conn})
				if try < len(row.tries)-1 {
					hooks.WroteHeaders()
				}
			}
			if refusal, sent := check.Refusal(); !errors.Is(refusal, errMoved) || sent != row.sent {
				t.Fatalf("Refusal = %v, %t; want the check's error, and sent %t", refusal, sent, row.sent)
			}
		})
	}
}

// failingConn is a connection whose writes write nothing and fail once it is broken.
type failingConn struct {
	net.Conn
	broken *atomic.Bool
}

func (c failingConn) Write(p []byte) (int, error) {
	if c.broken.Load() {
		return 0, errors.New("the connection broke")
	}
	return c.Conn.Write(p)
}

// TestAPostThatBreaksBeforeItIsFlushedIsUnsent: the kept connection of a POST breaks with its headers
// in the Transport's buffer and nothing written, so the Transport tries it on another one. A refusal
// there says that nothing was sent, and the upstream has seen none of it.
func TestAPostThatBreaksBeforeItIsFlushedIsUnsent(t *testing.T) {
	t.Parallel()
	var got atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got.Add(1) }))
	t.Cleanup(server.Close)
	var dialled []*atomic.Bool
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		dialled = append(dialled, new(atomic.Bool))
		return failingConn{conn, dialled[len(dialled)-1]}, nil
	}}
	t.Cleanup(transport.CloseIdleConnections)
	post := func(ask func(context.Context) error) (*lastcheck.Check, error) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		armed, check := lastcheck.Arm(request, ask)
		answer, err := transport.RoundTrip(armed)
		if err == nil {
			_, _ = io.Copy(io.Discard, answer.Body)
			answer.Body.Close()
		}
		return check, err
	}
	if _, err := post(func(context.Context) error { return nil }); err != nil {
		t.Fatalf("the request that opens the connection: %v", err)
	}
	dialled[0].Store(true)
	asked := 0
	check, err := post(func(context.Context) error {
		if asked++; asked > 1 {
			return errMoved
		}
		return nil
	})
	if err == nil || asked != 2 {
		t.Fatalf("the broken request = %v after %d questions; want an error after two", err, asked)
	}
	if refusal, sent := check.Refusal(); !errors.Is(refusal, errMoved) || sent {
		t.Fatalf("Refusal = %v, %t; want the check's error and nothing sent", refusal, sent)
	}
	if arrived := got.Load(); arrived != 1 {
		t.Fatalf("the upstream got %d requests; want the first alone", arrived)
	}
}

// TestARefusalOfASecondTrySaysTheFirstLeft: a request the Transport tries again after its first
// connection broke with no answer is asked about again, and a refusal then says that the request may
// have been read, since it is a GET.
func TestARefusalOfASecondTrySaysTheFirstLeft(t *testing.T) {
	t.Parallel()
	var got atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if got.Add(1) == 2 {
			panic(http.ErrAbortHandler)
		}
	}))
	t.Cleanup(server.Close)
	get := func(ask func(context.Context) error) (*lastcheck.Check, error) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		armed, check := lastcheck.Arm(request, ask)
		response, err := server.Client().Do(armed)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
		return check, err
	}
	// The Transport tries a request again only where a kept connection breaks.
	if _, err := get(func(context.Context) error { return nil }); err != nil {
		t.Fatalf("the request that opens the connection: %v", err)
	}
	asked := 0
	check, err := get(func(context.Context) error {
		if asked++; asked > 1 {
			return errMoved
		}
		return nil
	})
	if err == nil {
		t.Fatal("the request whose second try was refused was answered; want an error")
	}
	if refusal, sent := check.Refusal(); !errors.Is(refusal, errMoved) || !sent {
		t.Fatalf("Refusal = %v, %t after %d questions; want the check's error, and that the request had left", refusal, sent, asked)
	}
	if arrived := got.Load(); arrived != 2 {
		t.Fatalf("the upstream got %d requests; want the first and one try of the second", arrived)
	}
}
