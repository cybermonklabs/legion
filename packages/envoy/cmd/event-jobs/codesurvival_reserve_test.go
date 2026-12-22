package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// reserveStandIn is a GitHub that answers each read with the next of its rate limit headers, a
// clock that a wait moves forward, and a sleeper that records each wait.
type reserveStandIn struct {
	t      *testing.T
	server *httptest.Server
	client githubClient

	mu      sync.Mutex
	answers []map[string]string
	reads   int
	clock   time.Time
	waits   []time.Duration
}

var reserveT0 = time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)

// resetIn is an X-RateLimit-Reset d after reserveT0.
func resetIn(d time.Duration) string { return strconv.FormatInt(reserveT0.Add(d).Unix(), 10) }

func newReserveStandIn(t *testing.T, reserve int, answers ...map[string]string) *reserveStandIn {
	s := &reserveStandIn{t: t, answers: answers, clock: reserveT0}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		var answer map[string]string
		if s.reads < len(s.answers) {
			answer = s.answers[s.reads]
		}
		s.reads++
		s.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer ghs_reserve" {
			t.Errorf("GitHub %s: Authorization %q", r.URL, r.Header.Get("Authorization"))
		}
		for name, value := range answer {
			w.Header().Set(name, value)
		}
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(s.server.Close)
	s.client = newTokenGitHubClient(s.server.URL, githubToken{value: "ghs_reserve"}, reserve, s.server.Client().Transport)
	s.client.reserve.now = func() time.Time {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.clock
	}
	s.client.reserve.sleep = func(ctx context.Context, d time.Duration) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.waits = append(s.waits, d)
		s.clock = s.clock.Add(d)
		return nil
	}
	return s
}

// read reads once and answers the waits the read made.
func (s *reserveStandIn) read() []time.Duration {
	s.t.Helper()
	s.mu.Lock()
	before := len(s.waits)
	s.mu.Unlock()
	var into []any
	if _, err := s.client.get(s.t.Context(), s.server.URL+"/repos/example-org/example-repo/pulls", &into); err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.waits[before:])
}

// TestGitHubClientWaitsForTheResetUnderTheReserve: an answer that leaves fewer calls than the
// reserve holds the next read back until a second past the reset, and the wait is logged once
// with the count and the reset and no token. The answer after the reset, over the reserve, holds
// nothing back.
func TestGitHubClientWaitsForTheResetUnderTheReserve(t *testing.T) {
	logged := captureLog(t)
	s := newReserveStandIn(t, 5000,
		map[string]string{"X-RateLimit-Remaining": "4999", "X-RateLimit-Reset": resetIn(10 * time.Minute)},
		map[string]string{"X-RateLimit-Remaining": "14999", "X-RateLimit-Reset": resetIn(70 * time.Minute)},
	)
	if waits := s.read(); len(waits) != 0 {
		t.Fatalf("the first read, before any count, waited %v", waits)
	}
	if waits := s.read(); !slices.Equal(waits, []time.Duration{10*time.Minute + time.Second}) {
		t.Fatalf("the read after 4999 left of a reserve of 5000 waited %v, want until a second past the reset", waits)
	}
	if waits := s.read(); len(waits) != 0 {
		t.Fatalf("the read after the reset's 14999 left waited %v", waits)
	}
	if s.reads != 3 {
		t.Fatalf("GitHub answered %d reads, want 3", s.reads)
	}
	text := logged.String()
	if n := strings.Count(text, "waiting for its reset"); n != 1 {
		t.Fatalf("the wait was logged %d times, want once:\n%s", n, text)
	}
	if !strings.Contains(text, "remaining=4999") || !strings.Contains(text, "reset="+reserveT0.Add(10*time.Minute).Format(time.RFC3339)) {
		t.Fatalf("the wait's line does not give the count and the reset:\n%s", text)
	}
	if strings.Contains(text, "ghs_reserve") {
		t.Fatalf("the log holds the token:\n%s", text)
	}
}

