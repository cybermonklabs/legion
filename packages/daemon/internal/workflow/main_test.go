package workflow

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const workflowTestParallelism = 4

// TestMain sets this package's default -parallel (workflowTestParallelism), drops the migrated
// template migratedPool clones its databases from (testpg.Main) and shuts down testnats'
// in-process servers (testnats.Main).
func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	if err := flag.Set("test.parallel", strconv.Itoa(workflowTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_workflow_test", func() int { return testnats.Main(m) }))
}
