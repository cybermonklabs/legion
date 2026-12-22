package fixturegit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Under Bazel the walk for the jj rows stops at the root of the test's runfiles (TEST_SRCDIR):
// above it, a test run outside the sandbox reaches the execroot's links into the live checkout,
// whose manifest no target declares. The tree here holds a whole manifest at its top, where those
// links would put one, and runfiles below it:
//   - the control, with TEST_SRCDIR unset: the walk from the runfiles reaches that manifest, so the
//     next case fails if the walk climbs past the runfiles;
//   - the runfiles lack the excerpt: the walk refuses, naming TEST_SRCDIR;
//   - the runfiles hold it: the walk finds it there;
//   - a scratch tree outside the runfiles, with TEST_SRCDIR still set, as the models command runs a
//     model's Go test: the walk reaches the tree's own manifest.
func TestFindJJPinsStaysInsideTheRunfiles(t *testing.T) {
	// Not parallel: it sets TEST_SRCDIR and changes the working directory.
	top := t.TempDir()
	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("tools:\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mkdir := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	found := func() string {
		t.Helper()
		dir, relative, err := findJJPins()
		if err != nil {
			return "error: " + err.Error()
		}
		return filepath.Join(dir, relative)
	}
	live := write(filepath.Join(top, ".github", "ci-tools.yaml"))
	runfiles := filepath.Join(top, "bazel-out", "bin", "packages", "daemon", "internal", "fixturegit", "jj_pin_lookup_test_", "jj_pin_lookup_test.runfiles")
	t.Chdir(mkdir(filepath.Join(runfiles, "_main", "packages", "daemon", "internal", "fixturegit")))

	t.Setenv("TEST_SRCDIR", "")
	if got := found(); got != live {
		t.Fatalf("control, TEST_SRCDIR unset: findJJPins found %q, want the manifest above the runfiles, %s", got, live)
	}
	t.Setenv("TEST_SRCDIR", runfiles)
	if got := found(); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "TEST_SRCDIR "+runfiles) {
		t.Fatalf("runfiles without the excerpt: findJJPins found %q, want a refusal naming TEST_SRCDIR %s rather than the manifest above them", got, runfiles)
	}
	excerpt := write(filepath.Join(runfiles, "_main", jjPinFiles[0]))
	if got := found(); got != excerpt {
		t.Fatalf("runfiles with the excerpt: findJJPins found %q, want %s", got, excerpt)
	}

	tree := filepath.Join(top, "tmp", "legion-models-1", "tree-1")
	treeManifest := write(filepath.Join(tree, ".github", "ci-tools.yaml"))
	t.Chdir(mkdir(filepath.Join(tree, "packages", "daemon", "internal", "fixturegit")))
	if got := found(); got != treeManifest {
		t.Fatalf("a scratch tree outside the runfiles, TEST_SRCDIR %s: findJJPins found %q, want the tree's manifest, %s", runfiles, got, treeManifest)
	}
}
