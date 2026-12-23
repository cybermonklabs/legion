package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func assertLogLineSafe(t *testing.T, label string, line map[string]any, sideA, sideB string) {
	t.Helper()
	encoded, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(encoded))
	if strings.Contains(lower, strings.ToLower(sideA)) {
		t.Errorf("%s: log line leaked side-a token (sha256=%s)", label, digestSHA256(encoded))
	}
	if strings.Contains(lower, strings.ToLower(sideB)) {
		t.Errorf("%s: log line leaked side-b token (sha256=%s)", label, digestSHA256(encoded))
	}
	if strings.Contains(lower, "%0d") && !strings.Contains(lower, "%0d%0a") {
		t.Errorf("%s: log line holds percent-encoded lone CR (sha256=%s)", label, digestSHA256(encoded))
	}
	for k, v := range line {
		if s, ok := v.(string); ok && stringHoldsLoneCR(s) {
			t.Errorf("%s: log field %q holds raw lone CR (sha256=%s)", label, k, digestSHA256([]byte(s)))
		}
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestALogLineNamesNoLoneCRIdentifier(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))

	linesSince := func(mark int, msg string) []map[string]any {
		var found []map[string]any
		for _, entry := range logtest.JSONLines(t, logs.String()[mark:]) {
			if entry["msg"] == msg {
				found = append(found, entry)
			}
		}
		return found
	}

	// 1. spec_terms.go:337 (unreadApproved: "document" field + UnreadableError "error" text).
	t.Run("spec_terms-unreadApproved", func(t *testing.T) {
		const (
			sideA = "LOGSTAA"
			sideB = "LOGSTBB"
		)
		for _, tc := range []struct {
			name    string
			docName string
			loneCR  bool
		}{
			{"lone-cr", sideA + "\r" + sideB + ".md", true},
			{"ordinary", "UnreadClean.md", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
				approvedIssue := createFormIssue(t, tree.handler, tree.root, "Approved unread "+tc.name,
					"# Spec\n\n:::requirement{#clean}\nDispatch stores each record.\n:::\n")
				verID := uuid.NewString()
				seedExec(t, tree.database, "verification doc", `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, $2, 'ACME', 'verification-md', $3, 'doc', '{"kind":"user","id":"alice"}'::jsonb)
				`, verID, approvedIssue.Key, tc.docName)
				seedExec(t, tree.database, "verification v1", `
					insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Verification\n\n## Terms\n\n- **zephyr**: A gentle wind.\n')
				`, verID)
				approveFormDocument(t, tree.handler, verID)
				storeUnreadableVersion(t, tree.database, verID, 1)

				other := createFormIssue(t, tree.handler, tree.root, "Judged under root "+tc.name,
					"# Spec\n\n:::requirement{#clean-other}\nDispatch reads each record.\n:::\n")
				mark := logs.Len()
				_ = requestFormApproval(t, tree.handler, other.PrimaryArtifactID, nil)

				found := linesSince(mark, "dispatch: the form of The Spec compares no text with an approved version that it cannot read")
				if len(found) == 0 {
					t.Fatalf("spec_terms/%s: expected unreadApproved warn line, got none", tc.name)
				}
				entry := found[0]
				gotDoc, _ := entry["document"].(string)
				if tc.loneCR {
					if gotDoc != heldLoneCRPlaceholder {
						t.Errorf("spec_terms/lone-cr: document mismatch (sha256=%s)", digestSHA256([]byte(gotDoc)))
					}
					assertLogLineSafe(t, "spec_terms/lone-cr", entry, sideA, sideB)
				} else if gotDoc != tc.docName {
					t.Errorf("spec_terms/ordinary: document=%q, want %q", gotDoc, tc.docName)
				}

				// Non-sentinel UnreadableError reaches unreadApproved's error field verbatim (not masked by RefusalClass).
				mark = logs.Len()
				_ = unreadApproved(approvedSpecDocument{id: verID, name: tc.docName, issue: approvedIssue.Key}, 1,
					&specform.UnreadableError{Document: tc.docName, Version: 1, Err: errors.New("corrupt version")}, false)
				direct := linesSince(mark, "dispatch: the form of The Spec compares no text with an approved version that it cannot read")
				if len(direct) != 1 {
					t.Fatalf("spec_terms direct/%s: got %d lines, want 1", tc.name, len(direct))
				}
				gotErr, _ := direct[0]["error"].(string)
				if tc.loneCR {
					if !strings.Contains(gotErr, "read "+heldLoneCRPlaceholder+" version 1:") {
						t.Errorf("spec_terms/lone-cr: UnreadableError missing placeholder (sha256=%s)", digestSHA256([]byte(gotErr)))
					}
					assertLogLineSafe(t, "spec_terms-direct/lone-cr", direct[0], sideA, sideB)
				} else if !strings.Contains(gotErr, "read "+tc.docName+" version 1:") {
					t.Errorf("spec_terms/ordinary: UnreadableError=%q missing %q", gotErr, tc.docName)
				}
			})
		}
	})

	// 2. spec_form.go:731 (read version %d of %s, reaching docs/service.go settlement logs).
	t.Run("spec_form-markdown-read-error", func(t *testing.T) {
		const (
			sideA = "LOGSFAA"
			sideB = "LOGSFBB"
		)
		_, database := newTestHandlerWithStore(t)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		for _, tc := range []struct {
			name    string
			docName string
			loneCR  bool
		}{
			{"lone-cr", sideA + "\r" + sideB + ".md", true},
			{"ordinary", "SettleClean.md", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, err := specFormMarkdown(canceled, database.Pool, model.Artifact{ID: uuid.NewString(), Name: tc.docName}, 1)
				if err == nil {
					t.Fatalf("specFormMarkdown with canceled ctx returned nil")
				}
				mark := logs.Len()
				slog.Warn("dispatch: settle document form gate", "error", docs.LoggedError(err))
				found := linesSince(mark, "dispatch: settle document form gate")
				if len(found) != 1 {
					t.Fatalf("expected 1 logged line, got %d", len(found))
				}
				gotErr, _ := found[0]["error"].(string)
				if tc.loneCR {
					if !strings.Contains(gotErr, "read version 1 of "+heldLoneCRPlaceholder+":") {
						t.Errorf("spec_form/lone-cr: error missing placeholder (sha256=%s)", digestSHA256([]byte(gotErr)))
					}
					assertLogLineSafe(t, "spec_form/lone-cr", found[0], sideA, sideB)
				} else if !strings.Contains(gotErr, "read version 1 of "+tc.docName+":") {
					t.Errorf("spec_form/ordinary: error=%q missing %q", gotErr, tc.docName)
				}
			})
		}
	})

	// 3. delivery.go:809 and 816-817 (configured_job_names, configured_apply_step).
	t.Run("delivery-productionApplies", func(t *testing.T) {
		const (
			sideA = "LOGDLAA"
			sideB = "LOGDLBB"
		)
		for _, tc := range []struct {
			name      string
			jobName   string
			applyStep string
			loneCR    bool
		}{
			{"lone-cr", sideA + "\r" + sideB, "step-" + sideA + "\r" + sideB, true},
			{"ordinary", "prod / apply", "apply-step", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
				now := time.Now().UTC()
				successRun := delivery.DeliveryRunConclusionSuccess
				successJob := delivery.DeliveryJobConclusionSuccess

				// Unmatched job warning (delivery.go:809).
				mark := logs.Len()
				run1 := delivery.DeliveryRun{Repo: "acme/widgets", RunID: 7101, StartedAt: now, Conclusion: &successRun}
				jobs1 := map[int64][]delivery.DeliveryRunJob{
					7101: {{Repo: "acme/widgets", RunID: 7101, Name: "other-job", Conclusion: &successJob, CompletedAt: &now}},
				}
				served.productionApplies(context.Background(), []delivery.DeliveryRun{run1}, jobs1, delivery.Production{
					JobNames: []string{tc.jobName},
				})
				unmatchedLines := linesSince(mark, "dispatch delivery: a successfully concluded run has no job matching the configured production_job_names -- it will never count as a deploy")
				if len(unmatchedLines) != 1 {
					t.Fatalf("delivery unmatched/%s: got %d lines, want 1", tc.name, len(unmatchedLines))
				}
				wantJob := tc.jobName
				if tc.loneCR {
					wantJob = heldLoneCRPlaceholder
					assertLogLineSafe(t, "delivery-unmatched/lone-cr", unmatchedLines[0], sideA, sideB)
				}
				gotJobs, _ := unmatchedLines[0]["configured_job_names"].([]any)
				if len(gotJobs) != 1 || gotJobs[0] != wantJob {
					t.Errorf("delivery unmatched/%s: configured_job_names mismatch (gotLen=%d)", tc.name, len(gotJobs))
				}

				// Missing apply step warning (delivery.go:816-817).
				mark = logs.Len()
				run2 := delivery.DeliveryRun{Repo: "acme/widgets", RunID: 7102, StartedAt: now, Conclusion: &successRun}
				stepName := tc.applyStep
				jobs2 := map[int64][]delivery.DeliveryRunJob{
					7102: {{Repo: "acme/widgets", RunID: 7102, Name: tc.jobName, Conclusion: &successJob, CompletedAt: &now, ApplyStep: &stepName, ApplyStepConclusion: nil}},
				}
				served.productionApplies(context.Background(), []delivery.DeliveryRun{run2}, jobs2, delivery.Production{
					JobNames:  []string{tc.jobName},
					ApplyStep: &stepName,
				})
				stepLines := linesSince(mark, "dispatch delivery: a run's production job succeeded but lists no step named the configured production_apply_step_name -- it will never count as a deploy")
				if len(stepLines) != 1 {
					t.Fatalf("delivery step-missing/%s: got %d lines, want 1", tc.name, len(stepLines))
				}
				wantStep := tc.applyStep
				if tc.loneCR {
					wantStep = heldLoneCRPlaceholder
					assertLogLineSafe(t, "delivery-step/lone-cr", stepLines[0], sideA, sideB)
				}
				if gotStep, _ := stepLines[0]["configured_apply_step"].(string); gotStep != wantStep {
					t.Errorf("delivery step-missing/%s: configured_apply_step mismatch", tc.name)
				}
				gotStepJobs, _ := stepLines[0]["configured_job_names"].([]any)
				if len(gotStepJobs) != 1 || gotStepJobs[0] != wantJob {
					t.Errorf("delivery step-missing/%s: configured_job_names mismatch", tc.name)
				}
			})
		}
	})

	// 4. definitions.go:425 (sendSideQuestion WARN) and 530 (resumeSideQuestion INFO).
	t.Run("definitions-side-question", func(t *testing.T) {
		const (
			sideA = "LOGDFAA"
			sideB = "LOGDFBB"
		)
		for _, tc := range []struct {
			name    string
			session string
			loneCR  bool
		}{
			{"lone-cr", sideA + "\r" + sideB, true},
			{"ordinary", "def-clean-session", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				failStatus := http.StatusInternalServerError
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if failStatus >= 400 {
						w.WriteHeader(failStatus)
						_, _ = w.Write([]byte(`{"error":"listener unavailable"}`))
						return
					}
					WriteJSON(w, http.StatusOK, map[string]any{"event_id": "env-1", "recipient": "ok"})
				}))
				testcleanup.Add(t, listener.Close)
				handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
				issue := createInteractionIssue(t, handler, "LOGD", "Def log issue", "# Spec\n")

				defID := uuid.NewString()
				seedExec(t, database, "definition row", `
					insert into definitions (id, person, artifact_id, words, inputs, definitions, calls, writer, agent_question, question_owed)
					values ($1::uuid, 'alice', $2::uuid, array['store'], array[]::text[], '[]'::jsonb, '[]'::jsonb, $3, 'Why?', true)
				`, defID, issue.PrimaryArtifactID, tc.session)

				// WARN on failed sendSideQuestion (definitions.go:425).
				mark := logs.Len()
				if _, err := served.sendSideQuestion(context.Background(), defID, tc.session, "Why?"); err != nil {
					t.Fatalf("sendSideQuestion failed record: %v", err)
				}
				warnLines := linesSince(mark, "dispatch: send a definition's side question")
				if len(warnLines) != 1 {
					t.Fatalf("definitions warn/%s: got %d lines, want 1", tc.name, len(warnLines))
				}
				wantSession := tc.session
				if tc.loneCR {
					wantSession = heldLoneCRPlaceholder
					assertLogLineSafe(t, "definitions-warn/lone-cr", warnLines[0], sideA, sideB)
				}
				if got, _ := warnLines[0]["session"].(string); got != wantSession {
					t.Errorf("definitions warn/%s: session mismatch", tc.name)
				}

				// INFO on successful resumeSideQuestion (definitions.go:530).
				seedExec(t, database, "re-owe definition", `
					update definitions set writer = $2, agent_question = 'Why again?', question_owed = true where id = $1::uuid
				`, defID, tc.session)
				failStatus = http.StatusOK
				mark = logs.Len()
				if err := served.resumeSideQuestion(context.Background(), defID); err != nil {
					t.Fatalf("resumeSideQuestion: %v", err)
				}
				infoLines := linesSince(mark, "dispatch: sent a definition's side question a process left unsent")
				if len(infoLines) != 1 {
					t.Fatalf("definitions info/%s: got %d lines, want 1", tc.name, len(infoLines))
				}
				if tc.loneCR {
					assertLogLineSafe(t, "definitions-info/lone-cr", infoLines[0], sideA, sideB)
				}
				if got, _ := infoLines[0]["session"].(string); got != wantSession {
					t.Errorf("definitions info/%s: session mismatch", tc.name)
				}
			})
		}
	})

	// 5. Workflow-run diagnostic scope (delivery/github_runs.go:249 -> reconcile log): only the
	// workflow-path slot becomes LoneCRPathWords while the rest of the scope stays unchanged.
	t.Run("workflow-run-diagnostic-scope", func(t *testing.T) {
		const (
			sideA = "LOGWFAA"
			sideB = "LOGWFBB"
		)
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
		fakeGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/repos/acme/widgets/installation":
				WriteJSON(w, http.StatusOK, map[string]any{"id": 77, "app_slug": "dispatch-test", "permissions": map[string]string{"actions": "read"}})
			case r.URL.Path == "/app/installations/77/access_tokens":
				WriteJSON(w, http.StatusCreated, map[string]any{"token": "ghs_test_token", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			}
		}))
		testcleanup.Add(t, fakeGH.Close)
		client, err := githubapp.New(&auth.AppConfig{ID: 7, ClientID: "Iv1.test", PEM: string(pemBytes)}, fakeGH.URL)
		if err != nil {
			t.Fatalf("build githubapp client: %v", err)
		}
		since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		until := since.Add(time.Hour)

		for _, tc := range []struct {
			name   string
			wfPath string
			loneCR bool
		}{
			{"lone-cr", ".github/workflows/" + sideA + "\r" + sideB + ".yml", true},
			{"ordinary", ".github/workflows/deploy.yml", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				listErr := delivery.ListWorkflowRuns(context.Background(), clock.Real(), client,
					"acme", "widgets", tc.wfPath, since, until, 100, nil,
					func(time.Time, []delivery.FetchedRun) error { return nil })
				if listErr == nil {
					t.Fatalf("ListWorkflowRuns/%s returned nil on 404", tc.name)
				}
				mark := logs.Len()
				slog.Error("dispatch delivery: deploy workflow runs", "error", fmt.Errorf("list deploy workflow runs: %w", listErr))
				found := linesSince(mark, "dispatch delivery: deploy workflow runs")
				if len(found) != 1 {
					t.Fatalf("expected 1 reconcile log line, got %d", len(found))
				}
				gotErr, _ := found[0]["error"].(string)
				if tc.loneCR {
					wantPrefix := "list deploy workflow runs: " + heldLoneCRPathPlaceholder + " workflow runs for acme/widgets in [2026-12-01T00:00:00Z, 2026-12-01T01:00:00Z]:"
					if !strings.HasPrefix(gotErr, wantPrefix) {
						t.Errorf("workflow-scope/lone-cr: error does not preserve scope around path placeholder (sha256=%s)", digestSHA256([]byte(gotErr)))
					}
					if strings.Contains(gotErr, heldLoneCRPlaceholder) {
						t.Errorf("workflow-scope/lone-cr: used LoneCRWords instead of LoneCRPathWords")
					}
					assertLogLineSafe(t, "workflow-scope/lone-cr", found[0], sideA, sideB)
				} else {
					wantPrefix := "list deploy workflow runs: " + tc.wfPath + " workflow runs for acme/widgets in [2026-12-01T00:00:00Z, 2026-12-01T01:00:00Z]:"
					if !strings.HasPrefix(gotErr, wantPrefix) {
						t.Errorf("workflow-scope/ordinary: error=%q, want prefix %q", gotErr, wantPrefix)
					}
				}
			})
		}
	})
}
