package core_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
)

var runTests = func(m *testing.M) int { return cmdtest.Main(m) }

// TestMain owns the cached builds of the commands the tests start (cmdtest): calloutd for the
// layout's live tests, and Dispatch and the listener for the natslive build.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}
