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
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const workflowTestParallelism = 4

func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	if err := flag.Set("test.parallel", strconv.Itoa(workflowTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_workflow_test", func() int {
		return legacyStepRuns.template.Main(legacyStepRunsPrefix, prepareBeforeStepRuns, func() int {
			return testnats.Main(m)
		})
	}))
}
