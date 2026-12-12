package main

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// `legion-sim collect --native-evidence-manifest` restores native lines into a finished
// collection only as a refresh of it. Given one with no --resume, or with --resume and no
// --refresh-logs, the command is refused naming the flags it needs, before it reads or makes its
// --out and before any request. `legion-sim collect git-wants`, which writes no directory, takes
// no such flag and lists none in its help; `legion-sim collect --help` lists it.
func TestLegionSimCollectTakesANativeEvidenceManifestOnlyBesideAResumedRefresh(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	token, logs, manifest := filepath.Join(dir, "token"), filepath.Join(dir, "daemon.jsonl"), filepath.Join(dir, "native.json")
	for path, content := range map[string]string{
		token:    "dispatch-token-of-the-test\n",
		logs:     `{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}` + "\n",
		manifest: "{}\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a refused collection read %s of Dispatch", r.URL.RequestURI())
		http.Error(w, `{"error":"refused"}`, http.StatusNotFound)
	}))
	t.Cleanup(dispatch.Close)
	args := []string{"collect", "--native-evidence-manifest", manifest,
		"--project", "ACME", "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T13:00:00Z",
		"--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "abc1234",
		"--dispatch-url", dispatch.URL, "--dispatch-token-file", token,
		"--github-api", "http://127.0.0.1:9", "--github-token-env", testGitHubTokenVariable, "--log", logs}
	for _, row := range []struct {
		name  string
		extra []string
	}{
		{name: "no resume"},
		{name: "a resume that is no refresh", extra: []string{"--resume"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			run := exec.Command(binary, append(append(slices.Clone(args), "--out", out), row.extra...)...)
			run.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, testGitHubTokenVariable + "=" + testGitHubToken}
			said, err := run.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("`legion-sim collect --native-evidence-manifest` with %s ended with %v, where a refusal is "+
					"wanted:\n%s", row.name, err, said)
			}
			for _, says := range []string{"--native-evidence-manifest", "--resume", "--refresh-logs"} {
				if !strings.Contains(string(said), says) {
					t.Errorf("the refusal said\n%s\nwant %q in it", said, says)
				}
			}
			if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused collection made %s (%v)", out, err)
			}
		})
	}
	t.Run("git wants", func(t *testing.T) {
		t.Parallel()
		said, code := runLegionSimFailing(t, binary, "collect", "git-wants", "--native-evidence-manifest", manifest)
		if code != 2 || !strings.Contains(said, "--native-evidence-manifest") {
			t.Errorf("`legion-sim collect git-wants --native-evidence-manifest` exited %d saying\n%s\nwant 2 and a "+
				"refusal naming the flag", code, said)
		}
		help := runLegionSim(t, binary, "collect", "git-wants", "--help")
		for line := range strings.Lines(help) {
			if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "--native-evidence-manifest" {
				t.Errorf("`legion-sim collect git-wants --help` lists --native-evidence-manifest:\n%s", help)
			}
		}
		if help := runLegionSim(t, binary, "collect", "--help"); !strings.Contains(help, "--native-evidence-manifest") {
			t.Errorf("`legion-sim collect --help` lists no --native-evidence-manifest:\n%s", help)
		}
	})
}
