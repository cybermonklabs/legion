// packages/envoy/internal/agenttoken/agenttoken_test.go
//
// The admission against a stand-in for Dispatch's GET /api/v1/whoami that answers the bodies
// Dispatch's own handler wrote (testdata/whoami-<row>.json, which
// internal/dispatch/api's TestWhoamiAnswersTheTokenAndTheProjectsItSees writes with -update), or one
// of those bodies with one field changed. Every token here is made up at random.

package agenttoken_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// start is the moment every fake clock here stands at until its test moves it.
var start = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

// reply is one answer of the stand-in: a status, its headers and its body.
type reply struct {
	status int
	header map[string]string
	body   []byte
}

// asked is one request the stand-in took.
type asked struct{ method, path, authorization string }

// standIn is a stand-in for Dispatch: it records each request it takes, runs its gate, when it has
// one, and then answers the reply the test set last. A gate holds a request until the test lets it
// go, and ends at the request's own end, so Close, which waits for every handler, never waits on a
// gate the test left closed.
type standIn struct {
	server *httptest.Server
	gate   func(r *http.Request)

	mu    sync.Mutex
	reply reply
	asked []asked
}

// newStandIn starts a stand-in answering first, on a loopback address of its own
// (testport.ListenLoopback), until the test ends. Close alone stops it
// (docs/testing/a-fake-http-server-whose-client-gives-up-on-requests.md): its handler reads no body
// and fails the test on nothing.
func newStandIn(t *testing.T, first reply, gate func(r *http.Request)) *standIn {
	t.Helper()
	s := &standIn{gate: gate, reply: first}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	s.server = httptest.NewUnstartedServer(s)
	if err := s.server.Listener.Close(); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	s.server.Listener = listener
	s.server.Start()
	t.Cleanup(s.server.Close)
	return s
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.asked = append(s.asked, asked{r.Method, r.URL.Path, r.Header.Get("Authorization")})
	s.mu.Unlock()
	if s.gate != nil {
		s.gate(r)
	}
	s.mu.Lock()
	answer := s.reply
	s.mu.Unlock()
	for name, value := range answer.header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}

// answer sets the reply to every later request.
func (s *standIn) answer(r reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = r
}

