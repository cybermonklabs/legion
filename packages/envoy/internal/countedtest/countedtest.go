// Package countedtest finds the counted test binary a Bazel test target declares: its package's
// tests with coverage counters, which go_cover_test_binary (bazel/go/cover_test_binary.bzl) builds
// in a build action, which the target holds in its data and names in a variable of its env as its
// $(rlocationpath). Under go test no target declares one, and the test builds its own, except in a
// CI job, which builds none with the host go. It is an ordinary package rather than a _test.go
// file because Go cannot share test-only code across packages (see internal/ordertest).
package countedtest

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Declared is the path of the counted test binary the variable env names, and true, under Bazel,
// and "" and false under go test, where the test builds its own. Under Bazel it is an error when env
// names no binary or the target's runfiles do not hold it, and under go test in a GitHub Actions
// job it is always an error: the test then neither builds a binary nor skips.
func Declared(env string) (string, bool, error) {
	return declared(os.Getenv("TEST_SRCDIR"), os.Getenv("GITHUB_ACTIONS") == "true", env, os.Getenv(env))
}

func declared(srcdir string, actions bool, env, path string) (string, bool, error) {
	if srcdir == "" {
		if actions {
			return "", true, fmt.Errorf("a CI job builds no counted test binary with the host go: CI runs this test in its " +
				"package's counted Bazel part (COUNTED in its BUILD.bazel), from the binary go_cover_test_binary builds, " +
				"so name it there and in the skip_counted of the native leg's go_legs.py step (.github/workflows)")
		}
		return "", false, nil
	}
	if path == "" {
		return "", true, fmt.Errorf("under Bazel this test runs the counted test binary its target declares, and %s names none: "+
			"put the binary's go_cover_test_binary in the target's data and its $(rlocationpath) in %s", env, env)
	}
	binary := filepath.Join(srcdir, filepath.FromSlash(path))
	if _, err := os.Stat(binary); err != nil {
		return "", true, fmt.Errorf("the counted test binary %s names is not in this target's runfiles, so its data does not hold it: %w", env, err)
	}
	return binary, true, nil
}

// CountedImports is what a declared binary counts, each package's import path with its module ("" for
// the standard library), for a test that must count exactly its package and every package outside
// the standard library that it imports: go_cover_test_binary's <binary>.packages, refused unless it
// names the same packages as <binary>.imports, which the build lists from the package's sources
// whatever the target counts.
func CountedImports(binary string) (map[string]string, error) {
	counted, err := readList(binary + ".packages")
	if err != nil {
		return nil, err
	}
	imported, err := readList(binary + ".imports")
	if err != nil {
		return nil, err
	}
	return counted, sameSet(counted, imported)
}

func readList(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("a list go_cover_test_binary writes beside the counted test binary: %w", err)
	}
	defer file.Close()
	packages, err := readPackages(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return packages, nil
}

func sameSet(counted, imported map[string]string) error {
	var uncounted, unimported []string
	for pkg := range imported {
		if _, ok := counted[pkg]; !ok {
			uncounted = append(uncounted, pkg)
		}
	}
	for pkg := range counted {
		if _, ok := imported[pkg]; !ok {
			unimported = append(unimported, pkg)
		}
	}
	if len(uncounted) == 0 && len(unimported) == 0 {
		return nil
	}
	slices.Sort(uncounted)
	slices.Sort(unimported)
	return fmt.Errorf("the counted test binary counts %d packages, and its package and what it imports outside the standard library are %d: "+
		"it leaves uncounted %v and counts %v, which the package does not import; its go_cover_test_binary counts exactly those with "+
		"cover_imports and no coverpkg", len(counted), len(imported), uncounted, unimported)
}

// Inventory is the set of packages each profile of a counted test binary names: those its run of
// no test (-test.run=^$) names, every block of each counted package that has one, those that never
// ran with a count of 0. A counted package of declarations alone has no block, so it is in no
// profile, and a test holds each profile to this set, not to the packages the binary counts. dir is
// an empty directory for the run's profile and counter files; the run is in the test's own working
// directory, as the test's counted runs are.
func Inventory(binary, dir string) (map[string]bool, error) {
	profile := filepath.Join(dir, "inventory.out")
	run := exec.Command(binary, "-test.run=^$", "-test.count=1", "-test.coverprofile="+profile, "-test.gocoverdir="+dir)
	if out, err := run.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("the run of no test of the counted test binary %s: %w\n%s", binary, err, out)
	}
	file, err := os.Open(profile)
	if err != nil {
		return nil, fmt.Errorf("the counted test binary's run of no test wrote no profile: %w", err)
	}
	defer file.Close()
	inventory, err := readInventory(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", profile, err)
	}
	return inventory, nil
}

func readInventory(r io.Reader) (map[string]bool, error) {
	lines := bufio.NewScanner(r)
	if !lines.Scan() || !strings.HasPrefix(lines.Text(), "mode: ") {
		return nil, fmt.Errorf("a profile opens with its mode line, got %q", lines.Text())
	}
	packages := make(map[string]bool)
	for lines.Scan() {
		block, _, spaced := strings.Cut(lines.Text(), " ")
		file, _, positioned := strings.Cut(block, ":")
		if !spaced || !positioned || file == "" {
			return nil, fmt.Errorf("a line of a block, its statements and its count wanted, got %q", lines.Text())
		}
		packages[path.Dir(file)] = true
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("it names no block, so the binary counts nothing")
	}
	return packages, nil
}

func readPackages(r io.Reader) (map[string]string, error) {
	packages := make(map[string]string)
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		pkg, module, _ := strings.Cut(lines.Text(), " ")
		if pkg == "" || strings.ContainsAny(module, " \t") {
			return nil, fmt.Errorf("a line of an import path and, after one space, its module wanted, got %q", lines.Text())
		}
		if _, listed := packages[pkg]; listed {
			return nil, fmt.Errorf("%s is listed twice", pkg)
		}
		packages[pkg] = module
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("it lists no package, so the binary counts nothing")
	}
	return packages, nil
}
