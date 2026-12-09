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
	"sync"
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
// fork) changes nothing about which binary the test runs. On CI the install-jj action puts the
// pinned binary at ~/.local/bin/jj. A relative PATH entry is taken against the test's working
// directory at the lookup, so the path PinnedJJ answers is absolute and runs from any directory.
// The test logs the binary's path and its --version, and fails, naming the pin and each jj on PATH
// with its digest, when PATH holds none: a machine without the pinned jj fails the test by name
// rather than testing another binary.
func PinnedJJ(tb testing.TB) string {
	tb.Helper()
	row, ok := pinnedJJRows[runtime.GOARCH]
	if !ok {
		tb.Fatalf(".github/ci-tools.yaml pins no jj for %s", runtime.GOARCH)
	}
	pin, err := readRow(row)
	if err != nil {
		tb.Fatal(err)
	}
	found, _ := lookpath.Others(os.Getenv("PATH"), "jj", "")
	onPath := make([]string, len(found))
	for i, each := range found {
		onPath[i] = each.Path
	}
	// lookpath.Others keeps a relative entry as a shell does; exec.Cmd would take such a path
	// against its Dir, and the caller runs jj from directories of its own, so the scan answers an
	// absolute one.
	path, read := pinnedScan(onPath, pin.Digest)
	if path == "" {
		tb.Fatalf("PATH holds no jj whose sha256 is %s, the jj %s that .github/ci-tools.yaml (row %s) pins: this test tests that binary, and .github/actions/install-jj installs it. The jj on PATH: %s", pin.Digest, pin.Version, row, read)
	}
	command := exec.Command(path, "--version")
	command.Dir, command.Env = tb.TempDir(), fixtureenv.Isolated(tb.TempDir())
	out, err := command.Output()
	if err != nil {
		tb.Fatalf("the pinned jj %s at %s: --version: %v", pin.Version, path, err)
	}
	tb.Logf("the pinned jj %s (.github/ci-tools.yaml row %s, sha256 %s) is %s: %s", pin.Version, row, pin.Digest, path, strings.TrimSpace(string(out)))
	return path
}

// pinnedBazelRows are the rows of .github/ci-tools.yaml that pin bazelisk and the Bazel it runs, by
// GOARCH: each row's digest is the sha256 of the release binary itself.
var pinnedBazelRows = map[string][2]string{"amd64": {"bazelisk", "bazel"}, "arm64": {"bazelisk-aarch64", "bazel-aarch64"}}

// PinnedTool is one tool .github/ci-tools.yaml pins and the file of this machine's that holds its
// bytes: the row, its version and digest, the URL its primary source serves it at, and the path.
type PinnedTool struct {
	Row, Version, Digest, Primary, Path string
}

// PinnedBazel is the bazelisk and the Bazel that .github/ci-tools.yaml pins for this machine's
// architecture, for a test that serves .github/actions/setup-bazel the bytes of those two rows
// and then runs what it installs: bazelisk, the first bazelisk or bazel on the test process's PATH
// whose bytes have the bazelisk row's sha256 (the worker image's /usr/local/bin/bazelisk, or the
// bazel that setup-bazel puts on a runner's PATH); and Bazel, the binary of the bazel row's sha256
// where bazelisk keeps it, downloads/sha256/<digest>/bin/bazel under BAZELISK_HOME, under
// /opt/bazelisk (the worker image's) or under the user's cache directory. The test fails, naming
// the pin and each file it read, where the machine holds either binary nowhere: such a machine
// fails the test by name rather than testing another release. The two are found once for the
// test binary (pinnedBazel), and each test that asks logs them or fails with why they were not.
func PinnedBazel(tb testing.TB) (bazelisk, bazel PinnedTool) {
	tb.Helper()
	tools, err := pinnedBazel()
	if err != nil {
		tb.Fatal(err)
	}
	bazelisk, bazel = tools[0], tools[1]
	tb.Logf("the pinned bazelisk %s (row %s) is %s, and the pinned Bazel %s (row %s) is %s", bazelisk.Version, bazelisk.Row, bazelisk.Path, bazel.Version, bazel.Row, bazel.Path)
	return bazelisk, bazel
}

