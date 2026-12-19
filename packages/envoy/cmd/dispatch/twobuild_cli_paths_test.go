//go:build twobuild

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestTheCurrentCLIBundleSurvivesItsFirstRow holds that every row reuses one bundle of this tree's
// `dispatch` command, unchanged after an earlier row's cleanup, and that Bun loads it from a fresh
// home. Where DISPATCH_CURRENT_BUILD names this tree's own build (the declared-build Bazel targets),
// that bundle is the build's dispatch.js, an input of the test; elsewhere it is the bundle this
// process makes once with build-dispatch-cli.sh (twoBuilds.currentCLI).
func TestTheCurrentCLIBundleSurvivesItsFirstRow(t *testing.T) {
	// Not parallel: the first row must end before the shared bundle is used again.
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	serverExecutable := filepath.Join(t.TempDir(), "envoy-dispatch")
	if err := os.Symlink(executable, serverExecutable); err != nil {
		t.Fatal(err)
	}
	builds := &twoBuilds{executable: twoBuildExecutable{path: serverExecutable, input: twoBuildInput{
		Directory: testcheckout.Dir(t), CheckoutCommit: thisTreeCommit(t),
	}}}
	var first cliBuild
	var identity os.FileInfo
	var firstHome string
	if !t.Run("first_row", func(t *testing.T) {
		firstHome = t.TempDir()
		first = builds.currentCLI(t)
		identity, err = os.Stat(first.argv[1])
		if err != nil {
			t.Fatal(err)
		}
		requireCurrentCLIBundleHelp(t, first, firstHome)
		t.Logf("shared CLI bundle: %s", first.argv[1])
	}) {
		return
	}
	if _, err := os.Stat(firstHome); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the first row's home remains after its cleanup: %v", err)
	}
	t.Run("later_row", func(t *testing.T) {
		later := builds.currentCLI(t)
		if !slices.Equal(later.argv, first.argv) || later.input != first.input {
			t.Fatalf("the later row did not reuse the same CLI and source input: first=%+v later=%+v", first, later)
		}
		now, err := os.Stat(later.argv[1])
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(identity, now) || identity.Size() != now.Size() || !identity.ModTime().Equal(now.ModTime()) {
			t.Fatal("the shared CLI bundle was replaced or rebuilt after the first row")
		}
		home := t.TempDir()
		requireCurrentCLIBundleHelp(t, later, home)
	})
}

func requireCurrentCLIBundleHelp(t *testing.T, cli cliBuild, home string) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), cli.argv[0], cli.argv[1], "--help")
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.Getenv("TMPDIR"),
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
	}
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "dispatch") {
		t.Fatalf("Bun did not load the current CLI bundle %q: %v\n%s", cli.argv[1], err, output)
	}
}
