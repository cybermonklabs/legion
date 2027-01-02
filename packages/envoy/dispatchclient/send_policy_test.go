package dispatchclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

func TestSendKeylessWritesOnce(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "caller-key"} {
		t.Run("key="+key, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := r.Header["Idempotency-Key"]; ok {
					t.Errorf("keyless write carried an Idempotency-Key: %q", r.Header.Get("Idempotency-Key"))
				}
				for _, name := range []string{"Dispatch-Invocation-Id", "Dispatch-Invocation-Digest"} {
					if value := r.Header.Get(name); value != "" {
						t.Errorf("keyless write carried %s = %q", name, value)
					}
				}
				if attempts.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			clock := &retryClock{now: time.Now()}
			ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(time.Minute))
			defer cancel()
			req := issueRequest()
			req.Route.Document = tools.Unlisted
			req.Key = key
			req.Invocation = &Invocation{ID: "call-1", Digest: "digest"}
			req.Keyless = true
			answer, err := New(Options{BaseURL: server.URL, Doer: server.Client(), Clock: clock}).Send(ctx, req, nil)
			requireClientError(t, err, "HTTP_ERROR", Unknown, true)
			if answer.Status != http.StatusServiceUnavailable || attempts.Load() != 1 || len(clock.pauses) != 0 {
				t.Errorf("keyless refusal = %d, attempts = %d, pauses = %v", answer.Status, attempts.Load(), clock.pauses)
			}
		})
	}
}

func TestSendRetriesTokenPrecheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code       string
		status     int
		retryAfter string
		pause      time.Duration
	}{
		{"BROKER_TOKEN_RATE_LIMITED", http.StatusTooManyRequests, "3", 3 * time.Second},
		{"BROKER_UNAVAILABLE", http.StatusServiceUnavailable, "", time.Second},
		{"PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "1", time.Second},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if r.Header.Get("Idempotency-Key") != `"change-1"` || r.Header.Get("Authorization") != "Bearer same" || err != nil || string(body) != `{"text":"hello"}` {
					t.Errorf("retry used key %q, body %q, error %v", r.Header.Get("Idempotency-Key"), body, err)
				}
				if attempts.Add(1) == 7 {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"code":%q}`, tc.code)
			}))
			defer server.Close()
			clock := &retryClock{now: time.Now()}
			ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(time.Minute))
			defer cancel()
			req := issueRequest()
			req.Route.Document = tools.Unlisted
			req.RetryTokenNotChecked = true
			answer, err := New(Options{BaseURL: server.URL, Doer: withBearer(server.Client(), "same"), Clock: clock}).Send(ctx, req, nil)
			if want := []time.Duration{tc.pause, tc.pause, tc.pause, tc.pause, tc.pause, tc.pause}; err != nil || answer.Status != http.StatusNoContent || attempts.Load() != 7 || !slices.Equal(clock.pauses, want) {
				t.Errorf("precheck retry = %d, %v after %d attempts and waits %v, want 204 after seven attempts and waits %v", answer.Status, err, attempts.Load(), clock.pauses, want)
			}
		})
	}
}

func TestSendKeepsTokenRefusal(t *testing.T) {
	t.Parallel()
	for _, forwarded := range []string{"true", "unknown"} {
		t.Run(forwarded, func(t *testing.T) {
			t.Parallel()
			const body = `{"code":"BROKER_UNAVAILABLE","detail":"token could not be checked"}`
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/problem+json")
				w.Header().Set("Cipher-Proxy-Forwarded", forwarded)
				w.Header().Set("Retry-After", "240")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			clock := &retryClock{now: time.Now()}
			ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(time.Minute))
			defer cancel()
			req := issueRequest()
			req.Route.Document = tools.Unlisted
			req.RetryTokenNotChecked = true
			answer, err := New(Options{BaseURL: server.URL, Doer: server.Client(), Clock: clock}).Send(ctx, req, nil)
			if forwarded == "true" {
				requireClientError(t, err, "BROKER_UNAVAILABLE", NotApplied, true)
			} else {
				var failure *Error
				if !errors.As(err, &failure) || failure.Outcome != Unknown {
					t.Fatalf("proxy's possibly forwarded refusal = %v, want unknown outcome", err)
				}
			}
			if answer.Status != http.StatusServiceUnavailable || string(answer.Body) != body || attempts.Load() != 1 || len(clock.pauses) != 0 {
				t.Errorf("final refusal = %d %q, attempts = %d, pauses = %v", answer.Status, answer.Body, attempts.Load(), clock.pauses)
			}
		})
	}
}

func TestSendStopsRetryingInsideDeadlineMargin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		retryAfter string
		overshoot  time.Duration
		wantStatus int
		wantSends  int32
		wantPauses []time.Duration
	}{
		{"wait ends inside reserve", "47", 0, 503, 1, nil},
		{"timer wakes inside reserve", "42", 5 * time.Second, 503, 1, []time.Duration{42 * time.Second}},
		{"exact reserve remains", "46", 0, 204, 2, []time.Duration{46 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) == 1 {
					w.Header().Set("Retry-After", tc.retryAfter)
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"code":"TEMPORARY_OUTAGE"}`)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			clock := &overshootRetryClock{retryClock: retryClock{now: time.Now()}, overshoot: tc.overshoot}
			ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(ResultRecordBound))
			defer cancel()
			req := issueRequest()
			req.Route.Document = tools.Unlisted
			req.RetryDeadlineMargin = ResultRecordReserve
			answer, err := New(Options{BaseURL: server.URL, Doer: server.Client(), Clock: clock}).Send(ctx, req, nil)
			if tc.wantStatus == http.StatusServiceUnavailable {
				requireClientError(t, err, "TEMPORARY_OUTAGE", Unknown, true)
			} else if err != nil {
				t.Fatal(err)
			}
			if answer.Status != tc.wantStatus || attempts.Load() != tc.wantSends || !slices.Equal(clock.pauses, tc.wantPauses) {
				t.Errorf("retry with margin = %d, attempts = %d, waits = %v", answer.Status, attempts.Load(), clock.pauses)
			}
		})
	}
}

