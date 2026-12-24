package core_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// runTests runs the binary's tests. The natslive build (permissions_live_test.go) runs them inside
// storetest.RunProcesses, which claims the test connection budget for its Dispatch processes before
// any test runs; the plain build, layoutlive_test's and the mutant runner's claim none. One
// TestMain serves every build because tagged-tests refuses a test file whose constraint names
// natslive in any shape but `//go:build natslive`.
var runTests = func(m *testing.M) int { return cmdtest.Main(m) }

// TestMain owns the cached builds of the commands the tests start (cmdtest): calloutd for the
// layout's live tests, and Dispatch and the listener for the natslive build.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}
