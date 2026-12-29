package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type limitClock struct {
	mu       sync.Mutex
	ahead    time.Duration
	holdOver time.Duration
}

func (c *limitClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.ahead)
}

func (c *limitClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	hold := c.holdOver > 0 && d > c.holdOver
	if !hold && d > 0 {
		c.ahead += d
	}
	c.mu.Unlock()
	if hold {
		<-ctx.Done()
	}
	return ctx.Err()
}

func limitCalls() (*appCallBounds, *limitClock) {
	calls, clock := quickAppMints(), &limitClock{}
	calls.clock = clock
	return calls, clock
}

func clockedLogger(logs io.Writer, clock bootprobe.Clock) *slog.Logger {
	return slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
		if len(groups) == 0 && attr.Key == slog.TimeKey {
			return slog.Time(slog.TimeKey, clock.Now())
		}
		return attr
	}}))
}

const rateLimitWaitLine = "boot probe waits out GitHub's rate limit"

func spentUntil(now func() time.Time, ahead time.Duration, reset *atomic.Int64, refused func(r *http.Request) bool) func(w http.ResponseWriter, r *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !refused(r) {
			return false
		}
		reset.CompareAndSwap(0, now().Add(ahead).Unix())
		if !now().Before(time.Unix(reset.Load(), 0)) {
			return false
		}
		spentLimit(w, reset.Load())
		return true
	}
}

func keyProofRead(r *http.Request) bool { return r.URL.Path == "/app/installations" }

func oneRateLimitWait(t *testing.T, logs, probe string) map[string]any {
	t.Helper()
	waits := loggedLines(t, logs, rateLimitWaitLine)
	if len(waits) != 1 || waits[0]["probe"] != probe {
		t.Fatalf("rate-limit wait lines = %v, want one, for the %s", waits, probe)
	}
	return waits[0]
}

func loggedDuration(t *testing.T, line map[string]any, key string) time.Duration {
	t.Helper()
	text, _ := line[key].(string)
	duration, err := time.ParseDuration(text)
	if err != nil {
		t.Fatalf("the line's %s = %v, want a duration: %v", key, line[key], err)
	}
	return duration
}

func TestABootWaitsOutARateLimitOnTheAppKeyProofAndServesAfterTheReset(t *testing.T) {
	t.Parallel()
	calls, clock := limitCalls()
	var reset atomic.Int64
	tokens, _ := appTokensWith(t, discoveredOnAcme, spentUntil(clock.Now, 3*time.Second, &reset, keyProofRead))
	logs := &syncBuffer{}
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil))); err != nil {
		t.Fatalf("boot = %v, want it to wait out GitHub's rate limit on the key proof and serve after the reset", err)
	}
	resetAt := time.Unix(reset.Load(), 0)
	if served := clock.Now(); served.Before(resetAt) {
		t.Fatalf("the daemon served at %s, before GitHub's reset at %s", served, resetAt)
	}
	wait := oneRateLimitWait(t, logs.String(), "GitHub App key proof")
	if want := resetAt.UTC().Format(time.RFC3339); wait["until"] != want {
		t.Errorf("the wait line's until = %v, want GitHub's reset, %s", wait["until"], want)
	}
	if waited := loggedDuration(t, wait, "waited"); waited <= 0 || waited > 3*time.Second+100*time.Millisecond {
		t.Errorf("the wait line's waited = %s, want the time to the reset, at most 3s", waited)
	}
}

