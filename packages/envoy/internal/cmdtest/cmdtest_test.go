package cmdtest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// buildChildEnv makes this test binary's TestMain run its tests under Main ("main") or without
// it ("plain"): the processes the build rows (build_test.go) start, whose TestBuildChild builds
// hello.
const buildChildEnv = "CMDTEST_BUILD_CHILD"

// TestMain runs the build child under Main when requested and runs the tests otherwise.
func TestMain(m *testing.M) {
	if os.Getenv(buildChildEnv) == "main" {
		os.Exit(Main(m))
	}
	os.Exit(testwait.Run(m))
}
