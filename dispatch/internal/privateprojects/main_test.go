package privateprojects

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// TestMain drops the databases the package's tests cloned, and runs the tests through
// testwait.Run (storetest.Main).
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
