package paneuser_test

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// TestEveryTestCallsParallelOrSaysWhyNot holds the package's tests, of both its test packages, to
// the rule of a package whose tests run beside each other (testparallel.Require): each calls
// t.Parallel() first or says why not on its first line.
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
