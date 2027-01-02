package dispatchclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type retryClock struct {
	now    time.Time
	pauses []time.Duration
}

func (c *retryClock) Now() time.Time { return c.now }

func (c *retryClock) After(d time.Duration) <-chan time.Time {
	c.pauses = append(c.pauses, d)
	c.now = c.now.Add(d)
	fired := make(chan time.Time, 1)
	fired <- c.now
	return fired
}

func TestRetryKeepsRequest(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"text":"hello"}` || r.Header.Get("Idempotency-Key") != `"same"` || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("request body %q, headers %v, error %v", body, r.Header, err)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "still unavailable")
	}))
	defer server.Close()
	clock := &retryClock{now: time.Now()}
	ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(time.Minute))
	defer cancel()
	req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(`{"text":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", `"same"`)
	req.Header.Set("Authorization", "Bearer fixture")
	status, body := retryAnswer(t, ctx, server.Client(), clock, req)
	if status != 503 || body != "still unavailable" || attempts.Load() != 5 {
		t.Errorf("final response %d %q after %d exchanges, want 503 and five exchanges", status, body, attempts.Load())
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	if !slices.Equal(clock.pauses, want) {
		t.Errorf("pauses = %v, want %v", clock.pauses, want)
	}
}

func TestRetryResponses(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, method, body, retryAfter string
		status                         int
		delay                          time.Duration
	}{
		{name: "rate limit", method: "GET", status: 429, retryAfter: "7", delay: 7 * time.Second},
		{name: "timeout", method: "HEAD", status: 408, delay: time.Second},
		{name: "key in flight", method: "GET", status: 409, body: `{"code":"KEY_IN_FLIGHT"}`, delay: 6 * time.Second, retryAfter: "date"},
		{name: "other conflict", method: "GET", status: 409, body: `{"code":"STATE_CONFLICT"}`},
		{name: "key reused", method: "GET", status: 422, body: `{"code":"KEY_REUSED"}`},
		{name: "unkeyed write", method: "POST", status: 503, body: "unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			clock := &retryClock{now: time.Now().Truncate(time.Second)}
			retryAfter := test.retryAfter
			if retryAfter == "date" {
				retryAfter = clock.now.Add(6 * time.Second).UTC().Format(http.TimeFormat)
			}
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) > 1 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Retry-After", retryAfter)
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			req, err := http.NewRequest(test.method, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			status, body := retryAnswer(t, t.Context(), server.Client(), clock, req)
			if test.delay == 0 {
				if attempts.Load() != 1 || status != test.status || body != test.body || len(clock.pauses) != 0 {
					t.Errorf("response %d %q after %d exchanges and pauses %v", status, body, attempts.Load(), clock.pauses)
				}
				return
			}
			if attempts.Load() != 2 || status != 204 || !slices.Equal(clock.pauses, []time.Duration{test.delay}) {
				t.Errorf("response %d after %d exchanges and pauses %v, want 204 after two exchanges and pause %v", status, attempts.Load(), clock.pauses, test.delay)
			}
		})
	}
}

func TestRetryDeadline(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, retryAfter string
		attempts         int32
		pauses           []time.Duration
	}{
		{name: "whole call", attempts: 3, pauses: []time.Duration{time.Second, 2 * time.Second}},
		{name: "server wait exceeds budget", retryAfter: "30", attempts: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			clock := &retryClock{now: time.Now()}
			ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(5*time.Second))
			defer cancel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Retry-After", test.retryAfter)
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, "unavailable")
			}))
			defer server.Close()
			req, err := http.NewRequest(http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			status, body := retryAnswer(t, ctx, server.Client(), clock, req)
			if status != 503 || body != "unavailable" || attempts.Load() != test.attempts || !slices.Equal(clock.pauses, test.pauses) {
				t.Errorf("response %d %q after %d exchanges and pauses %v, want 503 after %d exchanges and pauses %v", status, body, attempts.Load(), clock.pauses, test.attempts, test.pauses)
			}
		})
	}
}

func TestRetryWithoutDeadlineStopsBeforeLongWait(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		delays   []string
		pauses   []time.Duration
		deadline time.Duration
	}{
		{name: "seconds", delays: []string{"3600"}},
		{name: "http date", delays: []string{"date"}},
		{name: "remaining budget", delays: []string{"20", "15"}, pauses: []time.Duration{20 * time.Second}},
		{name: "overflowing seconds", delays: []string{"184467440737095516160"}},
		{name: "http date exceeds caller deadline", delays: []string{"date"}, deadline: 5 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			clock := &retryClock{now: time.Now().Truncate(time.Second)}
			delays := slices.Clone(test.delays)
			if delays[0] == "date" {
				wait := time.Hour
				if test.deadline != 0 {
					wait = 11 * time.Second
				}
				delays[0] = clock.now.Add(wait).UTC().Format(http.TimeFormat)
			}
			var attempts atomic.Int32
			const problem = `{"code":"RATE_LIMITED","detail":"Wait before retrying."}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := int(attempts.Add(1))
				if attempt > len(delays) {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Retry-After", delays[attempt-1])
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, problem)
			}))
			defer server.Close()
			req, err := http.NewRequest(http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.WithoutCancel(t.Context())
			if test.deadline != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(t.Context(), clock.now.Add(test.deadline))
				defer cancel()
			}
			status, body := retryAnswer(t, ctx, server.Client(), clock, req)
			if status != http.StatusTooManyRequests || body != problem || int(attempts.Load()) != len(delays) || !slices.Equal(clock.pauses, test.pauses) {
				t.Errorf("response %d %q, exchanges %d, waits %v", status, body, attempts.Load(), clock.pauses)
			}
		})
	}
}

func TestRetryLostResponse(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, method, key string
		attempts          int32
	}{
		{name: "read", method: "GET", attempts: 2},
		{name: "keyed write", method: "POST", key: `"retry"`, attempts: 2},
		{name: "unkeyed write", method: "POST", attempts: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if attempts.Add(1) > 1 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			}))
			defer server.Close()
			clock := &retryClock{now: time.Now()}
			req, err := http.NewRequest(test.method, server.URL, strings.NewReader("content"))
			if err != nil {
				t.Fatal(err)
			}
			if test.key != "" {
				req.Header.Set("Idempotency-Key", test.key)
			}
			response, err := Retry(t.Context(), server.Client(), clock, req)
			if response != nil {
				response.Body.Close()
			}
			if test.attempts == 1 {
				if response != nil || !errors.Is(err, io.EOF) || len(clock.pauses) != 0 {
					t.Errorf("unkeyed response %v, error %v, pauses %v", response, err, clock.pauses)
				}
			} else if err != nil || response == nil || response.StatusCode != 204 || !slices.Equal(clock.pauses, []time.Duration{time.Second}) {
				t.Errorf("retry response %v, error %v, pauses %v", response, err, clock.pauses)
			}
			if attempts.Load() != test.attempts {
				t.Errorf("exchanges = %d, want %d", attempts.Load(), test.attempts)
			}
		})
	}
}

func retryAnswer(t *testing.T, ctx context.Context, doer Doer, clock Clock, req *http.Request) (int, string) {
	t.Helper()
	response, err := Retry(ctx, doer, clock, req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(body)
}
