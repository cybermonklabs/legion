// Package countedtest finds the counted test binary a Bazel test target declares: its package's
// tests with coverage counters, which go_cover_test_binary (bazel/go/cover_test_binary.bzl) builds
// in a build action, which the target holds in its data and names in a variable of its env as its
// $(rlocationpath). Under go test no target declares one, and the test builds its own. It is an
// ordinary package rather than a _test.go file because Go cannot share test-only code across
// packages (see internal/ordertest).
package countedtest

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Declared is the path of the counted test binary the variable env names, and true, under Bazel,
// and "" and false under go test. Under Bazel it is an error when env names no binary or the
// target's runfiles do not hold it: the test then neither builds a binary nor skips.
func Declared(env string) (string, bool, error) {
	srcdir := os.Getenv("TEST_SRCDIR")
	if srcdir == "" {
		return "", false, nil
	}
	binary, err := declared(srcdir, env, os.Getenv(env))
	return binary, true, err
}

func declared(srcdir, env, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("under Bazel this test runs the counted test binary its target declares, and %s names none: "+
			"put the binary's go_cover_test_binary in the target's data and its $(rlocationpath) in %s", env, env)
	}
	binary := filepath.Join(srcdir, filepath.FromSlash(path))
	if _, err := os.Stat(binary); err != nil {
		return "", fmt.Errorf("the counted test binary %s names is not in this target's runfiles, so its data does not hold it: %w", env, err)
	}
	return binary, nil
}

// Packages is what a declared binary counts, as go_cover_test_binary lists it beside the binary
// (<binary>.packages): each package's import path, with its module, "" for the standard library.
func Packages(binary string) (map[string]string, error) {
	file, err := os.Open(binary + ".packages")
	if err != nil {
		return nil, fmt.Errorf("the list of the packages the counted test binary counts, which go_cover_test_binary writes beside it: %w", err)
	}
	defer file.Close()
	packages, err := readPackages(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file.Name(), err)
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