// pinnedBazel is PinnedBazel's bazelisk and Bazel, in that order, or why the machine holds one of
// them nowhere, read once for the whole test binary: the rows and the files are those of the
// first call's working directory, PATH and BAZELISK_HOME, so no later call reads the manifest or
// hashes the two binaries again.
var pinnedBazel = sync.OnceValues(func() ([2]PinnedTool, error) {
	var tools [2]PinnedTool
	rows, ok := pinnedBazelRows[runtime.GOARCH]
	if !ok {
		return tools, fmt.Errorf(".github/ci-tools.yaml pins no bazelisk or Bazel for %s", runtime.GOARCH)
	}
	for i, row := range rows {
		pin, err := readRow(row)
		if err != nil {
			return tools, err
		}
		tools[i] = PinnedTool{Row: row, Version: pin.Version, Digest: pin.Digest, Primary: pin.Primary}
	}
	var onPath []string
	for _, name := range []string{"bazelisk", "bazel"} {
		found, _ := lookpath.Others(os.Getenv("PATH"), name, "")
		for _, each := range found {
			onPath = append(onPath, each.Path)
		}
	}
	var homes []string
	if home := os.Getenv("BAZELISK_HOME"); home != "" {
		homes = append(homes, home)
	}
	homes = append(homes, "/opt/bazelisk")
	if cache, err := os.UserCacheDir(); err == nil {
		homes = append(homes, filepath.Join(cache, "bazelisk"))
	}
	var kept []string
	for _, home := range homes {
		kept = append(kept, filepath.Join(home, "downloads", "sha256", tools[1].Digest, "bin", "bazel"))
	}
	for i, paths := range [][]string{onPath, kept} {
		path, read := pinnedScan(paths, tools[i].Digest)
		if path == "" {
			return tools, fmt.Errorf("no file holds the %s %s whose sha256 is %s, which .github/ci-tools.yaml (row %s) pins: this test serves and runs that binary, which .github/actions/setup-bazel installs. The files read: %s", tools[i].Row, tools[i].Version, tools[i].Digest, tools[i].Row, read)
		}
		tools[i].Path = path
	}
	return tools, nil
})

// pinnedScan is the first of paths, made absolute, whose bytes have the sha256 digest, and ""
// where none has, with what each path held for the caller's failure: its error or its own sha256
// after it, and `none` for no path at all.
func pinnedScan(paths []string, digest string) (path, read string) {
	passed := make([]string, 0, len(paths))
	for _, each := range paths {
		absolute, err := filepath.Abs(each)
		if err != nil {
			passed = append(passed, fmt.Sprintf("%s (%v)", each, err))
			continue
		}
		sum, err := fileSHA256(absolute)
		if err != nil {
			passed = append(passed, fmt.Sprintf("%s (%v)", absolute, err))
			continue
		}
		if sum != digest {
			passed = append(passed, fmt.Sprintf("%s (sha256 %s)", absolute, sum))
			continue
		}
		return absolute, ""
	}
	if len(passed) == 0 {
		passed = append(passed, "none")
	}
	return "", strings.Join(passed, ", ")
}

// pinRow is what readRow reads of a row: its version, its digest and its primary URL.
type pinRow struct {
	Version, Digest, Primary string
}

// readRow reads row from the .github/ci-tools.yaml of the repository the test runs in, found by
// walking up from the test's working directory.
func readRow(row string) (pinRow, error) {
	dir, err := os.Getwd()
	if err != nil {
		return pinRow{}, err
	}
	var path string
	for {
		candidate := filepath.Join(dir, ".github", "ci-tools.yaml")
		if _, err := os.Stat(candidate); err == nil {
			path = candidate
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return pinRow{}, fmt.Errorf("no .github/ci-tools.yaml in the test's working directory or any above it")
		}
		dir = parent
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return pinRow{}, err
	}
	var tools struct {
		Tools []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
			Digest  string `yaml:"digest"`
			Primary string `yaml:"primary"`
		} `yaml:"tools"`
	}
	if err := yaml.Unmarshal(data, &tools); err != nil {
		return pinRow{}, fmt.Errorf("read %s: %w", path, err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == row {
			if tool.Version == "" || len(tool.Digest) != sha256.Size*2 {
				return pinRow{}, fmt.Errorf("%s's row %s has version %q and digest %q, want a version and a sha256", path, row, tool.Version, tool.Digest)
			}
			return pinRow{Version: tool.Version, Digest: tool.Digest, Primary: tool.Primary}, nil
		}
	}
	return pinRow{}, fmt.Errorf("%s has no row %s", path, row)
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