// requests is every request the stand-in has taken, in order.
func (s *standIn) requests() []asked {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// admission is an Admission of the stand-in, sending on the server's own client, whose transport
// is the server's alone (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
func (s *standIn) admission(c clock.Clock) *agenttoken.Admission {
	return agenttoken.New(agenttoken.Options{DispatchURL: s.server.URL, HTTPClient: s.server.Client(), Clock: c})
}

// requireAskedOnce fails t unless the stand-in took exactly one request, the GET of whoami with
// token as its bearer.
func (s *standIn) requireAskedOnce(t *testing.T, token string) {
	t.Helper()
	want := asked{http.MethodGet, "/api/v1/whoami", "Bearer " + token}
	if got := s.requests(); len(got) != 1 || got[0] != want {
		t.Fatalf("the stand-in took %+v, want exactly one GET /api/v1/whoami with the token as its bearer", got)
	}
}

// newToken is a token of a Dispatch agent token's shape, `dsp_` and the 43 base64url characters of
// 32 random bytes, as Dispatch mints one.
func newToken() string {
	var secret [32]byte
	_, _ = rand.Read(secret[:])
	return "dsp_" + base64.RawURLEncoding.EncodeToString(secret[:])
}

// fixture is the body Dispatch's handler answered the row's token (testdata/whoami-<name>.json).
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "whoami-"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// edited is the fixture name with edit applied to its fields.
func edited(t *testing.T, name string, edit func(fields map[string]any)) []byte {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(fixture(t, name), &fields); err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	edit(fields)
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// ok is a 200 answering body.
func ok(body []byte) reply { return reply{status: http.StatusOK, body: body} }

// requireNoToken fails t when err's text, printed any way, holds raw or the secret after its
// prefix.
func requireNoToken(t *testing.T, err error, raw string) {
	t.Helper()
	secret := strings.TrimPrefix(raw, "dsp_")
	for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		if strings.Contains(text, raw) || strings.Contains(text, secret) {
			t.Fatalf("the error %q holds the token", text)
		}
	}
}

// requireNoCaller fails t unless got is the zero Caller.
func requireNoCaller(t *testing.T, got agenttoken.Caller) {
	t.Helper()
	if got.TokenID != "" || got.Owner != "" || got.Projects != nil || !got.AskedAt.IsZero() {
		t.Fatalf("a refusal answered the caller %+v, want none", got)
	}
}

// TestAdmitAnswersTheCallerDispatchNames: for each token Dispatch accepts, the caller is the
// token's id, its person's login in lower case and the projects Dispatch answered, sorted and each
// once, asked at the clock's present, from exactly one GET of whoami with the token as its bearer.
// The rows are the accepted fixtures: a full member's token listing private PRIV, the same token
// after PRIV left its list, a token whose person left PRIV's access list, a limited member's, a
// token listing nothing (which sees the public project), and the full member's answer with its
// owner in capitals and its projects out of order and one twice.
func TestAdmitAnswersTheCallerDispatchNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		body     func(t *testing.T) []byte
		tokenID  string
		owner    string
		projects []string
	}{
		{"full member", func(t *testing.T) []byte { return fixture(t, "full-member") },
			"00000000-0000-4000-8000-000000000001", "bob", []string{"PRIV", "PUB"}},
		{"project off its list", func(t *testing.T) []byte { return fixture(t, "project-off-list") },
			"00000000-0000-4000-8000-000000000001", "bob", []string{"PUB"}},
		{"access lost", func(t *testing.T) []byte { return fixture(t, "access-lost") },
			"00000000-0000-4000-8000-000000000001", "bob", []string{"PUB"}},
		{"limited member", func(t *testing.T) []byte { return fixture(t, "limited-member") },
			"00000000-0000-4000-8000-000000000002", "liam", []string{"PRIV"}},
		{"empty list", func(t *testing.T) []byte { return fixture(t, "empty-list") },
			"00000000-0000-4000-8000-000000000003", "alice", []string{"PUB"}},
		{"owner in capitals and projects out of order", func(t *testing.T) []byte {
			return edited(t, "full-member", func(f map[string]any) {
				f["owner"] = "Bob"
				f["projects"] = []string{"PUB", "PRIV", "PUB"}
			})
		}, "00000000-0000-4000-8000-000000000001", "bob", []string{"PRIV", "PUB"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := newStandIn(t, ok(row.body(t)), nil)
			token := newToken()
			got, err := dispatch.admission(clocktest.New(start)).Admit(t.Context(), token)
			if err != nil {
				t.Fatalf("Admit: %v, want the caller", err)
			}
			if got.TokenID != row.tokenID || got.Owner != row.owner || !slices.Equal(got.Projects, row.projects) || !got.AskedAt.Equal(start) {
				t.Fatalf("Admit = %+v, want token %s, owner %s, projects %v, asked at %s", got, row.tokenID, row.owner, row.projects, start)
			}
			dispatch.requireAskedOnce(t, token)
		})
	}
}

