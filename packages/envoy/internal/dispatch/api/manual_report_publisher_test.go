package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

type reportPublisherWorkflow struct {
	Jobs map[string]struct {
		Steps []struct {
			ID   string
			Uses string
			With map[string]string
			Env  map[string]string
		}
	}
}

func TestAManualRunsReportIsTakenOnlyWithItsEventFields(t *testing.T) {
	location := os.Getenv("TEST_REPORT_PUBLISHER")
	if location == "" {
		t.Fatal("use //packages/envoy/internal/dispatch/api:api_test_report_publisher_test to supply the reporter binary")
	}
	publisher := testcheckout.Runfile(location)
	manifest, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/test-report.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow reportPublisherWorkflow
	if err := yaml.Unmarshal(manifest, &workflow); err != nil {
		t.Fatal(err)
	}
	var name, path, selector string
	for _, step := range workflow.Jobs["report"].Steps {
		if step.ID == "event-fields" && strings.HasPrefix(step.Uses, "actions/upload-artifact@") {
			name, path = step.With["name"], step.With["path"]
		}
		if commit := step.Env["TESTED_COMMIT"]; commit != "" {
			selector = commit
		}
	}
	if name == "" || path == "" {
		t.Fatal("the reusable workflow has no manual event-fields upload")
	}
	for _, row := range []struct {
		name, requested, checkout string
		artifactAttempt, status   int
	}{
		{"this attempt's artifact", testReportMerge, testReportMerge, 2, 201},
		{"empty input uses the run commit", "", testReportHead, 2, 201},
		{"checkout mismatch", testReportHead, testReportMerge, 2, 403},
		{"only the earlier attempt's artifact", testReportMerge, testReportMerge, 1, 503},
		{"no artifact", testReportMerge, testReportMerge, 0, 503},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			expected := manualPublisherCommit(t, selector, row.requested)
			var artifact []byte
			var artifactName string
			if row.artifactAttempt != 0 {
				attemptDir := filepath.Join(root, strconv.Itoa(row.artifactAttempt))
				if refused := prepareManualPublisher(t, publisher, attemptDir, row.artifactAttempt, row.checkout, expected); refused {
					if row.status != 403 {
						t.Fatal("publisher refused a matching checkout")
					}
					return
				}
				artifactName = strings.ReplaceAll(name, "${{ github.run_attempt }}", strconv.Itoa(row.artifactAttempt))
				artifact = manualPublisherArchive(t, strings.ReplaceAll(path, "${{ runner.temp }}", attemptDir))
			}
			attemptDir := filepath.Join(root, "2")
			if row.artifactAttempt != 2 && prepareManualPublisher(t, publisher, attemptDir, 2, row.checkout, expected) {
				t.Fatal("publisher refused a matching second attempt")
			}
			want := row.status
			got, stored, storedCommit, storedMode, senderFailed, output := deliverManualPublisher(t, publisher, attemptDir, artifactName, artifact)
			if got != want {
				t.Fatalf("report route answered %d, want %d: %s", got, want, output)
			}
			switch want {
			case 201:
				if senderFailed || stored != 1 || storedCommit != row.checkout || storedMode != "full" {
					t.Fatalf("expected one stored full report at %s, got %d at %s (%s): %s", row.checkout, stored, storedCommit, storedMode, output)
				}
			case 403:
				if !senderFailed || stored != 0 || !strings.Contains(output, "COMMIT_NOT_THE_RUNS") {
					t.Fatalf("Dispatch did not independently refuse the checkout mismatch: %d stored: %s", stored, output)
				}
				t.Fatal("publisher did not refuse the checkout mismatch; Dispatch independently returned HTTP 403 COMMIT_NOT_THE_RUNS")
			case 503:
				if !senderFailed || stored != 0 {
					t.Fatalf("503 left %d reports: %s", stored, output)
				}
				if _, err := os.Stat(filepath.Join(attemptDir, "test-report", "report.json")); err != nil {
					t.Fatalf("failed delivery did not retain its report: %v", err)
				}
			}
		})
	}
}

