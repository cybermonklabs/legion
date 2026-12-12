package engine_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/testparallel"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// engineTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Every test calls t.Parallel as its first statement: each runs an engine of
// its own, over a database clone of its own where it needs one, and changes nothing the whole
// process shares. A test that has to change such a thing, or that holds a wall-clock bound the
// parallel tests' load could make it miss, says why in a `Not parallel:` comment on its first line
// instead, and go test runs it alone, before the parallel ones.
// TestEveryTestCallsParallelOrSaysWhyNot fails a test that does neither. Four is the CI runner's
// own core count.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const engineTestParallelism = 4

// TestMain sets this package's default -parallel (engineTestParallelism) and drops the migrated
// template the package's tests clone their databases from (testpg.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(engineTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_engine_test", m.Run))
}

// Every test of this package calls t.Parallel() as its first statement or says why not
// (engineTestParallelism, testparallel.Require).
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
