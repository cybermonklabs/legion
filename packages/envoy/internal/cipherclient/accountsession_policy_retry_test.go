package cipherclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

type policyRetryBroker http.HandlerFunc

func (b policyRetryBroker) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	w := httptest.NewRecorder()
	b(w, req)
	return w.Result(), nil
}

func TestPolicyStaleAccountGrant(t *testing.T) {
	// Not parallel: the budget cases set the process environment with t.Setenv.
	for _, row := range []struct {
		name, path     string
		status         int
		code           string
		ready, timeout time.Duration
		retryAfter     string
		wantError      string
		budget         string
	}{
		{"create recovers", "/v1/requests", 503, "POLICY_STALE", 130 * time.Second, 0, "75", "", "3m"},
		{"release recovers", "/v1/grants/grant/values", 503, "POLICY_STALE", 130 * time.Second, 0, "date", "", "3m"},
		{"budget exhausted", "/v1/requests", 503, "POLICY_STALE", 300 * time.Second, 0, "", "policy-stale retry budget", "3m"},
		{"caller deadline", "/v1/requests", 503, "POLICY_STALE", 300 * time.Second, 2 * time.Second, "", "context deadline exceeded", "3m"},
		{"different 503", "/v1/requests", 503, "REQUEST_ENDED", 300 * time.Second, 0, "1", "REQUEST_ENDED", "3m"},
		{"different status", "/v1/requests", 400, "POLICY_STALE", 300 * time.Second, 0, "1", "HTTP 400", "3m"},
		{"create without a budget", "/v1/requests", 503, "POLICY_STALE", 130 * time.Second, 0, "75", "POLICY_STALE", "0"},
		{"release without a budget", "/v1/grants/grant/values", 503, "POLICY_STALE", 130 * time.Second, 0, "", "POLICY_STALE", "0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("CIPHER_POLICY_STALE_RETRY_BUDGET", row.budget)
			synctest.Test(t, func(t *testing.T) {
				const broker = "https://broker.example.test"
				var attempts []time.Duration
				var began time.Time
				var logs bytes.Buffer
				proofs := map[string]bool{}
				transport := policyRetryBroker(func(w http.ResponseWriter, r *http.Request) {
					signed := r.Header.Get("Proof")
					require.NotEmpty(t, signed)
					require.False(t, proofs[signed], "each attempt must carry a fresh proof")
					proofs[signed] = true
					if r.URL.Path == "/v1/requests" {
						var body struct{ Request string }
						require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
						_, err := record.VerifyRequestObject(body.Request, broker, time.Minute, time.Now())
						require.NoError(t, err, "each attempt must carry a current request object")
					}
					if r.URL.Path == row.path {
						if began.IsZero() {
							began = time.Now()
						}
						attempts = append(attempts, time.Since(began))
						if time.Since(began) < row.ready {
							retryAfter := row.retryAfter
							if retryAfter == "date" {
								retryAfter = time.Now().Add(75 * time.Second).UTC().Format(http.TimeFormat)
							}
							if retryAfter != "" {
								w.Header().Set("Retry-After", retryAfter)
							}
							w.WriteHeader(row.status)
							fmt.Fprintf(w, `{"code":%q,"error":"fixture refusal"}`, row.code)
							return
						}
					}
					if r.URL.Path == "/v1/requests" {
						fmt.Fprint(w, `{"request_id":"request","state":"granted","grant_id":"grant"}`)
					} else {
						require.Equal(t, "/v1/grants/grant/values", r.URL.Path)
						fmt.Fprint(w, `{"airlock":{"proxy_password":"fixture-pass","names":{"PROFILE":{"value":"fixture-placeholder"}}}}`)
					}
				})
				session, err := NewAccountSession(AccountSessionConfig{
					Broker: cipheraddr.New(broker), Account: sessionAccount, Session: "session", Reason: "test rollout",
					HTTP: &http.Client{Transport: transport}, Log: slog.New(slog.NewTextHandler(&logs, nil)),
				})
				require.NoError(t, err)
				key, err := proof.NewKey()
				require.NoError(t, err)
				session.current = &accountSession{key: key, enrollment: "fixture", renewAt: time.Now().Add(time.Hour)}
				ctx := t.Context()
				if row.timeout != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, row.timeout)
					defer cancel()
				}
				release, err := session.AirlockGrant(ctx, "PROFILE")
				require.Equal(t, row.budget == "0", errors.Is(err, ErrPolicyStaleNotRetried), "only a refusal nothing asks again names itself so: %v", err)
				switch {
				case row.wantError == "":
					require.NoError(t, err)
					require.Equal(t, "fixture-placeholder", release.Placeholder)
					require.Equal(t, []time.Duration{0, 75 * time.Second, 150 * time.Second}, attempts)
				case row.timeout != 0:
					require.ErrorIs(t, err, context.DeadlineExceeded)
					require.LessOrEqual(t, time.Since(began), row.timeout)
				case row.budget != "0" && row.code == "POLICY_STALE" && row.status == http.StatusServiceUnavailable:
					require.ErrorContains(t, err, row.wantError)
					require.ErrorContains(t, err, row.code)
					require.Greater(t, time.Since(began), 160*time.Second)
					require.LessOrEqual(t, time.Since(began), 180*time.Second)
				default:
					require.ErrorContains(t, err, row.wantError)
					require.Equal(t, []time.Duration{0}, attempts)
				}
				require.Equal(t, len(attempts)-1, strings.Count(logs.String(), "retrying after HTTP 503 POLICY_STALE"), "one log per retry sent")
			})
		})
	}
}
