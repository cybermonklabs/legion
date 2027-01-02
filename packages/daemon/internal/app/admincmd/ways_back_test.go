package admincmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestWaysBackRefusesAUsageItCannotRun(t *testing.T) {
	t.Parallel()
	manifest := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no target", []string{"ways-back"}},
		{"both targets", []string{"ways-back", "--target-manifest", manifest, "--repository", ".", "--target", "HEAD"}},
		{"a repository with no target", []string{"ways-back", "--repository", "."}},
		{"a target with no repository", []string{"ways-back", "--target", "HEAD"}},
		{"a word", []string{"ways-back", "--target-manifest", manifest, "LEGION"}},
		{"an unknown flag", []string{"ways-back", "--target-manifest", manifest, "--force"}},
		{"a manifest with no target", []string{"ways-back", "manifest", "--repository", "."}},
		{"an outcome with a target", []string{"ways-back", "--outcome", "7", "--target-manifest", manifest}},
		{"an outcome with a plan", []string{"ways-back", "--outcome", "7", "--plan"}},
		{"an outcome that is no transaction ID", []string{"ways-back", "--outcome", "7; drop table outbox"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, out, stderr := legionRun(t, tc.args...)
			if code != 2 || out != "" || stderr == "" || strings.Contains(stderr, "unknown command") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want 2, nothing on stdout and the usage error on stderr", code, out, stderr)
			}
		})
	}
}

// TestWaysBackHelpListsOutcomeAsTheStagingGateReadsIt pins the line of legiond ways-back --help that
// agent-infra's staging gate reads to learn whether a runner's exit 1 says that no write of the run
// committed: runner_contract in .github/scripts/staging-ways-back-gate.sh of
// theorem-labs/agent-infra#27158 (line 583 at 565aca44d91a7e1b7783c1d39c0d6a7e28bcc43d) runs --help,
// keeps stdout alone, and tests each line with
//
//	grep -Eq '^[[:space:]]+--outcome[[:space:]]'
//
// To the gate, a runner whose help lists no such line comes from before these exit codes.
func TestWaysBackHelpListsOutcomeAsTheStagingGateReadsIt(t *testing.T) {
	t.Parallel()
	code, out, stderr := legionRun(t, "ways-back", "--help")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	gate := regexp.MustCompile(`^[[:space:]]+--outcome[[:space:]]`)
	for line := range strings.SplitSeq(out, "\n") {
		if gate.MatchString(line) {
			return
		}
	}
	t.Fatalf("legiond ways-back --help prints no line on stdout that agent-infra's staging gate reads as --outcome:\n%s", out)
}

// TestWaysBackHelpSetsTheRunnersSearchPathInTheCommandByHand reads the psql command that legiond
// ways-back --help gives for a rollback by hand. It sets the search path that the runner pins on
// its own transaction (the store's schema, then pg_temp;
// TestTheRunnerPinsTheSearchPathOfItsSession in internal/store reads the runner's), so a way back
// run by hand resolves each name as the runner read it, whatever search path the operator's session
// starts with.
func TestWaysBackHelpSetsTheRunnersSearchPathInTheCommandByHand(t *testing.T) {
	t.Parallel()
	code, out, stderr := legionRun(t, "ways-back", "--help")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	const command = `psql -X -v ON_ERROR_STOP=1 -c 'set search_path = public, pg_temp' -f FILE`
	if help := strings.Join(strings.Fields(out), " "); !strings.Contains(help, command) {
		t.Fatalf("legiond ways-back --help does not give the command %q for a rollback by hand:\n%s", command, out)
	}
}

