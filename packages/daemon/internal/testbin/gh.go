package testbin

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

const GHRelease = "2.98.0"

func GH(t *testing.T) string {
	t.Helper()
	path := binary(t, "LEGION_TEST_GH", "gh")
	if err := ghRelease(path, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return path
}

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
