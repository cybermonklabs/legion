package intake

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const intakeTestParallelism = 8

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(intakeTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_intake_test", func() int {
		return testbuild.Main(func() int { return testnats.Main(m) })
	}))
}
