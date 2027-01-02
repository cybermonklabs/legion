package toolwrap

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	if os.Getenv("LEGION_MASK_FUZZ") == "1" {
		os.Args = append(os.Args, "-test.fuzzcachedir="+filepath.Join(os.Getenv("TEST_TMPDIR"), "mask-fuzz-cache"))
	}
	os.Exit(testwait.Run(m))
}
