package ghroute

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const ghrouteTestParallelism = 8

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
