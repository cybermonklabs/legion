package main

import (
	"context"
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
	cmd.Env = append(os.Environ(), "EVENT_JOBS_TEST_PROCESS=1", "TEST_TOTAL_SHARDS=", "TEST_SHARD_INDEX=", "TEST_SHARD_STATUS_FILE=")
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
				!strings.Contains(string(out), "GITHUB_TOKEN_FILE") || !strings.Contains(string(out), "EVENT_JOBS_GIT_BACKFILL_PRS") ||
				!strings.Contains(string(out), "EVENT_JOBS_COVERAGE_REPOSITORIES") {
				t.Fatalf("command with %v = %v, %q; want usage naming the settings and exit 2", args, err, out)
			}
		})
	}
}

func TestMergeProofsJobCommandHelp(t *testing.T) {
	t.Setenv(mergeProofSourceModeSetting, "")
	cmd := testCommand(t, "merge-proofs-job", "--help")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), mergeProofSourcesSetting) {
		t.Fatalf("merge-proofs-job --help = %v, %q; want exit 0 and the source setting", err, out)
	}
}

func TestMergeProofsJobCommandRequiresSourceMode(t *testing.T) {
	t.Setenv(mergeProofSourceModeSetting, "")
	cmd := testCommand(t, "merge-proofs-job")
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), mergeProofSourceModeSetting+" must be staged") {
		t.Fatalf("merge-proofs-job = %v, %q; want exit 2 naming the required source mode", err, out)
	}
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

func TestGitFactsRefusesAMalformedListBeforeStarting(t *testing.T) {
	for _, key := range []string{"EVENT_JOBS_CLICKHOUSE_URL", "EVENT_JOBS_CLICKHOUSE_USER", "EVENT_JOBS_CLICKHOUSE_PASSWORD", "GITHUB_TOKEN"} {
		t.Setenv(key, "unused")
	}
	t.Setenv("GITHUB_TOKEN_FILE", "")
	work := t.TempDir()
	t.Setenv("EVENT_JOBS_WORK_DIR", work)
	for _, setting := range [][3]string{
		{"EVENT_JOBS_GIT_BACKFILL_PRS", "example-org/example-repo#6417, example-org/example-repo", `EVENT_JOBS_GIT_BACKFILL_PRS: "example-org/example-repo" is not owner/name#number`},
		{"EVENT_JOBS_COVERAGE_REPOSITORIES", "example-org/example-repo, example-repo", `EVENT_JOBS_COVERAGE_REPOSITORIES: repository "example-repo" is not owner/name`},
	} {
		t.Setenv(setting[0], setting[1])
		if err := runGitFacts(context.Background()); err == nil || !strings.Contains(err.Error(), setting[2]) {
			t.Fatalf("run = %v; want a refusal naming the setting and the entry", err)
		}
		t.Setenv(setting[0], "")
	}
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Fatalf("the refused run left %v, %v in its work directory", left, err)
	}
}