func TestABootWaitsOutARateLimitNamedOnlyByItsMessageOnTheAppKeyProof(t *testing.T) {
	t.Parallel()
	calls, clock := limitCalls()
	var refusals atomic.Int64
	tokens, _ := appTokensWith(t, discoveredOnAcme, func(w http.ResponseWriter, r *http.Request) bool {
		if !keyProofRead(r) || refusals.Add(1) > 1 {
			return false
		}
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "14671")
		w.Header().Set("X-RateLimit-Resource", "core")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 7.","status":"403"}`)
		return true
	})
	logs := &syncBuffer{}
	started := clock.Now()
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 90*time.Second, slog.New(slog.NewJSONHandler(logs, nil))); err != nil {
		t.Fatalf("boot = %v, want it to wait out the rate limit GitHub's message names and serve", err)
	}
	if took := clock.Now().Sub(started); took < time.Minute {
		t.Errorf("the daemon served %s after it started, want after the minute's wait", took)
	}
	if wait := loggedDuration(t, oneRateLimitWait(t, logs.String(), "GitHub App key proof"), "wait"); wait <= time.Minute-time.Second || wait > time.Minute {
		t.Errorf("the wait line's wait = %s, want 1m0s, the wait for a refusal that names no time", wait)
	}
}

func TestABootWaitsOutARateLimitOnTheAppLoginsRead(t *testing.T) {
	t.Parallel()
	calls, clock := limitCalls()
	var reset atomic.Int64
	tokens, _ := appTokensWith(t, discoveredOnAcme, spentUntil(clock.Now, 3*time.Second, &reset, func(r *http.Request) bool { return r.URL.Path == "/app" }))
	logs := &syncBuffer{}
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil))); err != nil {
		t.Fatalf("boot = %v, want it to wait out GitHub's rate limit on the logins read and serve after the reset", err)
	}
	resetAt := time.Unix(reset.Load(), 0)
	if served := clock.Now(); served.Before(resetAt) {
		t.Fatalf("the daemon served at %s, before GitHub's reset at %s", served, resetAt)
	}
	if wait := oneRateLimitWait(t, logs.String(), "GitHub App logins read"); wait["until"] != resetAt.UTC().Format(time.RFC3339) {
		t.Errorf("the wait line's until = %v, want GitHub's reset, %s", wait["until"], resetAt.UTC().Format(time.RFC3339))
	}
}

func TestABootWaitsOutARateLimitOnATokenCommandsAppRead(t *testing.T) {
	t.Parallel()
	calls, clock := limitCalls()
	var reset atomic.Int64
	tokens := commandTokens(t, spentUntil(clock.Now, 3*time.Second, &reset, func(r *http.Request) bool {
		return r.URL.Path == "/graphql" && r.Header.Get("Authorization") == "token ghs_implement_any_write"
	}))
	logs := &syncBuffer{}
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil))); err != nil {
		t.Fatalf("boot = %v, want it to wait out GitHub's rate limit on the released token's App read and serve after the reset", err)
	}
	resetAt := time.Unix(reset.Load(), 0)
	if served := clock.Now(); served.Before(resetAt) {
		t.Fatalf("the daemon served at %s, before GitHub's reset at %s", served, resetAt)
	}
	if wait := oneRateLimitWait(t, logs.String(), "GitHub App logins read"); wait["until"] != resetAt.UTC().Format(time.RFC3339) {
		t.Errorf("the wait line's until = %v, want GitHub's reset, %s", wait["until"], resetAt.UTC().Format(time.RFC3339))
	}
}

func bootStoppedWhen(t *testing.T, cfg config.Config, tokens appauth.Source, calls *appCallBounds, logs *syncBuffer, within time.Duration, ready func(logs string) bool) time.Duration {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewJSONHandler(logs, nil))
	if calls.clock != nil {
		log = clockedLogger(logs, calls.clock)
	}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, log, bootEnviron(cfg, overrides{
			listen:         heldListen,
			runtime:        fakeRuntime(fake.NewRuntime(), &built{}).runtime,
			clock:          stillClock{},
			workflowTokens: tokens,
			githubAPI:      repositoriesGitHub(t),
			appCalls:       calls,
			owedRest:       testOwedPassRest,
		}))
	}()
	var ended error
	returned := false
	if !testwait.Holds(within, testwait.Poll, func() bool {
		select {
		case ended = <-done:
			returned = true
			return true
		default:
		}
		return ready(logs.String())
	}) {
		t.Fatalf("the daemon's log did not hold what the test waits for within %s; it holds:\n%s", within, logs.String())
	}
	if returned {
		t.Fatalf("run returned %v before the test stopped it; the log holds:\n%s", ended, logs.String())
	}
	cancel()
	stopped := time.Now()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run stopped by the test = %v, want a clean stop", err)
		}
		return time.Since(stopped)
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return within 30s of its stop")
	}
	return 0
}

