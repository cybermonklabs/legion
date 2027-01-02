package testbin

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func OMP(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_OMP", "Oh My Pi")
}

func Claude(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_CLAUDE", "Claude Code")
}

func UV(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_UV", "uv")
}

// Python is the interpreter the target's python tool declares (bazel/tools/defs.bzl), for a
// program such as uv that must be told which Python to use instead of finding one on the machine.
func Python(t *testing.T) string {
	t.Helper()
	return binary(t, "LEGION_TEST_PYTHON", "Python")
}

func RequireJJFilters(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	out, _ := probeCommand(ctx, t.TempDir()).Output()
	if ctx.Err() != nil {
		t.Fatal("the jj filter probe had not answered by the end of its wait (testwait.Context)")
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		t.Fatal("this jj has no working-copy filters: provisioning is proven against the jj the worker image ships (packages/daemon/docker/worker.Dockerfile, ARG JJ_TOOL), which CI installs")
	}
}

func probeCommand(ctx context.Context, home string) *exec.Cmd {
	probe := exec.CommandContext(ctx, "jj", "config", "list", "--include-defaults", "git.filter.enabled")
	probe.Dir = home
	probe.Env = fixtureenv.Isolated(home)
	return probe
}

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
