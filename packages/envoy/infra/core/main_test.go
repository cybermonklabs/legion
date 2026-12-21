package core_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// takeMainSlots is the natslive build's claim of the test connection budget before any test runs
// (permissions_live_test.go sets it); the plain build, layoutlive_test's and the mutant runner's
// take none. One TestMain serves every build because tagged-tests refuses a test file whose
// constraint names natslive in any shape but `//go:build natslive`.
var takeMainSlots func() bool

// TestMain owns the cached builds of the commands the tests start (cmdtest): calloutd for the
// layout's live tests, and Dispatch and the listener for the natslive build.
func TestMain(m *testing.M) {
	if takeMainSlots != nil && !takeMainSlots() {
		os.Exit(1)
	}
	os.Exit(cmdtest.Main(m))
}
