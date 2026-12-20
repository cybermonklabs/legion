package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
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
// a bazel on PATH.
func environment(t *testing.T) (env map[string]string, workdir string) {
	t.Helper()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "bazel"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(t.TempDir(), "operator.bazelrc")
	if err := os.WriteFile(rc, []byte("build:remote --remote_executor=grpcs://executor.internal.example:443\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workdir = t.TempDir()
	// The bazelisk home the image seeds: the pinned Bazel under its own digest, and the metadata
	// file that names that digest for its version.
	home := t.TempDir()
	pinned := []byte("#!/bin/sh\nexit 2\n")
	sum := sha256.Sum256(pinned)
	digest := hex.EncodeToString(sum[:])
	metadata := runner.BazelMetadata(home, "8.9.0", arch(false))
	for _, dir := range []string{filepath.Dir(runner.SeededBazel(home, digest)), filepath.Dir(metadata)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(runner.SeededBazel(home, digest), pinned, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadata, []byte(digest), 0o600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "url.key")
	if err := os.WriteFile(key, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"PATH":                           bin + ":" + os.Getenv("PATH"),
		"MERGE_BOT_RUNNER_REPO":          "owner/name",
		"MERGE_BOT_RUNNER_WORKDIR":       workdir,
		"MERGE_BOT_RUNNER_BAZELRC":       rc,
		"MERGE_BOT_RUNNER_ARCH":          arch(false),
		"MERGE_BOT_RUNNER_LISTEN":        "127.0.0.1:0",
		"MERGE_BOT_RUNNER_PUBLIC_LISTEN": "127.0.0.1:0",
		"MERGE_BOT_RUNNER_PUBLIC_URL":    "https://archives.example.invalid",
		"MERGE_BOT_RUNNER_URL_KEY_FILE":  key,
		// The bus the runner publishes its events to: the publisher connects in the background,
		// so these tests need no server, and a missing one is its own case below.
		"NATS_URLS":                        "nats://bus.example.invalid:4222",
		"MERGE_BOT_RUNNER_NATS_TOKEN_FILE": key,
		"MERGE_BOT_RUNNER_PROJECT_TOKEN":   "infra",
		"BAZELISK_HOME":                    home,
	}, workdir
}

func command(binary string, env map[string]string) *exec.Cmd {
	cmd := exec.Command(binary)
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

// The runner refuses to start without a readable operator's file or URL key, with an architecture
// that is not the host's, and with a checkout whose .bazelrc names a remote executor.
func TestTheRunnerRefusesToStart(t *testing.T) {
	binary := cmdtest.Build(t, "merge-bot-runner")
	for name, tc := range map[string]struct {
		change func(env map[string]string, workdir string)
		says   string
	}{
		"without an operator's file": {func(env map[string]string, _ string) { delete(env, "MERGE_BOT_RUNNER_BAZELRC") }, "MERGE_BOT_RUNNER_BAZELRC is required"},
		"with an operator's file it cannot read": {func(env map[string]string, workdir string) {
			env["MERGE_BOT_RUNNER_BAZELRC"] = filepath.Join(workdir, "missing.bazelrc")
		}, "the operator's file cannot be read"},
		"with another architecture than the host's": {func(env map[string]string, _ string) { env["MERGE_BOT_RUNNER_ARCH"] = arch(true) }, "uname -m"},
		"without a URL key":                         {func(env map[string]string, _ string) { delete(env, "MERGE_BOT_RUNNER_URL_KEY_FILE") }, "MERGE_BOT_RUNNER_URL_KEY_FILE is required"},
		"with a short URL key": {func(env map[string]string, workdir string) {
			short := filepath.Join(workdir, "short.key")
			if err := os.WriteFile(short, []byte("too short"), 0o600); err != nil {
				t.Fatal(err)
			}
			env["MERGE_BOT_RUNNER_URL_KEY_FILE"] = short
		}, "MERGE_BOT_RUNNER_URL_KEY_FILE holds 9 bytes, fewer than 32"},
		"without the bus":         {func(env map[string]string, _ string) { delete(env, "NATS_URLS") }, "NATS_URLS is required"},
		"without a project token": {func(env map[string]string, _ string) { delete(env, "MERGE_BOT_RUNNER_PROJECT_TOKEN") }, "MERGE_BOT_RUNNER_PROJECT_TOKEN is required"},
		"with a project token that is no one subject token": {func(env map[string]string, _ string) {
			env["MERGE_BOT_RUNNER_PROJECT_TOKEN"] = "infra.legion"
		}, "is not 1 to 64 letters"},
		"with a Bazel that is not the pinned bytes": {func(env map[string]string, _ string) {
			_, pinned, err := runner.PinnedBazel(env["BAZELISK_HOME"])
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(runner.SeededBazel(env["BAZELISK_HOME"], pinned), []byte("another Bazel\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "and this runner's pin is "},
		"with no seeded Bazel": {func(env map[string]string, _ string) {
			env["BAZELISK_HOME"] = t.TempDir()
		}, "the bazelisk home holds no seeded Bazel"},
		"with a version that names another Bazel": {func(env map[string]string, _ string) {
			if err := os.WriteFile(runner.BazelMetadata(env["BAZELISK_HOME"], "8.9.0", arch(false)), []byte(strings.Repeat("0", 64)), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "names the Bazel " + strings.Repeat("0", 64) + ", not the seeded"},
		"with a checkout that names a remote executor": {func(_ map[string]string, workdir string) {
			checkout := filepath.Join(workdir, arch(false), "checkout")
			if err := os.MkdirAll(checkout, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(checkout, ".bazelrc"), []byte("build:remote --config=ci\nbuild:remote --remote_executor=grpcs://executor.internal.example:443\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "names a remote executor (.bazelrc line 2)"},
		// The API's listener opens first; the public one's error is the one the refusal names.
		"with a public address it cannot listen on": {func(env map[string]string, _ string) {
			env["MERGE_BOT_RUNNER_PUBLIC_LISTEN"] = "127.0.0.1:-1"
		}, "listen on 127.0.0.1:-1: listen tcp: address -1: invalid port"},
	} {
		t.Run(name, func(t *testing.T) {
			env, workdir := environment(t)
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
		})
	}
}

// A runner with its settings serves its API and its public archive listener, each on the address
// it reports; the public listener answers none of the API's routes.
func TestTheRunnerServesItsAPI(t *testing.T) {
	binary := cmdtest.Build(t, "merge-bot-runner")
	env, _ := environment(t)
	env["MERGE_BOT_RUNNER_EXCLUDE_TAGS"] = "external, browser"
	process := cmdtest.Start(t, "merge bot runner", command(binary, env))
	addresses := map[string]string{}
	testwait.Until(t, "the runner's two listening addresses", func() (string, bool) {
		for line := range strings.SplitSeq(process.Output.String(), "\n") {
			var entry struct{ Message, Listener, Address string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "merge bot runner: the runner serves" {
				addresses[entry.Listener] = entry.Address
			}
		}
		return process.Output.String(), addresses["api"] != "" && addresses["public"] != ""
	})
	for name, address := range addresses {
		if _, port, err := net.SplitHostPort(address); err != nil || port == "0" {
			t.Fatalf("the runner reported %q for its %s listener, want its bound port: %v", address, name, err)
		}
	}
	resp, err := http.Get("http://" + addresses["api"] + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var health struct {
		Arch        string   `json:"arch"`
		ExcludeTags []string `json:"exclude_tags"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || health.Arch != arch(false) || strings.Join(health.ExcludeTags, ",") != "external,browser" {
		t.Fatalf("health is %+v (%v), want %s with external,browser", health, err, arch(false))
	}
	public, err := http.Get("http://" + addresses["public"] + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = public.Body.Close()
	if public.StatusCode != http.StatusNotFound {
		t.Fatalf("the public listener answered /v1/health with %d, want 404", public.StatusCode)
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
}