// TestWaysBackOutcomeExitsFourWhereItCannotReadTheConfig gives --outcome a legion.yaml it cannot
// read, so it cannot ask the store. Exit 1 says that the transaction did not commit, and
// agent-infra's staging gate then takes the run as one that wrote nothing and lets the daemon go
// (.github/scripts/staging-ways-back-gate.sh of theorem-labs/agent-infra#27158: at 565aca44 its
// case lines `1) say "$key: $basis; $told says that it did not commit` and
// `reason="$reason, and $told says that transaction $xid did not commit" proof=1`), while the run
// may have committed. So it exits 4.
func TestWaysBackOutcomeExitsFourWhereItCannotReadTheConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	unparsed := filepath.Join(dir, "unparsed.yaml")
	if err := os.WriteFile(unparsed, []byte("postgres_dsn: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "absent.yaml"), unparsed} {
		code, out, stderr := legionRun(t, "ways-back", "--outcome", "1", "--config", path)
		if code != 4 || out != "" || !strings.Contains(stderr, "legion ways-back: ") || !strings.Contains(stderr, path) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 4, nothing on stdout and an error naming the file", path, code, out, stderr)
		}
	}
}

func TestWaysBackRefusesAManifestItCannotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bad := filepath.Join(dir, "target.json")
	if err := os.WriteFile(bad, []byte(`{"format":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{bad, filepath.Join(dir, "absent.json")} {
		code, out, stderr := legionRun(t, "ways-back", "--target-manifest", path, "--config", filepath.Join(dir, "legion.yaml"))
		if code != 1 || out != "" || !strings.Contains(stderr, "manifest") {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want 1 and an error naming the manifest", path, code, out, stderr)
		}
	}
}

func TestWaysBackManifestNamesAFeatureCommitTheRepositoryLacks(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q", "-b", "main")
	for path, text := range map[string]string{
		"packages/daemon/internal/store/migrations/0001_init.up.sql": "select 1;\n",
		"packages/daemon/internal/record/outbox.go":                  "package record\n\ntype OutboxKind string\n\nconst OutboxKindNotice OutboxKind = \"notice\"\n",
		"packages/daemon/internal/stateevent/stateevent.go":          "package stateevent\n\nconst KindChange = \"state_change\"\n",
	} {
		if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "a release that knows no feature of the procedures")
	code, out, stderr := legionRun(t, "ways-back", "manifest", "--repository", repo, "--target", "HEAD")
	if code != 1 || out != "" || !strings.Contains(stderr, "_way_back.sql") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and an error naming the procedure whose feature commit the repository lacks", code, out, stderr)
	}
}

// legion-v30.47.0 tags this commit, which is on main.
const legionV30470 = "af2e0f8545044c2cd0e6648b43bbc5961682c943"

// TestWaysBackManifestPrintsTheManifestOfARelease reads the files of legion-v30.47.0 from this
// checkout. A checkout cloned without file contents (--filter=blob:none) asks its origin for each
// file it lacks, over the origin's protocol, which TestMain's fixtureenv.Guard refuses for every
// test: so this test allows https and ssh for its own run. t.Setenv sets the variable for the whole
// process, so the test does not run in parallel.
func TestWaysBackManifestPrintsTheManifestOfARelease(t *testing.T) {
	t.Setenv("GIT_ALLOW_PROTOCOL", "file:https:ssh")
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skipf("UNKNOWN: this test runs outside a git checkout (%v), so it cannot print a release's manifest", err)
	}
	repository := strings.TrimSpace(string(root))
	if err := exec.Command("git", "-C", repository, "cat-file", "-e", legionV30470+"^{commit}").Run(); err != nil {
		t.Skipf("UNKNOWN: this checkout lacks %s, legion-v30.47.0, so the test cannot print its manifest: %v", legionV30470, err)
	}
	code, out, stderr := legionRun(t, "ways-back", "manifest", "--repository", repository, "--target", legionV30470)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	var manifest struct {
		Format      int             `json:"format"`
		Revision    string          `json:"revision"`
		Migrations  []int           `json:"migrations"`
		OutboxKinds []string        `json:"outboxKinds"`
		Procedures  json.RawMessage `json:"procedures"`
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(out)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		t.Fatalf("the output is not a manifest: %v\n%s", err, out)
	}
	if manifest.Format != 1 || manifest.Revision != legionV30470 || len(manifest.Migrations) != 343 || len(manifest.OutboxKinds) == 0 {
		t.Fatalf("the manifest reads format %d, revision %s, %d migrations and %d kinds; want 1, %s, 343 and some kinds",
			manifest.Format, manifest.Revision, len(manifest.Migrations), len(manifest.OutboxKinds), legionV30470)
	}
}
