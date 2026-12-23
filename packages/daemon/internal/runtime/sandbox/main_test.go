package sandbox

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sandboxTestParallelism = 8

// TestMain sets the package's default -parallel (sandboxTestParallelism), then takes out of the
// process every variable that could lead the init containers' and the roles' real git, which these
// tests run on this machine, to a repository, remote or credential not the test's own
// (fixtureenv.MustGuard), in the e2e build too, whose untagged tests are these same fixtures. The
// e2e build's live proof takes the process's own environment back for its run (fixtureenv.Live).
// It then drops the migrated template migratedStore clones its databases from (testpg.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(sandboxTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	fixtureenv.MustGuard()
	os.Exit(testpg.Main("legion_sandbox_test", func() int { return testwait.Run(m) }))
}
