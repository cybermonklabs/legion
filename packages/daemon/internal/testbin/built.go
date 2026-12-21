package testbin

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
)

// Runfile is the path of what the running test's target names in variable, as the runfiles path
// $(rlocationpath <label>) gives, and whether the target names one. A target names in variable a
// file or directory of its data that Bazel built, so the test reads no source and runs no build of
// its own. Under go test no variable is set, and the caller makes the thing itself. A variable set
// outside a Bazel test, where there is no runfiles root, or to a path the runfiles do not hold, is
// an error, so a broken declaration is never answered with a host build.
func Runfile(variable string) (string, bool, error) {
	relative := os.Getenv(variable)
	if relative == "" {
		return "", false, nil
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" {
		return "", true, fmt.Errorf("%s names the runfile %s, and neither RUNFILES_DIR nor TEST_SRCDIR says where this test's runfiles are", variable, relative)
	}
	path := filepath.Join(root, filepath.FromSlash(relative))
	if _, err := os.Stat(path); err != nil {
		return "", true, fmt.Errorf("%s names the runfile %s, which is not at %s: %w", variable, relative, path, err)
	}
	return path, true, nil
}

// Built is Runfile for an executable: a test that would build a program of this repository with
// `go build` takes Bazel's build of it here instead, keyed on its bytes. What variable names must
// be an executable file.
func Built(variable string) (string, bool, error) {
	binary, named, err := Runfile(variable)
	if err != nil || !named {
		return "", named, err
	}
	info, err := os.Stat(binary)
	if err != nil {
		return "", true, fmt.Errorf("%s names %s: %w", variable, binary, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", true, fmt.Errorf("%s names %s, which is no executable file", variable, binary)
	}
	return binary, true, nil
}
