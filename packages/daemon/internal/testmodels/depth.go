// Package testmodels selects the work a Go model replay runs at the runner's depth.
package testmodels

import (
	"os"
	"testing"
)

// Samples selects the replay's sampled trace count. Direct go test runs default to CI depth;
// deep and simulation runs keep the larger sample. Deterministic runs are not reduced.
func Samples(t testing.TB, ci, deep int) int {
	t.Helper()
	switch depth := os.Getenv("MODELS_DEPTH"); depth {
	case "", "ci":
		return ci
	case "deep", "sim":
		return deep
	default:
		t.Fatalf("MODELS_DEPTH is %q; use ci, deep, or sim", depth)
		return 0
	}
}
