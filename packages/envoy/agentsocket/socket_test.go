package agentsocket_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

func code(t *testing.T, err error, want string) *agentsocket.Error {
	t.Helper()
	var e *agentsocket.Error
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("error = %v; want %s", err, want)
	}
	return e
}

func localWrite(t *testing.T, c *agentsocket.Client, route string) error {
	t.Helper()
	var err error
	switch route {
	case "/subscribe":
		_, err = c.Subscribe(t.Context(), []string{"notifications.team.test"})
	case "/unsubscribe":
		_, err = c.Unsubscribe(t.Context(), nil)
	case "/role":
		_, err = c.Role(t.Context(), "reviewer")
	default:
		t.Fatalf("no local write %s", route)
	}
	return err
}

func paths(requests []agentsockettest.Request) []string {
	var out []string
	for _, r := range requests {
		out = append(out, r.Path)
	}
	return out
}

func TestSocketStartupAndReconnect(t *testing.T) {
	for _, route := range []string{"inbox", "subscribe", "unsubscribe", "role", "send", "publish"} {
		t.Run(route, func(t *testing.T) {
			fixture := agentsockettest.NewReconnectCase(t)
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path, Kind: "go-harness", Timeout: 70 * time.Millisecond})
			fixture.Stop()
			_, err := c.Session(t.Context())
			code(t, err, "not_connected")
			fixture.Start()
			if s, err := c.Session(t.Context()); err != nil || s.Session != agentsessiontest.SessionA {
				t.Fatalf("first session = %+v, %v", s, err)
			}
			fixture.Stop()
			call := func() error {
				switch route {
				case "inbox":
					inbox, e := c.Inbox(t.Context(), 50)
					if len(inbox.Messages) > 0 {
						t.Error("inbox leaked another session's messages")
					}
					return e
				case "subscribe":
					_, e := c.Subscribe(t.Context(), []string{"notifications.team.test"})
					return e
				case "unsubscribe":
					_, e := c.Unsubscribe(t.Context(), nil)
					return e
				case "role":
					_, e := c.Role(t.Context(), "reviewer")
					return e
				default:
					_, e := c.PrepareWrite(t.Context(), agentsocket.Write{Route: "envoy." + route, Destination: "peer"})
					return e
				}
			}
			code(t, call(), "not_connected")
			fixture.Start()
			code(t, call(), "SESSION_CHANGED")
			code(t, call(), "SESSION_CHANGED")
			for _, r := range fixture.Requests() {
				if r.Path != "/session" {
					t.Fatalf("cross-session operation: %+v", r)
				}
			}
		})
	}
}

func TestFirstSessionBinding(t *testing.T) {
	for _, start := range agentsockettest.FirstBindingStarts() {
		fixture := agentsockettest.NewFirstBindingCase(t, start)
		c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
		if _, err := c.Subscribe(t.Context(), []string{"notifications.team.test"}); err == nil {
			t.Fatal("invalid first answer admitted a write")
		}
		if got := len(fixture.Requests()); got != 1 {
			t.Fatalf("requests after refused start = %d; want 1", got)
		}
		var group sync.WaitGroup
		results := make(chan error, 2)
		for range 2 {
			group.Go(func() { _, err := c.Subscribe(t.Context(), []string{"notifications.team.test"}); results <- err })
		}
		group.Wait()
		close(results)
		successes := 0
		for err := range results {
			if err == nil {
				successes++
			} else {
				code(t, err, "SESSION_CHANGED")
			}
		}
		posts := 0
		for _, r := range fixture.Requests() {
			if r.Method == http.MethodPost {
				posts++
			}
		}
		if successes != 1 || posts != 1 {
			t.Fatalf("concurrent calls: %d successes, %d writes, want one of each", successes, posts)
		}
	}
}

func TestLocalWriteLostAnswerIsNotReplayed(t *testing.T) {
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			fixture := agentsockettest.NewLostWriteCase(t, route)
			err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path}), route)
			if e := code(t, err, "OUTCOME_UNKNOWN"); e.Applied != "unknown" || e.Retryable {
				t.Fatalf("applied = %q, retryable %t; want unknown, and no second try", e.Applied, e.Retryable)
			}
			requests := fixture.Requests()
			if len(requests) != 2 || requests[1].Path != route {
				t.Fatalf("requests = %+v; want one write", requests)
			}
			if route == "/unsubscribe" && string(requests[1].Body) != "{}" {
				t.Fatalf("unsubscribe-all body = %s", requests[1].Body)
			}
		})
	}
}

