package fixturegit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

// pinnedJJRows are the rows of .github/ci-tools.yaml that pin jj, by GOARCH: each row's digest is
// the sha256 of the jj binary itself, the `./jj` member of the release tarball.
var pinnedJJRows = map[string]string{"amd64": "jj", "arm64": "jj-aarch64"}

// PinnedJJ is the jj that .github/ci-tools.yaml pins for this machine's architecture, for a test of
// what the pinned jj does: the first jj on the test process's PATH whose bytes have the pin's
// sha256, wherever it stands on PATH, so another jj in front of it (a dev box's own build, a
// fork) changes nothing about which binary the test runs. On CI it is the target's declared jj
// tool (bazel/tools/defs.bzl), which holds the same pin. A relative PATH entry is taken against
// the test's working directory at the lookup, so the path PinnedJJ answers is absolute and runs
// from any directory.
// The test logs the binary's path and its --version, and fails, naming the pin and each jj on PATH
// with its digest, when PATH holds none: a machine without the pinned jj fails the test by name
// rather than testing another binary.
func PinnedJJ(tb testing.TB) string {
	tb.Helper()
	row, ok := pinnedJJRows[runtime.GOARCH]
	if !ok {
		tb.Fatalf(".github/ci-tools.yaml pins no jj for %s", runtime.GOARCH)
	}
	version, digest, err := readJJPin(row)
	if err != nil {
		tb.Fatal(err)
	}
	found, _ := lookpath.Others(os.Getenv("PATH"), "jj", "")
	passed := make([]string, 0, len(found))
	for _, each := range found {
		// lookpath.Others keeps a relative entry as a shell does; exec.Cmd would take such a path
		// against its Dir, and the caller runs jj from directories of its own.
		path, err := filepath.Abs(each.Path)
		if err != nil {
			passed = append(passed, fmt.Sprintf("%s (%v)", each.Path, err))
			continue
		}
		sum, err := fileSHA256(path)
		if err != nil {
			passed = append(passed, fmt.Sprintf("%s (%v)", path, err))
			continue
		}
		if sum != digest {
			passed = append(passed, fmt.Sprintf("%s (sha256 %s)", path, sum))
			continue
		}
		command := exec.Command(path, "--version")
		command.Dir, command.Env = tb.TempDir(), fixtureenv.Isolated(tb.TempDir())
		out, err := command.Output()
		if err != nil {
			tb.Fatalf("the pinned jj %s at %s: --version: %v", version, path, err)
		}
		tb.Logf("the pinned jj %s (.github/ci-tools.yaml row %s, sha256 %s) is %s: %s", version, row, digest, path, strings.TrimSpace(string(out)))
		return path
	}
	if len(passed) == 0 {
		passed = append(passed, "none")
	}
	tb.Fatalf("PATH holds no jj whose sha256 is %s, the jj %s that .github/ci-tools.yaml (row %s) pins: this test tests that binary, and the target's declared jj tool (bazel/tools/defs.bzl) supplies it. The jj on PATH: %s", digest, version, row, strings.Join(passed, ", "))
	return ""
}

// jjPinFiles are the files readJJPin takes the jj rows from, each relative to the directory it is
// found in, in the order it looks for them there: under Bazel a test's runfiles hold this package's
// :jj_rows, the jj rows of .github/ci-tools.yaml alone, so a change to any other row re-keys none of
// the tests that link this package; a plain go test reads the checkout's whole manifest.
var jjPinFiles = []string{
	filepath.Join("packages", "daemon", "internal", "fixturegit", "jj_rows.yaml"),
	filepath.Join(".github", "ci-tools.yaml"),
}

// findJJPins is the first of jjPinFiles found walking up from the test's working directory: the
// directory it is in, and its path relative to that directory. Under Bazel, whose go_test starts in
// its runfiles (TEST_SRCDIR), the walk stops at their root: above it, a test run outside the
// sandbox reaches the execroot's links into the live checkout, whose manifest no target declares,
// so a target whose data lost :jj_rows fails by name rather than read it. A test whose working
// directory is outside the runfiles walks up to the file system's root: a plain go test, and one
// a program starts in a tree of its own while TEST_SRCDIR is still set, as the models command
// starts a model's Go test in its scratch tree.
func findJJPins() (dir, relative string, err error) {
	dir, err = os.Getwd()
	if err != nil {
		return "", "", err
	}
	dir = filepath.Clean(dir)
	top := runfilesRoot(dir)
	for {
		for _, candidate := range jjPinFiles {
			if _, err := os.Stat(filepath.Join(dir, candidate)); err == nil {
				return dir, candidate, nil
			}
		}
		parent := filepath.Dir(dir)
		if dir == top {
			return "", "", fmt.Errorf("none of %s in the test's working directory or any above it up to the root of its runfiles, TEST_SRCDIR %s: a Bazel test that links this package holds //packages/daemon/internal/fixturegit:jj_rows through the package's data", strings.Join(jjPinFiles, ", "), top)
		}
		if parent == dir {
			return "", "", fmt.Errorf("none of %s in the test's working directory or any above it", strings.Join(jjPinFiles, ", "))
		}
		dir = parent
	}
}

// runfilesRoot is TEST_SRCDIR, the root of a Bazel test's runfiles, where dir is inside it, and
// empty where it is not, or where TEST_SRCDIR is unset or not absolute.
func runfilesRoot(dir string) string {
	root := os.Getenv("TEST_SRCDIR")
	if !filepath.IsAbs(root) {
		return ""
	}
	root = filepath.Clean(root)
	if rel, err := filepath.Rel(root, dir); err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	return root
}

// readJJPin reads the version and digest of row from the jj rows of the repository the test runs
// in (findJJPins).
func readJJPin(row string) (version, digest string, err error) {
	dir, relative, err := findJJPins()
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(dir, relative)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	var tools struct {
		Tools []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
			Digest  string `yaml:"digest"`
		} `yaml:"tools"`
	}
	if err := yaml.Unmarshal(data, &tools); err != nil {
		return "", "", fmt.Errorf("read %s: %w", path, err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == row {
			if tool.Version == "" || len(tool.Digest) != sha256.Size*2 {
				return "", "", fmt.Errorf("%s's row %s has version %q and digest %q, want a version and a sha256", path, row, tool.Version, tool.Digest)
			}
			return tool.Version, tool.Digest, nil
		}
	}
	return "", "", fmt.Errorf("%s has no row %s", path, row)
}

// fileSHA256 is the hex sha256 of the file at path.
func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
