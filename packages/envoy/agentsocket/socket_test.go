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
			fixture := agentsockettest.New(t)
			fixture.Script("GET", "/session", agentsockettest.Answer{Body: `{"session":"A","turn_mode":"assigned"}`}, agentsockettest.Answer{Body: `{"session":"B","turn_mode":"assigned"}`}, agentsockettest.Answer{Body: `{"session":"A","turn_mode":"assigned"}`})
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
	for _, invalid := range []agentsockettest.Answer{{Status: 503, Body: `{"code":"no_session","error":"waiting"}`}, {Body: `{"session":""}`}} {
		fixture := agentsockettest.New(t)
		fixture.Script("GET", "/session", invalid, agentsockettest.Answer{Body: `{"session":"A"}`}, agentsockettest.Answer{Body: `{"session":"B"}`})
		fixture.Script("POST", "/subscribe", agentsockettest.Answer{Body: `{"added":["notifications.team.test"]}`})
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
	for _, route := range []string{"/subscribe", "/unsubscribe", "/role"} {
		t.Run(route, func(t *testing.T) {
			fixture := agentsockettest.New(t)
			fixture.Script("GET", "/session", agentsockettest.Answer{Body: `{"session":"A"}`})
			fixture.Script("POST", route, agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{}`})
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
	fixture := agentsockettest.New(t)
	fixture.Script("GET", "/session", agentsockettest.Answer{Status: 409, Body: `{"code":"turn_over","error":"turn ended"}`}, agentsockettest.Answer{Body: `{"session":"A","turn_mode":"message","reply_grant":{"recipient":"recipient<&>","delivery":"delivery\u2028one","route":"envoy.send","destination":"session-42"}}`})
	c := agentsocket.New(agentsocket.Options{Path: fixture.Path, Kind: "go-harness"})
	_, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: "envoy.send", Destination: "session-42"})
	code(t, err, "turn_over")
	for _, w := range []agentsocket.Write{{Route: "envoy.send", Destination: "other"}, {Route: "envoy.publish", Destination: "session-42"}, {Route: "envoy.send", Destination: "session-42", Key: "different"}} {
		_, err := c.PrepareWrite(t.Context(), w)
		code(t, err, "refused")
	}
	for range 2 {
		allowed, err := c.PrepareWrite(t.Context(), agentsocket.Write{Route: "envoy.send", Destination: "session-42"})
		if err != nil || allowed.Key != "6041bc1025cc00a518507a9545f61e00" || !allowed.NoRetry || allowed.Session.Session != "A" {
			t.Fatalf("prepared write = %+v, %v", allowed, err)
		}
		fixture.Stop()
		fixture.Start()
	}
}

func TestReplyAddressPreservesNull(t *testing.T) {
	for _, tc := range []struct {
		suffix, direct string
		present        bool
	}{{"", "A", false}, {`,"reply_address":"subagent~QQ~task"`, "subagent~QQ~task", true}, {`,"reply_address":null`, "", true}} {
		fixture := agentsockettest.New(t)
		fixture.Script("GET", "/session", agentsockettest.Answer{Body: `{"session":"A","title":"test","machine_id":"pod","dir":"/work","role":"helper","connected":true,"topics":[{"topic":"notifications.team.test","source":"both"}],"refused":[{"topic":"notifications.other","reason":"repository_not_in_project"}],"registration_error":"pending"` + tc.suffix + `}`})
		c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
		s, err := c.Session(t.Context())
		if err != nil || s.Session != "A" || s.DirectSource() != tc.direct || s.ReplyAddress.Present != tc.present || s.RegistrationError != "pending" || len(s.Refused) != 1 || len(s.Topics) != 1 {
			t.Fatalf("session = %+v, %v", s, err)
		}
	}
}