func TestALocalWriteLostBeforeItsBytesWaitsForTheSocket(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		for _, drops := range []int{1, 2, 3} {
			t.Run(fmt.Sprintf("%s/%d lost connections", route, drops), func(t *testing.T) {
				t.Parallel()
				fixture := agentsockettest.NewLostBeforeWriteCase(t, route, drops)
				err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path}), route)
				want := append(slices.Repeat([]string{"/session"}, drops+1), route)
				if got := paths(fixture.Requests()); err != nil || !slices.Equal(got, want) {
					t.Fatalf("the write = %v with requests %q; want it written once, on connection %d: %q", err, got, drops+1, want)
				}
			})
		}
	}
}

func TestDraft11SessionRefusalsBindNothingAndLetNothingBeSent(t *testing.T) {
	t.Parallel()
	for _, r := range agentsockettest.SessionRefusals() {
		t.Run(r.Name, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.New(t)
			fixture.Script(http.MethodGet, "/session", r.Answer, agentsockettest.Session(agentsessiontest.SessionA, ""), agentsockettest.Session(agentsessiontest.SessionB, ""))
			fixture.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{}`})
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
			_, err := c.Subscribe(t.Context(), []string{"notifications.team.test"})
			e := code(t, err, r.Code)
			if e.Status != r.Status || e.Detail != r.Detail || e.Applied != "no" || e.Retryable != r.Retryable {
				t.Fatalf("error %+v; want status %d, Envoy's text %q, nothing applied and retryable %t", e, r.Status, r.Detail, r.Retryable)
			}
			says := map[bool]string{true: "a second try can help", false: "a second try does not help"}[r.Retryable]
			if !strings.Contains(err.Error(), says) {
				t.Errorf("error text %q does not say %q", err, says)
			}
			if got := paths(fixture.Requests()); !slices.Equal(got, []string{"/session"}) {
				t.Fatalf("requests %q; want the one GET /session and no write", got)
			}
			if s, err := c.Session(t.Context()); err != nil || s.Session != agentsessiontest.SessionA {
				t.Fatalf("the next session = %+v, %v; want %s, which the refusal left free to bind", s, err, agentsessiontest.SessionA)
			}
			code(t, func() error { _, err := c.Session(t.Context()); return err }(), "SESSION_CHANGED")
		})
	}
}

func TestDraft11RoleRefusalsTakeNoRoleAndAreNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, r := range agentsockettest.RoleRefusals() {
		t.Run(r.Name, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.New(t)
			fixture.Script(http.MethodGet, "/session", agentsockettest.Session(agentsessiontest.SessionA, ""))
			fixture.Script(http.MethodPost, "/role", r.Answer, agentsockettest.Answer{Body: `{"role":"` + agentsockettest.RefusedRole + `","warnings":[]}`})
			_, err := agentsocket.New(agentsocket.Options{Path: fixture.Path}).Role(t.Context(), agentsockettest.RefusedRole)
			e := code(t, err, r.Code)
			if e.Status != r.Status || e.Detail != r.Detail || e.Applied != "no" || e.Retryable != r.Retryable {
				t.Fatalf("error %+v; want status %d, Envoy's text %q, nothing applied and retryable %t", e, r.Status, r.Detail, r.Retryable)
			}
			requests := fixture.Requests()
			if got := paths(requests); !slices.Equal(got, []string{"/session", "/role"}) {
				t.Fatalf("requests %q; want one GET /session and one POST /role, which is not sent again", got)
			}
			if body := string(requests[1].Body); body != `{"role":"`+agentsockettest.RefusedRole+`"}` {
				t.Errorf("POST /role body %s; want the role %s", body, agentsockettest.RefusedRole)
			}
		})
	}
}

func TestASocketThatDoesNotAnswerCanBeTriedAgain(t *testing.T) {
	t.Parallel()
	fixture := agentsockettest.New(t)
	fixture.Stop()
	_, err := agentsocket.New(agentsocket.Options{Path: fixture.Path, Timeout: 100 * time.Millisecond}).Session(t.Context())
	if e := code(t, err, "not_connected"); !e.Retryable || e.Applied != "no" || !strings.Contains(err.Error(), "a second try can help") {
		t.Fatalf("error %+v (%q); want retryable, nothing applied, and a text that says a second try can help", e, err)
	}
}

func TestNoConfiguredSocketIsNotASecondTry(t *testing.T) {
	t.Parallel()
	_, err := agentsocket.New(agentsocket.Options{}).Session(t.Context())
	if e := code(t, err, "not_connected"); e.Retryable || e.Applied != "no" || e.Detail != "no Envoy socket is configured" {
		t.Fatalf("error %+v; want no Envoy socket configured, nothing applied, and no second try", e)
	}
}

func TestAnInvalidSubscriptionIsADefiniteRefusal(t *testing.T) {
	t.Parallel()
	for _, s := range agentsockettest.InvalidSubscriptions() {
		t.Run(s.Name, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.NewInvalidSubscriptionCase(t, s)
			_, err := agentsocket.New(agentsocket.Options{Path: fixture.Path}).Subscribe(t.Context(), []string{s.Topic})
			e := code(t, err, "invalid")
			if e.Status != http.StatusBadRequest || e.Detail != s.Detail || e.Applied != "no" || e.Retryable {
				t.Fatalf("error %+v; want 400, Envoy's text %q, nothing applied, and no second try", e, s.Detail)
			}
			requests := fixture.Requests()
			if got := paths(requests); !slices.Equal(got, []string{"/session", "/subscribe"}) || string(requests[1].Body) != `{"topics":["`+s.Topic+`"]}` {
				t.Fatalf("requests %q (write %s); want one GET /session and one write naming %s", got, requests[len(requests)-1].Body, s.Topic)
			}
		})
	}
}

func TestTurnOverAndGrant(t *testing.T) {
	for _, newCase := range []func(testing.TB) agentsockettest.GrantCase{agentsockettest.NewGrantCase, agentsockettest.NewPublishGrantCase} {
		g := newCase(t)
		t.Run(g.Route, func(t *testing.T) {
			c := agentsocket.New(agentsocket.Options{Path: g.Server.Path, Kind: "go-harness"})
			_, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: g.Route, Destination: g.Destination})
			code(t, err, "turn_over")
			otherRoute := map[string]string{"envoy.send": "envoy.publish", "envoy.publish": "envoy.send"}[g.Route]
			for _, w := range []agentsocket.Write{{Route: g.Route, Destination: "other"}, {Route: otherRoute, Destination: g.Destination}, {Route: g.Route, Destination: g.Destination, Key: "different"}} {
				_, err := c.PrepareWrite(t.Context(), w)
				code(t, err, "refused")
			}
			for range 2 {
				allowed, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: g.Route, Destination: g.Destination})
				if err != nil || allowed.Key != g.Key || allowed.Session.Session != agentsessiontest.SessionA {
					t.Fatalf("prepared write = %+v, %v", allowed, err)
				}
				g.Server.Stop()
				g.Server.Start()
			}
			if key := agentsocket.GrantIdempotencyKey(agentsocket.ReplyGrant{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Destination: g.Destination}); key != g.Key {
				t.Fatalf("grant key = %s; want %s", key, g.Key)
			}
			for _, r := range g.Server.Requests() {
				if r.Path != "/session" {
					t.Fatalf("a write reached the socket: %+v", r)
				}
			}
		})
	}
}

func TestGoHarnessWritesNothingWithoutAGrant(t *testing.T) {
	for i, answer := range agentsockettest.UngrantedSessions() {
		fixture := agentsockettest.New(t)
		fixture.Script("GET", "/session", answer)
		fixture.Script("POST", "/subscribe", agentsockettest.Answer{Body: `{"added":[]}`})
		c := agentsocket.New(agentsocket.Options{Path: fixture.Path, Kind: "go-harness"})
		for _, route := range []string{"envoy.send", "envoy.publish"} {
			_, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: route, Destination: "peer"})
			code(t, err, "refused")
		}
		_, err := c.Subscribe(t.Context(), []string{"notifications.team.test"})
		code(t, err, "refused")
		for _, r := range fixture.Requests() {
			if r.Path != "/session" {
				t.Fatalf("session %d: a write reached the socket: %+v", i, r)
			}
		}
		if _, err := agentsocket.New(agentsocket.Options{Path: fixture.Path}).PrepareWrite(t.Context(), agentsocket.Write{Route: "envoy.send", Destination: "peer"}); err != nil {
			t.Fatalf("session %d outside the Go harness refused: %v", i, err)
		}
	}
}

func TestReplyAddressPreservesNull(t *testing.T) {
	const session = agentsessiontest.SessionA
	for _, tc := range agentsockettest.ReplyAddressCases(session, "subagent~QQ~task") {
		fixture := agentsockettest.New(t)
		fixture.Script("GET", "/session", agentsockettest.Session(session, `,"title":"test","machine_id":"pod","dir":"/work","role":"helper","connected":true,"topics":[{"topic":"notifications.team.test","source":"both"}],"refused":[{"topic":"notifications.other","reason":"repository_not_in_project"}],"registration_error":"pending"`+tc.Member))
		c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
		s, err := c.Session(t.Context())
		if err != nil || s.Session != session || s.DirectSource() != tc.Direct || s.ReplyAddress.Present != (tc.Member != "") || s.RegistrationError != "pending" || len(s.Refused) != 1 || len(s.Topics) != 1 {
			t.Fatalf("%s: session = %+v, %v", tc.Name, s, err)
		}
	}
}

// Spec R7 and c-socket part (3): the UUID test of a session variable applies to the session of a
// successful GET /session. A session that is not a UUID is agentsession.ErrInvalidSocketSession,
// which the command gives as INVALID_SOCKET_SESSION, and no *Error of the socket's own: the
// socket's invalid refusal keeps its code. Such an answer binds nothing and writes nothing, so
// the next answer with a UUID binds and writes once. A reply_address is not put to the test.
func TestASocketSessionThatIsNotAUUIDIsAnInvalidSocketSession(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"", "  ", "with space", "bad-session"} {
		t.Run(fmt.Sprintf("%q", session), func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.New(t)
			fixture.Script(http.MethodGet, "/session", agentsockettest.Session(session, ""), agentsockettest.Session(agentsessiontest.SessionA, ""))
			fixture.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{}`})
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
			err := localWrite(t, c, "/subscribe")
			var socket *agentsocket.Error
			if !errors.Is(err, agentsession.ErrInvalidSocketSession) || errors.As(err, &socket) {
				t.Fatalf("error = %#v; want agentsession.ErrInvalidSocketSession and no refusal of the socket", err)
			}
			if got := paths(fixture.Requests()); !slices.Equal(got, []string{"/session"}) || fixture.Dials() != 1 || len(fixture.Effects()) != 0 {
				t.Fatalf("requests %q on %d connections, %d effects; want one GET /session on one, and nothing written", got, fixture.Dials(), len(fixture.Effects()))
			}
			if err := localWrite(t, c, "/subscribe"); err != nil {
				t.Fatalf("the next answer, session A: %v; want the write, since the malformed answer bound nothing", err)
			}
			if got := len(fixture.Effects()); got != 1 {
				t.Fatalf("%d writes; want one, under A", got)
			}
		})
	}
	t.Run("the socket's invalid refusal", func(t *testing.T) {
		t.Parallel()
		fixture := agentsockettest.New(t)
		fixture.Script(http.MethodGet, "/session", agentsockettest.Answer{Status: http.StatusBadRequest, Body: `{"code":"invalid","error":"the socket refuses this read"}`})
		err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path}), "/subscribe")
		if e := code(t, err, "invalid"); e.Status != http.StatusBadRequest || errors.Is(err, agentsession.ErrInvalidSocketSession) {
			t.Fatalf("error %+v; want the socket's own invalid, 400", e)
		}
		if got := paths(fixture.Requests()); !slices.Equal(got, []string{"/session"}) {
			t.Fatalf("requests %q; want one GET /session", got)
		}
	})
	t.Run("a UUID session with a reply address that is not a UUID", func(t *testing.T) {
		t.Parallel()
		fixture := agentsockettest.New(t)
		fixture.Script(http.MethodGet, "/session", agentsockettest.Session(agentsessiontest.SessionA, `,"reply_address":"subagent~QQ~task"`))
		fixture.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{}`})
		if err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path}), "/subscribe"); err != nil || len(fixture.Effects()) != 1 {
			t.Fatalf("write = %v with %d effects; want one write", err, len(fixture.Effects()))
		}
	})
}

// c-requests part (3): each request to the socket carries the caller's User-Agent, on each route;
// a client given none, such as the tool server's, keeps Go's default.
func TestEverySocketRequestCarriesTheUserAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, agent, want string }{
		{"a client given one", "envoy/9.9.9 (topic follow)", "envoy/9.9.9 (topic follow)"},
		{"a client given none", "", "Go-http-client/1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.New(t)
			fixture.Script(http.MethodGet, "/session", agentsockettest.Session(agentsessiontest.SessionA, ""))
			fixture.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
			for _, route := range agentsockettest.LocalWrites {
				fixture.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{}`})
			}
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path, UserAgent: tc.agent})
			if _, err := c.Session(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Inbox(t.Context(), 5); err != nil {
				t.Fatal(err)
			}
			for _, route := range agentsockettest.LocalWrites {
				if err := localWrite(t, c, route); err != nil {
					t.Fatalf("%s: %v", route, err)
				}
			}
			requests := fixture.Requests()
			want := []string{"/session", "/session", "/inbox", "/session", "/subscribe", "/session", "/unsubscribe", "/session", "/role"}
			if got := paths(requests); !slices.Equal(got, want) {
				t.Fatalf("requests %q; want %q", got, want)
			}
			for _, r := range requests {
				if got := r.Header.Get("User-Agent"); got != tc.want {
					t.Errorf("%s %s User-Agent %q; want %q", r.Method, r.Path, got, tc.want)
				}
			}
		})
	}
}