func prepareManualPublisher(t *testing.T, binary, dir string, attempt int, checkout, expected string) (mismatch bool) {
	t.Helper()
	input := filepath.Join(dir, "input")
	output := filepath.Join(dir, "test-report")
	if err := os.MkdirAll(input, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"meta.json":     fmt.Sprintf(`{"run_id":78,"run_attempt":%d,"commit":%q}`, attempt, checkout),
		"inventory.xml": `<query version="2"/>`, "bep.json": "",
	} {
		if err := os.WriteFile(filepath.Join(input, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), binary, "tests", "prepare", "--input-dir", input,
		"--output-dir", output, "--commit", expected, "--mode", "full")
	cmd.Env = append(os.Environ(), "GITHUB_REPOSITORY=acme/widgets", "GITHUB_RUN_ID=78",
		"GITHUB_RUN_ATTEMPT="+strconv.Itoa(attempt), "GITHUB_EVENT_NAME=workflow_dispatch",
		"GITHUB_REF=refs/heads/main", "GITHUB_SHA="+testReportHead)
	if got, err := cmd.CombinedOutput(); err != nil {
		if checkout == expected || !strings.Contains(string(got), "checkout "+checkout+", requested "+expected) {
			t.Fatalf("prepare: %v\n%s", err, got)
		}
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Fatalf("mismatched checkout wrote prepared output: %v", err)
		}
		return true
	}
	return false
}

func manualPublisherCommit(t *testing.T, expression, input string) string {
	t.Helper()
	body, wrapped := strings.CutPrefix(expression, "${{")
	body, closed := strings.CutSuffix(body, "}}")
	if !wrapped || !closed {
		t.Fatalf("TESTED_COMMIT is not a workflow expression: %q", expression)
	}
	for _, term := range strings.Split(body, "||") {
		switch strings.TrimSpace(term) {
		case "github.event.inputs.commit":
			if input != "" {
				return input
			}
		case "github.event.pull_request.head.sha":
			// A workflow_dispatch event has no pull request head.
		case "github.sha":
			return testReportHead
		default:
			t.Fatalf("unknown TESTED_COMMIT clause: %q", term)
		}
	}
	t.Fatal("TESTED_COMMIT did not resolve to a commit")
	return ""
}

func manualPublisherArchive(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil // The upload cannot publish a missing file (F14).
	}
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	zipper := zip.NewWriter(&archive)
	entry, err := zipper.Create(filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zipper.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func deliverManualPublisher(t *testing.T, binary, dir, name string, artifact []byte) (status, stored int, commit, mode string, failed bool, log string) {
	t.Helper()
	github := &testReportGitHub{}
	routes := github.mux(t)
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/78/artifacts":
			if len(artifact) == 0 || (r.URL.Query().Get("name") != "" && r.URL.Query().Get("name") != name) {
				fmt.Fprintln(w, `{"total_count":0,"artifacts":[]}`)
				return
			}
			fmt.Fprintf(w, `{"total_count":1,"artifacts":[{"id":91,"name":%q,"size_in_bytes":%d,"digest":"sha256:%x","workflow_run":{"id":78}}]}`, name, len(artifact), sha256.Sum256(artifact))
		case "/storage/91":
			_, _ = w.Write(artifact)
		default:
			routes.ServeHTTP(w, r)
		}
	}})
	broker := newBrokerTokenRigOn(t, testServerOptions{
		app: &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}, githubAPIBase: github.url,
	})
	if res := broker.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "ACME", "name": "ACME"}); res.Code != 201 {
		t.Fatalf("create project: %d %s", res.Code, res.Body)
	}
	setDefaultRepository(t, broker.handler, "ACME", "acme/widgets")
	rig := &testReportRig{brokerTokenRig: broker, db: broker.database, caller: newBrokerCaller(t), github: github}
	run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 2, RunKind: "main", Branch: "main", manual: true}
	const placeholder = "agent-secrets-placeholder-result-1234567890abcdefghijklmnopqrstuv"
	var code atomic.Int32
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != testReportRoute || r.Method != http.MethodPost || r.Header.Get("Authorization") != "DPoP "+placeholder {
			t.Errorf("unexpected publisher request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected publisher request", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "unreadable request", http.StatusBadRequest)
			return
		}
		res := rig.postInput(t, run, json.RawMessage(body))
		code.Store(int32(res.Code))
		for k, values := range res.Header() {
			w.Header()[k] = values
		}
		w.WriteHeader(res.Code)
		_, _ = w.Write(res.Body.Bytes())
		if res.Code == http.StatusServiceUnavailable {
			// The retry timing is covered by the reporter's fake-clock test.
			cancel()
		}
	}))
	defer server.Close()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "tests", "send", "--output-dir", filepath.Join(dir, "test-report"), "--project", "ACME")
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(os.Environ(), "DISPATCH_URL="+server.URL, "SSL_CERT_FILE="+ca, "DISPATCH_RESULTS_TOKEN="+placeholder,
		"GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"))
	got, cmdErr := cmd.CombinedOutput()
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*), coalesce(max(commit_sha), ''), coalesce(max(dispatch_mode), '') from test_reports`).Scan(&stored, &commit, &mode); err != nil {
		t.Fatal(err)
	}
	return int(code.Load()), stored, commit, mode, cmdErr != nil, string(got)
}