func TestABootWaitsAsLongAsGitHubAsksAtMostTheMaximum(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		retryAfter string
		want       time.Duration
	}{
		{name: "a Retry-After of a second", retryAfter: "1", want: time.Second},
		{name: "a Retry-After above the maximum", retryAfter: "30", want: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, clock := limitCalls()
			calls.rateLimits.Max = 2 * time.Second
			var mu sync.Mutex
			var reads []time.Time
			tokens, _ := appTokensWith(t, discoveredOnAcme, func(w http.ResponseWriter, r *http.Request) bool {
				if !keyProofRead(r) {
					return false
				}
				mu.Lock()
				reads = append(reads, clock.Now())
				first := len(reads) == 1
				mu.Unlock()
				if !first {
					return false
				}
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit."}`)
				return true
			})
			logs := &syncBuffer{}
			if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, clockedLogger(logs, clock)); err != nil {
				t.Fatalf("boot = %v, want it to wait out GitHub's Retry-After and serve", err)
			}
			wait := oneRateLimitWait(t, logs.String(), "GitHub App key proof")
			if waited := loggedDuration(t, wait, "waited"); waited != tc.want {
				t.Errorf("the start's waits so far = %s, want %s: the one wait it decided", waited, tc.want)
			}
			if left := loggedDuration(t, wait, "wait"); left > tc.want {
				t.Errorf("the wait left = %s, want at most the %s wait decided", left, tc.want)
			}
			until, err := time.Parse(time.RFC3339, fmt.Sprint(wait["until"]))
			if err != nil {
				t.Fatalf("the wait line's until = %v: %v", wait["until"], err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(reads) < 2 || reads[1].Sub(reads[0]) < tc.want || reads[1].Sub(reads[0]) > tc.want+3*time.Second {
				t.Fatalf("GitHub was read for the App's installations at %v, want the refused read and one more %s after it", reads, tc.want)
			}
			if line := loggedAt(t, wait); until.After(line.Add(tc.want)) || !until.After(reads[0].Add(tc.want-time.Second)) {
				t.Errorf("the wait line at %s says until %s, want at most %s past the line and less than a second short of %s past the refused read at %s",
					line, until, tc.want, tc.want, reads[0])
			}
		})
	}
}

