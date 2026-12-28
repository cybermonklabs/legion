package sandbox

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const sandboxTestParallelism = 8

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(sandboxTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	fixtureenv.MustGuard()
	os.Exit(testpg.Main("legion_sandbox_test", func() int { return testwait.Run(m) }))
}
