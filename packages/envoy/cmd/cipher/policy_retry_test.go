package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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

// If this test fails because it is brittle, delete it.
func TestPolicyStaleAgentGrantRecoversAfter130Seconds(t *testing.T) {
	for _, tc := range []struct{ name, stalePath, replaces string }{
		{"/v1/requests", "/v1/requests", ""},
		{"/v1/grants/grant/values", "/v1/grants/grant/values", ""},
		{"renewal", "/v1/requests", "previous-grant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const broker = "https://broker.example.test"
				key, err := proof.NewKey()
				if err != nil {
					t.Fatal(err)
				}
				signer := &fileSigner{key: key, enrollmentID: testEnrollmentID}
				var began time.Time
				proofs := map[string]bool{}
				c := newClient(cipheraddr.New(broker))
				c.http.Transport = policyRetryBroker(func(w http.ResponseWriter, r *http.Request) {
					signed := r.Header.Get("Proof")
					if signed == "" || proofs[signed] {
						t.Fatal("missing or repeated session proof")
					}
					proofs[signed] = true
					if r.URL.Path == "/v1/requests" {
						var body createRequestBody
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Fatal(err)
						}
						if body.Replaces != tc.replaces {
							t.Errorf("request predecessor = %q, want %q", body.Replaces, tc.replaces)
						}
						if _, err := record.VerifyRequestObject(body.Request, broker, time.Minute, time.Now()); err != nil {
							t.Fatalf("broker refused the request object's signature or age: %v", err)
						}
					}
					if r.URL.Path == tc.stalePath {
						if began.IsZero() {
							began = time.Now()
						}
						if time.Since(began) < 130*time.Second {
							w.WriteHeader(http.StatusServiceUnavailable)
							fmt.Fprint(w, `{"code":"POLICY_STALE","error":"policy behind"}`)
							return
						}
					}
					if r.URL.Path == "/v1/requests" {
						fmt.Fprint(w, `{"request_id":"request","state":"granted","grant_id":"grant"}`)
					} else {
						fmt.Fprint(w, `{"airlock":{"proxy_password":"fixture-pass","names":{"PROFILE":{"value":"fixture-placeholder"}}}}`)
					}
				})
				var request RequestResult
				if tc.replaces == "" {
					request, _, err = c.CreateRequest(t.Context(), signer, []string{"PROFILE"}, "test a broker rollout", nil, "", nil)
				} else {
					request, _, err = c.createRequest(t.Context(), signer, []string{"PROFILE"}, "test a broker rollout", nil, "", nil, createRequestBody{Replaces: tc.replaces})
				}
				if err != nil || request.GrantID == nil {
					t.Fatalf("create during a 130 s rollout: %v, want a grant", err)
				}
				values, err := c.GrantValues(t.Context(), signer, *request.GrantID, releaseCall{})
				if err != nil || values.Airlock == nil || values.Airlock.Names["PROFILE"].Value != "fixture-placeholder" {
					t.Fatalf("release during a 130 s rollout: %v, want the placeholder", err)
				}
				if elapsed := time.Since(began); elapsed < 130*time.Second || elapsed >= 180*time.Second {
					t.Fatalf("grant recovered after %s, want 130–180 s", elapsed)
				}
			})
		})
	}
}

func TestPolicyStaleAgentCommandRunsItsChild(t *testing.T) {
	t.Parallel()
	binary := buildStampedAgentSecrets(t)
	key := newProofKey(t)
	var creates, releases atomic.Int32
	var broker *httptest.Server
	broker = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.UserAgent(); got != "legion-cipher/9.9.9" {
			t.Errorf("%s %s User-Agent = %q, want legion-cipher/9.9.9", r.Method, r.URL.Path, got)
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/settings" {
			fmt.Fprint(w, `{"store":"memory"}`)
			return
		}
		if err := key.verify(r, broker.URL); err != nil {
			t.Errorf("broker could not verify session proof: %v", err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var count *atomic.Int32
		var response string
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/requests":
			count = &creates
			response = `{"request_id":"request","state":"granted","grant_id":"grant"}`
		case "POST /v1/grants/grant/values":
			count = &releases
			response = `{"values":{"PROFILE":"fixture-value"}}`
		default:
			t.Errorf("unexpected broker call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if count.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			response = `{"code":"POLICY_STALE","error":"policy behind"}`
		}
		fmt.Fprint(w, response)
	}))
	broker.Start()
	t.Cleanup(broker.Close)
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, key.keyDir, nil,
		"PROFILE", "--", "sh", "-c", `test "$PROFILE" = fixture-value && echo ran`)
	if exit != 0 || strings.TrimSpace(stdout) != "ran" {
		t.Fatalf("agent-secrets exited %d, stdout %q, stderr %q; want the child to run", exit, stdout, stderr)
	}
	if creates.Load() != 2 || releases.Load() != 2 || strings.Count(stderr, "retrying after HTTP 503 POLICY_STALE") != 2 {
		t.Fatalf("expected one retry and one log per operation, got %d creates, %d releases, stderr %q", creates.Load(), releases.Load(), stderr)
	}
}

