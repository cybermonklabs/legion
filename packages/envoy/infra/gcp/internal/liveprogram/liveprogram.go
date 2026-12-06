// Package liveprogram finds the programs gcp's natslive tests run as processes (nats-server, the
// config reloader, the exporter and helm) in the test's Bazel runfiles, where gcp_test's
// BUILD.bazel puts them, so a test installs nothing and fetches nothing when it runs.
package liveprogram

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Program is a program a test runs: its name, and the variable its target's BUILD.bazel sets to the
// program's runfiles path ($(rlocationpath ...) in the go_test's env).
type Program struct{ Name, Env string }

// Paths returns the path of each of programs in the test's runfiles, in programs' order, or an
// error naming each program that is not there. The runfiles are $RUNFILES_DIR's, else
// $TEST_SRCDIR's, as Bazel sets them for a test; a plain go test sets neither, nor any program's
// variable, so there every program is missing.
func Paths(programs ...Program) ([]string, error) {
	root := os.Getenv("RUNFILES_DIR")
	if root == "" {
		root = os.Getenv("TEST_SRCDIR")
	}
	paths := make([]string, len(programs))
	var errs []error
	for i, p := range programs {
		rel := os.Getenv(p.Env)
		if rel == "" {
			errs = append(errs, fmt.Errorf("%s is missing from the runfiles: %s names no runfiles path, which gcp_test's BUILD.bazel gives it under bazel test --config=natslive", p.Name, p.Env))
			continue
		}
		if root == "" {
			errs = append(errs, fmt.Errorf("%s is missing from the runfiles: neither RUNFILES_DIR nor TEST_SRCDIR is set", p.Name))
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s is missing from the runfiles: %w", p.Name, err))
			continue
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			errs = append(errs, fmt.Errorf("%s is missing from the runfiles: %s is not an executable file", p.Name, path))
			continue
		}
		paths[i] = path
	}
	return paths, errors.Join(errs...)
}
