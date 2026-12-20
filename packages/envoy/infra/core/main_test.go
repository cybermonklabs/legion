package core_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain owns the cached builds of the commands the tests start (cmdtest): calloutd for the
// layout's live tests, and Dispatch and the listener for the natslive build. It sits in an
// untagged file so the plain build, the mutant runner's and the natslive build each hold it once.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
