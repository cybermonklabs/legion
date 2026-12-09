package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A finished legacy directory proves its events-file inventory, but not the totals of missing
// or zero-event issues. Both offline commands must report that limit on stdout, not only stderr.
func TestLegionSimCollectReportsLegacyIssueTotalsAsUnavailableOffline(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, refresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh=%t", refresh), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			out := filepath.Join(dir, "raw")
			logs, token := filepath.Join(dir, "daemon.jsonl"), filepath.Join(dir, "token")
			boot := `{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`
			if err := os.WriteFile(logs, []byte(boot+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(token, []byte("dispatch-token-of-the-test\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			detail := func(key string) string {
				return fmt.Sprintf(`{"key":%q,"project":"ACME","status":"triage","parent":"","priority":2,`+
					`"resolved_priority":2,"blocked_by":[],"created_at":"2001-03-04T09:00:00Z"}`, key)
			}
			var offline atomic.Bool
			var offlineReads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if offline.Load() {
					offlineReads.Add(1)
					t.Errorf("the offline legacy command sent %s %s", r.Method, r.URL.RequestURI())
					http.Error(w, "offline", http.StatusForbidden)
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected collection method: %s %s", r.Method, r.URL.Path)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/events/log":
					fmt.Fprint(w, "[]")
				case "/api/v1/issues":
					fmt.Fprintf(w, `{"issues":[%s,%s,%s],"limit":250,"offset":0,"total":3}`,
						detail("ACME-1"), detail("ACME-7"), detail("ACME-404"))
				case "/api/v1/issues/ACME-1", "/api/v1/issues/ACME-7":
					fmt.Fprint(w, detail(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/")))
				case "/api/v1/issues/ACME-1/events":
					fmt.Fprint(w, `[{"id":1,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created",`+
						`"actor":{"kind":"person","id":"person-1"},"created_at":"2001-03-04T09:00:00Z",`+
						`"payload":{"key":"ACME-1","status":"triage","priority":2,"resolved_priority":2,`+
						`"blocked_by":[],"changed":["status"]}}]`)
				case "/api/v1/issues/ACME-7/events":
					fmt.Fprint(w, "[]")
				case "/api/v1/issues/ACME-404":
					http.NotFound(w, r)
				default:
					t.Errorf("unexpected collection request %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			args := []string{"collect", "--out", out,
				"--project", "ACME", "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T13:00:00Z",
				"--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "abc1234",
				"--part", "2001-03-05T09:00:00Z,legion-v20.42.5," + strings.Repeat("a", 40) + ",legion-v20.42.5",
				"--dispatch-url", server.URL, "--dispatch-token-file", token,
				"--github-api", server.URL, "--github-token-env", testGitHubTokenVariable, "--log", logs}
			runCollection := func(extra ...string) string {
				t.Helper()
				cmd := exec.Command(binary, slices.Concat(args, extra)...)
				cmd.Dir = dir
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir,
					testGitHubTokenVariable + "=" + testGitHubToken}
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("legion-sim collect %v: %v\nstdout:\n%s\nstderr:\n%s", extra, err, &stdout, &stderr)
				}
				return stdout.String()
			}
			if stdout := runCollection(); !strings.Contains(stdout, "issues: 2; Dispatch has no 1 of them") {
				t.Fatalf("the fixture did not collect one missing non-ancestor and one zero-event issue:\n%s", stdout)
			}
			if err := os.Remove(filepath.Join(out, "collect-issues.jsonl")); err != nil {
				t.Fatal(err)
			}
			var before raw.RawManifest
			if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, raw.RawManifestFile))), &before); err != nil {
				t.Fatal(err)
			}
			held := make(map[string]string, len(before.Files))
			for name := range before.Files {
				held[name] = readFile(t, filepath.Join(out, filepath.FromSlash(name)))
			}
			offline.Store(true)
			extra := []string{"--resume"}
			if refresh {
				extra = append(extra, "--refresh-logs")
			}
			stdout := runCollection(extra...)
			if !strings.Contains(stdout, "\nissues: unavailable; missing issues: unavailable") {
				t.Errorf("offline legacy stdout does not report both totals as unavailable:\n%s", stdout)
			}
			if strings.Contains(stdout, "Dispatch has no 0 of them") {
				t.Errorf("offline legacy stdout presents an unknown missing count as zero:\n%s", stdout)
			}
			if got := offlineReads.Load(); got != 0 {
				t.Errorf("offline legacy command sent %d requests, want none", got)
			}
			var after raw.RawManifest
			if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, raw.RawManifestFile))), &after); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(after.Files, before.Files) {
				t.Errorf("legacy command changed the input inventory or digests: got %v, want %v", after.Files, before.Files)
			}
			for name, content := range held {
				if got := readFile(t, filepath.Join(out, filepath.FromSlash(name))); got != content {
					t.Errorf("legacy command changed cached input %s", name)
				}
			}
		})
	}
}
