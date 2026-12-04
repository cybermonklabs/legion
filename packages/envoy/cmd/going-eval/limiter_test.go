package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// errWouldWait is what reserve answers on a testLimiter where the real limiter waits: the call
// does not fit the last minute now.
var errWouldWait = errors.New("the call would wait for room in the minute")

// testClock is a limiter's clock that a test moves by hand.
type testClock struct{ at time.Time }

func (c *testClock) now() time.Time { return c.at }

// testLimiter is a limiter of perMinute tokens on clock whose reserve answers errWouldWait where
// the real one waits: a test makes the call again at a later moment of its own, and a chat proxy
// on it answers the call 503.
func testLimiter(perMinute int, clock *testClock) *limiter {
	limits := newLimiter(perMinute)
	limits.now = clock.now
	limits.wait = func(context.Context, <-chan struct{}) error { return errWouldWait }
	return limits
}

// chatBodyOf is a Chat Completions request of size bytes whose answer may write maxTokens: one
// message of the person's, word and filler.
func chatBodyOf(size, maxTokens int, word string) []byte {
	head := fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":%d,"messages":[{"role":"user","content":"%s`, maxTokens, word)
	const tail = `"}]}`
	return []byte(head + strings.Repeat("x", max(0, size-len(head)-len(tail))) + tail)
}

// answeredWith5000 is a whole answer whose usage counts 5,000 tokens.
const answeredWith5000 = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop","index":0}],"usage":{"prompt_tokens":4800,"completion_tokens":200,"total_tokens":5000}}`

// limiterRig is a chat proxy on a testLimiter, in front of a stand-in deployment.
type limiterRig struct {
	clock  *testClock
	limits *limiter
	proxy  *chatProxy
	client *http.Client
}