func TestAgentCommandPrintsAccountTokenConflictAndExitsOne(t *testing.T) {
	t.Parallel()
	binary := buildStampedAgentSecrets(t)
	key := newProofKey(t)
	var releases atomic.Int32
	expiry := time.Now().UTC().Add(20 * time.Minute).Format(time.RFC3339)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/settings":
			fmt.Fprint(w, `{"store":"memory"}`)
		case "POST /v1/requests":
			fmt.Fprint(w, `{"request_id":"request","state":"granted","grant_id":"grant"}`)
		case "POST /v1/grants/grant/values":
			releases.Add(1)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code": "ACCOUNT_TOKEN_LIVE", "error": "a token for this Google service account is live until " + expiry,
			})
		default:
			t.Errorf("unexpected broker call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(broker.Close)
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, key.keyDir, nil, "PROFILE", "--", "sh", "-c", "echo ran")
	if exit != 1 || stdout != "" || !strings.Contains(stderr, "ACCOUNT_TOKEN_LIVE") || !strings.Contains(stderr, expiry) || releases.Load() != 1 {
		t.Fatalf("agent-secrets exited %d, stdout %q, stderr %q, release calls %d; want exit 1, the conflict and no child or retry", exit, stdout, stderr, releases.Load())
	}
}

// A probe that must see each refusal runs with a budget of 0: one POLICY_STALE ends the command, with an
// exit status no other end has, and the broker is not asked again. Any other refusal keeps exit 1.
func TestPolicyStaleEndsTheCommandAtOnceWithoutABudget(t *testing.T) {
	t.Parallel()
	binary := buildStampedAgentSecrets(t)
	run := []string{"PROFILE", "--", "sh", "-c", "echo ran"}
	for _, tc := range []struct {
		name, refused, code string
		args                []string
		creates, releases   int32
		exit                int
	}{
		{"the request form", "/v1/requests", "POLICY_STALE", []string{"request", "PROFILE"}, 1, 0, exitPolicyStale},
		{"the run form's request", "/v1/requests", "POLICY_STALE", run, 1, 0, exitPolicyStale},
		{"the run form's release", "/v1/grants/grant/values", "POLICY_STALE", run, 1, 1, exitPolicyStale},
		{"another refusal of the request", "/v1/requests", "REQUEST_ENDED", run, 1, 0, 1},
		{"another refusal of the release", "/v1/grants/grant/values", "REQUEST_ENDED", run, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := newProofKey(t)
			var creates, releases atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var response string
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/settings":
					fmt.Fprint(w, `{"store":"memory"}`)
					return
				case "POST /v1/requests":
					creates.Add(1)
					response = `{"request_id":"request","state":"granted","grant_id":"grant"}`
				case "POST /v1/grants/grant/values":
					releases.Add(1)
					response = `{"values":{"PROFILE":"fixture-value"}}`
				default:
					t.Errorf("unexpected broker call %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.URL.Path == tc.refused {
					w.WriteHeader(http.StatusServiceUnavailable)
					response = fmt.Sprintf(`{"code":%q,"error":"fixture refusal"}`, tc.code)
				}
				fmt.Fprint(w, response)
			}))
			t.Cleanup(broker.Close)
			stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, key.keyDir,
				[]string{"CIPHER_POLICY_STALE_RETRY_BUDGET=0"}, tc.args...)
			if exit != tc.exit || stdout != "" {
				t.Errorf("agent-secrets exited %d, stdout %q, stderr %q; want exit %d and nothing run", exit, stdout, stderr, tc.exit)
			}
			if creates.Load() != tc.creates || releases.Load() != tc.releases || strings.Contains(stderr, "retrying after") {
				t.Errorf("got %d creates and %d releases, want %d and %d with no retry; stderr %q", creates.Load(), releases.Load(), tc.creates, tc.releases, stderr)
			}
		})
	}
}
