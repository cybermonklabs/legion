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
	"unicode/utf8"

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
				"expires_at": time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano),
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

var r4NativeRFC3339RE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}(?::|%3A)\d{2}(?::|%3A)\d{2}(?:\.\d+)?Z`)

func r4NativeBindGitHubRunScoped(s, baseURL string, start, end time.Time) string {
	out := strings.ReplaceAll(s, baseURL, "http://github-stand-in")
	lo := start.UTC().Add(-29 * 24 * time.Hour)
	hi := end.UTC().Add(time.Minute)
	return r4NativeRFC3339RE.ReplaceAllStringFunc(out, func(tok string) string {
		norm := strings.ReplaceAll(tok, "%3A", ":")
		if parsed, err := time.Parse(time.RFC3339Nano, norm); err == nil && !parsed.Before(lo) && !parsed.After(hi) {
			return "<ts>"
		}
		return tok
	})
}

func r4NativeNullableText(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func r4NativeCaseGitHubWorkflowAllFailures(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo     = "acme/r4widgets"
		leftTok  = "GHWFAA"
		rightTok = "GHWFBB"
		wfCR     = ".github/workflows/" + leftTok + "\r" + rightTok + ".yml"
		wfClean  = ".github/workflows/deploy.yml"
		prClean  = ".github/workflows/pr-checks.yml"
	)

	type wfMode struct {
		name           string
		unsafePRChecks bool
		wantCause      bool
		wantBounded    []string
		handler        func(w http.ResponseWriter, r *http.Request) bool
	}
	modes := []wfMode{
		{
			name:        "404-check-response",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords, "404"},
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
			name:        "json-decode-error",
			wantCause:   true,
			wantBounded: []string{r4NativeLoneCRPathWords},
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
			name:        "dropped-connection",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords},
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
			name:        "echo-502-escaped-path",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords, "502"},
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
			name:        "response-size-cap",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords},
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
		{
			name:        "window-result-cap",
			wantCause:   false,
			wantBounded: []string{r4NativeLoneCRPathWords, "1001"},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"total_count":1001,"workflow_runs":[]}`)
					return true
				}
				return false
			},
		},
		{
			name:           "pr-checks-unsafe-path",
			unsafePRChecks: true,
			wantCause:      true,
			wantBounded:    []string{"GET", r4NativeLoneCRPathWords, "404"},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"pr-checks workflow missing `+leftTok+`\r`+rightTok+`"}`)
					return true
				}
				return false
			},
		},
	}

	type wfObs struct {
		lastErr      string
		cause        string
		timelineErr  string
		settingsBody []byte
		healthzAns   httpAnswer
		allLogs      []string
	}

	driveMode := func(t *testing.T, role string, input identifierRoleInput, mode wfMode) wfObs {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d14-" + mode.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, wfClean, prClean); ans.status != http.StatusOK {
			t.Fatalf("%s %s put clean delivery_settings status=%d", role, mode.name, ans.status)
		}
		// Rewrite the stored workflow selector in place so both B and H (and production mode without W) exercise a legacy lone-CR workflow path.
		col := "deploy_workflow_path"
		if mode.unsafePRChecks {
			col = "pr_checks_workflow_path"
		}
		gh.SetHandler(mode.handler)
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE delivery_settings SET `+col+` = $1, last_error = NULL WHERE singleton`, wfCR); err != nil {
			t.Fatalf("%s %s seed lone-CR %s: %v", role, mode.name, col, err)
		}

		var lastErr string
		r4NativeWaitUntil(t, 25*time.Second, role+" delivery_settings.last_error populated for "+mode.name, func() bool {
			var le *string
			_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
			if le != nil && *le != "" {
				lastErr = *le
				return true
			}
			return false
		})

		var cause string
		if mode.wantCause {
			var cPtr *string
			r4NativeWaitUntil(t, 10*time.Second, role+" github_read_attempts.cause populated for "+mode.name, func() bool {
				err := eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
				return err == nil && cPtr != nil && *cPtr != ""
			})
			cause = *cPtr
		}

		setAns, _, setLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/settings/delivery",
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d14-get-" + role + "-" + mode.name),
		})
		if setAns.status != http.StatusOK {
			t.Fatalf("%s %s GET /api/v1/settings/delivery status=%d, want 200", role, mode.name, setAns.status)
		}

		now := time.Now().UTC()
		tlAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", now.Add(-24*time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d14-tl-" + role + "-" + mode.name),
		})
		var tlResp struct {
			Freshness struct {
				LastError *string `json:"last_error"`
			} `json:"freshness"`
		}
		if tlAns.status != http.StatusOK || json.Unmarshal(tlAns.body, &tlResp) != nil || tlResp.Freshness.LastError == nil || *tlResp.Freshness.LastError == "" {
			t.Fatalf("%s %s GET /api/v1/delivery/timeline missing freshness.last_error (status=%d)", role, mode.name, tlAns.status)
		}

		hzAns := doHTTPRequest(t, eph.Stack.DirectHTTP, http.MethodGet, eph.Stack.Process.url("/healthz"), "", http.Header{}, "")
		allLogs := append(setLogs, strings.Split(eph.Stack.Process.Output.String(), "\n")...)
		return wfObs{
			lastErr:      lastErr,
			cause:        cause,
			timelineErr:  *tlResp.Freshness.LastError,
			settingsBody: setAns.body,
			healthzAns:   hzAns,
			allLogs:      allLogs,
		}
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			var bObs wfObs
			if h.Inputs.Mode == idRefModeComplete {
				bObs = driveMode(t, "B", h.Inputs.Base, mode)
				if !strings.Contains(bObs.lastErr, leftTok) && !strings.Contains(bObs.lastErr, rightTok) {
					t.Errorf("B %s: expected baseline last_error to name raw/escaped lone-CR workflow path", mode.name)
				}
			}
			hObs := driveMode(t, "H", h.Inputs.Head, mode)

			for _, wantTok := range mode.wantBounded {
				if !strings.Contains(hObs.lastErr, wantTok) {
					t.Errorf("H %s: delivery_settings.last_error missing bounded view token %q", mode.name, wantTok)
				}
			}
			if strings.Contains(hObs.lastErr, leftTok) || strings.Contains(hObs.lastErr, rightTok) || r4NativeHoldsLoneCR(hObs.lastErr) {
				t.Errorf("H %s: delivery_settings.last_error leaked lone-CR workflow path token", mode.name)
			}
			if hObs.timelineErr != hObs.lastErr {
				t.Errorf("H %s: timeline freshness.last_error does not match delivery_settings.last_error", mode.name)
			}
			if mode.wantCause {
				if strings.Contains(hObs.cause, leftTok) || strings.Contains(hObs.cause, rightTok) || r4NativeHoldsLoneCR(hObs.cause) {
					t.Errorf("H %s: github_read_attempts.cause leaked lone-CR workflow path token", mode.name)
				}
				if !strings.Contains(hObs.cause, r4NativeLoneCRPathWords) {
					t.Errorf("H %s: github_read_attempts.cause missing LoneCRPathWords", mode.name)
				}
			}

			var settingsRead struct {
				DeployRepo         string   `json:"deploy_repo"`
				DeployWorkflow     string   `json:"deploy_workflow_path"`
				PRChecksWorkflow   string   `json:"pr_checks_workflow_path"`
				ProductionJobNames []string `json:"production_job_names"`
				PopulationAuthors  []string `json:"population_authors"`
				LastError          *string  `json:"last_error"`
			}
			if err := json.Unmarshal(hObs.settingsBody, &settingsRead); err != nil {
				t.Fatalf("H %s: decode settings response: %v", mode.name, err)
			}
			wantDeploy, wantPR := wfCR, prClean
			if mode.unsafePRChecks {
				wantDeploy, wantPR = wfClean, wfCR
			}
			if settingsRead.DeployRepo != repo || settingsRead.DeployWorkflow != wantDeploy || settingsRead.PRChecksWorkflow != wantPR {
				t.Errorf("H %s: settings GET altered stored selectors", mode.name)
			}
			if len(settingsRead.ProductionJobNames) != 1 || settingsRead.ProductionJobNames[0] != "prod-apply" ||
				len(settingsRead.PopulationAuthors) != 1 || settingsRead.PopulationAuthors[0] != "alice" {
				t.Errorf("H %s: settings GET altered stored lists", mode.name)
			}
			if settingsRead.LastError == nil || *settingsRead.LastError != hObs.lastErr {
				t.Errorf("H %s: settings GET last_error does not match stored delivery_settings.last_error", mode.name)
			}

			tokens := []identifierSideTokenPair{{FieldID: "workflow_path", Left: leftTok, Right: rightTok}}
			r4NativeAssertNoLeakOnH(t, "r4/github/workflow/"+mode.name+"/healthz", hObs.healthzAns.body, hObs.healthzAns.header, hObs.allLogs, tokens, nil)
		})
	}
}

