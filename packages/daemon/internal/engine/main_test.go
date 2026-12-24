package engine_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// engineTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Parallel tests each run their own engine and, where needed, a database
// clone. A serial test has a paralleltest suppression that explains why it cannot run beside the
// others. Four is the CI runner's core count.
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
