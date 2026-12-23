package intake

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// intakeTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Every test calls t.Parallel but those whose assertion holds only inside a
// wall-clock margin that other tests' load can eat (each gives its reason in a `//nolint:paralleltest` directive above the function),
// which run first, one at a time. Cap the parallel tests at the number of NATS servers in the
// target's pool so the tests can use all eight without making more database clones wait for NATS.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const intakeTestParallelism = 8

// TestMain drops the migrated template this package's tests — the internal ones and the external
// intake_test ones, which share this binary — clone their databases from (testpg.Main), removes
// the directory their Envoy binaries were built into (testbuild.Main), and shuts down testnats'
// in-process servers (testnats.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(intakeTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_intake_test", func() int {
		return testbuild.Main(func() int { return testnats.Main(m) })
	}))
}