// TestGitHubClientReserveWaitsOnlyUnderIt: at the reserve no read waits; a reserve of 0 never
// waits, at no call left; an answer without the headers changes nothing, so the count before it
// holds; a reset over an hour ahead is waited on for an hour; and a reset already past waits not.
func TestGitHubClientReserveWaitsOnlyUnderIt(t *testing.T) {
	for _, row := range []struct {
		name      string
		reserve   int
		answers   []map[string]string
		wantWaits []time.Duration // the second read's, then the third's
	}{
		{"at the reserve", 5000, []map[string]string{
			{"X-RateLimit-Remaining": "5000", "X-RateLimit-Reset": resetIn(10 * time.Minute)}}, nil},
		{"a reserve of 0", 0, []map[string]string{
			{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": resetIn(10 * time.Minute)},
			{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": resetIn(10 * time.Minute)}}, nil},
		{"no headers", 5000, []map[string]string{
			{"X-RateLimit-Remaining": "6000", "X-RateLimit-Reset": resetIn(10 * time.Minute)}, {}}, nil},
		{"no headers after a count under the reserve", 5000, []map[string]string{
			{"X-RateLimit-Remaining": "100", "X-RateLimit-Reset": resetIn(10 * time.Minute)}, {}}, []time.Duration{10*time.Minute + time.Second}},
		{"a count with no reset", 5000, []map[string]string{
			{"X-RateLimit-Remaining": "100"}}, nil},
		{"a reset over an hour ahead", 5000, []map[string]string{
			{"X-RateLimit-Remaining": "100", "X-RateLimit-Reset": resetIn(3 * time.Hour)}}, []time.Duration{time.Hour}},
		{"a reset already past", 5000, []map[string]string{
			{"X-RateLimit-Remaining": "100", "X-RateLimit-Reset": resetIn(-time.Minute)}}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newReserveStandIn(t, row.reserve, row.answers...)
			var waits []time.Duration
			for range 3 {
				waits = append(waits, s.read()...)
			}
			if !slices.Equal(waits, row.wantWaits) {
				t.Fatalf("three reads waited %v, want %v", waits, row.wantWaits)
			}
		})
	}
}

// TestGitHubClientReserveWaitEndsWithTheContext: a wait under the reserve ends when the read's
// context does, and the read fails sending nothing.
func TestGitHubClientReserveWaitEndsWithTheContext(t *testing.T) {
	s := newReserveStandIn(t, 5000, map[string]string{"X-RateLimit-Remaining": "1", "X-RateLimit-Reset": resetIn(30 * time.Minute)})
	s.read()
	s.client.reserve.sleep = sleepOrDone
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var into []any
	if _, err := s.client.get(ctx, s.server.URL+"/next", &into); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("a read whose context ended in the wait: %v, want a failure naming the wait", err)
	}
	if s.reads != 1 {
		t.Fatalf("GitHub answered %d reads, want the first alone", s.reads)
	}
}

// TestGitHubReserveSetting: 5000 where EVENT_JOBS_GITHUB_RESERVE is unset, its value where it
// is a whole number, 0 included, and a refusal naming it otherwise.
func TestGitHubReserveSetting(t *testing.T) {
	for value, want := range map[string]int{"": 5000, "0": 0, "1200": 1200} {
		t.Setenv("EVENT_JOBS_GITHUB_RESERVE", value)
		if got, err := githubReserveSetting(); err != nil || got != want {
			t.Errorf("EVENT_JOBS_GITHUB_RESERVE=%q: %d, %v; want %d", value, got, err, want)
		}
	}
	for _, value := range []string{"-1", "lots", "5e3"} {
		t.Setenv("EVENT_JOBS_GITHUB_RESERVE", value)
		if _, err := githubReserveSetting(); err == nil || !strings.Contains(err.Error(), "EVENT_JOBS_GITHUB_RESERVE") {
			t.Errorf("EVENT_JOBS_GITHUB_RESERVE=%q: %v, want a refusal naming it", value, err)
		}
	}
}

// TestRateReserveKeepsItsCountThroughAnAnswerWithoutIt: an answer without both headers, or with
// one that does not parse, leaves the count and the reset of the answer before it.
func TestRateReserveKeepsItsCountThroughAnAnswerWithoutIt(t *testing.T) {
	t.Parallel()
	var r rateReserve
	r.observe(http.Header{"X-Ratelimit-Remaining": {"4999"}, "X-Ratelimit-Reset": {resetIn(time.Minute)}})
	for _, header := range []http.Header{{}, {"X-Ratelimit-Remaining": {"10"}}, {"X-Ratelimit-Reset": {resetIn(time.Hour)}},
		{"X-Ratelimit-Remaining": {"many"}, "X-Ratelimit-Reset": {resetIn(time.Hour)}}} {
		r.observe(header)
		if !r.known || r.remaining != 4999 || !r.reset.Equal(reserveT0.Add(time.Minute)) {
			t.Fatalf("after %v the reserve holds %t, %d, %v; want 4999 until %v", header, r.known, r.remaining, r.reset, reserveT0.Add(time.Minute))
		}
	}
}

// TestGitHubClientReserveAppliesToARedirectedRequest: a same-origin redirect whose answer leaves
// fewer calls than the reserve holds the redirected request back until the reset, as a next read
// would be; the wait runs between the two requests. Control: over the reserve, the redirected
// request goes at once.
func TestGitHubClientReserveAppliesToARedirectedRequest(t *testing.T) {
	for _, row := range []struct {
		remaining string
		want      []string
	}{
		{"4999", []string{"GET /start", "wait 10m1s", "GET /moved"}},
		{"5000", []string{"GET /start", "GET /moved"}},
	} {
		t.Run(row.remaining, func(t *testing.T) {
			var mu sync.Mutex
			var events []string
			clock := reserveT0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				events = append(events, r.Method+" "+r.URL.Path)
				mu.Unlock()
				if r.URL.Path == "/start" {
					w.Header().Set("X-RateLimit-Remaining", row.remaining)
					w.Header().Set("X-RateLimit-Reset", resetIn(10*time.Minute))
					http.Redirect(w, r, "/moved", http.StatusMovedPermanently)
					return
				}
				fmt.Fprint(w, "[]")
			}))
			t.Cleanup(server.Close)
			client := newTokenGitHubClient(server.URL, githubToken{value: "ghs_reserve"}, 5000, server.Client().Transport)
			client.reserve.now = func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return clock
			}
			client.reserve.sleep = func(_ context.Context, d time.Duration) error {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, "wait "+d.String())
				clock = clock.Add(d)
				return nil
			}
			var into []any
			if _, err := client.get(t.Context(), server.URL+"/start", &into); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(events, row.want) {
				t.Fatalf("the read went %q, want %q", events, row.want)
			}
		})
	}
}
