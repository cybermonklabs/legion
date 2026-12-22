//go:build memory

package main

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// TestEveryMemoryTestCallsParallelOrSaysWhyNot holds every top-level test in the memory-tagged
// files to the parallelism rule in docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md. Each test calls t.Parallel() first or gives
// its reason for running alone in a // Not parallel: comment on its first line.
func TestEveryMemoryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.RequireTag(t, ".", "memory")
}
