package outbox_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// outboxTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Every test calls t.Parallel as its first statement: each builds a registry
// of its own from values of its own and changes nothing the whole process shares. A test that has
// to change such a thing says why in a `Not parallel:` comment on its first line instead.
// TestEveryTestCallsParallelOrSaysWhyNot fails a test that does neither. Four is the CI runner's
// own core count, the one internal/admit runs at.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const outboxTestParallelism = 4

// TestMain sets this package's default -parallel (outboxTestParallelism).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(outboxTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// Every test of this package calls t.Parallel() as its first statement or says why not
// (outboxTestParallelism, testparallel.Require).
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
