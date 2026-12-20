package fixturegit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// A pinned jj that PATH reaches through a relative entry is found, and PinnedJJ answers it as an
// absolute path, which runs after the test moves to another directory: lookpath.Others keeps a
// relative entry as it is, and exec.Cmd would take a relative path against its own Dir. The
// relative entry holds a link to the pinned jj the test process's own PATH reaches, the one CI's
// install-jj puts at ~/.local/bin/jj, and is the only jj on the PATH the lookup reads.
func TestPinnedJJAnswersARelativeEntryAsAnAbsolutePath(t *testing.T) {
	// Not parallel: it sets the test process's PATH and changes its working directory.
	pinned := PinnedJJ(t)
	found, relative, err := findJJPins()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "relative-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pinned, filepath.Join(root, "relative-bin", "jj")); err != nil {
		t.Fatal(err)
	}
	// readJJPin walks up from the working directory to the jj rows (findJJPins), so the lookup's
	// working directory is root, which holds a link to the rows this test's own lookup found, at
	// the same path relative to it.
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(relative)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(found, relative), filepath.Join(root, relative)); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("PATH", "relative-bin")

	got := PinnedJJ(t)
	if want := filepath.Join(root, "relative-bin", "jj"); got != want {
		t.Fatalf("PinnedJJ answered %q for the relative PATH entry relative-bin, want the absolute %q", got, want)
	}
	t.Chdir(t.TempDir())
	command := exec.Command(got, "--version")
	command.Dir, command.Env = t.TempDir(), fixtureenv.Isolated(t.TempDir())
	if out, err := command.Output(); err != nil {
		t.Fatalf("the jj PinnedJJ answered, %s, run from another directory: %v (%s)", got, err, out)
	}
}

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
	runfiles := filepath.Join(top, "bazel-out", "bin", "packages", "daemon", "internal", "fixturegit", "fixturegit_test_", "fixturegit_test.runfiles")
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
