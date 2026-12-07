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
	version, digest, err := readPin(row)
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
	tb.Fatalf("PATH holds no jj whose sha256 is %s, the jj %s that .github/ci-tools.yaml (row %s) pins: this test tests that binary, and .github/actions/install-jj installs it. The jj on PATH: %s", digest, version, row, strings.Join(passed, ", "))
	return ""
}

// PinnedMise is the first mise on the test process's PATH, as an absolute path, which must be the
// release .github/ci-tools.yaml pins (row mise), for a test of what that release does: the row's
// digest is the release tarball's, not the binary's, so the binary is held to the row's version by
// what its `mise --version` prints first. The test fails, naming both versions, when that mise is
// another release, and when PATH holds no mise: such a machine fails the test by name rather than
// testing another release. On CI .github/actions/install-mise installs the pinned one.
func PinnedMise(tb testing.TB) string {
	tb.Helper()
	version, _, err := readPin("mise")
	if err != nil {
		tb.Fatal(err)
	}
	found, err := exec.LookPath("mise")
	if err != nil {
		tb.Fatalf("PATH holds no mise: this test runs mise %s, which .github/ci-tools.yaml (row mise) pins: %v", version, err)
	}
	path, err := filepath.Abs(found)
	if err != nil {
		tb.Fatal(err)
	}
	// The read runs with an empty mise home: no data, configuration, cache or state of the
	// machine's, and an empty global configuration file (mise reads /dev/null as a file of no type
	// it knows, and fails on it).
	home := tb.TempDir()
	global := filepath.Join(home, "mise-config.toml")
	if err := os.WriteFile(global, nil, 0o600); err != nil {
		tb.Fatal(err)
	}
	command := exec.Command(path, "--version")
	command.Dir = tb.TempDir()
	command.Env = append(fixtureenv.Isolated(home),
		"MISE_DATA_DIR="+filepath.Join(home, "mise-data"), "MISE_CONFIG_DIR="+filepath.Join(home, "mise-config"),
		"MISE_CACHE_DIR="+filepath.Join(home, "mise-cache"), "MISE_STATE_DIR="+filepath.Join(home, "mise-state"),
		"MISE_GLOBAL_CONFIG_FILE="+global)
	out, err := command.Output()
	if err != nil {
		tb.Fatalf("the mise on PATH, %s: --version: %v", path, err)
	}
	if fields := strings.Fields(string(out)); len(fields) == 0 || fields[0] != version {
		tb.Fatalf("the mise on PATH, %s, is %q, not mise %s, which .github/ci-tools.yaml (row mise) pins: this test tests that release", path, strings.TrimSpace(string(out)), version)
	}
	tb.Logf("the pinned mise %s (.github/ci-tools.yaml row mise) is %s", version, path)
	return path
}

// readPin reads the version and digest of row from the .github/ci-tools.yaml of the repository
// the test runs in, found by walking up from the test's working directory.
func readPin(row string) (version, digest string, err error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", "", err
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
			return "", "", fmt.Errorf("no .github/ci-tools.yaml in the test's working directory or any above it")
		}
		dir = parent
	}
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
