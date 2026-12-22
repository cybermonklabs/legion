package natscallout

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain runs the package's tests through cmdtest, which builds the restart storm's hub
// (stormHub) once for the binary and removes it when the tests end.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
