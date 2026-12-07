package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// TestServerWaitBoundsTheWaitAnAnswerNames: serverWait reads a server's wait by the rule of
// internal/serverwait, on a clock the test sets. A Retry-After of 9999999999 seconds, a
// Retry-After of a count of more seconds than an int64 holds and an X-RateLimit-Reset of
// math.MaxInt64 with no requests left are past what a Duration holds, and a Retry-After of two
// hours is past MaxWait; each reads as one hour. Converted as
// they came, the first and the third would overflow to zero or a negative wait, which
// mintRetry.again would take for no wait and make the call again at once; the second would fail
// Atoi and name no wait, so the retry would use its own jittered backoff. A negative Retry-After
// and a reset already past read as no wait, and an ordinary value of each header reads as itself.
// Each row is an answer that is no rate limit, so the wait it reads is the header's and never
// rateLimitedWait. The test counts the rows it drove and fails under the number the table must
// hold.
func TestServerWaitBoundsTheWaitAnAnswerNames(t *testing.T) {
	const rowsToDrive = 8
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	exhausted := func(reset string) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}
	}
	rows := []struct {
		name   string
		header http.Header
		want   time.Duration
	}{
		{"a Retry-After of 9999999999 seconds", http.Header{"Retry-After": {"9999999999"}}, time.Hour},
		{"a Retry-After of more seconds than an int64 holds", http.Header{"Retry-After": {"99999999999999999999"}}, time.Hour},
		{"an X-RateLimit-Reset of math.MaxInt64 with no requests left", exhausted(strconv.FormatInt(math.MaxInt64, 10)), time.Hour},
		{"a Retry-After of two hours", http.Header{"Retry-After": {"7200"}}, time.Hour},
		{"a negative Retry-After", http.Header{"Retry-After": {"-30"}}, 0},
		{"an X-RateLimit-Reset an hour past with no requests left", exhausted(strconv.FormatInt(now.Add(-time.Hour).Unix(), 10)), 0},
		{"a Retry-After of 30 seconds", http.Header{"Retry-After": {"30"}}, 30 * time.Second},
		{"an X-RateLimit-Reset 90 seconds out with no requests left", exhausted(strconv.FormatInt(now.Add(90*time.Second).Unix(), 10)), 90 * time.Second},
	}
	driven := 0
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			driven++
			wait, named := serverWait(row.header, false, now)
			if !named || wait != row.want {
				t.Errorf("serverWait = %s (named %t), want %s named", wait, named, row.want)
			}
		})
	}
	if driven < rowsToDrive {
		t.Fatalf("the table drove %d rows, want %d", driven, rowsToDrive)
	}
}

// TestTransportFailureNamesATimedOutReadInEitherShape holds TransportFailure's timeout rule to
// both shapes net/http gives one read that timed out, picked by a race between its read and write
// loops: the read's own error directly under the client's *url.Error, or that error wrapped first
// by the read loop as "readLoopPeekFailLocked: %w". *url.Error's own Timeout asks only the error
// it directly wraps, so a rule that stops at it misses the second shape and names it
// "could not be reached" instead.
func TestTransportFailureNamesATimedOutReadInEitherShape(t *testing.T) {
	read := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	for _, row := range []struct {
		name string
		err  error
	}{
		{"the read's own error", &url.Error{Op: "Post", URL: "https://api.github.com/x", Err: read}},
		{"the read's error wrapped by the transport's read loop", &url.Error{Op: "Post", URL: "https://api.github.com/x",
			Err: fmt.Errorf("readLoopPeekFailLocked: %w", read)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := TransportFailure(context.Background(), row.err); got != "did not answer in time" {
				t.Fatalf("TransportFailure(%v) = %q, want %q", row.err, got, "did not answer in time")
			}
		})
	}
}

