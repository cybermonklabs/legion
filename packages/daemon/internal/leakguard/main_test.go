package leakguard

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestMain takes out of the test process every variable that could lead a git to a workspace,
// repository, remote or credential not the test's own (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md, "A test that starts jj or
// git inherits no pod's environment"), but PrepushStraceVar. This package's own code starts git to
// read a push's records, and its fixtures build the repository those records come from, so both
// sides need the guard; in a Legion issue pod an unguarded run would read the pod's live workspace
// through the GIT_DIR its environment carries. It also points roleStateBase at a temporary
// directory so no test reaches the pod's real /var/run/legion/state volume; a test that keeps a
// visibility answer gives its guard a directory of its own (Options.RoleState), since the tests
// beside it share roleStateBase. It also makes PrepushHarnessDir, which it removes once every test
// has run.
// The guard also keeps the Bazel runfile path for the harness's Legion executable.
func TestMain(m *testing.M) {
	fixtureenv.MustGuard(PrepushStraceVar, "LEGION_PREPUSH_FIXTURE")
	os.Exit(runWithTempDirs(m))
}

// PrepushStraceVar names the push tests' recorder (prepush_rig_test.go's prepushRecorderPath).
// TestMain keeps it, where Guard would take it out with the other LEGION_* variables.
const PrepushStraceVar = "LEGION_PREPUSH_STRACE"

// PrepushHarnessDir is the directory of the push step's harness (prepush_step_test.go, of package
// leakguard_test, which this test binary holds beside this package): the shared Legion executable
// when built outside Bazel, and each kit's config, trusted list, hooks and wrappers. They
// outlive every test that pushes through them, so no test's own directory can hold them. TestMain
// makes it and removes it.
var PrepushHarnessDir string

func runWithTempDirs(m *testing.M) int {
	dir, err := os.MkdirTemp("", "legion-leakguard-role-state")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	roleStateBase = dir
	harness, err := os.MkdirTemp("", "legion-leakguard-prepush-harness")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(harness)
	PrepushHarnessDir = harness
	return testwait.Run(m)
}
