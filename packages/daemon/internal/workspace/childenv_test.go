package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// git and jj, which run in a managed repository's checkout, start without either raw NATS seed the
// daemon holds.
func TestWorkspaceCommandsGetNoNATSSeed(t *testing.T) {
	// Not parallel: plants NATS seeds in the process environment with t.Setenv.
	// Unique values, so that only a variable a seed reached can hold one (envlisting).
	paneSeed, daemonSeed := envlisting.Unique("pane-seed-"), envlisting.Unique("daemon-seed-")
	t.Setenv("NATS_NKEY_SEED", paneSeed)
	t.Setenv("NATS_DAEMON_NKEY_SEED", daemonSeed)
	git := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(git, []byte("#!/bin/sh\nenv\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := NewRunner(procgroup.NoReaper, 10*time.Second, map[string]string{"git": git}).Run(context.Background(), Command{Argv: []string{"git", "status"}, Dir: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	vars := envlisting.Vars(result.Stdout)
	if name, leaked := envlisting.Carrying(vars, paneSeed, daemonSeed); leaked {
		t.Errorf("git's environment carries a NATS seed in %s:\n%s", name, result.Stdout)
	}
	if vars["PATH"] == "" {
		t.Errorf("git's environment is not the daemon's (no PATH):\n%s", result.Stdout)
	}
}

func TestWorkspaceCommandsAppendTheirGitPairs(t *testing.T) {
	t.Parallel()
	env := merge(setupEnvironment(), []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fixture.setting", "GIT_CONFIG_VALUE_0=pod"})
	run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t))
	dir := t.TempDir()
	for _, own := range [][]string{nil, {"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fixture.setting", "GIT_CONFIG_VALUE_0=command"}} {
		result, err := RunChecked(t.Context(), run, []string{"git", "config", "--get-all", "fixture.setting"}, own, dir)
		want := "pod\n"
		if own != nil {
			want += "command\n"
		}
		if err != nil || result.Stdout != want {
			t.Errorf("git config with %s: %q (%v), want %q", strings.Join(own, " "), result.Stdout, err, want)
		}
	}
}

func TestHostProvisioningIgnoresAmbientGitCredentialHelpers(t *testing.T) {
	// Not parallel: supplies host Git configuration with t.Setenv.
	called := filepath.Join(t.TempDir(), "helper-called")
	helper := recordingScript(t, "ambient", called, "printf 'username=ambient\\npassword=not-the-provisioning-token\\n'")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.https://fixture.example.test.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "!"+shellprefix.Literal(helper))
	credential, err := newProvisioningCredential(t.TempDir(), "fixture-provisioning-token")
	if err != nil {
		t.Fatal(err)
	}
	tools := testTools(t)
	for _, run := range []Runner{
		NewRunner(procgroup.NoReaper, testTimeout, tools),
		NewRunnerIn(procgroup.NoReaper, os.Environ(), testTimeout, tools),
	} {
		result, err := run.Run(t.Context(), Command{
			Argv: []string{"git", "credential", "fill"}, Dir: t.TempDir(), Timeout: testTimeout,
			Stdin: "protocol=https\nhost=fixture.example.test\n\n", Env: credential.env,
		})
		if err != nil || result.ExitCode == 0 {
			t.Errorf("host git credential fill: exit %d, run error %v; want Git to refuse credentials", result.ExitCode, err)
		}
		if _, err := os.Stat(called); !os.IsNotExist(err) {
			t.Errorf("the ambient helper ran or its marker could not be checked: %v", err)
		}
	}
}
