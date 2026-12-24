package testbin

import (
	"os"
	"path/filepath"
	"testing"
)

func DispatchJS(t *testing.T) string {
	t.Helper()
	path := os.Getenv("LEGION_TEST_DISPATCH_JS")
	switch {
	case path != "":
	case os.Getenv("GITHUB_ACTIONS") == "true":
		t.Fatal("LEGION_TEST_DISPATCH_JS is unset on GitHub Actions: the target that runs the dispatch command names //packages/envoy-client:dispatch_js in its data and its rlocationpath in this variable")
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
