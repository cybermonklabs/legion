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
	root := os.Getenv("DISPATCH_CROSSING_ROOT")
	if root == "" {
		root = os.Getenv("LEGION_TEST_CHECKOUT")
	}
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
	args := []string{"check", "--crossing", "--exact", "--base-state", state}
	var stdout, stderr bytes.Buffer
	status := run(filepath.Join(root, tables.EnvoyTree), args, &stdout, &stderr)
	t.Log(stdout.String())
	if status != 0 {
		t.Fatalf("crossing checkout exits %d:\n%s", status, &stderr)
	}
	if err := checkCrossingPlatforms(t, root); err != nil {
		t.Fatal(err)
	}
}
