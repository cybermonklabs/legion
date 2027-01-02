package stagefault_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_stagefault_test", func() int { return testwait.Run(m) }))
}
