package secrets_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type retryClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func (c *retryClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *retryClock) Sleep(ctx context.Context, wait time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, wait)
	c.now = c.now.Add(wait)
	return nil
}

func (c *retryClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *retryClock) slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waits)
}

func oneTryToTheGiveUp(t *testing.T) *secrets.Retry {
	giveUp := testwait.Context(t)
	return &secrets.Retry{
		Bound: func(_ time.Duration, end func()) func() bool { return context.AfterFunc(giveUp, end) },
		Sleep: func(context.Context, time.Duration) error { return context.Canceled },
	}
}

func testRetry(draw func(time.Duration) time.Duration) (*secrets.Retry, *retryClock, *metrics.Registry) {
	clock := &retryClock{now: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	registry := metrics.New()
	retry := secrets.NewRetry(registry)
	retry.Now, retry.Sleep, retry.Draw = clock.Now, clock.Sleep, draw
	return retry, clock, registry
}

func atTheTop(ceiling time.Duration) time.Duration { return ceiling }

func atTheBottom(time.Duration) time.Duration { return 0 }

func attemptSamples(registry *metrics.Registry) string {
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var samples strings.Builder
	for line := range strings.Lines(recorder.Body.String()) {
		if strings.HasPrefix(line, "broker_mint_attempts_total{") {
			samples.WriteString(line)
		}
	}
	return samples.String()
}

type reply struct {
	status int
	header http.Header
	body   string
	lost   bool
}

type sentRequest struct {
	method, path, body string
}

type scripted struct {
	server *httptest.Server

	mu      sync.Mutex
	replies []reply
	sent    []sentRequest
}

func newScripted(t *testing.T, replies ...reply) *scripted {
	t.Helper()
	s := &scripted{replies: replies}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		s.mu.Lock()
		s.sent = append(s.sent, sentRequest{method: r.Method, path: r.URL.Path, body: body.String()})
		if len(s.replies) == 0 {
			s.mu.Unlock()
			t.Errorf("%s %s came past the end of the script", r.Method, r.URL.Path)
			http.Error(w, "past the script", http.StatusTeapot)
			return
		}
		next := s.replies[0]
		s.replies = s.replies[1:]
		s.mu.Unlock()
		if next.lost {
			connection, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("drop the answer to %s %s: %v", r.Method, r.URL.Path, err)
				return
			}
			_ = connection.Close()
			return
		}
		for name, values := range next.header {
			w.Header()[name] = values
		}
		w.WriteHeader(next.status)
		_, _ = w.Write([]byte(next.body))
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *scripted) requests() []sentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *scripted) tokenRequests() []sentRequest {
	var tokens []sentRequest
	for _, request := range s.requests() {
		if request.method == http.MethodPost && strings.HasSuffix(request.path, "/access_tokens") {
			tokens = append(tokens, request)
		}
	}
	return tokens
}

var (
	installed   = reply{status: http.StatusOK, body: `[{"id":7,"account":{"login":"acme"},"permissions":{"contents":"write","metadata":"read"}}]`}
	tokenMinted = reply{status: http.StatusCreated, body: `{"token":"token-7","expires_at":"2026-11-14T13:00:00Z","permissions":{"contents":"read"}}`}
)

func answered(status int, header http.Header) reply {
	return reply{status: status, header: header, body: `{"message":"no"}`}
}

func mintGitHub(ctx context.Context, t *testing.T, up *scripted, retry *secrets.Retry, scope *secrets.GitHubScope) (secrets.Minted, error) {
	t.Helper()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	if scope == nil {
		scope = readScope("acme")
	}
	return secrets.GitHubApp{Base: up.server.URL, HTTP: up.server.Client(), Retry: retry}.Mint(ctx, secrets.MintRequest{
		Type: "github-app", Value: githubAppValue(t, "1", key), GitHub: scope,
	})
}

