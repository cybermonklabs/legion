package leakguard

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/testparallel"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// TestMain takes out of the test process every variable that could lead a git to a workspace,
// repository, remote or credential not the test's own (docs/testing.md, "A test that starts jj or
// git inherits no pod's environment"). This package's own code starts git to read a push's
// records, and its fixtures build the repository those records come from, so both sides need the
// guard; in a Legion issue pod an unguarded run would read the pod's live workspace through the
// GIT_DIR its environment carries. It also points roleStateBase at a temporary directory so no
// test reaches the pod's real /var/run/legion/state volume; a test that keeps a visibility answer
// gives its guard a directory of its own (Options.RoleState), since the tests beside it share
// roleStateBase.
func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	os.Exit(runWithTempRoleState(m))
}

// Every test of this package calls t.Parallel() as its first statement or says why not in a
// `// Not parallel:` comment on its first line: it changes something the whole process shares (the
// working directory, the environment, the umask, a package variable). testparallel.Require fails
// naming each test that does neither (docs/testing.md, "A test in a daemon package that states the
// rule runs beside the others").
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}

func runWithTempRoleState(m *testing.M) int {
	dir, err := os.MkdirTemp("", "legion-leakguard-role-state")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	roleStateBase = dir
	return m.Run()
}
