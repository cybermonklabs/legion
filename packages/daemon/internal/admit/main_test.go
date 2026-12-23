package admit

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const admitTestParallelism = 4

// TestMain sets this package's default -parallel (admitTestParallelism), drops the migrated
// template migratedPool clones its databases from (testpg.Main) and shuts down testnats'
// in-process servers (testnats.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(admitTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_admit_test", func() int { return testnats.Main(m) }))
}
