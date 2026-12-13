//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func init() {
	registerR4Case(r4Case{
		Name:  "github/workflow/all-failures",
		PRow:  "P07",
		DRows: []string{"D14", "D38"},
		Run:   r4NativeCaseGitHubWorkflowAllFailures,
	})
	registerR4Case(r4Case{
		Name:  "github/workflow/backfill",
		PRow:  "P07",
		DRows: []string{"D14"},
		Run:   r4NativeCaseGitHubWorkflowBackfill,
	})
	registerR4Case(r4Case{
		Name:  "github/response/all-contributions",
		PRow:  "P07",
		DRows: []string{"D15", "D38"},
		Run:   r4NativeCaseGitHubResponseAllContributions,
	})
	registerR4Case(r4Case{
		Name:  "github/named-vs-unlisted-shared-error",
		PRow:  "P07",
		DRows: []string{"D14", "D15"},
		Run:   r4NativeCaseGitHubNamedVsUnlisted,
	})
	registerR4Case(r4Case{
		Name:  "github/permanent-jobs/interior-and-split-crlf",
		PRow:  "P08",
		DRows: []string{"D16", "D38"},
		Run:   r4NativeCaseGitHubPermanentJobs,
	})
	registerR4Case(r4Case{
		Name:  "github/pr-unfetchable-unchanged",
		PRow:  "P08",
		DRows: []string{"D16"},
		Run:   r4NativeCaseGitHubPRUnfetchableUnchanged,
	})
}

type r4NativeGitHubStandIn struct {
	URL    string
	mu     sync.Mutex
	custom func(w http.ResponseWriter, r *http.Request) bool
	mints  atomic.Int64
	calls  atomic.Int64
	repo   string
	perms  map[string]string
}

func r4NativeStartGitHubStandIn(t *testing.T, repo string) *r4NativeGitHubStandIn {
	t.Helper()
	gh := &r4NativeGitHubStandIn{
		repo:  repo,
		perms: map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"},
	}
	gh.URL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		gh.calls.Add(1)
		gh.mu.Lock()
		fn := gh.custom
		gh.mu.Unlock()
		if fn != nil && fn(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          1,
				"app_slug":    "r4-native-test",
				"permissions": gh.perms,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+gh.repo:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             11,
				"full_name":      gh.repo,
				"default_branch": "main",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":          1,
				"app_slug":    "r4-native-test",
				"account":     map[string]any{"login": "r4-account"},
				"permissions": gh.perms,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count":  1,
				"repositories": []map[string]any{{"full_name": gh.repo}},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			n := gh.mints.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      fmt.Sprintf("ghs_r4_%d", n),
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
			})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"search": map[string]any{
						"issueCount": 0,
						"pageInfo":   map[string]any{"hasNextPage": false, "endCursor": ""},
						"nodes":      []any{},
					},
				},
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count":   0,
				"workflow_runs": []any{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
	return gh
}

func (gh *r4NativeGitHubStandIn) SetHandler(fn func(w http.ResponseWriter, r *http.Request) bool) {
	gh.mu.Lock()
	gh.custom = fn
	gh.mu.Unlock()
}

func r4NativePutDeliverySettings(t *testing.T, s *identifierRoleStack, deployRepo, deployWF, prWF string) httpAnswer {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"deploy_repo":             deployRepo,
		"deploy_workflow_path":    deployWF,
		"production_job_names":    []string{"prod-apply"},
		"pr_checks_workflow_path": prWF,
		"population_authors":      []string{"alice"},
		"actor":                   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans, _, _ := s.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPut,
		Path:       "/api/v1/settings/delivery",
		Body:       string(body),
		Credential: credPersonalPerson,
		UserAgent:  "r4-put-delivery-settings-" + s.Role,
	})
	return ans
}

