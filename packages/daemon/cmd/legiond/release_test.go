package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

func TestTheReleasedLegiondReportsItsReleaseAndRevision(t *testing.T) {
	t.Parallel()
	var binary string
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		binary = bazelFixture(t, root, "LEGIOND_TEST_RELEASE")
	} else {
		binary = filepath.Join(t.TempDir(), "legiond")
		flags := "-X github.com/cybermonklabs/legion/packages/daemon/internal/app.release=v9.8.7 -X github.com/cybermonklabs/legion/packages/daemon/internal/app.revision=abc123"
		build := exec.Command("go", "build", "-ldflags", flags, "-o", binary, ".")
		build.Dir = testcheckout.Dir(t)
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build release-stamped legiond: %v\n%s", err, out)
		}
	}
	out, err := exec.Command(binary, "version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "legiond v9.8.7 commit abc123\n") {
		t.Fatalf("release-stamped legiond version = %q, %v", out, err)
	}
}
