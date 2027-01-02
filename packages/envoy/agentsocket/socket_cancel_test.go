package agentsocket_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

func write(ctx context.Context, c *agentsocket.Client, route string) error {
	var err error
	switch route {
	case "/subscribe":
		_, err = c.Subscribe(ctx, []string{"notifications.team.test"})
	case "/unsubscribe":
		_, err = c.Unsubscribe(ctx, nil)
	default:
		_, err = c.Role(ctx, "reviewer")
	}
	return err
}

func wantSocketCancelled(t *testing.T, err error, applied string) {
	t.Helper()
	var e *agentsocket.Error
	if !errors.As(err, &e) || e.Code != "CANCELLED" || e.Applied != applied || e.Retryable || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v; want CANCELLED, applied %s, no second try, and context.Canceled found", err, applied)
	}
}

func TestASocketCallCancelledBeforeItsDialIsCancelled(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			s := agentsockettest.NewRefusedDialsCase(t, route, 0)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			wantSocketCancelled(t, write(ctx, agentsocket.New(agentsocket.Options{Path: s.Path, Timeout: 2 * time.Second}), route), "no")
			if dials := s.Dials(); dials != 0 || len(s.Requests()) != 0 {
				t.Errorf("%d dials and %d requests; want none", dials, len(s.Requests()))
			}
		})
	}
}

func TestASocketCallCancelledDuringTheSocketWaitStopsAtOnce(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			s := agentsockettest.NewRefusedDialsCase(t, route, -1)
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(150*time.Millisecond, cancel)
			start := time.Now()
			err := write(ctx, agentsocket.New(agentsocket.Options{Path: s.Path, Timeout: 2 * time.Second}), route)
			took := time.Since(start)
			wantSocketCancelled(t, err, "no")
			if took >= time.Second || s.Dials() < 2 || len(s.Requests()) != 0 {
				t.Errorf("took %v with %d dials and %d requests; want the wait to stop at the cancel, after refused dials and no request", took, s.Dials(), len(s.Requests()))
			}
		})
	}
}

func TestASocketCallCancelledAfterItsBytesWentOutIsCancelledAndNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route, applied string
	}{{"a session read", "", "no"}, {"/subscribe", "/subscribe", "unknown"}, {"/unsubscribe", "/unsubscribe", "unknown"}, {"/role", "/role", "unknown"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := agentsockettest.New(t)
			held := agentsockettest.Answer{Hold: true}
			if tc.route == "" {
				s.Script(http.MethodGet, "/session", held)
			} else {
				s.Script(http.MethodGet, "/session", agentsockettest.Session(agentsessiontest.SessionA, ""))
				s.Script(http.MethodPost, tc.route, held)
			}
			c := agentsocket.New(agentsocket.Options{Path: s.Path, Timeout: 2 * time.Second})
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			result := make(chan error, 1)
			go func() {
				if tc.route == "" {
					_, err := c.Session(ctx)
					result <- err
					return
				}
				result <- write(ctx, c, tc.route)
			}()
			want := 1
			if tc.route != "" {
				want = 2
			}
			for deadline := time.Now().Add(5 * time.Second); len(s.Requests()) < want; time.Sleep(2 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the socket got %d requests within 5 s; want %d", len(s.Requests()), want)
				}
			}
			cancel()
			err := <-result
			if tc.route == "" {
				wantSocketCancelled(t, err, tc.applied)
			} else if e := (*agentsocket.Error)(nil); !errors.As(err, &e) || e.Code != "OUTCOME_UNKNOWN" || e.Applied != tc.applied || e.Retryable {
				t.Fatalf("error = %v; want OUTCOME_UNKNOWN, applied %s and no second try", err, tc.applied)
			}
			if got := len(s.Requests()); got != want || s.Dials() != 1 {
				t.Errorf("%d requests on %d connections; want %d on one, and nothing sent again", got, s.Dials(), want)
			}
		})
	}
}
