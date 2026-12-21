package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

func TestBazelReportRetriesExplicitRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   int
		code     string
		failures int
		attempts int
		outcome  string
		exit     int
	}{
		{"rate limited", http.StatusTooManyRequests, "BROKER_TOKEN_RATE_LIMITED", 1, 2, "reported", 0},
		{"Actions issuer unavailable", http.StatusServiceUnavailable, "ACTIONS_ISSUER_UNAVAILABLE", 1, 2, "reported", 0},
		{"unavailable", http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", 1, 2, "reported", 0},
		{"check run unreadable", http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE", 1, 2, "reported", 0},
		{"workflow unreadable", http.StatusServiceUnavailable, "WORKFLOW_UNREADABLE", 1, 2, "reported", 0},
		{"repository IDs unreadable", http.StatusServiceUnavailable, "REPOSITORY_IDS_UNREADABLE", 1, 2, "reported", 0},
		{"default branch unreadable", http.StatusServiceUnavailable, "DEFAULT_BRANCH_UNREADABLE", 1, 2, "reported", 0},
		{"stays unavailable", http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", 3, 3, "failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stub := newDispatchStub(t, func(w http.ResponseWriter, r *http.Request, index int) {
				if index >= tc.failures {
					storedAnswer(w, r, index)
					return
				}
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"code":%q,"error":"rejected before writing"}`, tc.code)
			})
			got := runBazel(t, retryTestReport(stub.url))
			assertRetryResult(t, got, stub, tc.attempts, tc.outcome, tc.exit)
			firstPayload, _, _ := bytes.Cut(readFixture(t, recordedTargetsGolden), []byte("\n"))
			for i, req := range stub.requests() {
				if req.method != http.MethodPost || req.path != "/api/v2/projects/ACME/ci-targets" || req.authorization != "Bearer "+bazelToken || req.contentType != "application/json" || req.accept != "application/json" || !bytes.Equal(req.body, firstPayload) {
					t.Errorf("attempt %d changed the route, headers or body", i+1)
				}
			}
		})
	}
}

func TestBazelReportRetriesPreWriteDialFailure(t *testing.T) {
	t.Parallel()
	stub := newDispatchStub(t, storedAnswer)
	refused := testport.Refused(t)
	var dials atomic.Int32
	dialer := &net.Dialer{}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			addr = refused
		}
		return dialer.DialContext(ctx, network, addr)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	report := retryTestReport(stub.url)
	report.client = &http.Client{Transport: transport}
	got := runBazel(t, report)
	assertRetryResult(t, got, stub, 1, "reported", 0)
	if n := dials.Load(); n != 2 {
		t.Errorf("the transport dialed %d times, want 2", n)
	}
}

func TestBazelReportDoesNotRetryMayHaveStored(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(*testing.T, http.ResponseWriter)
	}{
		{"bad request", func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusBadRequest) }},
		{"bad gateway", func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }},
		{"gateway timeout", func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusGatewayTimeout) }},
		{"unclassified unavailability", func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }},
		{"proxy may have forwarded", func(_ *testing.T, w http.ResponseWriter) {
			w.Header().Set(proxyForwardedHeader, "unknown")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"code":"BROKER_UNAVAILABLE","error":"rejected before writing"}`)
		}},
		{"identity refusal has a stored id", func(_ *testing.T, w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"code":"CHECK_RUN_UNREADABLE","id":"already-stored"}`)
		}},
		{"proxy's own response names an identity refusal", func(_ *testing.T, w http.ResponseWriter) {
			w.Header().Set(proxyCodeHeader, "UNAVAILABLE")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"code":"WORKFLOW_UNREADABLE","error":"proxy failed"}`)
		}},
		{"redirect", func(_ *testing.T, w http.ResponseWriter) {
			w.Header().Set("Location", "/would-resend")
			w.WriteHeader(http.StatusSeeOther)
		}},
		{"post write EOF", func(t *testing.T, w http.ResponseWriter) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		}},
		{"cut retryable response", func(_ *testing.T, w http.ResponseWriter) {
			w.Header().Set("Content-Length", "200")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"code":"BROKER_UNAVAILABLE","error":"rejected before writing"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stub := newDispatchStub(t, func(w http.ResponseWriter, r *http.Request, index int) {
				if index > 0 {
					storedAnswer(w, r, index)
					return
				}
				w.Header().Set("Retry-After", "0")
				tc.answer(t, w)
			})
			got := runBazel(t, retryTestReport(stub.url))
			assertRetryResult(t, got, stub, 1, "failed", 1)
		})
	}
}

