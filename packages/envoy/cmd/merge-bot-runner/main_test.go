package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const (
	runnerAudience  = "http://merge-bot-runner-x86-64.dispatch.svc.cluster.local:8790"
	dispatchAccount = "system:serviceaccount:dispatch:dispatch"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func arch(other bool) string {
	host := "x86_64"
	if runtime.GOARCH == "arm64" {
		host = "arm64"
	}
	if other {
		if host == "arm64" {
			return "x86_64"
		}
		return "arm64"
	}
	return host
}

// environment is a runner's environment over a workdir and an operator's file of the test's, with
// a bazel on PATH, the test's own user as the staging user, and issuer as the issuer of the tokens
// its API admits for Dispatch's account.
func environment(t *testing.T, issuer string) (env map[string]string, workdir string) {
	t.Helper()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "bazel"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(t.TempDir(), "operator.bazelrc")
	if err := os.WriteFile(rc, []byte("build:remote --remote_executor=grpcs://executor.internal.example:443\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	workdir = t.TempDir()
	return map[string]string{
		"PATH":                           bin + ":" + os.Getenv("PATH"),
		"MERGE_BOT_RUNNER_REPO":          "owner/name",
		"MERGE_BOT_RUNNER_STAGING_USER":  me.Username,
		"MERGE_BOT_RUNNER_WORKDIR":       workdir,
		"MERGE_BOT_RUNNER_BAZELRC":       rc,
		"MERGE_BOT_RUNNER_ARCH":          arch(false),
		"MERGE_BOT_RUNNER_LISTEN":        "127.0.0.1:0",
		"MERGE_BOT_RUNNER_OIDC_ISSUER":   issuer,
		"MERGE_BOT_RUNNER_OIDC_AUDIENCE": runnerAudience,
		"MERGE_BOT_RUNNER_OIDC_ACCOUNTS": dispatchAccount,
	}, workdir
}

func command(binary string, env map[string]string, args ...string) *exec.Cmd {
	cmd := exec.Command(binary, args...)
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

// commitExecutor makes the checkout a repository whose head commit puts a remote executor address
// into its .bazelrc, as a commit on main would.
func commitExecutor(t *testing.T, checkout string) {
	t.Helper()
	if err := os.MkdirAll(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".bazelrc"), []byte("build:remote --config=ci\nbuild:remote --remote_executor=grpcs://executor.internal.example:443\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", ".bazelrc"}, {"commit", "-q", "-m", "name an executor"}} {
		git := exec.Command("git", args...)
		git.Dir = checkout
		git.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=CI", "GIT_AUTHOR_EMAIL=ci@example.com", "GIT_COMMITTER_NAME=CI", "GIT_COMMITTER_EMAIL=ci@example.com"}
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

// The runner refuses to start without each required setting, without a readable operator's file,
// with an architecture that is not the host's, with a checkout whose .bazelrc a commit made name a
// remote executor, with a bound that is no duration, and with an issuer or an account list its API
// could admit no caller by.
func TestTheRunnerRefusesToStart(t *testing.T) {
	binary := cmdtest.Build(t, "merge-bot-runner")
	issuer := "https://container.googleapis.com/v1/projects/example/locations/us-central1/clusters/example"
	cases := map[string]struct {
		change func(env map[string]string, workdir string)
		says   string
	}{
		"with an operator's file it cannot read": {func(env map[string]string, workdir string) {
			env["MERGE_BOT_RUNNER_BAZELRC"] = filepath.Join(workdir, "missing.bazelrc")
		}, "the operator's file cannot be read"},
		"with another architecture than the host's": {func(env map[string]string, _ string) { env["MERGE_BOT_RUNNER_ARCH"] = arch(true) }, "uname -m"},
		"with a checkout a commit made name a remote executor": {func(_ map[string]string, workdir string) {
			commitExecutor(t, filepath.Join(workdir, arch(false), "checkout"))
		}, "names a remote executor (.bazelrc line 2)"},
		"with a run bound that is no duration": {func(env map[string]string, _ string) { env["MERGE_BOT_RUNNER_RUN_BOUND"] = "an hour" }, "MERGE_BOT_RUNNER_RUN_BOUND must be a positive duration"},
		"with a detection bound of zero":       {func(env map[string]string, _ string) { env["MERGE_BOT_RUNNER_DETECT_BOUND"] = "0s" }, "MERGE_BOT_RUNNER_DETECT_BOUND must be a positive duration"},
		"with an issuer holding a query": {func(env map[string]string, _ string) {
			env["MERGE_BOT_RUNNER_OIDC_ISSUER"] = "https://issuer.example/?tenant=example-tenant"
		}, "MERGE_BOT_RUNNER_OIDC_ISSUER cannot be read"},
		"with an account that is no service account": {func(env map[string]string, _ string) {
			env["MERGE_BOT_RUNNER_OIDC_ACCOUNTS"] = "dispatch@example.iam.gserviceaccount.com"
		}, "MERGE_BOT_RUNNER_OIDC_ACCOUNTS must be system:serviceaccount:<namespace>:<name> subjects"},
		"with an empty account": {func(env map[string]string, _ string) {
			env["MERGE_BOT_RUNNER_OIDC_ACCOUNTS"] = dispatchAccount + ","
		}, "MERGE_BOT_RUNNER_OIDC_ACCOUNTS must be system:serviceaccount:<namespace>:<name> subjects"},
	}
	for _, row := range settingsTable() {
		if row.Required != "" {
			cases["without "+row.Name] = struct {
				change func(env map[string]string, workdir string)
				says   string
			}{func(env map[string]string, _ string) { delete(env, row.Name) }, row.Name + " is required"}
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			env, workdir := environment(t, issuer)
			tc.change(env, workdir)
			// A runner that starts rather than refuses never exits; the context ends it, so the
			// case fails by name at once.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary)
			cmd.Env = command(binary, env).Env
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				t.Fatalf("the runner exited %v, want 1 (it refuses to start):\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.says) {
				t.Fatalf("the refusal does not say %q:\n%s", tc.says, out)
			}
			if strings.Contains(string(out), "example-tenant") {
				t.Fatalf("the refusal prints the issuer's value:\n%s", out)
			}
		})
	}
}

// -help prints every setting of the table, and the runner takes no argument.
func TestHelpPrintsEverySetting(t *testing.T) {
	binary := cmdtest.Build(t, "merge-bot-runner")
	out, err := exec.Command(binary, "-help").Output()
	if err != nil {
		t.Fatalf("-help: %v", err)
	}
	for _, row := range settingsTable() {
		if !strings.Contains(string(out), row.Name) {
			t.Errorf("-help names no %s:\n%s", row.Name, out)
		}
	}
	if err := exec.Command(binary, "serve").Run(); err == nil {
		t.Fatal("the runner took an argument")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
		t.Fatalf("an argument exited %v, want 2", err)
	}
}

// A runner with its settings serves its API on the address it reports, to Dispatch's token alone.
func TestTheRunnerServesItsAPIToDispatch(t *testing.T) {
	binary := cmdtest.Build(t, "merge-bot-runner")
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "runner-test-key")
	env, _ := environment(t, issuer.URL())
	env["MERGE_BOT_RUNNER_EXCLUDE_TAGS"] = "external, browser"
	process := cmdtest.Start(t, "merge bot runner", command(binary, env))
	var address string
	testwait.Until(t, "the runner's listening address", func() (string, bool) {
		for line := range strings.SplitSeq(process.Output.String(), "\n") {
			var entry struct{ Message, Address string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "merge bot runner: the runner serves" {
				address = entry.Address
				return line, true
			}
		}
		return process.Output.String(), false
	})
	if _, port, err := net.SplitHostPort(address); err != nil || port == "0" {
		t.Fatalf("the runner reported %q, want its bound port: %v", address, err)
	}
	resp, err := http.Get("http://" + address + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the health without a token answered %d, want 401", resp.StatusCode)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(issuer.Mint(t, key, issuer.Claims(dispatchAccount, runnerAudience))), 0o600); err != nil {
		t.Fatal(err)
	}
	health, err := runner.NewHTTPClient("http://"+address, tokenFile, http.DefaultClient).Health(context.Background())
	if err != nil || health.Arch != arch(false) || strings.Join(health.ExcludeTags, ",") != "external,browser" {
		t.Fatalf("health with Dispatch's token is %+v (%v), want %s with external,browser", health, err, arch(false))
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
}
