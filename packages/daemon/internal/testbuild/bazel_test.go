package testbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// TestABazelRunTakesOnlyItsOwnTreeAsTheCheckout drives bazelBinary with a declared dispatch: with
// RootEnv unset, or naming a directory inside TEST_TMPDIR (the test's own copy of its declared
// files), it takes the runfile; RootEnv naming a directory outside TEST_TMPDIR, beside it with
// the same prefix, a relative path, or any directory where TEST_TMPDIR is unset, is refused, naming
// the variable and the directory.
func TestABazelRunTakesOnlyItsOwnTreeAsTheCheckout(t *testing.T) {
	t.Parallel()
	srcdir := t.TempDir()
	binary := filepath.Join(srcdir, "_main", "dispatch")
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(t.TempDir(), "test-tmp")
	for _, tc := range []struct {
		name, root, tmp string
		taken           bool
	}{
		{name: "no checkout named", root: "", tmp: tmp, taken: true},
		{name: "the test's own copy", root: filepath.Join(tmp, "root"), tmp: tmp, taken: true},
		{name: "TEST_TMPDIR itself", root: tmp, tmp: tmp, taken: true},
		{name: "a checkout outside", root: filepath.Join(filepath.Dir(tmp), "checkout"), tmp: tmp},
		{name: "a sibling sharing the prefix", root: tmp + "-other/root", tmp: tmp},
		{name: "a path climbing out", root: filepath.Join(tmp, "..", "checkout"), tmp: tmp},
		{name: "a relative path", root: "root", tmp: tmp},
		{name: "no TEST_TMPDIR", root: filepath.Join(tmp, "root"), tmp: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				"LEGION_TEST_BUILD_BAZEL":    "1",
				"LEGION_TEST_BUILD_DISPATCH": "_main/dispatch",
				"TEST_SRCDIR":                srcdir,
				"TEST_TMPDIR":                tc.tmp,
				RootEnv:                      tc.root,
			}
			got, configured, err := bazelBinary(dispatchCommand, func(key string) string { return env[key] })
			if !configured {
				t.Fatalf("bazelBinary did not take the Bazel route with LEGION_TEST_BUILD_BAZEL set")
			}
			if tc.taken {
				if err != nil || got != binary {
					t.Fatalf("bazelBinary = %q, %v; want the declared %q", got, err, binary)
				}
				return
			}
			if err == nil {
				t.Fatalf("bazelBinary took %q with %s=%q and TEST_TMPDIR=%q; want a refusal", got, RootEnv, tc.root, tc.tmp)
			}
			if !strings.Contains(err.Error(), RootEnv) || !strings.Contains(err.Error(), tc.root) {
				t.Fatalf("the refusal %q names neither %s nor %q", err, RootEnv, tc.root)
			}
		})
	}
}
