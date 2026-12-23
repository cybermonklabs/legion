package ghroute

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ghrouteTestParallelism = 8

// TestMain first takes out of the test process every variable that could lead a git to a
// workspace, repository, remote or credential not the test's own (fixtureenv.MustGuard,
// docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md, "A test that starts jj or git inherits no pod's environment"): this package's
// code reads a working directory's remotes and configuration with git (ReadGitRemotes), and its
// tests run that git in fixtures of their own, so in a Legion issue pod an unguarded run would read
// the pod's live workspace through the GIT_DIR its environment carries. LEGION_GH_PATH is kept: it
// names the real gh TestCaptureGhHelpWalk saves the help of, a binary and no credential, as
// cmd/legion's TestMain keeps it. TestMain then sets the package's default -parallel
// (ghrouteTestParallelism).
//
// Last, it gives every bound registered with programbound, this package's help read's
// (helpTimeout) and git reads' (GitReadBound) among them, testwait.DefaultSpan from when its wait
// starts, or what is left of this test binary's deadline (testwait.BinaryDeadline) less 30 s where
// that comes first, as cmd/legion's TestMain does for `legion gh`: the help-read rows run ReadHelp
// on stand-in gh scripts, and one whose read a loaded machine made outlast the product's 30 s would
// read that stop in place of the one the row makes. A program that never answers still fails its
// row by name within the span. Under -timeout 0, which gives no deadline, the product's bounds
// hold.
func TestMain(m *testing.M) {
	fixtureenv.MustGuard("LEGION_GH_PATH")
	if err := flag.Set("test.parallel", strconv.Itoa(ghrouteTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	if deadline, ok := testwait.BinaryDeadline(); ok {
		programbound.SetDeadline(deadline, testwait.DefaultSpan)
	}
	os.Exit(testwait.Run(m))
}
