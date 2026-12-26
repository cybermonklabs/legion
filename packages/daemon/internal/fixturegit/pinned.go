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

var pinnedJJRows = map[string]string{"amd64": "jj", "arm64": "jj-aarch64"}

func PinnedJJ(tb testing.TB) string {
	tb.Helper()
	row, version, digest := jjPinForArch(tb)
	found, _ := lookpath.Others(os.Getenv("PATH"), "jj", "")
	passed := make([]string, 0, len(found))
	for _, each := range found {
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
	tb.Fatalf("PATH holds no jj whose sha256 is %s, the jj %s that .github/ci-tools.yaml (row %s) pins: this test tests that binary, which a Bazel test that declares the tool jj (bazel/tools/defs.bzl) has first on PATH. The jj on PATH: %s", digest, version, row, strings.Join(passed, ", "))
	return ""
}

func PinnedJJVersion(tb testing.TB) string {
	tb.Helper()
	_, version, _ := jjPinForArch(tb)
	return version
}

func jjPinForArch(tb testing.TB) (row, version, digest string) {
	tb.Helper()
	row, ok := pinnedJJRows[runtime.GOARCH]
	if !ok {
		tb.Fatalf(".github/ci-tools.yaml pins no jj for %s", runtime.GOARCH)
	}
	version, digest, err := readJJPin(row)
	if err != nil {
		tb.Fatal(err)
	}
	return row, version, digest
}

var jjPinFiles = []string{
	filepath.Join("packages", "daemon", "internal", "fixturegit", "jj_rows.yaml"),
	filepath.Join(".github", "ci-tools.yaml"),
}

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