// Spec R13 and c-writes part (5): a refusal is an answer also when its body is cut. The call ends
// with that refusal, its status and the code its body names, or failed where the cut leaves no
// code, on one connection with no second attempt, and nothing is applied. The control: a 2xx
// write whose body is cut stays an unknown outcome, written once.
func TestARefusalWithACutBodyIsThatRefusal(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		for _, tc := range []struct {
			name    string
			answer  agentsockettest.Answer
			code    string
			status  int
			applied string
			effects int
		}{
			{"a 429 whose cut body names its code", agentsockettest.Answer{Status: http.StatusTooManyRequests, Body: `{"code":"rate_limited","error":"slow down"}`, Cut: true}, "rate_limited", http.StatusTooManyRequests, "no", 0},
			{"a 429 cut inside its body", agentsockettest.Answer{Status: http.StatusTooManyRequests, Body: `{"code":"rate_li`, Cut: true}, "failed", http.StatusTooManyRequests, "no", 0},
			{"a 403 refused with a cut body", agentsockettest.Answer{Status: http.StatusForbidden, Body: `{"code":"refused","error":"Envoy refuses it"}`, Cut: true}, "refused", http.StatusForbidden, "no", 0},
			{"the control, a 2xx whose body is cut", agentsockettest.Answer{Body: `{"added":[]}`, Cut: true}, "OUTCOME_UNKNOWN", http.StatusOK, "unknown", 1},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				fixture := agentsockettest.New(t)
				fixture.Script(http.MethodGet, "/session", agentsockettest.Session(agentsessiontest.SessionA, ""))
				fixture.Script(http.MethodPost, route, tc.answer)
				err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path, Timeout: 2 * time.Second}), route)
				if e := code(t, err, tc.code); e.Status != tc.status || e.Applied != tc.applied || e.Retryable {
					t.Fatalf("error %+v; want status %d, applied %s and no second try", e, tc.status, tc.applied)
				}
				if got := paths(fixture.Requests()); !slices.Equal(got, []string{"/session", route}) || fixture.Dials() != 1 || len(fixture.Effects()) != tc.effects {
					t.Fatalf("requests %q on %d connections with %d effects; want one session read and one write on one connection, %d effects", got, fixture.Dials(), len(fixture.Effects()), tc.effects)
				}
			})
		}
	}
	t.Run("GET /session refused with a cut body", func(t *testing.T) {
		t.Parallel()
		fixture := agentsockettest.New(t)
		fixture.Script(http.MethodGet, "/session", agentsockettest.Answer{Status: http.StatusForbidden, Body: `{"code":"refused","error":"Envoy refuses it"}`, Cut: true})
		_, err := agentsocket.New(agentsocket.Options{Path: fixture.Path, Timeout: 2 * time.Second}).Session(t.Context())
		if e := code(t, err, "refused"); e.Status != http.StatusForbidden || e.Applied != "no" {
			t.Fatalf("error %+v; want the refusal, 403", e)
		}
		if got := paths(fixture.Requests()); !slices.Equal(got, []string{"/session"}) || fixture.Dials() != 1 {
			t.Fatalf("requests %q on %d connections; want one session read on one connection", got, fixture.Dials())
		}
	})
}