func TestMintCallRetriesA503TwiceAndMintsAtTheThird(t *testing.T) {
	for _, tc := range []struct {
		name            string
		first           reply
		waits, ceilings []time.Duration
	}{
		{"two 503s naming no wait", answered(http.StatusServiceUnavailable, nil), []time.Duration{2 * time.Second, 4 * time.Second}, []time.Duration{2 * time.Second, 4 * time.Second}},
		{"a 503 asking 9 s, then one naming no wait", answered(http.StatusServiceUnavailable, http.Header{"Retry-After": {"9"}}), []time.Duration{9 * time.Second, time.Second}, []time.Duration{time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ceilings []time.Duration
			retry, clock, registry := testRetry(func(ceiling time.Duration) time.Duration {
				ceilings = append(ceilings, ceiling)
				return ceiling
			})
			up := newScripted(t, installed, tc.first, answered(http.StatusServiceUnavailable, nil), tokenMinted)
			minted, err := mintGitHub(t.Context(), t, up, retry, nil)
			if err != nil || !strings.Contains(minted.Value, "token-7") {
				t.Fatalf("Mint after 503, 503, 201 = %q, %v; want acme's token", minted.Value, err)
			}
			if calls := len(up.tokenRequests()); calls != 3 {
				t.Fatalf("the mint made %d token requests; want 3", calls)
			}
			if waits := clock.slept(); !slices.Equal(waits, tc.waits) || !slices.Equal(ceilings, tc.ceilings) {
				t.Fatalf("with the draw at the top the mint waited %v under ceilings %v; want %v under %v", waits, ceilings, tc.waits, tc.ceilings)
			}
			samples := attemptSamples(registry)
			for _, sample := range []string{
				`broker_mint_attempts_total{type="github-app",app="1",outcome="ok",attempt="1"} 1`,
				`broker_mint_attempts_total{type="github-app",app="1",outcome="upstream",attempt="1"} 1`,
				`broker_mint_attempts_total{type="github-app",app="1",outcome="upstream",attempt="2"} 1`,
				`broker_mint_attempts_total{type="github-app",app="1",outcome="ok",attempt="3"} 1`,
				`broker_mint_attempts_total{type="github-app",app="1",outcome="rate_limited",attempt="1"} 0`,
				`broker_mint_attempts_total{type="github-app",app="1",outcome="rate_limited",attempt="3"} 0`,
			} {
				if !strings.Contains(samples, sample+"\n") {
					t.Errorf("the attempts counter holds\n%s\nwant the sample %s", samples, sample)
				}
			}
		})
	}

	var runs [2][]time.Duration
	for run := range runs {
		retry, clock, _ := testRetry(nil)
		up := newScripted(t, installed, answered(http.StatusServiceUnavailable, nil), answered(http.StatusServiceUnavailable, nil), tokenMinted)
		if _, err := mintGitHub(t.Context(), t, up, retry, nil); err != nil {
			t.Fatalf("run %d: Mint after 503, 503, 201: %v", run, err)
		}
		waits := clock.slept()
		if len(waits) != 2 || waits[0] > 2*time.Second || waits[1] > 4*time.Second {
			t.Fatalf("run %d with the real draw waited %v; want two waits, under 2 s and under 4 s", run, waits)
		}
		runs[run] = waits
	}
	if slices.Equal(runs[0], runs[1]) {
		t.Fatalf("two runs with the real draw both waited %v; want the jitter to differ between runs", runs[0])
	}
}