func r4NativeCaseGitHubWorkflowAllFailures(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	const (
		repo     = "acme/r4widgets"
		leftTok  = "GHWFAA"
		rightTok = "GHWFBB"
		wfCR     = ".github/workflows/" + leftTok + "\r" + rightTok + ".yml"
		prClean  = ".github/workflows/pr-checks.yml"
	)

	modes := []struct {
		name    string
		handler func(w http.ResponseWriter, r *http.Request) bool
	}{
		{
			name: "404-check-response",
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"workflow not found `+leftTok+`\r`+rightTok+`"}`)
					return true
				}
				return false
			},
		},
		{
			name: "json-decode-error",
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{invalid-json-for-workflow`)
					return true
				}
				return false
			},
		},
		{
			name: "dropped-connection",
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return true
						}
					}
				}
				return false
			},
		},
		{
			name: "echo-502-escaped-path",
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusBadGateway)
					_, _ = io.WriteString(w, "upstream 502 for "+leftTok+"%0D"+rightTok)
					return true
				}
				return false
			},
		},
		{
			name: "response-size-cap",
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{"pad":"`+strings.Repeat("x", 1100*1024)+`"}`)
					return true
				}
				return false
			},
		},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			gh := r4NativeStartGitHubStandIn(t, repo)

			upgradeDB := storetest.Empty(t)
			wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:            "W-d14-" + mode.name,
				Input:           h.Inputs.Warning,
				Rig:             h.Rig,
				DatabaseURL:     upgradeDB,
				CustomGitHubURL: gh.URL,
			})
			putAns := r4NativePutDeliverySettings(t, wEph.Stack, repo, wfCR, prClean)
			if putAns.status != http.StatusOK {
				t.Fatalf("W seed delivery_settings with lone-CR workflow path: status=%d body=%s", putAns.status, string(putAns.body))
			}
			wEph.stop(t)

			gh.SetHandler(mode.handler)
			hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:            "H-d14-" + mode.name,
				Input:           h.Inputs.Head,
				Rig:             h.Rig,
				DatabaseURL:     upgradeDB,
				CustomGitHubURL: gh.URL,
				SkipSeedProject: true,
				ExtraEnv: map[string]string{
					"DISPATCH_TEST_RECONCILE_AT_START":          "1",
					"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
				},
			})
			defer hUp.stop(t)

			var lastErr, cause string
			r4NativeWaitUntil(t, 20*time.Second, "H delivery_settings.last_error populated for "+mode.name, func() bool {
				var le *string
				_ = hUp.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
				if le != nil && *le != "" {
					lastErr = *le
					return true
				}
				return false
			})
			var cPtr *string
			_ = hUp.Stack.Pool.QueryRow(context.Background(),
				`SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
			if cPtr != nil {
				cause = *cPtr
			}

			if !strings.Contains(lastErr, r4NativeLoneCRPathWords) {
				t.Errorf("H %s: delivery_settings.last_error missing LoneCRPathWords", mode.name)
			}
			if strings.Contains(lastErr, leftTok) || strings.Contains(lastErr, rightTok) {
				t.Errorf("H %s: delivery_settings.last_error leaked lone-CR workflow path token", mode.name)
			}
			if cause != "" && (strings.Contains(cause, leftTok) || strings.Contains(cause, rightTok)) {
				t.Errorf("H %s: github_read_attempts.cause leaked lone-CR workflow path token", mode.name)
			}

			setAns, _, setLogs := hUp.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodGet, Path: "/api/v1/settings/delivery",
				Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d14-get-" + mode.name),
			})
			hzAns := doHTTPRequest(t, hUp.Stack.DirectHTTP, http.MethodGet, hUp.Stack.Process.url("/healthz"), "", http.Header{}, "")
			allLogs := append(setLogs, strings.Split(hUp.Stack.Process.Output.String(), "\n")...)
			tokens := []identifierSideTokenPair{{FieldID: "deploy_workflow_path", Left: leftTok, Right: rightTok}}
			if setAns.status != http.StatusOK {
				t.Fatalf("H %s: GET /api/v1/settings/delivery status=%d, want 200", mode.name, setAns.status)
			}
			var settingsRead struct {
				DeployRepo         string   `json:"deploy_repo"`
				DeployWorkflow     string   `json:"deploy_workflow_path"`
				PRChecksWorkflow   string   `json:"pr_checks_workflow_path"`
				ProductionJobNames []string `json:"production_job_names"`
				PopulationAuthors  []string `json:"population_authors"`
				LastError          *string  `json:"last_error"`
			}
			if err := json.Unmarshal(setAns.body, &settingsRead); err != nil {
				t.Fatalf("H %s: decode settings response: %v", mode.name, err)
			}
			if settingsRead.DeployRepo != repo || settingsRead.DeployWorkflow != wfCR || settingsRead.PRChecksWorkflow != prClean {
				t.Errorf("H %s: settings GET altered stored selectors", mode.name)
			}
			if len(settingsRead.ProductionJobNames) != 1 || settingsRead.ProductionJobNames[0] != "prod-apply" ||
				len(settingsRead.PopulationAuthors) != 1 || settingsRead.PopulationAuthors[0] != "alice" {
				t.Errorf("H %s: settings GET altered stored lists", mode.name)
			}
			if settingsRead.LastError == nil || *settingsRead.LastError != lastErr {
				t.Errorf("H %s: settings GET last_error does not match stored delivery_settings.last_error", mode.name)
			}
			r4NativeAssertNoLeakOnH(t, "r4/github/workflow/"+mode.name+"/healthz", hzAns.body, hzAns.header, allLogs, tokens, nil)
			var scope string
			if err := hUp.Stack.Pool.QueryRow(context.Background(),
				`SELECT scope FROM delivery_reconcile_progress WHERE step LIKE '%deploy%' LIMIT 1`).Scan(&scope); err == nil && scope != "" {
				if !strings.Contains(scope, wfCR) {
					t.Errorf("H %s: delivery_reconcile_progress.scope did not retain exact workflow path", mode.name)
				}
			}
		})
	}
}