func TestABootWaitsOneMinuteThenTwoForRefusalsOfOneCallThatNameNoTime(t *testing.T) {
	t.Parallel()
	calls, clock := limitCalls()
	clock.holdOver = time.Minute
	tokens, _ := appTokensWith(t, discoveredOnAcme, func(w http.ResponseWriter, r *http.Request) bool {
		if !keyProofRead(r) {
			return false
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"Too many requests."}`)
		return true
	})
	logs := &syncBuffer{}
	took := bootStoppedWhen(t, workflowConfig(t, workflowNATS(t)), tokens, calls, logs, 90*time.Second, func(logs string) bool {
		return strings.Count(logs, rateLimitWaitLine) >= 2
	})
	if took > time.Second {
		t.Errorf("run returned %s after its stop, want within 1s", took)
	}
	waits := loggedLines(t, logs.String(), rateLimitWaitLine)
	if len(waits) != 2 {
		t.Fatalf("rate-limit wait lines = %v, want two", waits)
	}
	if first, second := loggedDuration(t, waits[0], "waited"), loggedDuration(t, waits[1], "waited"); first != time.Minute || second != 3*time.Minute {
		t.Errorf("the start's waits so far = %s and then %s, want 1m0s and then 3m0s: a wait of a minute, then one of two", first, second)
	}
	if first, second := loggedDuration(t, waits[0], "wait"), loggedDuration(t, waits[1], "wait"); first <= 0 || first > time.Minute || second <= 0 || second > 2*time.Minute {
		t.Errorf("the waits left = %s and %s, want each above nothing and at most its wait, 1m0s and then 2m0s", first, second)
	}
	untils := make([]time.Time, len(waits))
	for i, wait := range waits {
		until, err := time.Parse(time.RFC3339, fmt.Sprint(wait["until"]))
		if err != nil {
			t.Fatalf("wait line %d's until = %v: %v", i+1, wait["until"], err)
		}
		untils[i] = until
	}
	if first := loggedAt(t, waits[0]); untils[0].After(first.Add(time.Minute)) {
		t.Errorf("the first wait's until = %s, want at most a minute after its line, %s", untils[0], first)
	}
	if second := loggedAt(t, waits[1]); second.Before(untils[0]) || untils[1].Before(untils[0].Add(2*time.Minute)) || untils[1].After(second.Add(2*time.Minute)) {
		t.Errorf("the second wait's line at %s and until %s, want both past the first wait's until %s, and the until two minutes or more past it and at most two minutes past the line",
			second, untils[1], untils[0])
	}
}

func TestABootEndsWhenItsRateLimitWaitsReachTheirBound(t *testing.T) {
	t.Parallel()
	calls, clock := limitCalls()
	calls.rateLimits.Bound = 3 * time.Second
	tokens, _ := appTokensWith(t, discoveredOnAcme, func(w http.ResponseWriter, r *http.Request) bool {
		if !keyProofRead(r) {
			return false
		}
		spentLimit(w, clock.Now().Add(10*time.Second).Unix())
		return true
	})
	logs := &syncBuffer{}
	cfg := workflowConfig(t, workflowNATS(t))
	started := clock.Now()
	err := bootsOn(t, cfg, tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil)))
	took := clock.Now().Sub(started)
	for _, want := range []string{
		"the GitHub App key proof waited 3s for GitHub's rate limit, the most a start waits, and GitHub still refuses it: ",
		"GitHub answered GET /app/installations with 403",
		`X-RateLimit-Remaining "0"`,
		"API rate limit exceeded for installation ID 7.",
		"prove the implement App's key by reading its installations: ",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("boot = %v, want the start ended naming %q", err, want)
		}
	}
	if took < 3*time.Second || took > 15*time.Second {
		t.Errorf("the start ended %s after it began, want soon after the 3s bound", took)
	}
	if waits := loggedLines(t, logs.String(), rateLimitWaitLine); len(waits) != 1 {
		t.Errorf("rate-limit wait lines = %v, want the one that ended at the bound", waits)
	}
}

func TestABootStoppedWhileItWaitsOutARateLimitEndsAtOnce(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	var reset atomic.Int64
	tokens, _ := appTokensWith(t, discoveredOnAcme, spentUntil(time.Now, time.Minute, &reset, keyProofRead))
	logs := &syncBuffer{}
	var waitSeen time.Time
	took := bootStoppedWhen(t, workflowConfig(t, workflowNATS(t)), tokens, calls, logs, 30*time.Second, func(logs string) bool {
		if !strings.Contains(logs, rateLimitWaitLine) {
			return false
		}
		if waitSeen.IsZero() {
			waitSeen = time.Now()
		}
		return time.Since(waitSeen) >= 500*time.Millisecond
	})
	if took > time.Second {
		t.Errorf("run returned %s after its stop, want within 1s", took)
	}
	if waits := loggedLines(t, logs.String(), rateLimitWaitLine); len(waits) != 1 {
		t.Errorf("rate-limit wait lines before the stop = %d, want the one: the wall clock's wait held for half a second", len(waits))
	}
	if stopped := loggedMessages(t, logs.String(), "legion daemon stopped while it opened its workflow"); len(stopped) != 1 {
		t.Errorf("the stop's lines = %v, want one", stopped)
	}
}
