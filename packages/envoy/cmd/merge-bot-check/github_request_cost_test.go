package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestRateLimitRefusalsSendNoMoreThanMain(t *testing.T) {
	t.Parallel()
	at := func(hour, minute int) time.Time { return time.Date(2026, 12, 31, hour, minute, 0, 0, time.UTC) }
	secondary := func(retryAfter string) func(http.ResponseWriter, time.Time) {
		return func(w http.ResponseWriter, _ time.Time) {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
		}
	}
	primary := func(resource string, window time.Duration) func(http.ResponseWriter, time.Time) {
		return func(w http.ResponseWriter, now time.Time) {
			w.Header().Set("X-RateLimit-Resource", resource)
			w.Header().Set("X-RateLimit-Limit", "15000")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Truncate(window).Add(window).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		}
	}
	const core, search = "/repos/acme/widgets/pulls/1", "/search/issues?q=is%3Amerged"
	for _, tc := range []struct {
		name         string
		goal         bool
		path         string
		start, lifts time.Time
		refuse       func(http.ResponseWriter, time.Time)
		sends, main  int
	}{
		{"verdict-time, no limit", false, core, at(10, 10), at(10, 10), nil, 1, 1},
		{"goal, no limit", true, core, at(10, 10), at(10, 10), nil, 1, 1},
		{"verdict-time, secondary limit for 3 minutes", false, core, at(10, 10), at(10, 13), secondary(""), 3, 3},
		{"verdict-time, secondary limit for 2 hours", false, core, at(10, 10), at(12, 10), secondary(""), 4, 0},
		{"verdict-time, secondary limit for 2 hours, Retry-After 60", false, core, at(10, 10), at(12, 10), secondary("60"), 4, 0},
		{"verdict-time, core limit from 10:40 to 11:00", false, core, at(10, 40), at(11, 0), primary("core", time.Hour), 2, 2},
		{"verdict-time, core limit for 2 hours from 10:40", false, core, at(10, 40), at(12, 40), primary("core", time.Hour), 2, 0},
		{"verdict-time, core limit for 2 hours from 10:10", false, core, at(10, 10), at(12, 10), primary("core", time.Hour), 1, 0},
		{"goal, core limit from 10:40 to 11:00", true, core, at(10, 40), at(11, 0), primary("core", time.Hour), 2, 2},
		{"goal, core limit for 2 hours from 10:40", true, core, at(10, 40), at(12, 40), primary("core", time.Hour), 2, 0},
		{"goal, core limit for 2 hours from 10:10", true, core, at(10, 10), at(12, 10), primary("core", time.Hour), 1, 0},
		{"goal, search limit for 2 minutes", true, search, at(10, 10), at(10, 12), primary("search", time.Minute), 3, 3},
		{"goal, search limit for 2 hours", true, search, at(10, 10), at(12, 10), primary("search", time.Minute), 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(tc.start)
			clk.MoveAtEachArm(t)
			end := tc.start.Add(2 * time.Hour)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var sent, notModified atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				now := clk.Now()
				if !now.Before(end) {
					cancel()
					http.Error(w, "past the measured 2 hours", http.StatusServiceUnavailable)
					return
				}
				sent.Add(1)
				if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
					notModified.Add(1)
				}
				if tc.refuse != nil && now.Before(tc.lifts) {
					tc.refuse(w, now)
					return
				}
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-RateLimit-Remaining", "14000")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(time.Hour).Unix(), 10))
				_, _ = fmt.Fprint(w, `{"total_count":0,"incomplete_results":false,"items":[]}`)
			}))
			defer server.Close()
			client := &apiClient{http: server.Client(), github: server.URL, clock: clk}
			if tc.goal {
				client.budget = &goalBudget{remaining: -1, clock: clk}
			} else {
				client.verdictBudget = &verdictReadBudget{clock: clk}
			}
			_, _, err := client.request(ctx, http.MethodGet, tc.path, nil)
			total := sent.Load()
			t.Logf("%s: %d requests, %d charged (%d conditional), over %s; main sends %d", tc.name, total, total-notModified.Load(), notModified.Load(), clk.Now().Sub(tc.start), tc.main)
			switch answered := !tc.lifts.After(tc.start.Add(30 * time.Minute)); {
			case answered && err != nil:
				t.Errorf("a limit that lifts at %s gave %v; want an answer", tc.lifts.Format("15:04"), err)
			case !answered && (err == nil || !strings.Contains(err.Error(), "refused for a rate limit")):
				t.Errorf("a limit held past the deadline gave %v; want the refusal named", err)
			}
			if total != int64(tc.sends) || tc.main > 0 && total > int64(tc.main) {
				t.Errorf("%d requests; want %d, and main sends %d", total, tc.sends, tc.main)
			}
		})
	}
}