func r4NativeCaseGitHubWorkflowBackfill(t *testing.T, h *identifierRefusalsHarness) {
	if h.Inputs.Mode != idRefModeComplete {
		return
	}
	const (
		repo     = "acme/r4backfill"
		leftTok  = "GHBFAA"
		rightTok = "GHBFBB"
		wfCR     = ".github/workflows/" + leftTok + "\r" + rightTok + ".yml"
		prClean  = ".github/workflows/pr-checks.yml"
	)

	gh := r4NativeStartGitHubStandIn(t, repo)
	upgradeDB := storetest.Empty(t)
	wEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "W-d14-bf",
		Input:           h.Inputs.Warning,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		CustomGitHubURL: gh.URL,
	})
	if ans := r4NativePutDeliverySettings(t, wEph.Stack, repo, wfCR, prClean); ans.status != http.StatusOK {
		t.Fatalf("W seed backfill delivery_settings status=%d", ans.status)
	}
	wEph.stop(t)

	// Let the regular deploy-workflow runs call succeed (first call), then fail the backfill window (subsequent call).
	var wfCalls atomic.Int64
	gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
			if wfCalls.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"backfill 404 `+leftTok+`\r`+rightTok+`"}`)
			return true
		}
		return false
	})

	hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:            "H-d14-bf",
		Input:           h.Inputs.Head,
		Rig:             h.Rig,
		DatabaseURL:     upgradeDB,
		CustomGitHubURL: gh.URL,
		SkipSeedProject: true,
		ExtraEnv: map[string]string{
			"DISPATCH_TEST_RECONCILE_AT_START":          "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "5m",
		},
	})
	defer hUp.stop(t)

	r4NativeWaitUntil(t, 20*time.Second, "H backfill window warning logged", func() bool {
		return strings.Contains(hUp.Stack.Process.Output.String(), "dispatch delivery: backfill runs: window")
	})

	// Backfill must never write delivery_settings.last_error.
	var lastErr *string
	_ = hUp.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
	if lastErr != nil && *lastErr != "" {
		t.Errorf("H backfill unexpectedly populated delivery_settings.last_error")
	}
	r4NativeAssertNoLeakOnH(t, "r4/github/workflow/backfill", nil, nil, strings.Split(hUp.Stack.Process.Output.String(), "\n"),
		[]identifierSideTokenPair{{FieldID: "deploy_workflow_path", Left: leftTok, Right: rightTok}}, nil)
}

func r4NativeCaseGitHubResponseAllContributions(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4resp"
		deployW = ".github/workflows/deploy.yml"
		prW     = ".github/workflows/pr-checks.yml"
	)

	type contribCase struct {
		name      string
		bodyText  string
		hasLoneCR bool
		setup     func(gh *r4NativeGitHubStandIn, body string)
	}
	splitCRLF := strings.Repeat("a", 511) + "\r\n" + "tail"
	cases := []contribCase{
		{
			name:      "workflow-page-404-lone-cr",
			bodyText:  "WFPAGAA\rWFPAGBB",
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "nonpermanent-jobs-422-lone-cr",
			bodyText:  "JOB422AA\rJOB422BB",
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						now := time.Now().UTC().Format(time.RFC3339)
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"total_count": 1,
							"workflow_runs": []map[string]any{{
								"id": 7001, "head_sha": strings.Repeat("a", 40),
								"html_url": "https://github.com/" + repo + "/actions/runs/7001",
								"status":   "completed", "conclusion": "success",
								"head_branch": "main", "event": "push",
								"created_at": now, "run_started_at": now, "updated_at": now,
								"head_commit": map[string]any{"timestamp": now},
							}},
						})
						return true
					}
					if strings.Contains(r.URL.Path, "/actions/runs/7001/jobs") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-split-crlf-512",
			bodyText:  splitCRLF,
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-rate-limit-429",
			bodyText:  "RL429AA\rRL429BB",
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", time.Now().Add(time.Minute).Unix()))
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-crlf-control",
			bodyText:  "WFCTRLAA\r\nWFCTRLBB",
			hasLoneCR: false,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-literal-backslash-control",
			bodyText:  `WFLITAA\rWFLITBB`,
			hasLoneCR: false,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
	}
	rfc3339RE := regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}(?::|%3A)\d{2}(?::|%3A)\d{2}(?:\.\d+)?Z`)
	bindRunScoped := func(s, baseURL string, start, end time.Time) string {
		out := strings.ReplaceAll(s, baseURL, "http://github-stand-in")
		lo := start.UTC().Add(-29 * 24 * time.Hour)
		hi := end.UTC().Add(time.Minute)
		return rfc3339RE.ReplaceAllStringFunc(out, func(tok string) string {
			norm := strings.ReplaceAll(tok, "%3A", ":")
			if parsed, err := time.Parse(time.RFC3339Nano, norm); err == nil && !parsed.Before(lo) && !parsed.After(hi) {
				return "<ts>"
			}
			return tok
		})
	}

	observe := func(t *testing.T, role string, input identifierRoleInput, tc contribCase) (lastErr, cause string) {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d15-" + tc.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s %s put delivery settings status=%d", role, tc.name, ans.status)
		}
		tc.setup(gh, tc.bodyText)

		r4NativeWaitUntil(t, 20*time.Second, role+" "+tc.name+" last_error populated", func() bool {
			var le *string
			_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
			if le != nil && *le != "" {
				lastErr = *le
				return true
			}
			return false
		})
		var cPtr *string
		_ = eph.Stack.Pool.QueryRow(context.Background(),
			`SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
		if cPtr != nil {
			cause = *cPtr
		}
		end := time.Now()
		return bindRunScoped(lastErr, gh.URL, start, end), bindRunScoped(cause, gh.URL, start, end)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bLastErr, bCause string
			if h.Inputs.Mode == idRefModeComplete {
				bLastErr, bCause = observe(t, "B", h.Inputs.Base, tc)
			}
			hLastErr, hCause := observe(t, "H", h.Inputs.Head, tc)
			if tc.hasLoneCR {
				if r4NativeHoldsLoneCR(hLastErr) {
					t.Errorf("H %s: delivery_settings.last_error still holds raw lone CR", tc.name)
				}
				if hCause != "" && r4NativeHoldsLoneCR(hCause) {
					t.Errorf("H %s: github_read_attempts.cause still holds raw lone CR", tc.name)
				}
				if strings.Contains(hLastErr, r4NativeLoneCRPathWords) {
					t.Errorf("H %s: clean workflow path must keep body text, not LoneCRPathWords", tc.name)
				}
				if bLastErr != "" && r4NativeLoneCRLineFeeds(bLastErr) != hLastErr {
					t.Errorf("H %s: delivery_settings.last_error differs from exact lone-CR-to-LF transform of B", tc.name)
				}
				if bCause != "" && hCause != "" && r4NativeLoneCRLineFeeds(bCause) != hCause {
					t.Errorf("H %s: github_read_attempts.cause differs from exact lone-CR-to-LF transform of B", tc.name)
				}
			} else if bLastErr != "" {
				if hLastErr != bLastErr || hCause != bCause {
					t.Errorf("H %s control changed non-lone-CR GitHub response diagnostic relative to B", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseGitHubNamedVsUnlisted(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4unlisted"
		bodyTxt = "UNLISTAA\rUNLISTBB"
	)

	observeUnlisted := func(role string, input identifierRoleInput) httpAnswer {
		gh := r4NativeStartGitHubStandIn(t, repo)
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/installation") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"`+bodyTxt+`"}`)
				return true
			}
			return false
		})
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d15-unlisted",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
		})
		defer eph.stop(t)
		return r4NativePutDeliverySettings(t, eph.Stack, repo, ".github/workflows/deploy.yml", ".github/workflows/pr-checks.yml")
	}

	var bAns httpAnswer
	if h.Inputs.Mode == idRefModeComplete {
		bAns = observeUnlisted("B", h.Inputs.Base)
	}
	hAns := observeUnlisted("H", h.Inputs.Head)
	if hAns.status < 400 {
		t.Fatalf("H unlisted CheckSource expected error status, got %d", hAns.status)
	}
	if bAns.status != 0 && hAns.status != bAns.status {
		t.Errorf("H unlisted CheckSource status=%d differs from B status=%d", hAns.status, bAns.status)
	}
}