// newLimiterRig starts a chat proxy of deployment on a testLimiter of perMinute tokens, its clock
// at start. It sets SSL_CERT_FILE, so its test does not run in parallel.
func newLimiterRig(t *testing.T, deployment http.Handler, perMinute int, start time.Time) *limiterRig {
	t.Helper()
	upstream := httptest.NewServer(deployment)
	t.Cleanup(upstream.Close)
	authorities := filepath.Join(t.TempDir(), "system.pem")
	if err := os.WriteFile(authorities, []byte("# no system authority is needed: the upstream is plain http\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", authorities)
	target, err := url.Parse(upstream.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{at: start}
	limits := testLimiter(perMinute, clock)
	proxy, err := startChatProxy(target, limits, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.close)
	bundle, err := os.ReadFile(proxy.bundle)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(bundle)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	t.Cleanup(client.CloseIdleConnections)
	return &limiterRig{clock: clock, limits: limits, proxy: proxy, client: client}
}

// call sends body through the proxy and answers the status it drew, once the limiter holds what
// a call it let through spent: the proxy settles a call with the limiter after it has written the
// call's answer. A 503 is the limiter's: the call would wait, and the limiter holds nothing of it.
func (r *limiterRig) call(t *testing.T, body []byte) int {
	t.Helper()
	r.limits.mu.Lock()
	settled := r.limits.changed
	r.limits.mu.Unlock()
	request, err := http.NewRequest(http.MethodPost, r.proxy.endpoint()+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response, err := r.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		select {
		case <-settled:
		case <-time.After(10 * time.Second):
			t.Fatalf("the proxy answered %d and put nothing in place of the call's reservation", response.StatusCode)
		}
	}
	return response.StatusCode
}

// TestTheLimiterHoldsTheRealSpendOfEveryMinuteUnderItsLimit: no 60 seconds of a run spend more
// chat tokens than the limiter's limit where calls spend more than a token for each 3 bytes of
// their requests and their max_tokens; a call the deployment refused with a 429 spends nothing of
// the minute; and a call that ends with no usage keeps its reservation. Each row runs on a clock
// the test moves, with a limit of 10,000 tokens a minute, over several minutes. The rows of the
// proxy set SSL_CERT_FILE, so the test does not run in parallel.
func TestTheLimiterHoldsTheRealSpendOfEveryMinuteUnderItsLimit(t *testing.T) {
	const limit = 10_000
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

	t.Run("under-estimated calls stay under the bound", func(t *testing.T) {
		// Eight callers make calls back to back for ten minutes, as the tries of a task do. Each
		// call's request holds 1,500 to 4,500 bytes and lets its answer write 1,000 or 1,500
		// tokens; the call runs 2 to 20 seconds once the limiter lets it through, and spends 10%
		// more than len(body)/3 + max_tokens.
		clock := &testClock{at: start}
		limits := testLimiter(limit, clock)
		type caller struct {
			body  []byte
			spent int
			runs  time.Duration
			// done settles the call running, nil while the caller waits to make body's call.
			done func(spent int, known bool)
			ends time.Time
		}
		made := 0
		next := func(c *caller) {
			maxTokens := 1000 + made%2*500
			c.body = chatBodyOf(1500+made*1237%3001, maxTokens, "")
			c.spent = (len(c.body)/3 + maxTokens) * 11 / 10
			c.runs = time.Duration(2+made*7%19) * time.Second
			made++
		}
		callers := make([]caller, 8)
		for i := range callers {
			next(&callers[i])
		}
		end := start.Add(10 * time.Minute)
		for ; ; clock.at = clock.at.Add(100 * time.Millisecond) {
			running := false
			for i := range callers {
				c := &callers[i]
				if c.done != nil && !clock.at.Before(c.ends) {
					c.done(c.spent, true)
					c.done = nil
					next(c)
				}
				running = running || c.done != nil
			}
			if !clock.at.Before(end) {
				if !running {
					break
				}
				continue
			}
			for i := range callers {
				c := &callers[i]
				if c.done != nil {
					continue
				}
				done, err := limits.reserve(t.Context(), estimateTokens(c.body))
				if errors.Is(err, errWouldWait) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				c.done, c.ends = done, clock.at.Add(c.runs)
			}
		}
		highest, calls := limits.highestMinute()
		t.Logf("%d calls in ten minutes; the most tokens they spent within any 60 seconds: %d", calls, highest)
		if highest > limit {
			t.Errorf("the calls spent %d tokens within 60 seconds, over the limit of %d: the limiter let calls through beside calls that spent more than it reserved", highest, limit)
		}
		if highest < limit*7/10 {
			t.Errorf("the calls spent at most %d tokens within 60 seconds; want the callers to press on the limit of %d", highest, limit)
		}
	})

	t.Run("a 429 spends nothing", func(t *testing.T) {
		// The deployment refuses each call that names refuse-429 with a 429, as a deployment over
		// its own quota does, and answers the same call made again at once with 5,000 tokens.
		rig := newLimiterRig(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte("refuse-429")) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"code":"429","message":"Requests to the deployment have exceeded its rate limit."}}`)
				return
			}
			_, _ = io.WriteString(w, answeredWith5000)
		}), limit, start)
		refused, again := chatBodyOf(15_000, 1000, "refuse-429"), chatBodyOf(15_000, 1000, "answer-200")
		for minute := range 3 {
			if status := rig.call(t, refused); status != http.StatusTooManyRequests {
				t.Fatalf("minute %d: the first call drew %d, want the deployment's 429", minute, status)
			}
			if status := rig.call(t, again); status != http.StatusOK {
				t.Errorf("minute %d: the call made again after the 429 drew %d, want the deployment's 200: the limiter held it back as though the 429 spent tokens of the minute (each call reserves %d of the %d)",
					minute, status, estimateTokens(again), limit)
			}
			rig.clock.at = rig.clock.at.Add(time.Minute)
		}
		if highest, calls := rig.limits.highestMinute(); highest != 5000 || calls != 6 {
			t.Errorf("the limiter counts %d tokens in its highest minute, over %d calls; want the 5000 of one answered call, over 6 calls, each 429 spending nothing", highest, calls)
		}
	})

	t.Run("a call with no usage keeps its estimate", func(t *testing.T) {
		// The deployment fails each call that names fail-500 with a 500, cuts the stream of each
		// call that names cut-stream before its usage, and answers every other with 5,000 tokens.
		rig := newLimiterRig(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			switch {
			case bytes.Contains(body, []byte("fail-500")):
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"code":"InternalServerError","message":"The server had an error."}}`)
			case bytes.Contains(body, []byte("cut-stream")):
				_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"Reading"},"index":0}]}`+"\n\n")
			default:
				_, _ = io.WriteString(w, answeredWith5000)
			}
		}), limit, start)
		next := chatBodyOf(15_000, 1000, "answer-200")
		reserved := estimateTokens(next)
		for _, unknown := range []struct {
			name, word string
			status     int
		}{
			{"an error status other than 429", "fail-500", http.StatusInternalServerError},
			{"a stream cut before its usage", "cut-stream", http.StatusOK},
		} {
			if status := rig.call(t, chatBodyOf(15_000, 1000, unknown.word)); status != unknown.status {
				t.Fatalf("the call of %s drew %d, want %d", unknown.name, status, unknown.status)
			}
			if status := rig.call(t, next); status != http.StatusServiceUnavailable {
				t.Errorf("right after %s, the next call drew %d, want the limiter's 503: the minute holds the first call's reservation of %d tokens, and the next call's %d do not fit beside it under %d",
					unknown.name, status, reserved, reserved, limit)
			}
			rig.clock.at = rig.clock.at.Add(time.Minute)
			if status := rig.call(t, next); status != http.StatusOK {
				t.Errorf("a minute after %s, the next call drew %d, want the deployment's 200", unknown.name, status)
			}
			rig.clock.at = rig.clock.at.Add(time.Minute)
		}
		if highest, calls := rig.limits.highestMinute(); highest != reserved || calls != 4 {
			t.Errorf("the limiter counts %d tokens in its highest minute, over %d calls; want the reservation of %d of each call with no usage, over 4 calls", highest, calls, reserved)
		}
	})
}