// TestAdmitRefusesWithoutAskingDispatch: a bearer that is not `dsp_` and 43 base64url characters is
// ErrNotAgentToken, with no caller, and Dispatch is asked nothing: the stand-in takes no request
// for any row. Its text holds no row's bearer.
func TestAdmitRefusesWithoutAskingDispatch(t *testing.T) {
	t.Parallel()
	dispatch := newStandIn(t, ok(fixture(t, "full-member")), nil)
	admission := dispatch.admission(clocktest.New(start))
	token := newToken()
	last := len(token) - 1
	shared := make([]byte, 32)
	_, _ = rand.Read(shared)
	for _, row := range []struct{ name, raw string }{
		{"no bearer", ""},
		{"the prefix alone", "dsp_"},
		{"one character short", token[:last]},
		{"one character long", token + "A"},
		{"standard base64's plus", token[:last] + "+"},
		{"standard base64's slash", token[:last] + "/"},
		{"base64 padding", token[:last] + "="},
		{"a space inside", token[:20] + " " + token[21:]},
		{"a newline at its end", token[:last] + "\n"},
		{"a letter outside ASCII", token[:last-1] + "é"},
		{"another prefix", "dsx_" + token[len("dsp_"):]},
		{"the prefix in capitals", "DSP_" + token[len("dsp_"):]},
		{"the scheme left on", "Bearer " + token},
		{"the shared token's shape", hex.EncodeToString(shared)},
		{"a broker token's shape", "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJzZXNzaW9uIn0." + token[len("dsp_"):]},
	} {
		got, err := admission.Admit(t.Context(), row.raw)
		if !errors.Is(err, agenttoken.ErrNotAgentToken) {
			t.Errorf("%s: Admit = %+v, %v; want ErrNotAgentToken", row.name, got, err)
			continue
		}
		requireNoCaller(t, got)
		if len(row.raw) > len("dsp_") {
			requireNoToken(t, err, row.raw)
		}
		if asked := dispatch.requests(); len(asked) != 0 {
			t.Fatalf("%s: the stand-in took %+v, want no request", row.name, asked)
		}
	}
}

// TestAdmitRefusesEveryAnswerThatIsNoPersonsAgentToken: each answer of Dispatch that is no
// person's agent token seeing a project now is ErrNotAccepted, never an UnavailableError, with no
// caller, from one request, and its text holds no token: a revoked token's 401 (naming its code),
// the shared token's and a broker token's answers, a read-only token's, a token that sees no
// project, one with no token id or one that is not one subject token, an answer that is not an
// agent's, names no person, or names a service, a session or a project scope, and a 403.
func TestAdmitRefusesEveryAnswerThatIsNoPersonsAgentToken(t *testing.T) {
	t.Parallel()
	member := func(edit func(f map[string]any)) func(t *testing.T) reply {
		return func(t *testing.T) reply { return ok(edited(t, "full-member", edit)) }
	}
	for _, row := range []struct {
		name  string
		reply func(t *testing.T) reply
		// names is a word the error's text holds, or empty.
		names string
	}{
		{"revoked", func(t *testing.T) reply {
			return reply{status: http.StatusUnauthorized, body: fixture(t, "revoked")}
		}, "401 TOKEN_REVOKED"},
		{"shared", func(t *testing.T) reply { return ok(fixture(t, "shared")) }, ""},
		{"broker", func(t *testing.T) reply { return ok(fixture(t, "broker")) }, ""},
		{"read-only", func(t *testing.T) reply { return ok(fixture(t, "read-only")) }, "read-only"},
		{"no projects", member(func(f map[string]any) { f["projects"] = []string{} }), "sees no project"},
		{"no token id", member(func(f map[string]any) { f["token_id"] = nil }), "token_id is null"},
		{"a token id holding a dot", member(func(f map[string]any) { f["token_id"] = "a.b" }), "subject token"},
		{"a token id that is a wildcard", member(func(f map[string]any) { f["token_id"] = "*" }), "subject token"},
		{"a token id that is the tail wildcard", member(func(f map[string]any) { f["token_id"] = ">" }), "subject token"},
		{"a token id holding a space", member(func(f map[string]any) { f["token_id"] = "a b" }), "subject token"},
		{"an empty token id", member(func(f map[string]any) { f["token_id"] = "" }), "subject token"},
		{"not an agent", member(func(f map[string]any) { f["kind"] = "user" }), ""},
		{"no owner", member(func(f map[string]any) { f["owner"] = nil }), "no person"},
		{"a service", member(func(f map[string]any) { f["service"] = "system:serviceaccount:jobs:runner" }), "service"},
		{"a session", member(func(f map[string]any) { f["session"] = "ses_b1c2d3e4f5a6" }), "session"},
		{"a project scope", member(func(f map[string]any) { f["project_scope"] = "person" }), "project scope"},
		{"a 403", func(t *testing.T) reply {
			return reply{status: http.StatusForbidden, body: []byte(`{"code":"APPROVE_ONLY_TOKEN","error":"this token only approves"}`)}
		}, "403 APPROVE_ONLY_TOKEN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := newStandIn(t, row.reply(t), nil)
			token := newToken()
			got, err := dispatch.admission(clocktest.New(start)).Admit(t.Context(), token)
			var unavailable *agenttoken.UnavailableError
			if !errors.Is(err, agenttoken.ErrNotAccepted) || errors.As(err, &unavailable) || errors.Is(err, agenttoken.ErrNotAgentToken) {
				t.Fatalf("Admit = %+v, %v; want ErrNotAccepted alone", got, err)
			}
			requireNoCaller(t, got)
			if !strings.Contains(err.Error(), row.names) {
				t.Errorf("the error %q does not name %q", err, row.names)
			}
			requireNoToken(t, err, token)
			dispatch.requireAskedOnce(t, token)
		})
	}
}

