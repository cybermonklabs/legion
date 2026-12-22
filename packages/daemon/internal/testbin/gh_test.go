package testbin

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// The gh a test runs is the release the worker image ships. A gh that prints another release is
// refused, naming what it printed; the gh this test's target declares prints the pinned release, and
// testbin.GH answers it.
func TestGHIsThePinnedRelease(t *testing.T) {
	other := filepath.Join(t.TempDir(), "gh")
	if err := testexec.WriteFile(other, []byte("#!/bin/sh\necho 'gh version 2.104.0 (2026-11-30)'\necho 'https://github.com/cli/cli/releases/tag/v2.104.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := ghRelease(other, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), `"gh version 2.104.0 (2026-11-30)"`) {
		t.Errorf("a gh printing gh version 2.104.0 answered %v, want a refusal naming what it printed", err)
	}

	gh := GH(t)
	version := exec.Command(gh, "--version")
	version.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "GH_NO_UPDATE_NOTIFIER=1"}
	out, err := version.Output()
	if err != nil {
		t.Fatalf("%s --version: %v", gh, err)
	}
	if want := "gh version " + GHRelease + " ("; !strings.HasPrefix(string(out), want) {
		t.Errorf("%s --version printed %q, want a first line starting %q", gh, out, want)
	}
	t.Logf("testbin.GH is %s: %s", gh, strings.SplitN(string(out), "\n", 2)[0])
}
