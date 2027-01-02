package eventstoreaccess

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// ClickHouse stops reading a connection that rests for its keep-alive limit, and its close does not
// always reach the client. The server's clock starts before a slow answer is read, so a client that
// counts from its own last read still takes a dead connection. Controls: a transport that keeps
// connections fails here, and so does one that drops a connection after 25 seconds at rest.
func TestAStatementAfterARestReachesClickHouse(t *testing.T) {
	t.Parallel()
	for name, client := range map[string]func() *Client{
		"NewClient": func() *Client { return NewClient("http://store.example.invalid:8123", Login{User: "job"}) },
		"NewClientAt": func() *Client {
			return NewClientAt("http://store.example.invalid:8123", Login{User: "job"}, "192.0.2.1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const keepAlive, slowRead, rest = 30 * time.Second, 10 * time.Second, 21 * time.Second
				client := client()
				transport := client.http.Transport.(*http.Transport)
				transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
					near, far := net.Pipe()
					go answerUntilQuiet(far, keepAlive, slowRead)
					return near, nil
				}
				defer transport.CloseIdleConnections()
				for statement := range 5 {
					asked := time.Now()
					if answer, err := client.Query(t.Context(), "SELECT 1"); err != nil || answer != "1\n" {
						t.Fatalf("statement %d = %q, %v after %s", statement+1, answer, err, time.Since(asked))
					}
					time.Sleep(rest)
				}
			})
		})
	}
}

func answerUntilQuiet(conn net.Conn, keepAlive, slowRead time.Duration) {
	requests := bufio.NewReader(conn)
	quietAt := time.Now().Add(keepAlive)
	for {
		request, err := http.ReadRequest(requests)
		if err != nil || time.Now().After(quietAt) {
			return
		}
		quietAt = time.Now().Add(keepAlive)
		fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n1")
		time.Sleep(slowRead)
		fmt.Fprint(conn, "\n")
		_ = request.Body.Close()
	}
}

// A statement can be an INSERT, so a failed one goes to ClickHouse once, and its caller decides about
// another try. The statement before it leaves a connection that a client could keep, since Go sends a
// request again by itself only on a kept one. Controls: a client that asks again after an error fails
// here, and so does one that keeps its connections and marks its statements as safe to repeat.
func TestAFailedStatementIsSentOnce(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]struct {
		answer   func(net.Conn)
		patience time.Duration
		after    time.Duration
	}{
		"the connection ends before the answer": {answer: func(conn net.Conn) { _ = conn.Close() }},
		"the connection ends inside the answer": {answer: func(conn net.Conn) {
			fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n1")
			_ = conn.Close()
		}},
		"no answer within the client's limit": {answer: func(net.Conn) {}, after: 6 * time.Minute},
		"the caller gives up":                 {answer: func(net.Conn) {}, patience: time.Second, after: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const insert = "INSERT INTO facts VALUES (1)"
				var sent atomic.Int32
				client := NewClient("http://store.example.invalid:8123", Login{User: "job"})
				transport := client.http.Transport.(*http.Transport)
				transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
					near, far := net.Pipe()
					go func() {
						requests := bufio.NewReader(far)
						for {
							request, err := http.ReadRequest(requests)
							if err != nil {
								return
							}
							if statement, err := io.ReadAll(request.Body); err == nil && string(statement) == insert {
								sent.Add(1)
								broken.answer(far)
								continue
							}
							fmt.Fprint(far, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n1\n")
						}
					}()
					return near, nil
				}
				defer transport.CloseIdleConnections()
				ask := func() {
					t.Helper()
					if answer, err := client.Query(t.Context(), "SELECT 1"); err != nil || answer != "1\n" {
						t.Fatalf("a sound statement = %q, %v", answer, err)
					}
				}
				ask()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if broken.patience > 0 {
					time.AfterFunc(broken.patience, cancel)
				}
				asked := time.Now()
				err := client.Exec(ctx, insert)
				if waited := time.Since(asked); err == nil || waited != broken.after {
					t.Fatalf("the broken statement ended after %s with %v, want an error after %s", waited, err, broken.after)
				}
				synctest.Wait()
				if got := sent.Load(); got != 1 {
					t.Fatalf("ClickHouse read the statement %d times, want once", got)
				}
				ask()
			})
		})
	}
}

