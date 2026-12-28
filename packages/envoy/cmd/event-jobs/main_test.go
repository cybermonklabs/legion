package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandProcess(t *testing.T) {
	if os.Getenv("EVENT_JOBS_TEST_PROCESS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append(os.Args[:1], os.Args[i+1:]...)
			main()
			os.Exit(0)
		}
	}
	t.Fatal("missing test process argument separator")
}

func testCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestCommandProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "EVENT_JOBS_TEST_PROCESS=1")
	return cmd
}

func TestCommandRequiresExactlyOneKnownSubcommand(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"unknown"}, {"code-survival", "extra"}, {"git-facts", "extra"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			t.Parallel()
			cmd := testCommand(t, args...)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "usage: event-jobs code-survival|git-facts") ||
				!strings.Contains(string(out), "GITHUB_TOKEN_FILE") || !strings.Contains(string(out), "EVENT_JOBS_GIT_BACKFILL_PRS") {
				t.Fatalf("command with %v = %v, %q; want usage naming the settings and exit 2", args, err, out)
			}
		})
	}
}

func TestMergeProofsCommandReadsJSONLinesFromABareRepository(t *testing.T) {
	t.Parallel()
	const file = "Somewhere/Lemmas.lean"
	h := newProofHistory(t, survivalRepo, map[string]string{file: "namespace N\ntheorem x : True := sorry\nend N\n"})
	sha := h.landed("Add proof", map[string]string{file: "namespace N\ntheorem x : True := True.intro\nend N\n"})
	docs := h.remote.commitOn(sha, factsAt(2), "Edit docs", map[string]string{"Notes.md": "done\n"})
	h.remote.push(docs)
	cmd := testCommand(t, "merge-proofs", h.remote.bare)
	cmd.Env = append(gitTestEnvironment(t), "EVENT_JOBS_TEST_PROCESS=1")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s %s\n%s %s\n", h.base, sha, sha, docs))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("merge-proofs: %v, %s", err, err.(*exec.ExitError).Stderr)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one JSON line per commit, got %q", out)
	}
	for i, want := range []string{
		fmt.Sprintf(`{"sha":%q,"first_parent":%q,"evidence":"declarations_complete","files":[{"old_path":%q,"new_path":%q,"status":"modified","before_count":1,"after_count":0,"complete":1,"declarations":[{"side":"before","kind":"theorem","name":"N.x","count":1},{"side":"after","kind":"theorem","name":"N.x","count":0}],"reason":""}]}`, sha, h.base, file, file),
		fmt.Sprintf(`{"sha":%q,"first_parent":%q,"evidence":"no_lean_or_rocq_file","files":[]}`, docs, sha),
	} {
		requireJSONEqual(t, []byte(lines[i]), want)
	}
}

func TestMergeProofsCommandRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	cmd := testCommand(t, "merge-proofs", t.TempDir())
	cmd.Stdin = strings.NewReader("not-a-parent\n")
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "line 1") {
		t.Fatalf("merge-proofs with invalid input = %v, %q; want an error naming line 1", err, out)
	}
}

func TestMergeProofsCommandKeepsTheReadableSideOfAMissingPromisedBlob(t *testing.T) {
	t.Parallel()
	const file = "Witness.lean"
	h := newProofHistory(t, survivalRepo, map[string]string{file: "theorem x : True := sorry\n"})
	sha := h.landed("Add proof", map[string]string{file: "theorem x : True := True.intro\n"})
	dir := filepath.Join(h.remote.work, ".git")
	blob := h.remote.git(dir, nil, "rev-parse", h.base+":"+file)
	h.remote.git(dir, nil, "cat-file", "blob", blob)
	h.remote.git(dir, nil, "config", "remote.gone.promisor", "true")
	h.remote.git(dir, nil, "config", "remote.gone.url", filepath.Join(t.TempDir(), "unavailable.git"))
	if err := os.Remove(filepath.Join(dir, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	probe := exec.CommandContext(t.Context(), "git", "cat-file", "blob", blob)
	probe.Dir, probe.Env = dir, gitTestEnvironment(t)
	if out, err := probe.CombinedOutput(); err == nil || probe.ProcessState.ExitCode() != 128 || !strings.Contains(string(out), "unavailable.git") {
		t.Fatalf("fixture must trigger a lazy-fetch failure, got %v: %s", err, out)
	}
	cmd := testCommand(t, "merge-proofs", dir)
	cmd.Env = append(gitTestEnvironment(t), "EVENT_JOBS_TEST_PROCESS=1")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s %s\n", h.base, sha))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("merge-proofs: %v, %s", err, err.(*exec.ExitError).Stderr)
	}
	var row gitMergeProofRow
	if err := json.Unmarshal(out, &row); err != nil {
		t.Fatalf("merge-proofs did not emit a row: %s, %v", out, err)
	}
	if row.Evidence != "declarations_incomplete" || len(row.Files) != 1 {
		t.Fatalf("want one incomplete file, got %s", out)
	}
	requireProofFileJSON(t, row.Files[0], `{"old_path":"Witness.lean","new_path":"Witness.lean","status":"modified","before_count":null,"after_count":0,"complete":0,"declarations":[{"side":"after","kind":"theorem","name":"x","count":0}],"reason":"lean_blob_unreadable"}`)
}

func TestMergeProofsCommandMarksRocqNotRead(t *testing.T) {
	t.Parallel()
	const file = "Proof.v"
	h := newProofHistory(t, survivalRepo, map[string]string{file: "Lemma witness : True. Admitted.\n"})
	sha := h.landed("Finish proof", map[string]string{file: "Lemma witness : True. Proof. exact I. Qed.\n"})
	cmd := testCommand(t, "merge-proofs", h.remote.bare)
	cmd.Env = append(gitTestEnvironment(t), "EVENT_JOBS_TEST_PROCESS=1")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s %s\n", h.base, sha))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("merge-proofs: %v, %s", err, stderr.String())
	}
	var row gitMergeProofRow
	if err := json.Unmarshal(out, &row); err != nil {
		t.Fatalf("merge-proofs did not emit a row: %s, %v", out, err)
	}
	if row.Evidence != "declarations_incomplete" || len(row.Files) != 1 {
		t.Fatalf("want one incomplete Rocq file, got %s", out)
	}
	if got := strings.Count(stderr.String(), `because="not read"`); got != 2 {
		t.Fatalf("want a not-read reason for each side, got %q", stderr.String())
	}
	requireProofFileJSON(t, row.Files[0], `{"old_path":"Proof.v","new_path":"Proof.v","status":"modified","before_count":null,"after_count":null,"complete":0,"declarations":[],"reason":"rocq_not_read"}`)
}

