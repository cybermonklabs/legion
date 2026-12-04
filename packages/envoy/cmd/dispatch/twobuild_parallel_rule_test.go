//go:build twobuild

// The rule of a package whose tests run beside each other, held over the two-build suite's files
// alone: the package's files of other builds do not keep it, so Require, which reads them all,
// cannot run here.

package main

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// TestEveryTwoBuildTestCallsParallelOrSaysWhyNot holds every top-level test of the twobuild files
// to the rule of a package whose tests run beside each other (testparallel.RequireTag;
// docs/testing.md, "A test in a package whose tests run beside each other"): each calls
// t.Parallel() as its first statement, or says on its first line, in a `// Not parallel:`
// comment, the call or bound that keeps it from running beside the others. It reads the files
// .github/scripts/go-tagged-tests.sh selects for the twobuild tag, and it is one of them, so that
// script puts it in the twobuild Go step of both dispatch-two-builds jobs, beside the rows it
// checks.
func TestEveryTwoBuildTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.RequireTag(t, ".", "twobuild")
}
