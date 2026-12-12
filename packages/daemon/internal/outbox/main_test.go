package outbox_test

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/testparallel"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const outboxTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(outboxTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set parallelism: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_outbox_test", m.Run))
}

func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