func TestEachJobRefusesEachMissingSettingBeforeStarting(t *testing.T) {
	keys := []string{
		"EVENT_JOBS_CLICKHOUSE_URL", "EVENT_JOBS_CLICKHOUSE_USER", "EVENT_JOBS_CLICKHOUSE_PASSWORD", "EVENT_JOBS_WORK_DIR",
	}
	for _, key := range keys {
		t.Setenv(key, "unused")
	}
	t.Setenv("GITHUB_TOKEN", "unused")
	t.Setenv("GITHUB_TOKEN_FILE", "")
	for job, run := range map[string]func(context.Context) error{"code-survival": runCodeSurvival, "git-facts": runGitFacts} {
		for _, key := range keys {
			t.Run(job+"/"+key, func(t *testing.T) {
				t.Setenv(key, "")
				err := run(context.Background())
				if err == nil || err.Error() != key+" is required" {
					t.Fatalf("run = %v; want a refusal naming %s", err, key)
				}
			})
		}
		t.Run(job+"/neither GITHUB_TOKEN_FILE nor GITHUB_TOKEN", func(t *testing.T) {
			t.Setenv("GITHUB_TOKEN", "")
			err := run(context.Background())
			if err == nil || err.Error() != "GITHUB_TOKEN_FILE or GITHUB_TOKEN is required" {
				t.Fatalf("run = %v; want a refusal naming both token settings", err)
			}
		})
		t.Run(job+"/a GITHUB_TOKEN_FILE that does not exist, beside GITHUB_TOKEN", func(t *testing.T) {
			missing := filepath.Join(t.TempDir(), "token")
			t.Setenv("GITHUB_TOKEN_FILE", missing)
			err := run(context.Background())
			if err == nil || !strings.Contains(err.Error(), missing) {
				t.Fatalf("run = %v; want a refusal naming %s, the file taking precedence over GITHUB_TOKEN", err, missing)
			}
		})
	}
	for job, run := range map[string]func(context.Context) error{"code-survival": runCodeSurvival, "git-facts": runGitFacts} {
		t.Run(job+"/an EVENT_JOBS_GITHUB_RESERVE that is no whole number", func(t *testing.T) {
			t.Setenv("EVENT_JOBS_GITHUB_RESERVE", "-1")
			err := run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "EVENT_JOBS_GITHUB_RESERVE") {
				t.Fatalf("run = %v; want a refusal naming EVENT_JOBS_GITHUB_RESERVE", err)
			}
		})
	}
}

func TestGitFactsRefusesAMalformedBackfillListBeforeStarting(t *testing.T) {
	for _, key := range []string{"EVENT_JOBS_CLICKHOUSE_URL", "EVENT_JOBS_CLICKHOUSE_USER", "EVENT_JOBS_CLICKHOUSE_PASSWORD", "GITHUB_TOKEN"} {
		t.Setenv(key, "unused")
	}
	t.Setenv("GITHUB_TOKEN_FILE", "")
	work := t.TempDir()
	t.Setenv("EVENT_JOBS_WORK_DIR", work)
	t.Setenv("EVENT_JOBS_GIT_BACKFILL_PRS", "example-org/example-repo#6417, example-org/example-repo")
	if err := runGitFacts(context.Background()); err == nil || !strings.Contains(err.Error(), `EVENT_JOBS_GIT_BACKFILL_PRS: "example-org/example-repo" is not owner/name#number`) {
		t.Fatalf("run = %v; want a refusal naming the setting and the entry", err)
	}
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Fatalf("the refused run left %v, %v in its work directory", left, err)
	}
}
