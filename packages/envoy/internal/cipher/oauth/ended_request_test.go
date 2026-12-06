package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// oauthFailedLine is the line the provider writes for a server error of its own.
const oauthFailedLine = "broker: OAuth request failed"

// TestAnOAuthRequestThatEndedWritesNoFailureLine: a device authorization whose caller goes away
// while the broker writes what it asked for fails on the request's end, not on the broker or its
// store: it writes no "broker: OAuth request failed" line and its answer is counted cancelled, as
// a reread and a held read whose caller went away are. A server error of a request whose caller
// still waits writes the line and is counted failed.
//
// The named revert: log every server error whatever the request's context, and the ended request
// writes the line.
func TestAnOAuthRequestThatEndedWritesNoFailureLine(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newFixture(t)
	registry := prometheus.NewRegistry()
	answers := answer.NewAnswers(registry)
	entered := make(chan struct{}, 1)
	var live atomic.Bool
	server := httptest.NewServer(answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.provider.DeviceAuthorize(w, r, f.provider.VerificationURL(), func(ctx context.Context, _ url.Values, _ string) error {
			if live.Load() {
				return errors.New("store device code: the database is down")
			}
			entered <- struct{}{}
			<-ctx.Done()
			return fmt.Errorf("store device code: timeout: context already done: %w", ctx.Err())
		})
	}), answers))
	t.Cleanup(server.Close)
	form := url.Values{"client_id": {oauthwire.ClientID}}.Encode()

	ctx, cut := context.WithCancel(testwait.Context(t))
	defer cut()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ended := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(request)
		if err == nil {
			resp.Body.Close()
		}
		ended <- err
	}()
	testwait.Receive(t, "the device authorization to reach its store write", entered)
	cut()
	if err := testwait.Receive(t, "the device authorization to end with its caller", ended); err == nil {
		t.Fatal("the device authorization answered before its caller went away, want it still running")
	}
	// The answer is counted once its handler returns, after its caller stopped waiting: wait for
	// it under either outcome, so one counted failed fails here at once.
	testwait.Until(t, "the ended request to be counted", func() (struct{}, bool) {
		return struct{}{}, answersSampled(registry, `outcome="cancelled"`)+answersSampled(registry, `outcome="failed"`) > 0
	})
	if n := answersSampled(registry, `outcome="cancelled"`); n != 1 {
		t.Fatalf("broker_answers_total{outcome=\"cancelled\"} = %d, want 1: the request its caller ended", n)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 0 {
		t.Fatalf("the request its caller ended wrote %d %q lines, want none", lines, oauthFailedLine)
	}

	live.Store(true)
	resp, err := http.Post(server.URL, "application/x-www-form-urlencoded", strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("a device authorization whose store write failed = %d, want 500 server_error", resp.StatusCode)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 1 {
		t.Fatalf("the store write that failed while its caller waited wrote %d %q lines, want one", lines, oauthFailedLine)
	}
	if n := answersSampled(registry, `outcome="failed"`); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1", `outcome="failed"`, n)
	}
}