func TestMintCallRetriesWhatItsClassifierRetries(t *testing.T) {
	past := reply{status: http.StatusOK, body: "[" + strings.Repeat(" ", 1<<20) + "]"}
	for _, tc := range []struct {
		name     string
		replies  []reply
		class    string
		attempts int
		outcomes []string
	}{
		{name: "a 500, then a 201", replies: []reply{installed, answered(http.StatusInternalServerError, nil), tokenMinted}, outcomes: []string{"upstream", "ok"}},
		{name: "a 408, then a 201", replies: []reply{installed, answered(http.StatusRequestTimeout, nil), tokenMinted}, outcomes: []string{"upstream", "ok"}},
		{name: "a 502 three times", replies: []reply{installed, answered(http.StatusBadGateway, nil), answered(http.StatusBadGateway, nil), answered(http.StatusBadGateway, nil)}, class: "upstream", attempts: 3, outcomes: []string{"upstream", "upstream", "upstream"}},
		{name: "a 429 asking a second, then a 201", replies: []reply{installed, answered(http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}}), tokenMinted}, outcomes: []string{"rate_limited", "ok"}},
		{name: "a 403 that is no rate limit", replies: []reply{installed, reply{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}}, class: "refused", attempts: 1, outcomes: []string{"refused"}},
		{name: "a 404", replies: []reply{installed, answered(http.StatusNotFound, nil)}, class: "refused", attempts: 1, outcomes: []string{"refused"}},
		{name: "a 200 the token call does not want", replies: []reply{installed, reply{status: http.StatusOK, body: tokenMinted.body}}, class: "upstream", attempts: 1, outcomes: []string{"upstream"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry, _, registry := testRetry(atTheTop)
			up := newScripted(t, tc.replies...)
			minted, err := mintGitHub(t.Context(), t, up, retry, nil)
			if len(up.requests()) != len(tc.replies) {
				t.Fatalf("the mint made %d requests; want the %d its script answers", len(up.requests()), len(tc.replies))
			}
			if tc.class == "" && (err != nil || minted.Value == "") {
				t.Fatalf("Mint = %q, %v; want a token", minted.Value, err)
			}
			if tc.class != "" && (secrets.MintErrorClass(err) != tc.class || secrets.MintAttempts(err) != tc.attempts) {
				t.Fatalf("Mint = %v (class %s, %d attempts); want class %s after %d attempts", err, secrets.MintErrorClass(err), secrets.MintAttempts(err), tc.class, tc.attempts)
			}
			samples := attemptSamples(registry)
			for number, outcome := range tc.outcomes {
				sample := `broker_mint_attempts_total{type="github-app",app="1",outcome="` + outcome + `",attempt="` + strconv.Itoa(number+1) + `"} 1`
				if !strings.Contains(samples, sample+"\n") {
					t.Errorf("the attempts counter holds\n%s\nwant the sample %s", samples, sample)
				}
			}
		})
	}

	t.Run("an answer past its cap", func(t *testing.T) {
		retry, _, _ := testRetry(atTheTop)
		up := newScripted(t, past)
		_, err := mintGitHub(t.Context(), t, up, retry, nil)
		if len(up.requests()) != 1 || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != 1 || !strings.Contains(err.Error(), "more than 1048576 bytes") {
			t.Fatalf("Mint against an answer past its cap = %v after %d requests (%d attempts); want one upstream attempt naming the cap", err, len(up.requests()), secrets.MintAttempts(err))
		}
	})
	t.Run("a stored value the minter refuses", func(t *testing.T) {
		retry, _, _ := testRetry(atTheTop)
		_, err := secrets.GitHubApp{Retry: retry}.Mint(t.Context(), secrets.MintRequest{Value: "not json", GitHub: readScope("acme")})
		if secrets.MintErrorClass(err) != "stored-value" || secrets.MintAttempts(err) != 0 {
			t.Fatalf("Mint of a value that is no JSON = %v (%d attempts); want stored-value and no attempt", err, secrets.MintAttempts(err))
		}
	})
}

func TestANilRetryMakesOneAttempt(t *testing.T) {
	up := newScripted(t, installed, answered(http.StatusServiceUnavailable, nil))
	_, err := mintGitHub(t.Context(), t, up, nil, nil)
	if len(up.tokenRequests()) != 1 || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != 1 {
		t.Fatalf("Mint with no Retry = %v after %d token requests (%d attempts); want one upstream attempt", err, len(up.tokenRequests()), secrets.MintAttempts(err))
	}
}

type failingFirst struct {
	failed atomic.Bool
}