// TestAdmitIsUnavailableWhenDispatchDoesNotAnswer: an ask that gets no answer about the token is an
// UnavailableError, never ErrNotAccepted, with no caller and no token in its text: a refused
// connection; an ask Dispatch holds, which ends at exactly 5 s on the clock and not before; a 503
// with Retry-After, whose wait it carries, and a 500 with none; a body with no projects field, or
// projects null; a body that is no JSON object; one naming a project key that is not one subject
// token; one past 1 MiB; a 429 with Retry-After; a 404; and a redirect, which it does not follow.
func TestAdmitIsUnavailableWhenDispatchDoesNotAnswer(t *testing.T) {
	t.Parallel()
	requireUnavailable := func(t *testing.T, got agenttoken.Caller, err error, token string, retryAfter time.Duration) *agenttoken.UnavailableError {
		t.Helper()
		var unavailable *agenttoken.UnavailableError
		if !errors.As(err, &unavailable) || errors.Is(err, agenttoken.ErrNotAccepted) || errors.Is(err, agenttoken.ErrNotAgentToken) {
			t.Fatalf("Admit = %+v, %v; want an UnavailableError alone", got, err)
		}
		if unavailable.RetryAfter != retryAfter {
			t.Errorf("RetryAfter = %s, want %s", unavailable.RetryAfter, retryAfter)
		}
		requireNoCaller(t, got)
		requireNoToken(t, err, token)
		return unavailable
	}

	t.Run("refused connection", func(t *testing.T) {
		t.Parallel()
		transport := http.DefaultTransport.(*http.Transport).Clone()
		t.Cleanup(transport.CloseIdleConnections)
		admission := agenttoken.New(agenttoken.Options{
			DispatchURL: "http://" + testport.Refused(t), HTTPClient: &http.Client{Transport: transport}, Clock: clocktest.New(start),
		})
		token := newToken()
		got, err := admission.Admit(t.Context(), token)
		requireUnavailable(t, got, err, token, 0)
	})

	t.Run("no answer in 5 s", func(t *testing.T) {
		t.Parallel()
		arrived := make(chan struct{}, 1)
		dispatch := newStandIn(t, ok(fixture(t, "full-member")), func(r *http.Request) {
			arrived <- struct{}{}
			<-r.Context().Done()
		})
		fake := clocktest.New(start)
		token := newToken()
		type admitted struct {
			caller agenttoken.Caller
			err    error
		}
		done := make(chan admitted, 1)
		go func() {
			caller, err := dispatch.admission(fake).Admit(t.Context(), token)
			done <- admitted{caller, err}
		}()
		testwait.Receive(t, "the ask at the Dispatch that does not answer", arrived)
		fake.AwaitArmedAt(t, "the ask's 5 s bound", start.Add(5*time.Second))
		select {
		case r := <-done:
			t.Fatalf("Admit returned %+v, %v before the clock reached its 5 s bound", r.caller, r.err)
		default:
		}
		fake.Advance(5 * time.Second)
		r := testwait.Receive(t, "the ask, once the clock reached its 5 s bound", done)
		requireUnavailable(t, r.caller, r.err, token, 0)
		if !errors.Is(r.err, context.DeadlineExceeded) {
			t.Errorf("the error %q is not the ask's deadline", r.err)
		}
		dispatch.requireAskedOnce(t, token)
	})

	member := func(edit func(f map[string]any)) func(t *testing.T) reply {
		return func(t *testing.T) reply { return ok(edited(t, "full-member", edit)) }
	}
	for _, row := range []struct {
		name       string
		reply      func(t *testing.T) reply
		retryAfter time.Duration
	}{
		{"503 with Retry-After", func(*testing.T) reply {
			return reply{status: http.StatusServiceUnavailable, header: map[string]string{"Retry-After": "7"}, body: []byte(`{"code":"UNAVAILABLE"}`)}
		}, 7 * time.Second},
		{"500 with no Retry-After", func(*testing.T) reply {
			return reply{status: http.StatusInternalServerError, body: []byte(`{"code":"INTERNAL"}`)}
		}, 0},
		{"the projects field missing", member(func(f map[string]any) { delete(f, "projects") }), 0},
		{"projects null", member(func(f map[string]any) { f["projects"] = nil }), 0},
		{"a body that is no JSON", func(*testing.T) reply { return ok([]byte("<html>bad gateway</html>")) }, 0},
		{"a body that is no object", func(*testing.T) reply { return ok([]byte(`["PRIV"]`)) }, 0},
		{"a project key that is not one subject token", member(func(f map[string]any) { f["projects"] = []string{"PRIV.>", "PUB"} }), 0},
		{"an answer past 1 MiB", member(func(f map[string]any) { f["padding"] = strings.Repeat("x", 1<<20) }), 0},
		{"429 with Retry-After", func(*testing.T) reply {
			return reply{status: http.StatusTooManyRequests, header: map[string]string{"Retry-After": "3"}, body: []byte(`{"code":"RATE_LIMITED"}`)}
		}, 3 * time.Second},
		{"404", func(*testing.T) reply {
			return reply{status: http.StatusNotFound, body: []byte(`{"code":"NOT_FOUND"}`)}
		}, 0},
		{"a redirect", func(*testing.T) reply {
			return reply{status: http.StatusFound, header: map[string]string{"Location": "/elsewhere"}}
		}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := newStandIn(t, row.reply(t), nil)
			token := newToken()
			got, err := dispatch.admission(clocktest.New(start)).Admit(t.Context(), token)
			requireUnavailable(t, got, err, token, row.retryAfter)
			dispatch.requireAskedOnce(t, token)
		})
	}
}