func r4NativeCaseGitHubPermanentJobs(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4permjobs"
		deployW = ".github/workflows/deploy.yml"
		prW     = ".github/workflows/pr-checks.yml"
	)

	type permCase struct {
		name      string
		runID     int64
		bodyText  string
		hasLoneCR bool
	}
	splitCRLF := strings.Repeat("j", 511) + "\r\n" + "tail"
	cases := []permCase{
		{name: "interior-cr", runID: 8101, bodyText: "PERMJOBAA\rPERMJOBBB", hasLoneCR: true},
		{name: "split-crlf-512", runID: 8102, bodyText: splitCRLF, hasLoneCR: true},
		{name: "ordinary", runID: 8103, bodyText: "PERMORDAA-clean-PERMORDBB", hasLoneCR: false},
		{name: "lf", runID: 8104, bodyText: "PERMLFAA\nPERMLFBB", hasLoneCR: false},
		{name: "crlf", runID: 8105, bodyText: "PERMCLAA\r\nPERMCLBB", hasLoneCR: false},
		{name: "literal", runID: 8106, bodyText: `PERMBSAA\rPERMBSBB`, hasLoneCR: false},
	}

	observe := func(t *testing.T, role string, input identifierRoleInput, tc permCase) (reason string, lastErr, cause *string) {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d16-" + tc.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s %s put delivery settings status=%d", role, tc.name, ans.status)
		}

		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "deploy.yml") {
				now := time.Now().UTC().Format(time.RFC3339)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"total_count": 1,
					"workflow_runs": []map[string]any{{
						"id": tc.runID, "head_sha": fmt.Sprintf("%040d", tc.runID),
						"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, tc.runID),
						"status":   "completed", "conclusion": "success",
						"head_branch": "main", "event": "push",
						"created_at": now, "run_started_at": now, "updated_at": now,
						"head_commit": map[string]any{"timestamp": now},
					}},
				})
				return true
			}
			if strings.Contains(r.URL.Path, fmt.Sprintf("/actions/runs/%d/jobs", tc.runID)) {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, tc.bodyText)
				return true
			}
			return false
		})

		r4NativeWaitUntil(t, 20*time.Second, role+" "+tc.name+" delivery_runs.jobs_unfetchable_reason recorded", func() bool {
			var rPtr *string
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT jobs_unfetchable_reason FROM delivery_runs WHERE repo = $1 AND run_id = $2`,
				repo, tc.runID).Scan(&rPtr)
			if err == nil && rPtr != nil && *rPtr != "" {
				reason = *rPtr
				return true
			}
			return false
		})

		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cause)
		return reason, lastErr, cause
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bReason string
			if h.Inputs.Mode == idRefModeComplete {
				bReason, _, _ = observe(t, "B", h.Inputs.Base, tc)
			}
			hReason, hLastErr, hCause := observe(t, "H", h.Inputs.Head, tc)
			if hLastErr != nil && *hLastErr != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate delivery_settings.last_error", tc.name)
			}
			if hCause != nil && *hCause != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate github_read_attempts.cause", tc.name)
			}
			if tc.hasLoneCR {
				if r4NativeHoldsLoneCR(hReason) {
					t.Errorf("H %s: delivery_runs.jobs_unfetchable_reason still holds raw lone CR", tc.name)
				}
				if bReason != "" && r4NativeLoneCRLineFeeds(bReason) != hReason {
					t.Errorf("H %s: delivery_runs.jobs_unfetchable_reason differs from exact lone-CR-to-LF transform of B", tc.name)
				}
			} else if bReason != "" && hReason != bReason {
				t.Errorf("H %s control changed non-lone-CR jobs_unfetchable_reason relative to B", tc.name)
			}
		})
	}
}

func r4NativeCaseGitHubPRUnfetchableUnchanged(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4prunfetch"
		deployW = ".github/workflows/deploy.yml"
		prW     = ".github/workflows/pr-checks.yml"
		prNum   = 9042
	)

	observe := func(role string, input identifierRoleInput) (reason string, apiBody []byte) {
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d16-pr",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s put delivery settings status=%d", role, ans.status)
		}

		// Seed a partial PR row so reconcile's completing fetch hits GET /repos/{repo}/pulls/9042 -> 404.
		if _, err := eph.Stack.Pool.Exec(context.Background(), `
			INSERT INTO delivery_pull_requests (repo, number, title, url, author, partial)
			VALUES ($1, $2, 'Partial PR', $3, 'alice', true)
		`, repo, prNum, fmt.Sprintf("https://github.com/%s/pull/%d", repo, prNum)); err != nil {
			t.Fatalf("%s seed partial delivery_pull_requests row: %v", role, err)
		}

		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", repo, prNum) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"PR gone"}`)
				return true
			}
			return false
		})

		r4NativeWaitUntil(t, 20*time.Second, role+" delivery_pull_requests.unfetchable_reason recorded", func() bool {
			var rPtr *string
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT unfetchable_reason FROM delivery_pull_requests WHERE repo = $1 AND number = $2`,
				repo, prNum).Scan(&rPtr)
			if err == nil && rPtr != nil && *rPtr != "" {
				reason = *rPtr
				return true
			}
			return false
		})

		now := time.Now().UTC()
		from := now.Add(-24 * time.Hour).Format(time.RFC3339)
		to := now.Add(time.Hour).Format(time.RFC3339)
		tlAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", from, to),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d16-pr-tl-" + role),
		})
		return reason, tlAns.body
	}

	var bReason string
	if h.Inputs.Mode == idRefModeComplete {
		bReason, _ = observe("B", h.Inputs.Base)
	}
	hReason, _ := observe("H", h.Inputs.Head)
	if hReason == "" {
		t.Fatalf("H delivery_pull_requests.unfetchable_reason was empty")
	}
	if bReason != "" && hReason != bReason {
		t.Errorf("H delivery_pull_requests.unfetchable_reason=%q differs from B=%q (PR column must stay byte-exact)", hReason, bReason)
	}
}
