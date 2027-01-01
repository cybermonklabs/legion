package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestRateLimitDeadlineRunsFromTheFirstRefusalSinceAnAnswer(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		answered     bool
		second, want int64
	}{
		{"an answer between the two refusals", true, 2, 4},
		{"no answer between the two refusals", false, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(start)
			clk.MoveAtEachArm(t)
			var sent atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				now := clk.Now()
				reset := start.Add(20 * time.Minute)
				if now.After(reset) {
					reset = start.Add(65 * time.Minute)
				}
				if r.URL.Path == "/first" && now.Before(start.Add(20*time.Minute)) || r.URL.Path == "/second" && now.Before(reset) {
					w.Header().Set("X-RateLimit-Resource", "core")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Header().Set("X-RateLimit-Remaining", "14000")
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			limits := &rateLimits{}
			client := &apiClient{http: server.Client(), github: server.URL, clock: clk, budget: &goalBudget{remaining: -1, clock: clk}, rateLimits: limits}
			if _, _, err := client.request(t.Context(), http.MethodGet, "/first", nil); err != nil {
				t.Fatalf("a limit that lifts 20 minutes after the first refusal: %v", err)
			}
			if !tc.answered {
				limits.refused(start)
			}
			clk.Set(start.Add(40 * time.Minute))
			_, _, err := client.request(t.Context(), http.MethodGet, "/second", nil)
			if got := sent.Load() - 2; got != tc.second || (tc.answered != (err == nil)) {
				t.Errorf("the second read sent %d times and gave %v; want %d sends, answered %t", got, err, tc.second, tc.answered)
			}
			if sent.Load() != tc.want {
				t.Errorf("%d requests in all; want %d", sent.Load(), tc.want)
			}
		})
	}
}

func TestRateLimitRefusalEndsEveryReadOfTheCommand(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 10, 0, 0, time.UTC)
	clk := clocktest.New(start)
	arrived, release := make(chan struct{}), make(chan struct{})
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
			<-release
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
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	client := &apiClient{http: server.Client(), github: server.URL, clock: clk, verdictBudget: &verdictReadBudget{clock: clk}, rateLimits: &rateLimits{stop: stop}}
	core := make(chan error, 1)
	go func() {
		_, _, err := client.request(ctx, http.MethodGet, "/core", nil)
		core <- err
	}()
	<-arrived
	held := make(chan error, 1)
	go func() {
		_, _, err := client.request(ctx, http.MethodGet, "/held", nil)
		held <- err
	}()
	clk.AwaitArmed(t, "the held read's wait for the secondary limit", 1)
	close(release)
	var refusal *rateLimitError
	if err := <-core; !errors.As(err, &refusal) || refusal.path != "/core" || refusal.next.IsZero() {
		t.Fatalf("the core read gave %v; want its refusal, past the deadline", err)
	}
	if err := <-held; err == nil || !errors.Is(err, context.Canceled) {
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
