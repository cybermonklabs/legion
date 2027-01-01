package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestRateLimitDeadlineRunsFromTheFirstRefusalSinceAnAnswer(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		between  int
		token    bool
		sends    int64
		answered bool
	}{
		{"no read between the two refusals", 0, true, 1, false},
		{"a read answered 200 between the two refusals", http.StatusOK, true, 2, true},
		{"a read answered 404 between the two refusals", http.StatusNotFound, true, 2, true},
		{"a read answered 401 twice, with a new token between, between the two refusals", http.StatusUnauthorized, true, 1, false},
		{"a read answered 401 with no token command between the two refusals", http.StatusUnauthorized, false, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(start)
			clk.MoveAtEachArm(t)
			var searches, seconds atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				now := clk.Now()
				switch r.URL.Path {
				case "/search/issues":
					searches.Add(1)
					w.Header().Set("X-RateLimit-Resource", "search")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Truncate(time.Minute).Add(time.Minute).Unix(), 10))
					w.WriteHeader(http.StatusForbidden)
				case "/between":
					w.Header().Set("X-RateLimit-Remaining", "14000")
					w.WriteHeader(tc.between)
					_, _ = fmt.Fprint(w, `{}`)
				case "/second":
					seconds.Add(1)
					if reset := start.Add(50 * time.Minute); now.Before(reset) {
						w.Header().Set("X-RateLimit-Resource", "core")
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.Header().Set("X-RateLimit-Remaining", "14000")
					_, _ = fmt.Fprint(w, `{}`)
				default:
					t.Errorf("a read of %s", r.URL.Path)
				}
			}))
			defer server.Close()
			client := &apiClient{http: server.Client(), github: server.URL, clock: clk, budget: &goalBudget{remaining: -1, clock: clk}, rateLimits: &rateLimits{}}
			if tc.token {
				client.tokenCommand, _ = goalTokenScript(t)
			}
			var refusal *rateLimitError
			if _, _, err := client.request(t.Context(), http.MethodGet, "/search/issues?q=is%3Amerged", nil); !errors.As(err, &refusal) || refusal.sent != 4 || refusal.path != "/search/issues?q=is%3Amerged" || searches.Load() != 4 {
				t.Fatalf("a search refused at each try gave %v after %d sends; want the refusal named after 4", err, searches.Load())
			}
			clk.Set(start.Add(40 * time.Minute))
			if tc.between != 0 {
				_, _, _ = client.request(t.Context(), http.MethodGet, "/between", nil)
			}
			_, _, err := client.request(t.Context(), http.MethodGet, "/second", nil)
			if seconds.Load() != tc.sends || tc.answered != (err == nil) {
				t.Errorf("the second read sent %d times and gave %v; want %d sends, answered %t", seconds.Load(), err, tc.sends, tc.answered)
			}
		})
	}
}

type lateClock struct {
	*clocktest.Fake
	late func() time.Duration
}

func (c *lateClock) Now() time.Time { return c.Fake.Now().Add(c.late()) }

func TestRateLimitDeadlineHoldsAtTheSend(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		late  time.Duration
		sends int64
	}{
		{"a token command that ends exactly at the deadline", 0, 2},
		{"a token command that ends a nanosecond past the deadline", time.Nanosecond, 1},
		{"a token command that ends a minute past the deadline", time.Minute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			fake.MoveAtEachArm(t)
			command, tokens := goalTokenScript(t)
			clk := &lateClock{fake, func() time.Duration {
				if tokens() > 1 {
					return tc.late
				}
				return 0
			}}
			var sent atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sent.Add(1)
				if fake.Now().Before(start.Add(rateLimitDeadline)) {
					w.Header().Set("X-RateLimit-Resource", "core")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(start.Add(rateLimitDeadline-time.Second).Unix(), 10))
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set("X-RateLimit-Remaining", "14000")
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			client := &apiClient{http: server.Client(), github: server.URL, clock: clk, budget: &goalBudget{remaining: -1, clock: clk}, tokenCommand: command}
			_, _, err := client.request(t.Context(), http.MethodGet, "/repos/acme/widgets/pulls/1", nil)
			var refusal *rateLimitError
			answered := tc.sends == 2
			if sent.Load() != tc.sends || tokens() != 2 || answered != (err == nil) || !answered && (!errors.As(err, &refusal) || refusal.next.IsZero()) {
				t.Errorf("gave %v after %d requests and %d tokens; want %d requests and 2 tokens, answered %t, else the deadline named", err, sent.Load(), tokens(), tc.sends, answered)
			}
		})
	}
}

