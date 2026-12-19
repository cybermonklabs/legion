package testbin

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// GHRelease is the gh release the worker image ships, which its agents and the daemon's gh tool
// run: packages/daemon/docker/worker.Dockerfile's ARG GH_TOOL (gh@2.98.0). The gh-worker row of
// .github/ci-tools.yaml answers to that ARG, and the declared gh_worker tool (bazel/tools/defs.bzl)
// is that row's binary.
const GHRelease = "2.98.0"

// GH is the pinned gh LEGION_TEST_GH names: the declared gh_worker tool of the test that runs it
// (bazel/tools/defs.bzl). A gh of another release fails the test, since the stand-in GitHub is held
// to the requests this release sends.
func GH(t *testing.T) string {
	t.Helper()
	path := binary(t, "LEGION_TEST_GH", "gh")
	if err := ghRelease(path, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return path
}

// ghRelease is nil when the first line `<path> --version` prints is `gh version <GHRelease>`
// followed by the release date, and an error naming what it printed otherwise. gh runs with HOME
// set to home and nothing else of the process's environment.
func ghRelease(path, home string) error {
	version := exec.Command(path, "--version")
	version.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "GH_NO_UPDATE_NOTIFIER=1"}
	out, err := version.Output()
	if err != nil {
		return fmt.Errorf("%s --version: %v", path, err)
	}
	first, _, _ := strings.Cut(string(out), "\n")
	if fields := strings.Fields(first); len(fields) < 3 || fields[0] != "gh" || fields[1] != "version" || fields[2] != GHRelease {
		return fmt.Errorf("%s --version printed %q, and the pinned gh is gh version %s (packages/daemon/docker/worker.Dockerfile, ARG GH_TOOL)", path, first, GHRelease)
	}
	return nil
}