// mintClock is a mint's clock a test sets: its Retry reads now, and waits by recording the wait
// and moving now on by it, so no real time passes. A mint calls both from its caller's goroutine.
type mintClock struct {
	now   time.Time
	waits []time.Duration
}

// retry is a Retry on the clock, counting its attempts on registry.
func (c *mintClock) retry(registry *metrics.Registry) *Retry {
	retry := NewRetry(registry)
	retry.Now = func() time.Time { return c.now }
	retry.Sleep = func(ctx context.Context, wait time.Duration) error {
		c.waits = append(c.waits, wait)
		c.now = c.now.Add(wait)
		return ctx.Err()
	}
	return retry
}

// mintAttemptSamples is every sample of broker_mint_attempts_total on registry, sorted.
func mintAttemptSamples(registry *metrics.Registry) []string {
	var samples []string
	for line := range strings.Lines(string(registry.Text("broker_mint_attempts_total"))) {
		if strings.HasPrefix(line, "broker_mint_attempts_total{") {
			samples = append(samples, strings.TrimSuffix(line, "\n"))
		}
	}
	slices.Sort(samples)
	return samples
}

// sharedGitHubAnswers are the seven answers of GitHub's rate limits that the module's tests share
// (internal/githubtest's testdata), and which every caller of githubrate.ClassifyLimit reads.
var sharedGitHubAnswers = []string{
	"rate-limit-primary-403.txt",
	"rate-limit-primary-429.txt",
	"rate-limit-secondary-60.txt",
	"rate-limit-secondary-7200.txt",
	"rate-limit-secondary-http-date.txt",
	"rate-limit-abuse-403.txt",
	"rate-limit-plain-403.txt",
}