func TestRateLimitRenewalAfterA401IsNeitherAResendNorAnAnswer(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	refuse := func(w http.ResponseWriter, reset time.Time) {
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
	}
	for _, tc := range []struct {
		name     string
		answer   func(w http.ResponseWriter, now time.Time)
		sends    int64
		deadline bool
	}{
		{"refused at every other try", func(w http.ResponseWriter, now time.Time) { refuse(w, now.Add(-10*time.Second)) }, 5, false},
		{"refused past the deadline after the 401", func(w http.ResponseWriter, now time.Time) {
			switch {
			case now.Before(start.Add(20 * time.Minute)):
				refuse(w, start.Add(20*time.Minute))
			case now.Before(start.Add(45 * time.Minute)):
				refuse(w, start.Add(45*time.Minute))
			default:
				w.Header().Set("X-RateLimit-Remaining", "14000")
				_, _ = fmt.Fprint(w, `{}`)
			}
		}, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(start)
			clk.MoveAtEachArm(t)
			var sent atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if sent.Add(1) == 2 {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				tc.answer(w, clk.Now())
			}))
			defer server.Close()
			command, _ := goalTokenScript(t)
			client := &apiClient{http: server.Client(), github: server.URL, clock: clk, budget: &goalBudget{remaining: -1, clock: clk}, rateLimits: &rateLimits{}, tokenCommand: command}
			_, _, err := client.request(t.Context(), http.MethodGet, "/repos/acme/widgets/pulls/1", nil)
			var refusal *rateLimitError
			if !errors.As(err, &refusal) || sent.Load() != tc.sends || refusal.next.IsZero() == tc.deadline {
				t.Errorf("a read refused, then answered 401, then %s, gave %v after %d sends; want the refusal after %d sends, past the deadline %t", tc.name, err, sent.Load(), tc.sends, tc.deadline)
			}
		})
	}
}

func receiveWithin[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: nothing within 10 seconds", what)
	}
	var zero T
	return zero
}

func TestRateLimitRefusalEndsEveryReadOfTheCommand(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 10, 0, 0, time.UTC)
	clk := clocktest.New(start)
	arrived, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	var reads, holds atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/held":
			holds.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
		case "/core":
			if reads.Add(1) == 1 {
				close(arrived)
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(start.Add(50*time.Minute).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		default:
			t.Errorf("a read of %s after the command ended", r.URL.Path)
		}
	}))
	defer server.Close()
	defer free()
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	client := &apiClient{http: server.Client(), github: server.URL, clock: clk, verdictBudget: &verdictReadBudget{clock: clk}, rateLimits: &rateLimits{stop: stop}}
	core := make(chan error, 1)
	go func() {
		_, _, err := client.request(ctx, http.MethodGet, "/core", nil)
		core <- err
	}()
	receiveWithin(t, "the core read's arrival", arrived)
	held := make(chan error, 1)
	go func() {
		_, _, err := client.request(ctx, http.MethodGet, "/held", nil)
		held <- err
	}()
	clk.AwaitArmed(t, "the held read's wait for the secondary limit", 1)
	free()
	var refusal *rateLimitError
	if err := receiveWithin(t, "the core read's end", core); !errors.As(err, &refusal) || refusal.path != "/core" || refusal.next.IsZero() {
		t.Fatalf("the core read gave %v; want its refusal, past the deadline", err)
	}
	if err := receiveWithin(t, "the held read's end", held); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("the held read gave %v; want the command's end", err)
	}
	if !errors.As(context.Cause(ctx), &refusal) || refusal.path != "/core" {
		t.Fatalf("the command ended for %v; want the core read's refusal", context.Cause(ctx))
	}
	if _, _, err := client.request(ctx, http.MethodGet, "/later", nil); err == nil {
		t.Fatal("a read after the command ended was answered")
	}
	if reads.Load() != 1 || holds.Load() != 1 || !clk.Now().Equal(start) {
		t.Errorf("%d core reads and %d held reads by %s; want 1 each, with no wait", reads.Load(), holds.Load(), clk.Now())
	}
}