func (f *failingFirst) RoundTrip(request *http.Request) (*http.Response, error) {
	if strings.HasSuffix(request.URL.Path, "/access_tokens") && f.failed.CompareAndSwap(false, true) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	return http.DefaultTransport.RoundTrip(request)
}

func TestMintCallRetriesATransportFailure(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	retry, clock, registry := testRetry(atTheTop)
	up := newScripted(t, installed, tokenMinted)
	minted, err := secrets.GitHubApp{Base: up.server.URL, HTTP: &http.Client{Transport: &failingFirst{}}, Retry: retry}.
		Mint(t.Context(), secrets.MintRequest{Type: "github-app", Value: githubAppValue(t, "1", key), GitHub: readScope("acme")})
	if err != nil || !strings.Contains(minted.Value, "token-7") {
		t.Fatalf("Mint after a transport failure = %q, %v; want acme's token", minted.Value, err)
	}
	if waits := clock.slept(); !slices.Equal(waits, []time.Duration{2 * time.Second}) {
		t.Fatalf("the mint waited %v; want one wait at the first ceiling", waits)
	}
	if samples := attemptSamples(registry); !strings.Contains(samples, `broker_mint_attempts_total{type="github-app",app="1",outcome="upstream",attempt="1"} 1`+"\n") {
		t.Fatalf("the attempts counter holds\n%s\nwant the transport failure as attempt 1's upstream outcome", samples)
	}
}

func TestMintCallTriesACancelledContextOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bound := testwait.Context(t)
	var tokenCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(installed.body))
			return
		}
		tokenCalls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		select {
		case <-r.Context().Done():
		case <-bound.Done():
		}
	}))
	defer server.Close()
	retry, clock, registry := testRetry(atTheTop)
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	_, err = secrets.GitHubApp{Base: server.URL, HTTP: server.Client(), Retry: retry}.
		Mint(ctx, secrets.MintRequest{Type: "github-app", Value: githubAppValue(t, "1", key), GitHub: readScope("acme")})
	if tokenCalls.Load() != 1 || secrets.MintAttempts(err) != 1 || !strings.Contains(err.Error(), "was cancelled before it answered") {
		t.Fatalf("Mint under a context cancelled mid-call = %v after %d token calls (%d attempts); want one attempt, named cancelled", err, tokenCalls.Load(), secrets.MintAttempts(err))
	}
	if waits := clock.slept(); len(waits) != 0 {
		t.Fatalf("the mint waited %v; want no wait", waits)
	}
	if samples := attemptSamples(registry); !strings.Contains(samples, `broker_mint_attempts_total{type="github-app",app="1",outcome="cancelled",attempt="1"} 1`+"\n") {
		t.Fatalf("the attempts counter holds\n%s\nwant attempt 1 counted as cancelled", samples)
	}
}

type refusingTokens struct{}