// Go's default transport serves every other caller in the process. Control: a client that turns off
// kept connections on that transport itself, and not on a copy, fails here.
func TestTheClientsLeaveOtherCallersTheirConnections(t *testing.T) {
	t.Parallel()
	NewClient("http://store.example.invalid:8123", Login{User: "job"})
	NewClientAt("http://store.example.invalid:8123", Login{User: "job"}, "192.0.2.1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "1\n") }))
	t.Cleanup(server.Close)
	shared := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(shared.CloseIdleConnections)
	other := &http.Client{Transport: shared}
	var reused []bool
	traced := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(got httptrace.GotConnInfo) { reused = append(reused, got.Reused) }})
	for range 2 {
		request, err := http.NewRequestWithContext(traced, http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := other.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	if want := []bool{false, true}; !slices.Equal(reused, want) {
		t.Fatalf("another client's two requests reused a connection %v, want %v", reused, want)
	}
}

// A pinned client sends its login to the endpoint its caller named alone: a redirect is refused
// before the target sees a request, and no proxy comes from the environment. Control: the
// migrator's NewClient follows the same redirect and its login reaches the target, so the test can
// see a login that leaves.
func TestAPinnedClientFollowsNoRedirectAndTakesNoProxy(t *testing.T) {
	t.Parallel()
	var reached atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-Key") != "" {
			reached.Add(1)
		}
		fmt.Fprint(w, "1\n")
	}))
	t.Cleanup(target.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)
	login := Login{User: "schema", Password: "example-password"}
	if _, err := NewPinnedClient(redirecting.URL, login).Query(t.Context(), "SELECT 1"); !errors.Is(err, ErrRedirectRefused) {
		t.Fatalf("a pinned client's statement to a redirecting server answered %v, want ErrRedirectRefused", err)
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the redirect's target received the login %d times from a pinned client, want none", n)
	}
	if _, err := NewClient(redirecting.URL, login).Query(t.Context(), "SELECT 1"); err != nil {
		t.Fatalf("control: the migrator's client did not follow the redirect: %v", err)
	}
	if n := reached.Load(); n != 1 {
		t.Fatalf("control: the redirect's target received the migrator's login %d times, want 1, so the test cannot see a login that leaves", n)
	}
	pinned := NewPinnedClient(target.URL, login)
	if proxy := pinned.http.Transport.(*http.Transport).Proxy; proxy != nil {
		t.Fatal("a pinned client's transport takes a proxy, want none: an environment proxy would carry its login")
	}
	if proxy := NewClient(target.URL, login).http.Transport.(*http.Transport).Proxy; proxy == nil {
		t.Fatal("control: the migrator's transport takes no environment proxy, so the check above shows nothing")
	}
}

// A pinned client reads an answer up to its limit and refuses a larger one, with no more of it read
// than the limit and a byte. Control: the migrator's NewClient, which has no limit, reads the same
// answer whole.
func TestAPinnedClientRefusesAnAnswerOverItsLimit(t *testing.T) {
	t.Parallel()
	const limit = 1 << 10
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size := limit
		if body, _ := io.ReadAll(r.Body); string(body) == "over" {
			size = limit + 1
		}
		_, _ = w.Write(make([]byte, size))
	}))
	t.Cleanup(server.Close)
	pinned := NewPinnedClient(server.URL, Login{User: "u"})
	pinned.answerLimit = limit
	if answer, err := pinned.Query(t.Context(), "at"); err != nil || len(answer) != limit {
		t.Fatalf("an answer at the limit: %d bytes, %v; want %d bytes", len(answer), err, limit)
	}
	var refused *Error
	if _, err := pinned.Query(t.Context(), "over"); !errors.As(err, &refused) || refused.Code != 0 {
		t.Fatalf("an answer over the limit: %v, want a refusal with no exception code", err)
	}
	if NewPinnedClient(server.URL, Login{}).answerLimit != PinnedAnswerLimit {
		t.Error("a pinned client does not take PinnedAnswerLimit")
	}
	if answer, err := NewClient(server.URL, Login{User: "u"}).Query(t.Context(), "over"); err != nil || len(answer) != limit+1 {
		t.Fatalf("the migrator's client read %d bytes, %v; want the whole answer", len(answer), err)
	}
}