// TestTheMintPathReadsEachSharedGitHubAnswerThroughClassifyLimit: a GitHub mint whose token
// request GitHub answers with one of the seven shared answers (sharedGitHubAnswers) gives it the
// verdict githubrate.ClassifyLimit gives it on the mint's clock, as every other caller of
// ClassifyLimit does. Each row's verdict is ClassifyLimit's on the same answer, so the table has
// one source. The attempt is rate limited, counted rate_limited in broker_mint_attempts_total and
// failed as upstream, exactly when ClassifyLimit gives the answer a limit; otherwise it is GitHub
// refusing the request, counted and failed as refused. A limit's wait is ClassifyLimit's, held to
// serverwait.MaxWait, and the mint waits it and asks again, which GitHub answers with the token,
// exactly when it fits the mint's 10 s. Each answer is served with the mint's clock at the
// answer's own Date, and again 5 s before the wait it names at that Date ends, where that wait is
// longer: at its Date no answer's wait fits, and 5 s before an exhausted budget's reset or a
// Retry-After date it does. The abuse answer names no rate limit and has requests remaining, so a
// rule that reads only a 429, X-RateLimit-Remaining and the words "rate limit" refuses it.
func TestTheMintPathReadsEachSharedGitHubAnswerThroughClassifyLimit(t *testing.T) {
	const answersToDrive = 7
	_, pemText := githubtest.Key(t)
	value, err := json.Marshal(map[string]string{"app_id": "1", "private_key": pemText})
	if err != nil {
		t.Fatalf("encode the github-app secret: %v", err)
	}
	scope := &GitHubScope{Accounts: []string{"acme"}, Permissions: map[string]string{"contents": "read", "metadata": "read"}, Value: githubname.ValueInstallations}
	driven, retried := 0, 0
	for _, name := range sharedGitHubAnswers {
		status, header, body := githubtest.ReadHTTPFixture(t, name)
		date, err := http.ParseTime(header.Get("Date"))
		if err != nil {
			t.Fatalf("%s has no Date to set the mint's clock at: %v", name, err)
		}
		moments := []struct {
			name string
			now  time.Time
		}{{"at its Date", date}}
		if kind, wait := githubrate.ClassifyLimit(status, header, body, date); kind != githubrate.NoLimit && wait > 5*time.Second {
			moments = append(moments, struct {
				name string
				now  time.Time
			}{"5 s before the wait it names at its Date ends", date.Add(wait - 5*time.Second)})
		}
		for _, moment := range moments {
			t.Run(name+" "+moment.name, func(t *testing.T) {
				driven++
				kind, wait := githubrate.ClassifyLimit(status, header, body, moment.now)
				limited, held := kind != githubrate.NoLimit, min(wait, serverwait.MaxWait)
				again := limited && held <= mintWaitBudget
				verdict := "no limit"
				if limited {
					verdict = fmt.Sprintf("a limit (kind %d) of %s, held to %s", kind, wait, held)
				}

				var tokenRequests atomic.Int32
				server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
						_, _ = io.WriteString(w, `[{"id":7,"account":{"login":"acme"},"permissions":{"contents":"write","metadata":"read"}}]`)
					case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
						if tokenRequests.Add(1) > 1 {
							w.WriteHeader(http.StatusCreated)
							_, _ = io.WriteString(w, `{"token":"token-7","expires_at":"2026-12-03T09:20:42Z","permissions":{"contents":"read"}}`)
							return
						}
						maps.Copy(w.Header(), header.Clone())
						w.WriteHeader(status)
						_, _ = w.Write(body)
					default:
						githubtest.Unexpected(t, w, r)
					}
				}})
				clock := &mintClock{now: moment.now}
				registry := metrics.New()
				minted, err := GitHubApp{Base: server.URL, HTTP: server.Client(), Retry: clock.retry(registry)}.
					Mint(t.Context(), MintRequest{Type: "github-app", Value: string(value), GitHub: scope})

				first := "refused"
				if limited {
					first = "rate_limited"
				}
				samples := []string{
					`broker_mint_attempts_total{type="github-app",outcome="ok",attempt="1"} 1`,
					`broker_mint_attempts_total{type="github-app",outcome="` + first + `",attempt="1"} 1`,
				}
				var waits []time.Duration
				if again {
					retried++
					samples = append(samples, `broker_mint_attempts_total{type="github-app",outcome="ok",attempt="2"} 1`)
					waits = []time.Duration{held}
					if err != nil || !strings.Contains(minted.Value, "token-7") || tokenRequests.Load() != 2 {
						t.Fatalf("Mint = %q, %v after %d token requests; ClassifyLimit gives HTTP %d %s, which fits the mint's %s, so want acme's token at the second request",
							minted.Value, err, tokenRequests.Load(), status, verdict, mintWaitBudget)
					}
				} else {
					class := "refused"
					if limited {
						class = "upstream"
					}
					var answer *mintStatusError
					if !errors.As(err, &answer) || tokenRequests.Load() != 1 || MintAttempts(err) != 1 || MintErrorClass(err) != class {
						t.Fatalf("Mint = %v (class %s, %d attempts) after %d token requests; ClassifyLimit gives HTTP %d %s, so want class %s after the one",
							err, MintErrorClass(err), MintAttempts(err), tokenRequests.Load(), status, verdict, class)
					}
					if answer.code != status || answer.rateLimited != limited || limited && (!answer.waitNamed || answer.wait != held) {
						t.Fatalf("the token request's answer reads as HTTP %d, rate limited %t, waiting %s (named %t); ClassifyLimit gives HTTP %d %s",
							answer.code, answer.rateLimited, answer.wait, answer.waitNamed, status, verdict)
					}
				}
				slices.Sort(samples)
				if got := mintAttemptSamples(registry); !slices.Equal(got, samples) {
					t.Errorf("the attempts counter holds %q; ClassifyLimit gives HTTP %d %s, so want %q", got, status, verdict, samples)
				}
				if !slices.Equal(clock.waits, waits) {
					t.Errorf("the mint waited %v; ClassifyLimit gives HTTP %d %s, so want %v", clock.waits, status, verdict, waits)
				}
			})
		}
	}
	if len(sharedGitHubAnswers) != answersToDrive {
		t.Errorf("the table names %d shared GitHub answers; want all %d", len(sharedGitHubAnswers), answersToDrive)
	}
	if driven < answersToDrive || retried == 0 {
		t.Fatalf("the table drove %d rows, %d of them a wait that fits; want at least %d, and at least one that fits", driven, retried, answersToDrive)
	}
}

