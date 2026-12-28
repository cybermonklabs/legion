package buckets

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testmemory"
	"github.com/sjawhar/envoy/internal/testwait"
)

const storesOfOneShard = 16 << 20

func TestMain(m *testing.M) { os.Exit(runWithStoresInMemory(m)) }

func runWithStoresInMemory(m *testing.M) int {
	logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	dir, err := testmemory.Own(storesOfOneShard, logf)
	if err != nil {
		logf("buckets: the test servers' stores stay on the disk, since %v", err)
		return testwait.Run(m)
	}
	code := 1
	if err := os.Setenv("TEST_TMPDIR", dir.Path); err != nil {
		logf("buckets: point TEST_TMPDIR at %s: %v", dir.Path, err)
	} else {
		code = testwait.Run(m)
	}
	if err := dir.Remove(); err != nil {
		logf("buckets: remove the test servers' stores: %v", err)
		code = 1
	}
	return code
}