func r4NativeCaseGitHubWorkflowBackfill(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo     = "acme/r4backfill"
		leftTok  = "GHBFAA"
		rightTok = "GHBFBB"
		wfCR     = ".github/workflows/" + leftTok + "\r" + rightTok + ".yml"
		wfClean  = ".github/workflows/deploy.yml"
		prClean  = ".github/workflows/pr-checks.yml"
	)

	drive := func(t *testing.T, role string, input identifierRoleInput) (warnLine, scope string, allLogs []string) {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, repo)
		var wfCalls atomic.Int64
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d14-bf",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, wfClean, prClean); ans.status != http.StatusOK {
			t.Fatalf("%s backfill put delivery_settings status=%d", role, ans.status)
		}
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
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE delivery_settings SET deploy_workflow_path = $1, last_error = NULL WHERE singleton`, wfCR); err != nil {
			t.Fatalf("%s seed lone-CR deploy_workflow_path for backfill: %v", role, err)
		}

		r4NativeWaitUntil(t, 25*time.Second, role+" backfill window warning logged", func() bool {
			for _, line := range strings.Split(eph.Stack.Process.Output.String(), "\n") {
				if strings.Contains(line, "dispatch delivery: backfill runs: window") {
					warnLine = line
					return true
				}
			}
			return false
		})

		var lastErr *string
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		if lastErr != nil && *lastErr != "" {
			t.Errorf("%s backfill unexpectedly populated delivery_settings.last_error", role)
		}

		r4NativeWaitUntil(t, 10*time.Second, role+" delivery_reconcile_progress.scope recorded", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT scope FROM delivery_reconcile_progress WHERE step LIKE '%deploy%' LIMIT 1`).Scan(&scope)
			return err == nil && scope != ""
		})
		if !strings.Contains(scope, wfCR) {
			t.Errorf("%s backfill delivery_reconcile_progress.scope did not retain exact workflow path", role)
		}
		return warnLine, scope, strings.Split(eph.Stack.Process.Output.String(), "\n")
	}

	if h.Inputs.Mode == idRefModeComplete {
		_, bScope, _ := drive(t, "B", h.Inputs.Base)
		if !strings.Contains(bScope, wfCR) {
			t.Errorf("B backfill delivery_reconcile_progress.scope missing exact workflow path")
		}
	}
	hWarn, _, hLogs := drive(t, "H", h.Inputs.Head)
	if !strings.Contains(hWarn, r4NativeLoneCRPathWords) {
		t.Errorf("H backfill window WARN line missing LoneCRPathWords")
	}
	r4NativeAssertNoLeakOnH(t, "r4/github/workflow/backfill", nil, nil, hLogs,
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
		wantCut   bool
		wantSub   string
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
			name:      "repository-token-500-lone-cr",
			bodyText:  "TOK500AA\rTOK500BB",
			hasLoneCR: true,
			wantSub:   "mint installation token",
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "repeated-502-last-try",
			bodyText:  "R502AA\rR502BB",
			hasLoneCR: true,
			wantSub:   "try=3",
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				var tries atomic.Int64
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						n := tries.Add(1)
						if n > 3 {
							n = 3
						}
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusBadGateway)
						_, _ = io.WriteString(w, fmt.Sprintf("try=%d %s", n, body))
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
			name:      "cause-1024-cut",
			hasLoneCR: true,
			wantCut:   true,
			setup: func(gh *r4NativeGitHubStandIn, _ string) {
				// 10 concluded 4-digit runs (7101..7110) with 420-byte 422 job bodies yield a 5049-byte joined
				// reconcile error: byte 997 (githubreads.Cause 1024-byte cut, 26-byte marker) falls at run 7102
				// body offset 360, and byte 3999 (reconcile.fail 4000-byte cut) falls at run 7108 body offset 368.
				now := time.Now().UTC()
				runs := make([]map[string]any, 0, 10)
				for i := range 10 {
					id := 7101 + i
					runs = append(runs, map[string]any{
						"id":          id,
						"name":        "Deploy",
						"head_sha":    fmt.Sprintf("dddddddddddddddddddddddddddddddddddd%04d", id),
						"head_branch": "main",
						"event":       "push",
						"status":      "completed",
						"conclusion":  "success",
						"html_url":    fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id),
						"created_at":  now.Add(-5 * time.Minute).Format(time.RFC3339),
						"updated_at":  now.Add(-4 * time.Minute).Format(time.RFC3339),
					})
				}
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml/runs") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"total_count":   len(runs),
							"workflow_runs": runs,
						})
						return true
					}
					if strings.Contains(r.URL.Path, "/actions/runs/") && strings.HasSuffix(r.URL.Path, "/jobs") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusUnprocessableEntity)
						switch {
						case strings.Contains(r.URL.Path, "/runs/7102/jobs"):
							_, _ = io.WriteString(w, strings.Repeat("b", 360)+"\r\n"+strings.Repeat("c", 58))
						case strings.Contains(r.URL.Path, "/runs/7108/jobs"):
							_, _ = io.WriteString(w, strings.Repeat("d", 368)+"\r\n"+strings.Repeat("e", 50))
						default:
							_, _ = io.WriteString(w, strings.Repeat("a", 420))
						}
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
						w.Header().Set("X-RateLimit-Reset", "1900000000")
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-mixed-cr-crlf",
			bodyText:  "WFMXAA\rMID\r\nWFMXBB",
			hasLoneCR: true,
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
			name:      "workflow-page-ordinary-control",
			bodyText:  "WFORDAA-clean-WFORDBB",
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
			name:      "workflow-page-lf-control",
			bodyText:  "WFLFAA\nWFLFBB",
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

		r4NativeWaitUntil(t, 25*time.Second, role+" "+tc.name+" last_error populated", func() bool {
			var le *string
			_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
			if le != nil && *le != "" {
				lastErr = *le
				return true
			}
			return false
		})
		var cPtr *string
		r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" github_read_attempts.cause populated", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
			return err == nil && cPtr != nil && *cPtr != ""
		})
		cause = *cPtr
		end := time.Now()
		return r4NativeBindGitHubRunScoped(lastErr, gh.URL, start, end), r4NativeBindGitHubRunScoped(cause, gh.URL, start, end)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wLastErr, wCause, bLastErr, bCause string
			if h.Inputs.Mode == idRefModeComplete {
				wLastErr, wCause = observe(t, "W", h.Inputs.Warning, tc)
				bLastErr, bCause = observe(t, "B", h.Inputs.Base, tc)
			}
			hLastErr, hCause := observe(t, "H", h.Inputs.Head, tc)
			wObs := r4Observation{
				Role: "W",
				Tables: map[string][]r4TableRow{
					"delivery_settings":    {{Key: "singleton=true", Columns: map[string]any{"last_error": wLastErr}}},
					"github_read_attempts": {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": wCause}}},
				},
			}
			if tc.wantSub != "" && !strings.Contains(hLastErr, tc.wantSub) {
				t.Errorf("H %s: delivery_settings.last_error missing expected substring %q", tc.name, tc.wantSub)
			}
			if tc.wantCut {
				if len(hCause) > 1024 || !utf8.ValidString(hCause) || !strings.Contains(hCause, "… (cut from ") {
					t.Errorf("H %s: github_read_attempts.cause failed 1,024-byte UTF-8 cut contract (len=%d valid=%v)", tc.name, len(hCause), utf8.ValidString(hCause))
				}
				if !strings.Contains(hLastErr, "... (truncated from ") {
					t.Errorf("H %s: delivery_settings.last_error missing 4,000-byte truncation marker (len=%d)", tc.name, len(hLastErr))
				}
			}
			if tc.hasLoneCR {
				if r4NativeHoldsLoneCR(hLastErr) {
					t.Errorf("H %s: delivery_settings.last_error still holds raw lone CR", tc.name)
				}
				if r4NativeHoldsLoneCR(hCause) {
					t.Errorf("H %s: github_read_attempts.cause still holds raw lone CR", tc.name)
				}
				if strings.Contains(hLastErr, r4NativeLoneCRPathWords) {
					t.Errorf("H %s: clean workflow path must keep body text, not LoneCRPathWords", tc.name)
				}
				if h.Inputs.Mode == idRefModeComplete {
					bObs := r4Observation{
						Role: "B",
						Tables: map[string][]r4TableRow{
							"delivery_settings":    {{Key: "singleton=true", Columns: map[string]any{"last_error": bLastErr}}},
							"github_read_attempts": {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": bCause}}},
						},
					}
					hObs := r4Observation{
						Role: "H",
						Tables: map[string][]r4TableRow{
							"delivery_settings":    {{Key: "singleton=true", Columns: map[string]any{"last_error": hLastErr}}},
							"github_read_attempts": {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": hCause}}},
						},
					}
					r4NativeAssertCompareTriple(t, "r4/github/response/"+tc.name, &wObs, bObs, hObs,
						r4ComparisonConfig{},
						r4ComparisonConfig{
							Permitted: []r4PermittedTransform{
								{RuleID: "D15", Location: r4TableLocation("delivery_settings", "singleton=true", "last_error"), Kind: r4TransformLoneCRToLF},
								{RuleID: "D15", Location: r4TableLocation("github_read_attempts", "read=delivery_reconcile", "cause"), Kind: r4TransformLoneCRToLF},
							},
						})
				}
			} else if h.Inputs.Mode == idRefModeComplete {
				bObs := r4Observation{
					Role: "B",
					Tables: map[string][]r4TableRow{
						"delivery_settings":    {{Key: "singleton=true", Columns: map[string]any{"last_error": bLastErr}}},
						"github_read_attempts": {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": bCause}}},
					},
				}
				hObs := r4Observation{
					Role: "H",
					Tables: map[string][]r4TableRow{
						"delivery_settings":    {{Key: "singleton=true", Columns: map[string]any{"last_error": hLastErr}}},
						"github_read_attempts": {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": hCause}}},
					},
				}
				r4NativeAssertCompareTriple(t, "r4/github/response/"+tc.name, &wObs, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}

	t.Run("recovered-502-clears-held-note", func(t *testing.T) {
		gh := r4NativeStartGitHubStandIn(t, repo)
		var tries atomic.Int64
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d15-recover",
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)
		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("H recover put delivery settings status=%d", ans.status)
		}
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "deploy.yml") && tries.Add(1) == 1 {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, "transient 502 REC502AA\rREC502BB")
				return true
			}
			return false
		})
		r4NativeWaitUntil(t, 20*time.Second, "H recovered pass advances last_reconcile_at", func() bool {
			var ok bool
			_ = eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT last_reconcile_at IS NOT NULL FROM delivery_settings WHERE singleton`).Scan(&ok)
			return ok
		})
		var lastErr, cause *string
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cause)
		if (lastErr != nil && *lastErr != "") || (cause != nil && *cause != "") {
			t.Errorf("H recovered 502 pass unexpectedly kept last_error or cause")
		}
	})
}

func r4NativeCaseGitHubNamedVsUnlisted(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4unlisted"
		deployW = ".github/workflows/deploy.yml"
		prW     = ".github/workflows/pr-checks.yml"
		bodyTxt = "UNLISTAA\rUNLISTBB"
	)

	type bothObs struct {
		unlistedAns httpAnswer
		unlistedObs identifierObservedAnswer
		namedLast   string
		namedCause  string
	}

	observeBoth := func(t *testing.T, role string, input identifierRoleInput) bothObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		var failInstall atomic.Bool
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if failInstall.Load() && strings.HasSuffix(r.URL.Path, "/installation") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"`+bodyTxt+`"}`)
				return true
			}
			return false
		})
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d15-scope",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
		})
		defer eph.stop(t)

		failInstall.Store(true)
		putBody, _ := json.Marshal(map[string]any{
			"deploy_repo":             repo,
			"deploy_workflow_path":    deployW,
			"production_job_names":    []string{"prod-apply"},
			"pr_checks_workflow_path": prW,
			"population_authors":      []string{"alice"},
			"actor":                   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		unlistedAns, unlistedObs, _ := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v1/settings/delivery", Body: string(putBody),
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d15-unlisted-" + role),
		})

		failInstall.Store(false)
		if okAns := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); okAns.status != http.StatusOK {
			t.Fatalf("%s configure clean settings status=%d", role, okAns.status)
		}
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/access_tokens") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"`+bodyTxt+`"}`)
				return true
			}
			return false
		})
		var lastErr string
		r4NativeWaitUntil(t, 20*time.Second, role+" named consumer last_error", func() bool {
			var le *string
			_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
			if le != nil && *le != "" {
				lastErr = *le
				return true
			}
			return false
		})
		var cPtr *string
		r4NativeWaitUntil(t, 10*time.Second, role+" named consumer cause", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
			return err == nil && cPtr != nil && *cPtr != ""
		})
		end := time.Now()
		return bothObs{
			unlistedAns: unlistedAns,
			unlistedObs: unlistedObs,
			namedLast:   r4NativeBindGitHubRunScoped(lastErr, gh.URL, start, end),
			namedCause:  r4NativeBindGitHubRunScoped(*cPtr, gh.URL, start, end),
		}
	}

	var bOut bothObs
	if h.Inputs.Mode == idRefModeComplete {
		bOut = observeBoth(t, "B", h.Inputs.Base)
	}
	hOut := observeBoth(t, "H", h.Inputs.Head)

	if hOut.unlistedAns.status < 400 {
		t.Fatalf("H unlisted CheckSource expected error status, got %d", hOut.unlistedAns.status)
	}
	if r4NativeHoldsLoneCR(hOut.namedLast) || r4NativeHoldsLoneCR(hOut.namedCause) {
		t.Errorf("H named delivery_reconcile consumer leaked raw lone CR")
	}
	if h.Inputs.Mode == idRefModeComplete {
		if hOut.unlistedAns.status != bOut.unlistedAns.status {
			t.Errorf("H unlisted CheckSource status=%d differs from B=%d", hOut.unlistedAns.status, bOut.unlistedAns.status)
		}
		if r4NativeLoneCRLineFeeds(bOut.namedLast) != hOut.namedLast {
			t.Errorf("H named consumer last_error differs from exact lone-CR-to-LF transform of B")
		}
		if r4NativeLoneCRLineFeeds(bOut.namedCause) != hOut.namedCause {
			t.Errorf("H named consumer cause differs from exact lone-CR-to-LF transform of B")
		}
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
		{name: "mixed-cr-crlf", runID: 8107, bodyText: "PERMMXAA\rMID\r\nPERMMXBB", hasLoneCR: true},
		{name: "split-crlf-512", runID: 8102, bodyText: splitCRLF, hasLoneCR: true},
		{name: "ordinary", runID: 8103, bodyText: "PERMORDAA-clean-PERMORDBB", hasLoneCR: false},
		{name: "lf", runID: 8104, bodyText: "PERMLFAA\nPERMLFBB", hasLoneCR: false},
		{name: "crlf", runID: 8105, bodyText: "PERMCLAA\r\nPERMCLBB", hasLoneCR: false},
		{name: "literal", runID: 8106, bodyText: `PERMBSAA\rPERMBSBB`, hasLoneCR: false},
	}

	observe := func(t *testing.T, role string, input identifierRoleInput, tc permCase) (reason string, lastErr, cause *string, jobCalls int64) {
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

		var jobsHit, wfHit atomic.Int64
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "deploy.yml") {
				wfHit.Add(1)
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
				jobsHit.Add(1)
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

		// Wait for at least one more reconcile pass to confirm the permanent mark stops re-fetching the jobs endpoint.
		firstWF := wfHit.Load()
		r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" second reconcile pass skips marked run", func() bool {
			return wfHit.Load() > firstWF
		})

		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cause)
		return reason, lastErr, cause, jobsHit.Load()
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wReason, bReason string
			var wLastErr, wCause, bLastErr, bCause *string
			var wCalls, bCalls int64
			if h.Inputs.Mode == idRefModeComplete {
				wReason, wLastErr, wCause, wCalls = observe(t, "W", h.Inputs.Warning, tc)
				bReason, bLastErr, bCause, bCalls = observe(t, "B", h.Inputs.Base, tc)
			}
			hReason, hLastErr, hCause, hCalls := observe(t, "H", h.Inputs.Head, tc)
			observation := func(role, reason string, lastErr, cause *string, calls int64) r4Observation {
				return r4Observation{
					Role: role,
					Tables: map[string][]r4TableRow{
						"delivery_runs": {{Key: "run=1", Columns: map[string]any{"jobs_unfetchable_reason": reason}}},
						"nil_return": {{Key: "read=delivery_reconcile", Columns: map[string]any{
							"last_error": r4NativeNullableText(lastErr), "cause": r4NativeNullableText(cause),
						}}},
					},
					Probes: map[string]int64{"jobs_requests": calls},
				}
			}
			wObs := observation("W", wReason, wLastErr, wCause, wCalls)
			bObs := observation("B", bReason, bLastErr, bCause, bCalls)
			hObs := observation("H", hReason, hLastErr, hCause, hCalls)
			if hLastErr != nil && *hLastErr != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate delivery_settings.last_error", tc.name)
			}
			if hCause != nil && *hCause != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate github_read_attempts.cause", tc.name)
			}
			if hCalls != 1 {
				t.Errorf("H %s: permanent 404 run jobs endpoint called %d times, want 1 (skipped on later pass)", tc.name, hCalls)
			}
			if h.Inputs.Mode == idRefModeComplete && hCalls != bCalls {
				t.Errorf("H %s: jobs call count=%d differs from B=%d", tc.name, hCalls, bCalls)
			}
			if tc.hasLoneCR {
				if r4NativeHoldsLoneCR(hReason) {
					t.Errorf("H %s: delivery_runs.jobs_unfetchable_reason still holds raw lone CR", tc.name)
				}
				if h.Inputs.Mode == idRefModeComplete {
					r4NativeAssertCompareTriple(t, "r4/github/permanent-jobs/"+tc.name, &wObs, bObs, hObs,
						r4ComparisonConfig{},
						r4ComparisonConfig{
							Permitted: []r4PermittedTransform{
								{RuleID: "D16", Location: r4TableLocation("delivery_runs", "run=1", "jobs_unfetchable_reason"), Kind: r4TransformLoneCRToLF},
							},
						})
				}
			} else if h.Inputs.Mode == idRefModeComplete {
				r4NativeAssertCompareTriple(t, "r4/github/permanent-jobs/"+tc.name, &wObs, bObs, hObs,
					r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}
}

