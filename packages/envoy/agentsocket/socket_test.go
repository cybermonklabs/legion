package agentsocket_test

import (
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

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

func TestSocketStartupAndReconnect(t *testing.T) {
	for _, route := range []string{"inbox", "subscribe", "unsubscribe", "role", "send", "publish"} {
		t.Run(route, func(t *testing.T) {
			fixture := agentsockettest.NewReconnectCase(t)
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path, Kind: "go-harness", Timeout: 70 * time.Millisecond})
			fixture.Stop()
			_, err := c.Session(t.Context())
			code(t, err, "not_connected")
			fixture.Start()
			if s, err := c.Session(t.Context()); err != nil || s.Session != "A" {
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
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
			var err error
			switch route {
			case "/subscribe":
				_, err = c.Subscribe(t.Context(), []string{"notifications.team.test"})
			case "/unsubscribe":
				_, err = c.Unsubscribe(t.Context(), nil)
			case "/role":
				_, err = c.Role(t.Context(), "reviewer")
			}
			if e := code(t, err, "OUTCOME_UNKNOWN"); e.Applied != "unknown" {
				t.Fatalf("applied = %q", e.Applied)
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

func TestTurnOverAndGrant(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	c := agentsocket.New(agentsocket.Options{Path: g.Server.Path, Kind: "go-harness"})
	_, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: g.Route, Destination: g.Destination})
	code(t, err, "turn_over")
	for _, w := range []agentsocket.Write{{Route: g.Route, Destination: "other"}, {Route: "envoy.publish", Destination: g.Destination}, {Route: g.Route, Destination: g.Destination, Key: "different"}} {
		_, err := c.PrepareWrite(t.Context(), w)
		code(t, err, "refused")
	}
	for range 2 {
		allowed, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: g.Route, Destination: g.Destination})
		if err != nil || allowed.Key != g.Key || !allowed.NoRetry || allowed.Session.Session != "A" {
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
	for _, tc := range agentsockettest.ReplyAddressCases("A", "subagent~QQ~task") {
		fixture := agentsockettest.New(t)
		fixture.Script("GET", "/session", agentsockettest.Session("A", `,"title":"test","machine_id":"pod","dir":"/work","role":"helper","connected":true,"topics":[{"topic":"notifications.team.test","source":"both"}],"refused":[{"topic":"notifications.other","reason":"repository_not_in_project"}],"registration_error":"pending"`+tc.Member))
		c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
		s, err := c.Session(t.Context())
		if err != nil || s.Session != "A" || s.DirectSource() != tc.Direct || s.ReplyAddress.Present != (tc.Member != "") || s.RegistrationError != "pending" || len(s.Refused) != 1 || len(s.Topics) != 1 {
			t.Fatalf("%s: session = %+v, %v", tc.Name, s, err)
		}
	}
}