// TestAdmitAsksDispatchAtEveryCall: no call takes another call's answer. Two calls at once are two
// requests: the stand-in holds the first until the second has arrived, so a second call that
// waited on the first's ask would hold both until the wait the tests share gives up. Two calls one
// after the other are two more, and the second answers what Dispatch answers then: the token,
// accepted at the first, revoked before the second, is refused at the second.
func TestAdmitAsksDispatchAtEveryCall(t *testing.T) {
	t.Parallel()
	var arrivals atomic.Int32
	both := make(chan struct{})
	dispatch := newStandIn(t, ok(fixture(t, "full-member")), func(r *http.Request) {
		switch arrivals.Add(1) {
		case 1:
		case 2:
			close(both)
		default:
			return
		}
		select {
		case <-both:
		case <-r.Context().Done():
		}
	})
	admission := dispatch.admission(clocktest.New(start))
	token := newToken()
	type admitted struct {
		caller agenttoken.Caller
		err    error
	}
	done := make(chan admitted, 2)
	for range 2 {
		go func() {
			caller, err := admission.Admit(t.Context(), token)
			done <- admitted{caller, err}
		}()
	}
	for i := range 2 {
		r := testwait.Receive(t, fmt.Sprintf("call %d of the two at once, each held until both have reached Dispatch", i+1), done)
		if r.err != nil || r.caller.TokenID != "00000000-0000-4000-8000-000000000001" {
			t.Fatalf("a call at once = %+v, %v; want the full member's caller", r.caller, r.err)
		}
	}
	if got := len(dispatch.requests()); got != 2 {
		t.Fatalf("two calls at once made %d requests, want 2", got)
	}

	if got, err := admission.Admit(t.Context(), token); err != nil || !slices.Equal(got.Projects, []string{"PRIV", "PUB"}) {
		t.Fatalf("the first call after = %+v, %v; want the full member's caller", got, err)
	}
	dispatch.answer(reply{status: http.StatusUnauthorized, body: fixture(t, "revoked")})
	if got, err := admission.Admit(t.Context(), token); !errors.Is(err, agenttoken.ErrNotAccepted) {
		t.Fatalf("the second call after, once Dispatch revoked the token = %+v, %v; want ErrNotAccepted", got, err)
	}
	requests := dispatch.requests()
	if len(requests) != 4 {
		t.Fatalf("four calls made %d requests, want 4: %+v", len(requests), requests)
	}
	for _, request := range requests {
		if request != (asked{http.MethodGet, "/api/v1/whoami", "Bearer " + token}) {
			t.Fatalf("a request was %+v, want a GET of whoami with the token as its bearer", request)
		}
	}
}

