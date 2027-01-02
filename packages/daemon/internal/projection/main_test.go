package projection

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_projection_test", func() int { return testwait.Run(m) }))
}
