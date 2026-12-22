package projection

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestMain drops the migrated template the package's tests clone their databases from
// (testpg.Main).
func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_projection_test", func() int { return testwait.Run(m) }))
}