// TestAnOAuthRequestThatPassesTheRequestBoundIsAFailure: a device authorization whose store write
// outlasts the request's own bound (context.DeadlineExceeded, which cmd/cipherd's
// withRequestDeadline gives every request) waited on a store too slow to answer, which is the
// broker's failure: it writes "broker: OAuth request failed" and its answer is counted failed,
// never cancelled as a caller that went away is (TestAnOAuthRequestThatEndedWritesNoFailureLine).
//
// The named revert: answer every server error whose context ended as one whose caller went away,
// and this request writes no line and is counted cancelled.
func TestAnOAuthRequestThatPassesTheRequestBoundIsAFailure(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newFixture(t)
	registry := prometheus.NewRegistry()
	answers := answer.NewAnswers(registry)
	server := httptest.NewServer(answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
		defer cancel()
		f.provider.DeviceAuthorize(w, r.WithContext(bound), f.provider.VerificationURL(), func(ctx context.Context, _ url.Values, _ string) error {
			<-ctx.Done()
			return fmt.Errorf("store device code: timeout: context already done: %w", ctx.Err())
		})
	}), answers))
	t.Cleanup(server.Close)
	resp, err := http.Post(server.URL, "application/x-www-form-urlencoded", strings.NewReader(url.Values{"client_id": {oauthwire.ClientID}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("a device authorization whose store write outlasted the bound = %d, want 500 server_error", resp.StatusCode)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 1 {
		t.Fatalf("the store write that outlasted the request's bound wrote %d %q lines, want one", lines, oauthFailedLine)
	}
	if failed, cancelled := answersSampled(registry, `outcome="failed"`), answersSampled(registry, `outcome="cancelled"`); failed != 1 || cancelled != 0 {
		t.Fatalf("the request that outlasted its bound is counted %d failed and %d cancelled, want 1 and 0", failed, cancelled)
	}
}

// TestAnExchangeThatEndedDuringItsKeyWaitWritesNoFailureLine: a pod's token exchange whose caller
// goes away while the exchange waits for the cluster's key set, whose endpoint holds its answer
// (oidctest.Issuer.HoldKeys), ends that wait on the caller's leaving, which says nothing of the
// issuer: it writes no "broker: OAuth request failed" line and its answer is counted cancelled,
// as every other OAuth request whose caller went away is
// (TestAnOAuthRequestThatEndedWritesNoFailureLine). An exchange whose caller still waits while
// the key set cannot be read is the issuer's outage: it is answered 503, writes the line and is
// counted failed.
//
// The named revert: write the line for every exchange whose key set could not be read, whatever
// the request's context, and the ended exchange writes it and is counted failed.
func TestAnExchangeThatEndedDuringItsKeyWaitWritesNoFailureLine(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	registry := prometheus.NewRegistry()
	answers := answer.NewAnswers(registry)
	// The exchange runs hooks.Trade alone, and only on the trade of one of the broker's own access
	// tokens, so a pod's trade needs no hook.
	server := httptest.NewServer(answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.provider.Token(w, r, oauth.TokenHooks{})
	}), answers))
	t.Cleanup(server.Close)
	exchangeRequest := func(ctx context.Context) *http.Request {
		form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("DPoP", dpopProof(t, newKey(t), server.URL+"/token"))
		return request
	}
	// The key-set endpoint answers the held read with a failure once it is released, so the set
	// the fixture has never read stays unreadable for the exchange whose caller waits.
	f.cluster.FailKeys(http.StatusServiceUnavailable)
	release := f.cluster.HoldKeys(t)
	reads := f.cluster.JWKSFetches()

	ctx, cut := context.WithCancel(testwait.Context(t))
	defer cut()
	request := exchangeRequest(ctx)
	ended := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(request)
		if err == nil {
			resp.Body.Close()
		}
		ended <- err
	}()
	testwait.Until(t, "the exchange's read of the cluster's key set to reach the held endpoint", func() (int, bool) {
		n := f.cluster.JWKSFetches()
		return n, n > reads
	})
	cut()
	if err := testwait.Receive(t, "the exchange to end with its caller", ended); err == nil {
		t.Fatal("the exchange answered before its caller went away, want it still waiting for the key set")
	}
	// The answer is counted once its handler returns, after its caller stopped waiting: wait for
	// it under either outcome, so one counted failed fails here at once.
	testwait.Until(t, "the ended exchange to be counted", func() (struct{}, bool) {
		return struct{}{}, answersSampled(registry, `outcome="cancelled"`)+answersSampled(registry, `outcome="failed"`) > 0
	})
	if cancelled, failed := answersSampled(registry, `outcome="cancelled"`), answersSampled(registry, `outcome="failed"`); cancelled != 1 || failed != 0 {
		t.Fatalf("the exchange its caller ended during its key wait is counted %d cancelled and %d failed, want 1 and 0", cancelled, failed)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 0 {
		t.Fatalf("the exchange its caller ended during its key wait wrote %d %q lines, want none", lines, oauthFailedLine)
	}

	release()
	resp, err := http.DefaultClient.Do(exchangeRequest(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an exchange whose caller waits while the key set cannot be read = %d, want 503 temporarily_unavailable", resp.StatusCode)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 1 {
		t.Fatalf("the exchange whose caller waited while the key set could not be read wrote %d %q lines, want one", lines, oauthFailedLine)
	}
	if n := answersSampled(registry, `outcome="failed"`); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1: the exchange whose caller waited", `outcome="failed"`, n)
	}
}

// oauthRevocationFailedLine is the line the provider writes for a server error of a revocation.
const oauthRevocationFailedLine = "broker: OAuth revocation failed"

// revocationForm revokes a token no row holds, hinted as an access token, so the revocation's
// first lookup reads oauth_access_tokens.
var revocationForm = url.Values{"token": {"not-a-live-token"}, "token_type_hint": {"access_token"}, "client_id": {oauthwire.ClientID}}.Encode()

// holdAccessTokens takes oauth_access_tokens in access exclusive mode on a transaction of f's pool,
// so a revocation's lookup of an access token waits on it, and answers that transaction and the
// backend that holds the lock. The test's end rolls the transaction back.
func holdAccessTokens(t *testing.T, f *fixture) (pgx.Tx, uint32) {
	t.Helper()
	holder, err := f.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), `lock table oauth_access_tokens in access exclusive mode`); err != nil {
		t.Fatalf("hold oauth_access_tokens: %v", err)
	}
	return holder, holder.Conn().PgConn().PID()
}