func TestBazelReportDoesNotRetryOldRouter(t *testing.T) {
	t.Parallel()
	stub := newDispatchStub(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"code":"NO_ROUTE","error":%q}`, "no route for "+r.Method+" "+r.URL.EscapedPath())
	})
	got := runBazel(t, retryTestReport(stub.url))
	assertRetryResult(t, got, stub, 1, "not_reported", 0)
}

func TestBazelReportDeclinesRetryAfterBeyondDeadline(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]string{
		"seconds":          "600",
		"HTTP date":        time.Now().Add(10 * time.Minute).UTC().Format(http.TimeFormat),
		"overflow seconds": "99999999999999999999",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stub := newDispatchStub(t, func(w http.ResponseWriter, r *http.Request, index int) {
				if index > 0 {
					storedAnswer(w, r, index)
					return
				}
				w.Header().Set("Retry-After", after)
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"code":"BROKER_UNAVAILABLE","error":"rejected before writing"}`)
			})
			report := retryTestReport(stub.url)
			report.deadline = time.Now().Add(5 * time.Second)
			got := runBazel(t, report)
			l := assertRetryResult(t, got, stub, 1, "failed", 1)
			if !strings.Contains(l.Why, "503 BROKER_UNAVAILABLE") {
				t.Errorf("wanted the last refusal, got %q", l.Why)
			}
		})
	}
}

func TestBazelReportRenewsTokenAfterRetryWait(t *testing.T) {
	t.Parallel()
	for _, holdMint := range []bool{false, true} {
		name := "new bearer and same deadline"
		if holdMint {
			name = "deadline ends a stalled mint"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				deadline := now.Add(3 * time.Second)
				held := jwtUntil(now.Add(callBound + renewMargin + time.Second))
				fresh := jwtUntil(now.Add(tokenLife))
				const endpoint = "http://dispatch.test"
				report := retryTestReport(endpoint)
				report.deadline = deadline
				report.getenv = bazelEnv(endpoint, resultsToken, held, oidcRequest[0], "http://oidc.test/token", oidcRequest[1], requestBearer, resultsAudience, writeAudience)
				var posts, mints int
				report.client = &http.Client{Transport: retryTestTransport(func(r *http.Request) (*http.Response, error) {
					if end, ok := r.Context().Deadline(); !ok || !end.Equal(deadline) {
						t.Errorf("%s deadline = %s, want %s", r.Method, end, deadline)
					}
					if r.URL.Host == "oidc.test" {
						mints++
						if r.Method != http.MethodGet || r.URL.Query().Get("audience") != writeAudience || r.Header.Get("Authorization") != "Bearer "+requestBearer {
							t.Error("the mint did not use the configured job credential and audience")
						}
						if holdMint {
							<-r.Context().Done()
							return nil, r.Context().Err()
						}
						return retryTestAnswer(r, http.StatusOK, fmt.Sprintf(`{"value":%q}`, fresh)), nil
					}
					posts++
					if posts == 1 {
						if r.Header.Get("Authorization") != "Bearer "+held {
							t.Error("the first POST did not present the original bearer")
						}
						answer := retryTestAnswer(r, http.StatusServiceUnavailable, `{"code":"ACTIONS_ISSUER_UNAVAILABLE","error":"issuer unavailable"}`)
						answer.Header.Set("Retry-After", now.Add(2*time.Second).UTC().Format(http.TimeFormat))
						return answer, nil
					}
					if r.Header.Get("Authorization") != "Bearer "+fresh || time.Now().Before(now.Add(2*time.Second)) {
						t.Error("the second POST did not wait for Retry-After and present a fresh bearer")
					}
					return retryTestAnswer(r, http.StatusBadRequest, fmt.Sprintf(`{"error":%q}`, held+" "+fresh)), nil
				})}
				got := runBazel(t, report)
				if got.code != 1 || mints != 1 {
					t.Fatalf("exit %d with %d mints, want exit 1 with one mint; stderr:\n%s", got.code, mints, got.stderr)
				}
				if holdMint {
					if posts != 1 || !time.Now().Equal(deadline) {
						t.Errorf("the stalled mint gave %d POSTs and ended at %s, want one POST and end at %s", posts, time.Now(), deadline)
					}
				} else if posts != 2 || !strings.Contains(got.stdout, redacted+" "+redacted) || !strings.Contains(got.stderr, "::add-mask::"+fresh+"\n") {
					t.Error("wanted two POSTs, a mask for the new bearer, and both bearers redacted from the verdict")
				}
			})
		})
	}
}

type retryTestTransport func(*http.Request) (*http.Response, error)

func (f retryTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func retryTestAnswer(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), StatusCode: status,
		Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r,
	}
}

func retryTestReport(endpoint string) bazelReport {
	return bazelReport{results: []string{recordedInvocation}, unit: recordedUnit, commit: recordedCommit, project: "ACME", getenv: bazelEnv(endpoint)}
}

func assertRetryResult(t *testing.T, got result, stub *dispatchStub, attempts int, outcome string, exit int) line {
	t.Helper()
	if n := len(stub.requests()); n != attempts || got.code != exit {
		t.Fatalf("exit %d after %d requests, want exit %d after %d requests; stdout:\n%s\nstderr:\n%s", got.code, n, exit, attempts, got.stdout, got.stderr)
	}
	lines := parseLines(t, got.stdout)
	if len(lines) != 1 || lines[0].Outcome != outcome {
		t.Fatalf("stdout = %q, want one line with outcome %q", got.stdout, outcome)
	}
	return lines[0]
}
