//go:build !natslive

package core_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain owns the cached builds of the commands the tests start (cmdtest): calloutd for the
// layout's live tests. It sits in a file of its own so the plain build and the mutant runner's,
// layoutlive_test's among them, each hold it once; the natslive build, which also starts Dispatch
// and the listener, holds the one in permissions_live_test.go, which first takes its Postgres
// slots.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