// TestGoogleAnswersKeepTheirOwnCheck: a Google answer is a rate limit by Google's own reasons,
// never by GitHub's classifier. A 403 whose body names rateLimitExceeded, userRateLimitExceeded or
// RATE_LIMIT_EXCEEDED is one, and so is a 429: each is counted rate_limited and fails as upstream,
// and its wait, which it does not name, is rateLimitedWait, past the mint's 10 s, so the mint asks
// once. A 403 that names none of them is Google refusing the refresh, counted and failed as
// refused, and so is one carrying X-RateLimit-Remaining: 0 and no Google reason, which
// githubrate.ClassifyLimit reads as GitHub's primary limit.
func TestGoogleAnswersKeepTheirOwnCheck(t *testing.T) {
	const value = `{"type":"authorized_user","client_id":"client-id","client_secret":"client-not-a-secret","refresh_token":"refresh-not-a-secret"}`
	denied := `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`
	for _, row := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		limited bool
	}{
		{"a 403 naming rateLimitExceeded", http.StatusForbidden, nil, `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"rateLimitExceeded"}]}}`, true},
		{"a 403 naming userRateLimitExceeded", http.StatusForbidden, nil, `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"userRateLimitExceeded"}]}}`, true},
		{"a 403 naming RATE_LIMIT_EXCEEDED", http.StatusForbidden, nil, `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"reason":"RATE_LIMIT_EXCEEDED"}]}}`, true},
		{"a 429", http.StatusTooManyRequests, nil, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`, true},
		{"a 403 naming no rate limit", http.StatusForbidden, nil, denied, false},
		{"a 403 with X-RateLimit-Remaining: 0 and no Google reason", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, denied, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var requests atomic.Int32
			google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				maps.Copy(w.Header(), row.header.Clone())
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			}))
			t.Cleanup(google.Close)
			clock := &mintClock{now: time.Date(2026, 12, 3, 8, 20, 42, 0, time.UTC)}
			registry := metrics.New()
			_, err := GoogleLogin{TokenURL: google.URL, HTTP: google.Client(), Retry: clock.retry(registry)}.
				Mint(t.Context(), MintRequest{Type: "google-login", Value: value})

			outcome, class := "refused", "refused"
			if row.limited {
				outcome, class = "rate_limited", "upstream"
			}
			var answer *mintStatusError
			if !errors.As(err, &answer) || requests.Load() != 1 || MintAttempts(err) != 1 || MintErrorClass(err) != class {
				t.Fatalf("Mint = %v (class %s, %d attempts) after %d requests; want class %s after one", err, MintErrorClass(err), MintAttempts(err), requests.Load(), class)
			}
			if answer.rateLimited != row.limited || row.limited && (!answer.waitNamed || answer.wait != rateLimitedWait) {
				t.Fatalf("Google's answer reads as rate limited %t, waiting %s (named %t); want rate limited %t, and a limit's wait %s", answer.rateLimited, answer.wait, answer.waitNamed, row.limited, rateLimitedWait)
			}
			want := []string{`broker_mint_attempts_total{type="google-login",outcome="` + outcome + `",attempt="1"} 1`}
			if got := mintAttemptSamples(registry); !slices.Equal(got, want) {
				t.Errorf("the attempts counter holds %q; want %q", got, want)
			}
			if len(clock.waits) != 0 {
				t.Errorf("the mint waited %v; want no wait", clock.waits)
			}
		})
	}
}