func (refusingTokens) RoundTrip(request *http.Request) (*http.Response, error) {
	if strings.HasSuffix(request.URL.Path, "/access_tokens") {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	return http.DefaultTransport.RoundTrip(request)
}

func TestAMintsTransportFailureWhileItsContextLivesIsTheUpstreams(t *testing.T) {
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	retry, _, registry := testRetry(atTheTop)
	up := newScripted(t, installed)
	_, err = secrets.GitHubApp{Base: up.server.URL, HTTP: &http.Client{Transport: refusingTokens{}}, Retry: retry}.
		Mint(t.Context(), secrets.MintRequest{Type: "github-app", Value: githubAppValue(t, "1", key), GitHub: readScope("acme")})
	if class := secrets.MintErrorClass(err); err == nil || class != "upstream" {
		t.Fatalf("Mint whose every token call failed while its context lives = %v, of class %q; want an upstream failure", err, class)
	}
	if samples := attemptSamples(registry); strings.Contains(samples, `outcome="cancelled"`) || !strings.Contains(samples, `broker_mint_attempts_total{type="github-app",app="1",outcome="upstream",attempt="1"} 1`+"\n") {
		t.Fatalf("the attempts counter holds\n%s\nwant the attempts counted upstream and none cancelled", samples)
	}
}

func TestAMintCallItsDeadlineEndsIsTheUpstreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	bound := testwait.Context(t)
	var tokenCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(installed.body))
			return
		}
		tokenCalls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-bound.Done():
		}
	}))
	defer server.Close()
	retry, clock, registry := testRetry(atTheTop)
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	_, err = secrets.GitHubApp{Base: server.URL, HTTP: server.Client(), Retry: retry}.
		Mint(ctx, secrets.MintRequest{Type: "github-app", Value: githubAppValue(t, "1", key), GitHub: readScope("acme")})
	if tokenCalls.Load() != 1 || secrets.MintAttempts(err) != 1 || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("Mint whose deadline passed mid-call = %v after %d token calls (%d attempts); want one attempt, named as not answered in time", err, tokenCalls.Load(), secrets.MintAttempts(err))
	}
	if class := secrets.MintErrorClass(err); class != "upstream" {
		t.Fatalf("Mint whose deadline passed mid-call is of class %q; want upstream", class)
	}
	if waits := clock.slept(); len(waits) != 0 {
		t.Fatalf("the mint waited %v; want no wait", waits)
	}
	if samples := attemptSamples(registry); strings.Contains(samples, `outcome="cancelled"`) || !strings.Contains(samples, `broker_mint_attempts_total{type="github-app",app="1",outcome="upstream",attempt="1"} 1`+"\n") {
		t.Fatalf("the attempts counter holds\n%s\nwant attempt 1 counted upstream and none cancelled", samples)
	}
}

func TestMintCallWaitsTheWaitTheServerNamesInFull(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(now time.Time) reply
		want   time.Duration
	}{
		{"Retry-After: 2 on a 503", func(time.Time) reply {
			return answered(http.StatusServiceUnavailable, http.Header{"Retry-After": {"2"}})
		}, 2 * time.Second},
		{"Retry-After as an HTTP date on a 429", func(now time.Time) reply {
			return answered(http.StatusTooManyRequests, http.Header{"Retry-After": {now.Add(3 * time.Second).Format(http.TimeFormat)}})
		}, 3 * time.Second},
		{"X-RateLimit-Reset on a 403 with none remaining", func(now time.Time) reply {
			return answered(http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(4*time.Second).Unix(), 10)}})
		}, 4 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry, clock, _ := testRetry(atTheBottom)
			up := newScripted(t, installed, tc.answer(clock.Now()), tokenMinted)
			if _, err := mintGitHub(t.Context(), t, up, retry, nil); err != nil {
				t.Fatalf("Mint after the named wait: %v", err)
			}
			if waits := clock.slept(); !slices.Equal(waits, []time.Duration{tc.want}) {
				t.Fatalf("the mint waited %v; want the %v the answer named, in full", waits, tc.want)
			}
		})
	}
}

