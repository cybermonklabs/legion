package blockers

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// TestMain drops the migrated template the package's tests clone their databases from
// (testpg.Main).
func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_blockers_test", m.Run)) }