func r4NativeCaseGitHubPRUnfetchableUnchanged(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo        = "acme/r4prunfetch"
		deletedRepo = "acme/r4deletedrepo"
		deployW     = ".github/workflows/deploy.yml"
		prW         = ".github/workflows/pr-checks.yml"
		prNum404    = 9042
		prNumNoInst = 9043
	)

	type prUnfObs struct {
		reason404      string
		reasonNoInst   string
		apiReason404   string
		apiReasonNoIns string
	}

	observe := func(t *testing.T, role string, input identifierRoleInput) prUnfObs {
		t.Helper()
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

		if _, err := eph.Stack.Pool.Exec(context.Background(), `
			INSERT INTO delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
			VALUES
				($1, $2, 'Partial PR 404', $3, 'alice', now() - interval '1 hour', now() - interval '30 minutes', true),
				($4, $5, 'Partial PR deleted repo', $6, 'alice', now() - interval '1 hour', now() - interval '30 minutes', true)
		`, repo, prNum404, fmt.Sprintf("https://github.com/%s/pull/%d", repo, prNum404),
			deletedRepo, prNumNoInst, fmt.Sprintf("https://github.com/%s/pull/%d", deletedRepo, prNumNoInst)); err != nil {
			t.Fatalf("%s seed partial delivery_pull_requests rows: %v", role, err)
		}

		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", repo, prNum404) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"PR gone"}`)
				return true
			}
			if r.URL.Path == "/repos/"+deletedRepo+"/installation" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return true
			}
			return false
		})

		var out prUnfObs
		r4NativeWaitUntil(t, 20*time.Second, role+" both delivery_pull_requests.unfetchable_reason rows recorded", func() bool {
			var r1, r2 *string
			err1 := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT unfetchable_reason FROM delivery_pull_requests WHERE repo = $1 AND number = $2`,
				repo, prNum404).Scan(&r1)
			err2 := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT unfetchable_reason FROM delivery_pull_requests WHERE repo = $1 AND number = $2`,
				deletedRepo, prNumNoInst).Scan(&r2)
			if err1 == nil && err2 == nil && r1 != nil && *r1 != "" && r2 != nil && *r2 != "" {
				out.reason404 = *r1
				out.reasonNoInst = *r2
				return true
			}
			return false
		})

		now := time.Now().UTC()
		tlAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", now.Add(-24*time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d16-pr-tl-" + role),
		})
		if tlAns.status != http.StatusOK {
			t.Fatalf("%s GET /api/v1/delivery/timeline status=%d", role, tlAns.status)
		}
		var tlResp struct {
			PRs []struct {
				Repo              string  `json:"repo"`
				Number            int     `json:"number"`
				UnfetchableReason *string `json:"unfetchable_reason"`
			} `json:"prs"`
		}
		if err := json.Unmarshal(tlAns.body, &tlResp); err != nil {
			t.Fatalf("%s decode timeline response: %v", role, err)
		}
		for _, pr := range tlResp.PRs {
			if pr.Repo == repo && pr.Number == prNum404 && pr.UnfetchableReason != nil {
				out.apiReason404 = *pr.UnfetchableReason
			}
			if pr.Repo == deletedRepo && pr.Number == prNumNoInst && pr.UnfetchableReason != nil {
				out.apiReasonNoIns = *pr.UnfetchableReason
			}
		}
		if out.apiReason404 == "" || out.apiReasonNoIns == "" {
			t.Fatalf("%s timeline missing unfetchable_reason for seeded PRs (404=%q noInst=%q)", role, out.apiReason404, out.apiReasonNoIns)
		}
		return out
	}

	var wOut, bOut prUnfObs
	if h.Inputs.Mode == idRefModeComplete {
		wOut = observe(t, "W", h.Inputs.Warning)
		bOut = observe(t, "B", h.Inputs.Base)
	}
	hOut := observe(t, "H", h.Inputs.Head)
	if hOut.reason404 == "" || hOut.reasonNoInst == "" {
		t.Fatalf("H delivery_pull_requests.unfetchable_reason empty")
	}
	if hOut.apiReason404 != hOut.reason404 || hOut.apiReasonNoIns != hOut.reasonNoInst {
		t.Errorf("H timeline API UnfetchableReason did not match stored delivery_pull_requests.unfetchable_reason")
	}
	if h.Inputs.Mode == idRefModeComplete {
		wObs := r4Observation{
			Role: "W",
			Tables: map[string][]r4TableRow{
				"delivery_pull_requests": {
					{Key: "pr=404", Columns: map[string]any{"db_reason": wOut.reason404, "api_reason": wOut.apiReason404}},
					{Key: "pr=no_inst", Columns: map[string]any{"db_reason": wOut.reasonNoInst, "api_reason": wOut.apiReasonNoIns}},
				},
			},
		}
		r4NativeAssertCompareTriple(t, "r4/github/pr-unfetchable-unchanged", &wObs,
			r4Observation{
				Role: "B",
				Tables: map[string][]r4TableRow{
					"delivery_pull_requests": {
						{Key: "pr=404", Columns: map[string]any{"db_reason": bOut.reason404, "api_reason": bOut.apiReason404}},
						{Key: "pr=no_inst", Columns: map[string]any{"db_reason": bOut.reasonNoInst, "api_reason": bOut.apiReasonNoIns}},
					},
				},
			},
			r4Observation{
				Role: "H",
				Tables: map[string][]r4TableRow{
					"delivery_pull_requests": {
						{Key: "pr=404", Columns: map[string]any{"db_reason": hOut.reason404, "api_reason": hOut.apiReason404}},
						{Key: "pr=no_inst", Columns: map[string]any{"db_reason": hOut.reasonNoInst, "api_reason": hOut.apiReasonNoIns}},
					},
				},
			},
			r4ComparisonConfig{}, r4ComparisonConfig{})
	}
}