func TestMintCallEndsAtANamedWaitPastWhatIsLeft(t *testing.T) {
	maxInt64 := strconv.FormatInt(math.MaxInt64, 10)
	for _, tc := range []struct {
		name     string
		replies  []reply
		waits    []time.Duration
		attempts int
	}{
		{"a 429 asking 11 s", []reply{installed, answered(http.StatusTooManyRequests, http.Header{"Retry-After": {"11"}})}, nil, 1},
		{"a 503 asking 9999999999 s", []reply{installed, answered(http.StatusServiceUnavailable, http.Header{"Retry-After": {"9999999999"}})}, nil, 1},
		{"a 503 asking math.MaxInt64 s", []reply{installed, answered(http.StatusServiceUnavailable, http.Header{"Retry-After": {maxInt64}})}, nil, 1},
		{"a 503 asking more seconds than an int64 holds", []reply{installed, answered(http.StatusServiceUnavailable, http.Header{"Retry-After": {"99999999999999999999"}})}, nil, 1},
		{"a 403 whose X-RateLimit-Reset is math.MaxInt64", []reply{installed, answered(http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {maxInt64}})}, nil, 1},
		{"a secondary rate limit naming no wait", []reply{installed, {status: http.StatusForbidden, body: `{"message":"You have exceeded a secondary rate limit."}`}}, nil, 1},
		{"a 429 naming no wait", []reply{installed, answered(http.StatusTooManyRequests, nil)}, nil, 1},
		{"a 429 asking 2 s after a 503 asked 9 s", []reply{installed,
			answered(http.StatusServiceUnavailable, http.Header{"Retry-After": {"9"}}),
			answered(http.StatusTooManyRequests, http.Header{"Retry-After": {"2"}}),
		}, []time.Duration{9 * time.Second}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry, clock, _ := testRetry(atTheTop)
			up := newScripted(t, tc.replies...)
			_, err := mintGitHub(t.Context(), t, up, retry, nil)
			if len(up.requests()) != len(tc.replies) || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != tc.attempts {
				t.Fatalf("Mint = %v after %d requests (%d attempts); want class upstream after %d attempts and no further request",
					err, len(up.requests()), secrets.MintAttempts(err), tc.attempts)
			}
			if waits := clock.slept(); !slices.Equal(waits, tc.waits) {
				t.Fatalf("the mint waited %v; want %v", waits, tc.waits)
			}
		})
	}
}

func TestMintCallEndsWhenTheDeadlineIsShorterThanTheWait(t *testing.T) {
	retry, clock, _ := testRetry(atTheTop)
	clock.now = clock.now.AddDate(100, 0, 0)
	ctx, cancel := context.WithDeadline(t.Context(), clock.Now().Add(time.Second))
	defer cancel()
	up := newScripted(t, installed, answered(http.StatusServiceUnavailable, nil))
	_, err := mintGitHub(ctx, t, up, retry, nil)
	if len(up.tokenRequests()) != 1 || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != 1 {
		t.Fatalf("Mint under a 1 s deadline before a 2 s wait = %v after %d token requests (%d attempts); want one attempt", err, len(up.tokenRequests()), secrets.MintAttempts(err))
	}
	if waits := clock.slept(); len(waits) != 0 {
		t.Fatalf("the mint waited %v; want no wait", waits)
	}
}

func TestMintCallMakesItsFirstAttemptWhateverTheDeadlineLeaves(t *testing.T) {
	retry, clock, registry := testRetry(atTheBottom)
	clock.now = clock.now.AddDate(100, 0, 0)
	ctx, cancel := context.WithDeadline(t.Context(), clock.Now().Add(secrets.MintAttemptTimeoutForTest-time.Second))
	defer cancel()
	up := newScripted(t, answered(http.StatusServiceUnavailable, nil))
	_, err := secrets.GoogleLogin{TokenURL: up.server.URL, HTTP: up.server.Client(), Retry: retry}.
		Mint(ctx, secrets.MintRequest{Type: "google-login", Value: googleLoginValue()})
	if len(up.requests()) != 1 || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != 1 {
		t.Fatalf("Mint with 4 s left = %v after %d requests (%d attempts); want one upstream attempt", err, len(up.requests()), secrets.MintAttempts(err))
	}
	if waits := clock.slept(); len(waits) != 0 {
		t.Fatalf("the mint waited %v; want no wait", waits)
	}
	if samples := attemptSamples(registry); !strings.Contains(samples, `broker_mint_attempts_total{type="google-login",outcome="upstream",attempt="1"} 1`+"\n") || strings.Contains(samples, `attempt="2"`) {
		t.Fatalf("the attempts counter holds\n%s\nwant attempt 1 counted upstream and no attempt 2", samples)
	}
}

