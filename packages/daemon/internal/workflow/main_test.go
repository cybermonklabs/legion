package workflow

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const workflowTestParallelism = 4

func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	if err := flag.Set("test.parallel", strconv.Itoa(workflowTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_workflow_test", func() int { return testnats.Main(m) }))
}
