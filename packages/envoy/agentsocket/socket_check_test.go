package agentsocket_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

type checkedCall struct {
	route string
	call  func(context.Context, *agentsocket.Client) error
}

func checkedCalls() []checkedCall {
	return []checkedCall{
		{"/subscribe", func(ctx context.Context, c *agentsocket.Client) error {
			_, err := c.Subscribe(ctx, []string{"notifications.team.test"})
			return err
		}},
		{"/unsubscribe", func(ctx context.Context, c *agentsocket.Client) error { _, err := c.Unsubscribe(ctx, nil); return err }},
		{"/role", func(ctx context.Context, c *agentsocket.Client) error { _, err := c.Role(ctx, "reviewer"); return err }},
		{"/inbox", func(ctx context.Context, c *agentsocket.Client) error { _, err := c.Inbox(ctx, 10); return err }},
	}
}

func checkedServer(t *testing.T, sessions ...agentsockettest.Answer) *agentsockettest.Server {
	t.Helper()
	s := agentsockettest.New(t)
	s.Script(http.MethodGet, "/session", sessions...)
	for _, route := range agentsockettest.LocalWrites {
		s.Script(http.MethodPost, route, agentsockettest.Answer{Body: `{}`})
	}
	s.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[]}`})
	return s
}

// A view's check sees the GET /session answer of the call's own connection, before the call's
// request goes out, so the call reads the session once; an error from the check ends the call
// with nothing written and is the call's error as it came.
func TestAViewChecksTheSessionItsOwnConnectionReadsBeforeTheRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range checkedCalls() {
		t.Run(tc.route+"/passes", func(t *testing.T) {
			t.Parallel()
			s := checkedServer(t, agentsockettest.Session(agentsessiontest.SessionA, ""))
			var seen []string
			view := agentsocket.New(agentsocket.Options{Path: s.Path}).WithCheck(func(session agentsocket.Session) error {
				seen = append(seen, session.Session)
				return nil
			})
			if err := tc.call(t.Context(), view); err != nil {
				t.Fatalf("%s: %v", tc.route, err)
			}
			if !slices.Equal(seen, []string{agentsessiontest.SessionA}) {
				t.Errorf("the check saw %q; want the one session %s that the call read", seen, agentsessiontest.SessionA)
			}
			if got := paths(s.Requests()); !slices.Equal(got, []string{"/session", tc.route}) {
				t.Errorf("requests %q; want one GET /session, then %s", got, tc.route)
			}
		})
		t.Run(tc.route+"/refuses", func(t *testing.T) {
			t.Parallel()
			s := checkedServer(t, agentsockettest.Session(agentsessiontest.SessionA, ""))
			refusal := errors.New("the caller refuses this session")
			view := agentsocket.New(agentsocket.Options{Path: s.Path}).WithCheck(func(agentsocket.Session) error { return refusal })
			if err := tc.call(t.Context(), view); err != refusal {
				t.Fatalf("%s: %v; want the check's error as it came", tc.route, err)
			}
			if got := paths(s.Requests()); !slices.Equal(got, []string{"/session"}) {
				t.Errorf("requests %q; want the one GET /session and no %s", got, tc.route)
			}
			if got := len(s.Effects()); got != 0 {
				t.Errorf("%d stored effects; want none", got)
			}
		})
	}
	t.Run("the view shares the client's binding", func(t *testing.T) {
		t.Parallel()
		s := checkedServer(t, agentsockettest.Session(agentsessiontest.SessionA, ""), agentsockettest.Session(agentsessiontest.SessionB, ""))
		c := agentsocket.New(agentsocket.Options{Path: s.Path})
		if session, err := c.Session(t.Context()); err != nil || session.Session != agentsessiontest.SessionA {
			t.Fatalf("Session = %+v, %v; want A", session, err)
		}
		checks := 0
		view := c.WithCheck(func(agentsocket.Session) error { checks++; return nil })
		_, err := view.Subscribe(t.Context(), []string{"notifications.team.test"})
		code(t, err, "SESSION_CHANGED")
		if checks != 0 {
			t.Errorf("the check ran %d times; want none for a session the binding refused", checks)
		}
		if got := paths(s.Requests()); !slices.Equal(got, []string{"/session", "/session"}) {
			t.Errorf("requests %q; want two session reads and no write", got)
		}
	})
	t.Run("the client keeps no check of a view", func(t *testing.T) {
		t.Parallel()
		s := checkedServer(t, agentsockettest.Session(agentsessiontest.SessionA, ""))
		c := agentsocket.New(agentsocket.Options{Path: s.Path})
		_ = c.WithCheck(func(agentsocket.Session) error { return errors.New("refused") })
		if _, err := c.Subscribe(t.Context(), []string{"notifications.team.test"}); err != nil {
			t.Fatalf("the client after a view: %v; want its own unchecked call", err)
		}
	})
}
