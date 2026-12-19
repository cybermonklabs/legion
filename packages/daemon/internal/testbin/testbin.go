// Package testbin names the pinned binaries the real-binary tests run (OMP, Claude, UV, GH). It
// readies the fresh HOME a test runs Oh My Pi under (OMPHome) in a directory whose path Oh My Pi
// can load from (OMPDir), with the profile and environment it runs with (WriteOMPProfile,
// OMPEnviron). It reads back what that run said: the frame shape (OMPFrame), the model one answer
// names (StateModel) and the session files it left (SessionFiles). It answers a test's own
// provider as Anthropic does (AnthropicAnswer). It probes the pinned jj for the working-copy
// filters provisioning is proven against (RequireJJFilters). It names a program of this repository
// Bazel built for the running test, in place of a `go build` of its own (Built), and the real
// `dispatch` command's bundle a test runs with Bun (DispatchJS).
package testbin

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// OMP is the pinned Oh My Pi binary LEGION_TEST_OMP names (.github/actions/install-omp).
func OMP(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_OMP", "Oh My Pi")
}

// Claude is the pinned Claude Code binary LEGION_TEST_CLAUDE names: in CI the declared claude tool
// of the test that runs it (bazel/tools/defs.bzl), the release .claude-code-pin names.
func Claude(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_CLAUDE", "Claude Code")
}

// UV is the uv the worker image ships, which LEGION_TEST_UV names: under Bazel the declared uv tool
// (bazel/tools/defs.bzl, from worker.Dockerfile's ARG UV_VERSION and ARG UV_SHA256), and
// elsewhere the one .github/actions/install-uv installs.
func UV(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_UV", "uv")
}

// RequireJJFilters fails unless the jj under test, reading no configuration of the user's, has
// working-copy filters: provisioning is proven against the jj the worker image ships. The probe is
// killed 30 s before the test binary's deadline, and a probe killed so fails the test by name
// rather than at the binary's alarm.
func RequireJJFilters(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-30*time.Second))
		defer cancel()
	}
	out, _ := probeCommand(ctx, t.TempDir()).Output()
	if ctx.Err() != nil {
		t.Fatal("the jj filter probe had not answered 30 s before the test binary's deadline")
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		t.Fatal("this jj has no working-copy filters: provisioning is proven against the jj the worker image ships (packages/daemon/docker/worker.Dockerfile, ARG JJ_TOOL), which CI installs")
	}
}

// probeCommand is the jj RequireJJFilters runs, killed when ctx ends. It runs in the empty home it
// reads its configuration from: jj searches upward from the directory it runs in for the closest
// .jj, so a probe with no Dir would open the workspace the test process stands in, which in a
// Legion issue pod is a real one. Its environment is fixtureenv.Isolated's, which holds nothing
// that could lead jj to another workspace, repository, remote or credential — the test process
// holds the pod's own — and which supplies HOME, the XDG_CONFIG_HOME under it and a JJ_CONFIG
// naming a file that does not exist, so the probe answers for the pinned jj's own defaults. The
// command is built apart from the run so that TestTheJJProbeTakesNoVariableOfTheProcess reads what
// RequireJJFilters starts, and starts no jj of its own.
func probeCommand(ctx context.Context, home string) *exec.Cmd {
	probe := exec.CommandContext(ctx, "jj", "config", "list", "--include-defaults", "git.filter.enabled")
	probe.Dir = home
	probe.Env = fixtureenv.Isolated(home)
	return probe
}

// binary is the path variable names. A run without one skips, except on GitHub Actions, where the
// target that runs the tool declares it (a tools entry of bazel/tools/defs.bzl, or an install of
// ci.yaml for the pins that have one) and a skip would hide the only check of the code a real
// binary exercises.
func binary(t *testing.T, variable, name string) string {
	t.Helper()
	path := os.Getenv(variable)
	switch {
	case path != "":
		return path
	case os.Getenv("GITHUB_ACTIONS") == "true":
		t.Fatalf("%s is unset on GitHub Actions: name the pinned %s binary (the target that runs it declares the tool, bazel/tools/defs.bzl)", variable, name)
	}
	t.Skipf("%s names no %s binary", variable, name)
	return ""
}
