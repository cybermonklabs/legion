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
	cmd.Env = append(os.Environ(), "EVENT_JOBS_TEST_PROCESS=1")
	return cmd
}

func TestCommandRequiresExactlyOneKnownSubcommand(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"code-survival", "extra"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			cmd := testCommand(t, args...)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "usage: event-jobs code-survival") ||
				!strings.Contains(string(out), "GITHUB_TOKEN_FILE") {
				t.Fatalf("command with %v = %v, %q; want usage naming the settings and exit 2", args, err, out)
			}
		})
	}
}

func TestCodeSurvivalRefusesEachMissingSettingBeforeStarting(t *testing.T) {
	keys := []string{
		"EVENT_JOBS_CLICKHOUSE_URL", "EVENT_JOBS_CLICKHOUSE_USER", "EVENT_JOBS_CLICKHOUSE_PASSWORD", "EVENT_JOBS_WORK_DIR",
	}
	for _, key := range keys {
		t.Setenv(key, "unused")
	}
	t.Setenv("GITHUB_TOKEN", "unused")
	t.Setenv("GITHUB_TOKEN_FILE", "")
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			err := runCodeSurvival(context.Background())
			if err == nil || err.Error() != key+" is required" {
				t.Fatalf("run = %v; want a refusal naming %s", err, key)
			}
		})
	}
	t.Run("neither GITHUB_TOKEN_FILE nor GITHUB_TOKEN", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "")
		err := runCodeSurvival(context.Background())
		if err == nil || err.Error() != "GITHUB_TOKEN_FILE or GITHUB_TOKEN is required" {
			t.Fatalf("run = %v; want a refusal naming both token settings", err)
		}
	})
	t.Run("a GITHUB_TOKEN_FILE that does not exist, beside GITHUB_TOKEN", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "token")
		t.Setenv("GITHUB_TOKEN_FILE", missing)
		err := runCodeSurvival(context.Background())
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("run = %v; want a refusal naming %s, the file taking precedence over GITHUB_TOKEN", err, missing)
		}
	})
	t.Run("an EVENT_JOBS_GITHUB_RESERVE that is no whole number", func(t *testing.T) {
		t.Setenv("EVENT_JOBS_GITHUB_RESERVE", "-1")
		err := runCodeSurvival(context.Background())
		if err == nil || !strings.Contains(err.Error(), "EVENT_JOBS_GITHUB_RESERVE") {
			t.Fatalf("run = %v; want a refusal naming EVENT_JOBS_GITHUB_RESERVE", err)
		}
	})
}