func TestMintCallRetriesOnlyWhenTheDeadlineHoldsTheWaitAndAnAttempt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deadline time.Duration
		attempts int
		waits    []time.Duration
	}{
		{"a deadline 20 s off", 20 * time.Second, 2, []time.Duration{2 * time.Second}},
		{"no deadline", 0, 3, []time.Duration{2 * time.Second, 4 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry, clock, registry := testRetry(atTheTop)
			clock.now = clock.now.AddDate(100, 0, 0)
			start := clock.Now()
			ctx := t.Context()
			if tc.deadline > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, start.Add(tc.deadline))
				defer cancel()
			}
			var mu sync.Mutex
			var began []time.Duration
			google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				began = append(began, clock.Now().Sub(start))
				mu.Unlock()
				clock.advance(secrets.MintAttemptTimeoutForTest)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			defer google.Close()
			_, err := secrets.GoogleLogin{TokenURL: google.URL, HTTP: google.Client(), Retry: retry}.
				Mint(ctx, secrets.MintRequest{Type: "google-login", Value: googleLoginValue()})
			mu.Lock()
			attempts := slices.Clone(began)
			mu.Unlock()
			if len(attempts) != tc.attempts || secrets.MintErrorClass(err) != "upstream" || secrets.MintAttempts(err) != tc.attempts {
				t.Fatalf("Mint = %v after attempts begun at %v (%d attempts); want class upstream after %d attempts", err, attempts, secrets.MintAttempts(err), tc.attempts)
			}
			if waits := clock.slept(); !slices.Equal(waits, tc.waits) {
				t.Fatalf("the mint waited %v; want %v", waits, tc.waits)
			}
			for _, at := range attempts {
				if tc.deadline > 0 && at+secrets.MintAttemptTimeoutForTest > tc.deadline {
					t.Fatalf("an attempt began at %v, too late to end its %v by the deadline at %v", at, secrets.MintAttemptTimeoutForTest, tc.deadline)
				}
			}
			samples := attemptSamples(registry)
			last := `broker_mint_attempts_total{type="google-login",outcome="upstream",attempt="` + strconv.Itoa(tc.attempts) + `"} 1`
			if !strings.Contains(samples, last+"\n") || strings.Contains(samples, `attempt="`+strconv.Itoa(tc.attempts+1)+`"`) {
				t.Fatalf("the attempts counter holds\n%s\nwant the sample %s and no later attempt", samples, last)
			}
		})
	}
}

func TestMintCallSendsItsBodyAgain(t *testing.T) {
	retry, _, _ := testRetry(atTheTop)
	scoped := reply{status: http.StatusCreated, body: `{"token":"token-7","expires_at":"2026-11-14T13:00:00Z","permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"name":"proofs"}]}`}
	up := newScripted(t, installed, answered(http.StatusServiceUnavailable, nil), scoped)
	scope := readScope("acme")
	scope.Repositories = []string{"acme/proofs"}
	if _, err := mintGitHub(t.Context(), t, up, retry, scope); err != nil {
		t.Fatalf("Mint of a token naming a repository after a 503: %v", err)
	}
	tokens := up.tokenRequests()
	if len(tokens) != 2 || tokens[0].body != `{"repositories":["proofs"],"permissions":{"contents":"read","metadata":"read"}}` || tokens[1].body != tokens[0].body {
		t.Fatalf("the token requests sent %+v; want the scope's body twice", tokens)
	}
}

