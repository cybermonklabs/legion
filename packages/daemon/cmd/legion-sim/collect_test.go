package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `legion-sim collect --resume` carries on the collection its --out holds. A directory of
// another window is refused before any read, by each field of the collection's own marker that
// differs, so an operator who resumes with a command they have changed is told which change
// refuses it rather than collecting a window of two configurations.
func TestLegionSimCollectResumeRefusesADirectoryOfAnotherWindow(t *testing.T) {
	// The run reads a GitHub token from the environment, which this test sets, so it does not
	// run beside the other tests of this package.
	t.Setenv("LEGION_SIM_TEST_GITHUB_TOKEN", "github-token-of-the-test")
	binary := buildLegionSim(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "raw")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// The marker a collection of another window left, which no read of this one is made under.
	marker := `{"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T13:00:00Z","before":"1h","after":"30m",` +
		`"parts":[],"collector":"","skipRepositories":[],"clones":[],"logs":["daemon.jsonl"],"launcherLogs":[],` +
		`"provider":"","manifests":[]}`
	if err := os.WriteFile(filepath.Join(out, "collect.json"), []byte(marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("dispatch-token-of-the-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "daemon.jsonl")
	if err := os.WriteFile(logs, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out2, code := runLegionSimFailing(t, binary, "collect", "--resume",
		"--project", "ACME", "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T14:00:00Z",
		"--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "abc1234",
		"--dispatch-url", "http://127.0.0.1:9", "--dispatch-token-file", token,
		"--github-api", "http://127.0.0.1:9", "--github-token-env", "LEGION_SIM_TEST_GITHUB_TOKEN",
		"--log", logs, "--out", out)
	if code == 0 {
		t.Fatalf("`legion-sim collect --resume` of a directory of another window exited 0:\n%s", out2)
	}
	for _, says := range []string{
		"to (2001-03-05T13:00:00Z in the directory, 2001-03-05T14:00:00Z now)",
		"collector ( in the directory, abc1234 now)",
		"logs ([daemon.jsonl] in the directory, [" + logs + "] now)",
	} {
		if !strings.Contains(out2, says) {
			t.Errorf("`legion-sim collect --resume` said\n%s\nwant %q among the differences it names", out2, says)
		}
	}
}

// `legion-sim collect git-wants --resume` is refused: git-wants writes no raw directory, so there
// is nothing of an earlier collection for it to carry on.
func TestLegionSimCollectGitWantsTakesNoResume(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	out, code := runLegionSimFailing(t, binary, "collect", "git-wants", "--resume")
	if code != 2 || !strings.Contains(out, "--resume") {
		t.Errorf("`legion-sim collect git-wants --resume` exited %d saying\n%s\nwant 2 and a refusal naming --resume",
			code, out)
	}
}