// TestAnOAuthRevocationThatEndedWritesNoFailureLine: a revocation (POST /v1/oauth/revoke) whose
// caller goes away while its lookup of the token waits on the store fails on the request's end,
// not on the broker or its store: it writes no "broker: OAuth revocation failed" line and its
// answer is counted cancelled, as every other OAuth request whose caller went away is
// (TestAnOAuthRequestThatEndedWritesNoFailureLine). A server error of a revocation whose caller
// still waits writes the line and is counted failed.
//
// The named revert: log every server error of a revocation whatever the request's context, and the
// ended revocation writes the line.
func TestAnOAuthRevocationThatEndedWritesNoFailureLine(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newFixture(t)
	registry := prometheus.NewRegistry()
	answers := answer.NewAnswers(registry)
	server := httptest.NewServer(answer.Middleware(http.HandlerFunc(f.provider.Revoke), answers))
	t.Cleanup(server.Close)
	holder, pid := holdAccessTokens(t, f)

	ctx, cut := context.WithCancel(testwait.Context(t))
	defer cut()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(revocationForm))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ended := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(request)
		if err == nil {
			resp.Body.Close()
		}
		ended <- err
	}()
	waitForBlocked(t, f.pool, pid, "%oauth_access_tokens%")
	cut()
	if err := testwait.Receive(t, "the revocation to end with its caller", ended); err == nil {
		t.Fatal("the revocation answered before its caller went away, want it still waiting on the store")
	}
	// The answer is counted once its handler returns, after its caller stopped waiting: wait for
	// it under either outcome, so one counted failed fails here at once.
	testwait.Until(t, "the ended revocation to be counted", func() (struct{}, bool) {
		return struct{}{}, answersSampled(registry, `outcome="cancelled"`)+answersSampled(registry, `outcome="failed"`) > 0
	})
	if n := answersSampled(registry, `outcome="cancelled"`); n != 1 {
		t.Fatalf("broker_answers_total{outcome=\"cancelled\"} = %d, want 1: the revocation its caller ended", n)
	}
	if lines := linesAtError(capture, oauthRevocationFailedLine); lines != 0 {
		t.Fatalf("the revocation its caller ended wrote %d %q lines, want none", lines, oauthRevocationFailedLine)
	}

	// A store that cannot be asked while the caller waits: the lock is let go and the pool closed,
	// so the revocation's transaction cannot begin.
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release oauth_access_tokens: %v", err)
	}
	f.pool.Close()
	resp, err := http.Post(server.URL, "application/x-www-form-urlencoded", strings.NewReader(revocationForm))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("a revocation whose store could not be asked = %d, want 500", resp.StatusCode)
	}
	if lines := linesAtError(capture, oauthRevocationFailedLine); lines != 1 {
		t.Fatalf("the revocation that failed while its caller waited wrote %d %q lines, want one", lines, oauthRevocationFailedLine)
	}
	if n := answersSampled(registry, `outcome="failed"`); n != 1 {
		t.Fatalf("broker_answers_total{%s} = %d, want 1", `outcome="failed"`, n)
	}
}

// TestAnOAuthRevocationThatPassesTheRequestBoundIsAFailure: a revocation whose lookup of the token
// waits on the store past the request's own bound (context.DeadlineExceeded, which cmd/cipherd's
// withRequestDeadline gives every request) waited on a store too slow to answer, which is the
// broker's failure: it writes "broker: OAuth revocation failed" and its answer is counted failed,
// never cancelled as a revocation whose caller went away is
// (TestAnOAuthRevocationThatEndedWritesNoFailureLine).
//
// The named revert: answer every server error of a revocation whose context ended as one whose
// caller went away, and this revocation writes no line and is counted cancelled.
func TestAnOAuthRevocationThatPassesTheRequestBoundIsAFailure(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newFixture(t)
	registry := prometheus.NewRegistry()
	answers := answer.NewAnswers(registry)
	holdAccessTokens(t, f)
	server := httptest.NewServer(answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
		defer cancel()
		f.provider.Revoke(w, r.WithContext(bound))
	}), answers))
	t.Cleanup(server.Close)
	resp, err := http.Post(server.URL, "application/x-www-form-urlencoded", strings.NewReader(revocationForm))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("a revocation whose lookup outlasted the bound = %d, want 500", resp.StatusCode)
	}
	if lines := linesAtError(capture, oauthRevocationFailedLine); lines != 1 {
		t.Fatalf("the lookup that outlasted the request's bound wrote %d %q lines, want one", lines, oauthRevocationFailedLine)
	}
	if failed, cancelled := answersSampled(registry, `outcome="failed"`), answersSampled(registry, `outcome="cancelled"`); failed != 1 || cancelled != 0 {
		t.Fatalf("the revocation that outlasted its bound is counted %d failed and %d cancelled, want 1 and 0", failed, cancelled)
	}
}

// answersSampled is the sum of registry's broker_answers_total samples whose labels hold labels.
func answersSampled(registry *prometheus.Registry, labels string) int {
	recorder := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	total := 0
	for line := range strings.Lines(recorder.Body.String()) {
		if !strings.HasPrefix(line, "broker_answers_total{") || !strings.Contains(line, labels) {
			continue
		}
		var n int
		if _, err := fmt.Sscan(line[strings.LastIndex(line, " ")+1:], &n); err == nil {
			total += n
		}
	}
	return total
}

// linesAtError counts capture's records at ERROR or above under message.
func linesAtError(capture *logtest.Recorder, message string) int {
	n := 0
	for _, r := range capture.Records() {
		if r.Level >= slog.LevelError && r.Message == message {
			n++
		}
	}
	return n
}