// TestACallerIsLiveForAnswerLife: AnswerLife is 40 s, and a caller is live while the clock is
// before its AskedAt and 40 s: at 39 s it is, at 40 s it is not. AskedAt is the moment the ask
// began: the clock moves 3 s while Dispatch holds the request, and AskedAt is still the start.
// LiveAt answers the same of the ask's time alone, which is what a holder that stores no Caller
// keeps (a session's record, a socket's last answer), and AnswerEnds is the moment both turn.
func TestACallerIsLiveForAnswerLife(t *testing.T) {
	t.Parallel()
	if agenttoken.AnswerLife != 40*time.Second {
		t.Fatalf("AnswerLife = %s, want 40s", agenttoken.AnswerLife)
	}
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	dispatch := newStandIn(t, ok(fixture(t, "full-member")), func(r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	fake := clocktest.New(start)
	token := newToken()
	type admitted struct {
		caller agenttoken.Caller
		err    error
	}
	done := make(chan admitted, 1)
	go func() {
		caller, err := dispatch.admission(fake).Admit(t.Context(), token)
		done <- admitted{caller, err}
	}()
	testwait.Receive(t, "the ask at Dispatch", arrived)
	fake.Advance(3 * time.Second)
	close(release)
	r := testwait.Receive(t, "the ask's answer", done)
	if r.err != nil || !r.caller.AskedAt.Equal(start) {
		t.Fatalf("Admit = %+v, %v; want a caller asked at %s, the moment the ask began", r.caller, r.err, start)
	}
	if ends := agenttoken.AnswerEnds(start); !ends.Equal(start.Add(40 * time.Second)) {
		t.Errorf("AnswerEnds(%s) = %s, want 40 s later", start, ends)
	}
	fake.Set(start.Add(39 * time.Second))
	if !r.caller.Live(fake.Now()) || !agenttoken.LiveAt(start, fake.Now()) {
		t.Errorf("the caller is not live at 39 s after its ask began: Live %t, LiveAt %t", r.caller.Live(fake.Now()), agenttoken.LiveAt(start, fake.Now()))
	}
	fake.Advance(time.Second)
	if r.caller.Live(fake.Now()) || agenttoken.LiveAt(start, fake.Now()) {
		t.Errorf("the caller is still live at 40 s after its ask began: Live %t, LiveAt %t", r.caller.Live(fake.Now()), agenttoken.LiveAt(start, fake.Now()))
	}
}