type overshootRetryClock struct {
	retryClock
	overshoot time.Duration
}

func (c *overshootRetryClock) After(d time.Duration) <-chan time.Time {
	c.now = c.now.Add(c.overshoot)
	return c.retryClock.After(d)
}

func TestSendStartsNoTokenRetryInsideDeadlineMargin(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/problem+json")
			w.Header().Set("Retry-After", "47")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"BROKER_UNAVAILABLE"}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	clock := &retryClock{now: time.Now()}
	ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(ResultRecordBound))
	defer cancel()
	req := issueRequest()
	req.Route.Document = tools.Unlisted
	req.RetryTokenNotChecked = true
	req.RetryDeadlineMargin = ResultRecordReserve
	answer, err := New(Options{BaseURL: server.URL, Doer: server.Client(), Clock: clock}).Send(ctx, req, nil)
	requireClientError(t, err, "BROKER_UNAVAILABLE", NotApplied, true)
	if answer.Status != http.StatusServiceUnavailable || attempts.Load() != 1 || len(clock.pauses) != 0 {
		t.Errorf("token refusal with 47 s asked and 46 s left before the reserve = %d after %d attempts and waits %v, want the refusal and no wait", answer.Status, attempts.Load(), clock.pauses)
	}
}

func TestSendAirlockRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, text string
		connect          bool
		status           int
	}{
		{"proxy refuses write", "NO_PLACEHOLDER", "grant header required", false, http.StatusForbidden},
		{"tunnel refused", "GRANT_NOT_LIVE", "", true, http.StatusProxyAuthRequired},
		{"tunnel refused without code", "", "", true, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const credential = "private-test-credential"
			t.Parallel()
			var attempts atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				if tc.connect != (r.Method == http.MethodConnect) {
					t.Errorf("proxy received %s, tunnel expected %t", r.Method, tc.connect)
				}
				w.Header().Set("Cipher-Proxy-Forwarded", "false")
				if tc.code != "" {
					w.Header().Set("Cipher-Proxy-Code", tc.code)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.text+" "+r.Header.Get("Authorization"))
			}))
			defer proxy.Close()
			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), OnProxyConnectResponse: CheckProxyConnectResponse}
			defer transport.CloseIdleConnections()
			target := "http://dispatch.example"
			if tc.connect {
				target = "https://dispatch.example"
			}
			clock := &retryClock{now: time.Now()}
			ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(time.Minute))
			defer cancel()
			req := issueRequest()
			req.Route.Document = tools.Unlisted
			_, err = New(Options{BaseURL: target, Doer: withBearer(&http.Client{Transport: transport}, credential), Clock: clock}).Send(ctx, req, nil)
			failure := requireClientError(t, err, "AIRLOCK_REFUSED", NotApplied, false)
			if failure.Airlock == nil {
				t.Fatal("proxy refusal did not expose Airlock details")
			}
			payload, err := json.Marshal(failure.Airlock)
			if err != nil {
				t.Fatal(err)
			}
			var details struct {
				Status int
				Code   *string
				Said   string
			}
			if err := json.Unmarshal(payload, &details); err != nil {
				t.Fatal(err)
			}
			wantSaid := tc.text
			if tc.connect {
				wantSaid = http.StatusText(tc.status)
			}
			if details.Status != tc.status || (details.Code == nil) != (tc.code == "") || (details.Code != nil && *details.Code != tc.code) || !strings.Contains(details.Said, wantSaid) {
				t.Errorf("proxy details = %s, expected status %d, code %q and words %q", payload, tc.status, tc.code, wantSaid)
			}
			if (tc.code == "" && !strings.Contains(string(payload), `"code":null`)) || strings.Contains(details.Said, credential) {
				t.Errorf("proxy details did not preserve a null code or redacted words: %s", payload)
			}
			wantAttempts := int32(1)
			if tc.status == http.StatusBadGateway {
				wantAttempts = 5
			}
			if attempts.Load() != wantAttempts {
				t.Errorf("proxy attempts = %d, want %d", attempts.Load(), wantAttempts)
			}
		})
	}
}

func TestSendKeepsUncertainOutcomeAfterAirlockRefusal(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Cipher-Proxy-Forwarded", "unknown")
			w.Header().Set("Cipher-Proxy-Code", "UPSTREAM_UNREACHABLE")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Cipher-Proxy-Forwarded", "false")
		w.Header().Set("Cipher-Proxy-Code", "GRANT_NOT_LIVE")
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	clock := &retryClock{now: time.Now()}
	ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(time.Minute))
	defer cancel()
	req := issueRequest()
	req.Route.Document = tools.Unlisted
	_, err := New(Options{BaseURL: proxy.URL, Doer: proxy.Client(), Clock: clock}).Send(ctx, req, nil)
	requireClientError(t, err, "AIRLOCK_REFUSED", Unknown, true)
	if attempts.Load() != 2 {
		t.Errorf("proxy attempts = %d, want two", attempts.Load())
	}
}
