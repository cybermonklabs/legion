package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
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
		{"verdict-time, secondary limit for 2 hours", false, core, at(10, 10), at(12, 10), secondary(""), 4, 11},
		{"verdict-time, secondary limit for 2 hours, Retry-After 60", false, core, at(10, 10), at(12, 10), secondary("60"), 4, 120},
		{"verdict-time, core limit from 10:40 to 11:00", false, core, at(10, 40), at(11, 0), primary("core", time.Hour), 2, 2},
		{"verdict-time, core limit for 2 hours from 10:40", false, core, at(10, 40), at(12, 40), primary("core", time.Hour), 2, 3},
		{"verdict-time, core limit for 2 hours from 10:10", false, core, at(10, 10), at(12, 10), primary("core", time.Hour), 1, 3},
		{"goal, core limit from 10:40 to 11:00", true, core, at(10, 40), at(11, 0), primary("core", time.Hour), 2, 2},
		{"goal, core limit for 2 hours from 10:40", true, core, at(10, 40), at(12, 40), primary("core", time.Hour), 2, 3},
		{"goal, core limit for 2 hours from 10:10", true, core, at(10, 10), at(12, 10), primary("core", time.Hour), 1, 3},
		{"goal, search limit for 2 minutes", true, search, at(10, 10), at(10, 12), primary("search", time.Minute), 3, 3},
		{"goal, search limit for 2 hours", true, search, at(10, 10), at(12, 10), primary("search", time.Minute), 4, 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(tc.start)
			clk.MoveAtEachArm(t)
			end := tc.start.Add(2 * time.Hour)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var sent atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				now := clk.Now()
				if !now.Before(end) {
					cancel()
					http.Error(w, "past the measured 2 hours", http.StatusServiceUnavailable)
					return
				}
				sent.Add(1)
				if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
					t.Errorf("a conditional read of %s; this harness counts every read as charged", r.URL)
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
			t.Logf("%s: %d requests in the first 2 hours, each charged, over %s; main sends %d", tc.name, total, clk.Now().Sub(tc.start), tc.main)
			switch answered := !tc.lifts.After(tc.start.Add(30 * time.Minute)); {
			case answered && err != nil:
				t.Errorf("a limit that lifts at %s gave %v; want an answer", tc.lifts.Format("15:04"), err)
			case !answered && (err == nil || !strings.Contains(err.Error(), "refused for a rate limit")):
				t.Errorf("a limit held past the deadline gave %v; want the refusal named", err)
			}
			if total != int64(tc.sends) || total > int64(tc.main) {
				t.Errorf("%d requests; want %d, and main sends %d", total, tc.sends, tc.main)
			}
		})
	}
}

func TestVerdictTimeLiveStopsAtTheRateLimitCap(t *testing.T) {
	fixture := readFixture[map[string]any](t, "verdict-time", "pass")
	manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
	var byEnded atomic.Int64
	standIn := verdictTimeStandIn(t, fixture, (standInShape{}).withoutLabelJournal(), &byEnded)
	defer standIn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	refused, later := map[string]int{}, []string{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/issues/") && strings.HasSuffix(r.URL.Path, "/events") {
			if refused[r.URL.Path]++; refused[r.URL.Path] > 10 {
				cancel()
			}
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/reviews") || strings.HasSuffix(r.URL.Path, "/check-runs") || strings.HasPrefix(r.URL.Path, "/api/v2/") {
			later = append(later, r.URL.Path)
		}
		standIn.Config.Handler.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	t.Setenv("DISPATCH_URL", gateway.URL)
	fake := clocktest.New(time.Now())
	fake.MoveAtEachArm(t)
	previous := requestClock
	requestClock = fake
	defer func() { requestClock = previous }()
	record := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", gateway.URL,
		"--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
	mu.Lock()
	reads, most := 0, 0
	for _, n := range refused {
		reads, most = reads+n, max(most, n)
	}
	t.Logf("verdict-time with every issue-event read refused for a secondary limit: exit %d; refused sends per read %v; reads after the issue events %v", code, refused, later)
	if code != 3 || most != 4 || len(later) != 0 || stdout.Len() != 0 || !verdictRefusalLine.MatchString(stderr.String()) {
		t.Errorf("exit=%d, %d refused sends of %d reads (at most %d of one), %d reads after the issue events; want 3, at most 4 sends of each read, none after, and only the refusal on stderr: %s%s",
			code, reads, len(refused), most, len(later), &stdout, &stderr)
	}
	mu.Unlock()
	stdout.Reset()
	stderr.Reset()
	if replay := run(t.Context(), []string{"verdict-time", "--from-file", record}, &stdout, &stderr); replay != 3 || stdout.Len() != 0 || !verdictRefusalLine.MatchString(stderr.String()) {
		t.Errorf("replay exit=%d, want 3 with only the refusal on stderr: %s%s", replay, &stdout, &stderr)
	}
}

var verdictRefusalLine = regexp.MustCompile(`\AUNKNOWN: GitHub GET /repos/acme/widgets/issues/[0-9]+/events\S*: HTTP 403, refused for a rate limit 4 times; [^\n]*\n\z`)
