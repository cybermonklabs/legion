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

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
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
	registry := metrics.New()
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
	registry := metrics.New()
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

// answersSampled is the sum of registry's broker_answers_total samples whose labels hold labels.
func answersSampled(registry *metrics.Registry, labels string) int {
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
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
