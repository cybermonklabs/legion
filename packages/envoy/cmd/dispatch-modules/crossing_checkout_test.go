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
	state := os.Getenv("DISPATCH_CROSSING_BASE_STATE")
	if state == "" {
		t.Fatal("DISPATCH_CROSSING_BASE_STATE must name the staged dispatch_crossing_base state")
	}
	if !filepath.IsAbs(state) {
		state = filepath.Join(os.Getenv("TEST_SRCDIR"), state)
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	_, err = checkWithOptions(repo, checkOptions{crossingOnly: true, exact: true, baseState: state}, &stdout)
	t.Log(stdout.String())
	if err != nil {
		t.Fatalf("crossing checkout: %v", err)
	}
	if err := checkCrossingPlatforms(t, root); err != nil {
		t.Fatal(err)
	}
}
