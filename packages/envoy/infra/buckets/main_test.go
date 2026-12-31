package buckets

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(runWithStoresInMemory(m)) }

func runWithStoresInMemory(m *testing.M) int {
	if runtime.GOOS != "linux" {
		return testwait.Run(m)
	}
	dir, err := os.MkdirTemp("/dev/shm", "envoy-infra-buckets")
	if err == nil {
		defer func() { _ = os.RemoveAll(dir) }()
		err = os.Setenv("TEST_TMPDIR", dir)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "buckets: a directory in memory for the test servers' stores: %v\n", err)
		return 1
	}
	return testwait.Run(m)
}
