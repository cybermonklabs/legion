package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

func TestWorkspaceCommandsGetNoNATSSeed(t *testing.T) {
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

func TestTheRunnerRecordsEachHTTP429GitHubAnsweredItsGit(t *testing.T) {
	t.Parallel()
	const retried = "warning: rate limited, waiting 1 seconds before retry\n" +
		"fatal: rate limited by 'https://github.com/acme/widgets.git/', please try again in 1 seconds\n"
	const posted = "error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429\nfatal: the remote end hung up unexpectedly\n"
	for _, tc := range []struct {
		name, tool, stderr string
		argv               []string
		want               []string
	}{{
		name: "git's retries, then its last answer", tool: "git", stderr: retried, argv: []string{"fetch", "origin"},
		want: []string{
			`{"msg":"github_quota_refusal","source":"git","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport"}`,
			`{"msg":"github_quota_refusal","source":"git","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport","owner":"acme","repository":"widgets"}`,
		},
	}, {
		name: "jj's git, refused a pack", tool: "jj", stderr: posted, argv: []string{"git", "fetch"},
		want: []string{`{"msg":"github_quota_refusal","source":"git","resource":"git","status":429,"observed_timestamp_seconds":0,"class":"git_transport"}`},
	}, {
		name: "a fetch from a remote that is not GitHub", tool: "git", stderr: posted, argv: []string{"fetch", "https://git-cache.example.test/acme/widgets.git"},
	}, {
		name: "a refusal that is no rate's", tool: "git", argv: []string{"fetch", "origin"},
		stderr: "fatal: unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 403\n",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tool := filepath.Join(dir, tc.tool)
			if err := execfile.Write(tool, []byte("#!/bin/sh\nprintf '%s' "+shellprefix.Literal(tc.stderr)+" >&2\nexit 128\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			var log strings.Builder
			run := execRunner{start: procgroup.NoReaper, timeout: testTimeout, tools: map[string]string{tc.tool: tool, "git": tool}, refusals: &log}
			result, err := run.Run(t.Context(), Command{Argv: append([]string{tc.tool}, tc.argv...), Dir: dir, Timeout: testTimeout})
			if err != nil || result.ExitCode != 128 || result.Stderr != tc.stderr {
				t.Fatalf("run: exit %d, stderr %q, error %v; want the tool's own exit and output", result.ExitCode, result.Stderr, err)
			}
			var got []string
			for line := range strings.Lines(log.String()) {
				var receipt map[string]any
				if err := json.Unmarshal([]byte(line), &receipt); err != nil {
					t.Fatalf("receipt %q is no JSON line: %v", line, err)
				}
				if at, _ := receipt["observed_timestamp_seconds"].(float64); time.Since(time.Unix(int64(at), 0)) > time.Minute {
					t.Errorf("receipt %q is not stamped with the time the runner read it", line)
				}
				got = append(got, observedAtZero.ReplaceAllString(strings.TrimSuffix(line, "\n"), `"observed_timestamp_seconds":0`))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the runner recorded\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestOnlyAPodsRunnerRecordsGitRefusals(t *testing.T) {
	t.Parallel()
	tools := map[string]string{"git": "/bin/false"}
	for name, run := range map[string]Runner{
		"NewRunner":   NewRunner(procgroup.NoReaper, testTimeout, tools),
		"NewRunnerIn": NewRunnerIn(procgroup.NoReaper, nil, testTimeout, tools),
	} {
		if run.(execRunner).refusals != nil {
			t.Errorf("%s records git refusals to a host process's standard error", name)
		}
	}
	for name, run := range map[string]Runner{
		"NewPodRunner":         NewPodRunner(procgroup.NoReaper, nil, testTimeout, tools),
		"NewPodRunnerEntering": NewPodRunnerEntering(procgroup.NoReaper, testTimeout, tools, nil),
	} {
		if run.(execRunner).refusals != os.Stderr {
			t.Errorf("%s does not record git refusals to its pod's container log", name)
		}
	}
}

var observedAtZero = regexp.MustCompile(`"observed_timestamp_seconds":\d+`)
