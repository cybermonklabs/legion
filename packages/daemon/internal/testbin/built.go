package testbin

import (
	"fmt"
	"os"
	"path/filepath"
)

// Built is the executable Bazel built for the running test and its target names in variable, as
// the runfiles path $(rlocationpath <label>) gives, and whether the target names one. A test that
// would build a program of this repository with `go build` takes it here instead: Bazel compiles it
// once, keys the test on its bytes, and the test reads no source and runs no go command. Under go
// test no variable is set and the caller builds the program itself. A variable set to a path that is
// no executable file is an error, so a broken declaration is never answered with a host build.
func Built(variable string) (string, bool, error) {
	relative := os.Getenv(variable)
	if relative == "" {
		return "", false, nil
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		return "", true, fmt.Errorf("%s names %s, and TEST_SRCDIR, the runfiles it is a path of, is unset", variable, relative)
	}
	binary := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Stat(binary)
	if err != nil {
		return "", true, fmt.Errorf("%s names %s: %w", variable, relative, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", true, fmt.Errorf("%s names %s, which is no executable file", variable, binary)
	}
	return binary, true, nil
}
