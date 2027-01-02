package engine_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const engineTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(engineTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv("LEGION_ENGINE_TEST_DSN") == "" {
		testwait.SkipChildTests("TestMultiKeyWorker")
	}
	os.Exit(testpg.Main("legion_engine_test", func() int { return testwait.Run(m) }))
}
