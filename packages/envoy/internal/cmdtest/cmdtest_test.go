package cmdtest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// buildChildEnv makes this test binary run TestBuildChild under Main when set to "main".
const buildChildEnv = "CMDTEST_BUILD_CHILD"

// TestMain runs a build row's child under Main and other tests without it.
func TestMain(m *testing.M) {
	if os.Getenv(buildChildEnv) == "main" {
		os.Exit(Main(m))
	}
	os.Exit(testwait.Run(m))
}
