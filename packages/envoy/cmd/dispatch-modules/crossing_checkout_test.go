//go:build bazel

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/testcheckout"
)

func runfilePath(t *testing.T, variable string) string {
	t.Helper()
	value := os.Getenv(variable)
	if value == "" {
		t.Fatalf("%s must name a runfile of crossing_check", variable)
	}
	if filepath.IsAbs(value) {
		return value
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), value)
}

func TestCrossingCheckout(t *testing.T) {
	root := os.Getenv("LEGION_TEST_CHECKOUT")
	if root == "" {
		root = testcheckout.RepositoryRoot(t)
	}
	var err error
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	state, err := prepareCrossingBase(t, root, runfilePath(t, "DISPATCH_CROSSING_BASE_STATE"), runfilePath(t, "DISPATCH_CROSSING_INPUTS"), sandboxTools{
		producer:      runfilePath(t, provenanceProgramEnv),
		bun:           runfilePath(t, "DISPATCH_CROSSING_BUN"),
		typescriptKey: runfilePath(t, "DISPATCH_CROSSING_TYPESCRIPT_KEY"),
		modules:       runfilePath(t, "DISPATCH_CROSSING_MODULES"),
	})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	_, err = checkWithOptions(repo, checkOptions{mode: checkCrossing, exact: true, baseState: state}, &stdout)
	t.Log(stdout.String())
	if err != nil {
		t.Fatalf("crossing checkout: %v", err)
	}
	if err := checkCrossingPlatforms(t, root); err != nil {
		t.Fatal(err)
	}
}
