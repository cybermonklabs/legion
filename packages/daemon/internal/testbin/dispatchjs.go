package testbin

import (
	"os"
	"path/filepath"
	"testing"
)

// DispatchJS is the bundle of the real `dispatch` command (packages/envoy-client/bin/dispatch.ts)
// that LEGION_TEST_DISPATCH_JS names, which a test runs with the pinned Bun as `bun <bundle> …`.
// Under Bazel the variable is the rlocationpath of //packages/envoy-client:dispatch_cli_bundle, the
// directory scripts/build-dispatch-cli.sh writes dispatch.js into, resolved under TEST_SRCDIR; in a
// build Job on the worker image it names that image's bundle itself
// (/opt/legion/pi-envoy/dist/dispatch.js). A name that holds no bundle fails the test. A run
// without the variable skips, except on GitHub Actions, as binary does for the pinned tools.
func DispatchJS(t *testing.T) string {
	t.Helper()
	path := os.Getenv("LEGION_TEST_DISPATCH_JS")
	switch {
	case path != "":
	case os.Getenv("GITHUB_ACTIONS") == "true":
		t.Fatal("LEGION_TEST_DISPATCH_JS is unset on GitHub Actions: the target that runs the dispatch command names //packages/envoy-client:dispatch_cli_bundle in its data and its rlocationpath in this variable")
	default:
		t.Skip("LEGION_TEST_DISPATCH_JS names no dispatch command bundle")
	}
	if !filepath.IsAbs(path) {
		root := os.Getenv("TEST_SRCDIR")
		if root == "" {
			t.Fatalf("LEGION_TEST_DISPATCH_JS=%s is a runfiles path, and TEST_SRCDIR, the root it is under, is unset", path)
		}
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, "dispatch.js")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("LEGION_TEST_DISPATCH_JS names no dispatch command bundle: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("LEGION_TEST_DISPATCH_JS names %s, which is not a regular file", path)
	}
	return path
}