func TestGoogleMintersRetryA503AndAnswerInvalidGrantAtOnce(t *testing.T) {
	unavailable := reply{status: http.StatusServiceUnavailable, body: `{"error":{"code":503,"status":"UNAVAILABLE"}}`}
	login := func(retry *secrets.Retry, up *scripted) (secrets.Minted, error) {
		return secrets.GoogleLogin{TokenURL: up.server.URL, HTTP: up.server.Client(), Retry: retry}.
			Mint(t.Context(), secrets.MintRequest{Type: "google-login", Value: googleLoginValue()})
	}
	account := func(retry *secrets.Retry, up *scripted) (secrets.Minted, error) {
		minter := &secrets.GoogleServiceAccount{
			BaseURL: up.server.URL, HTTP: up.server.Client(), Source: brokerSource(),
			Accounts: map[string]string{"GCP_FLEET": serviceAccountEmail}, Retry: retry,
		}
		return minter.Mint(t.Context(), secrets.MintRequest{Name: "GCP_FLEET", Source: "GCP_FLEET", Type: "google-service-account", Value: serviceAccountValue})
	}
	for _, tc := range []struct {
		name       string
		mint       func(*secrets.Retry, *scripted) (secrets.Minted, error)
		secretType string
		replies    []reply
		class      string
	}{
		{"a login through a 503", login, "google-login", []reply{unavailable, {status: http.StatusOK, body: `{"access_token":"minted"}`}}, ""},
		{"a login's invalid_grant", login, "google-login", []reply{{status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`}}, "refused"},
		{"a service account through a 503", account, "google-service-account", []reply{unavailable, {status: http.StatusOK, body: `{"accessToken":"minted","expireTime":"2026-11-14T13:00:00Z"}`}}, ""},
		{"a service account's permission denied", account, "google-service-account", []reply{{status: http.StatusForbidden, body: `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`}}, "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retry, _, registry := testRetry(atTheTop)
			up := newScripted(t, tc.replies...)
			minted, err := tc.mint(retry, up)
			sent := up.requests()
			if len(sent) != len(tc.replies) {
				t.Fatalf("the mint made %d requests; want %d", len(sent), len(tc.replies))
			}
			if tc.class != "" {
				if secrets.MintErrorClass(err) != tc.class || secrets.MintAttempts(err) != 1 {
					t.Fatalf("Mint = %v (class %s, %d attempts); want class %s at the first attempt", err, secrets.MintErrorClass(err), secrets.MintAttempts(err), tc.class)
				}
				return
			}
			if err != nil || minted.Value != "minted" {
				t.Fatalf("Mint through a 503 = %q, %v; want the minted token", minted.Value, err)
			}
			if sent[0].body == "" || sent[1].body != sent[0].body {
				t.Fatalf("the two attempts sent %q and %q; want the one body twice", sent[0].body, sent[1].body)
			}
			if samples := attemptSamples(registry); !strings.Contains(samples, `broker_mint_attempts_total{type="`+tc.secretType+`",outcome="ok",attempt="2"} 1`+"\n") {
				t.Fatalf("the attempts counter holds\n%s\nwant attempt 2's ok under type %s", samples, tc.secretType)
			}
		})
	}
}

func TestRetryBudgetStopsManyMintsFailingAtOnce(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	var mu sync.Mutex
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	retry := secrets.NewRetry(metrics.New())
	retry.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	retry.Sleep = func(context.Context, time.Duration) error { return nil }
	mint := func() error {
		_, err := secrets.GoogleLogin{TokenURL: server.URL, HTTP: server.Client(), Retry: retry}.
			Mint(t.Context(), secrets.MintRequest{Type: "google-login", Value: googleLoginValue()})
		return err
	}

	const mints = 50
	var wg sync.WaitGroup
	for range mints {
		wg.Go(func() {
			if err := mint(); secrets.MintErrorClass(err) != "upstream" {
				t.Errorf("a mint against a 503 = %v; want upstream", err)
			}
		})
	}
	testwait.Returns(t, "the fifty mints against a 503 to return", wg.Wait)
	if got, want := calls.Load(), int64(mints+60); got != want {
		t.Fatalf("%d mints failing at once made %d calls; want %d, their first attempts and the budget's 60 retries", mints, got, want)
	}
	if err := mint(); calls.Load() != mints+61 || secrets.MintAttempts(err) != 1 {
		t.Fatalf("a mint once the budget is spent made %d attempts; want 1", secrets.MintAttempts(err))
	}

	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()
	for _, want := range []int{3, 1} {
		if err := mint(); secrets.MintAttempts(err) != want {
			t.Fatalf("a mint two seconds on made %d attempts (%v); want %d", secrets.MintAttempts(err), err, want)
		}
	}
}
