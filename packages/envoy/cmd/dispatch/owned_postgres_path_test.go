package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ownedPostgresBinary(binaryEnv string) (string, error) {
	value, root := os.Getenv(binaryEnv), os.Getenv("TEST_SRCDIR")
	if root == "" && os.Getenv("RUNFILES_DIR") == "" && filepath.IsAbs(value) {
		return value, nil
	}
	if root == "" || !filepath.IsLocal(value) {
		return "", fmt.Errorf("%s=%q must name the pinned Postgres binary in TEST_SRCDIR, or name it by an absolute path outside Bazel", binaryEnv, value)
	}
	return filepath.Join(root, value), nil
}

func TestTheOwnedPostgresBinaryIsARunfilesPathUnderBazelAndAnAbsolutePathOutsideIt(t *testing.T) {
	// Not parallel: t.Setenv of TEST_SRCDIR, RUNFILES_DIR and the binary's variable.
	const variable = "DISPATCH_TEST_OWNED_POSTGRES_PATH_RULE"
	runfiles := t.TempDir()
	for _, row := range []struct {
		name, srcdir, runfilesDir, value string
		want                             string
	}{
		{name: "a runfiles path under Bazel", srcdir: runfiles, value: "postgres/bin/postgres", want: filepath.Join(runfiles, "postgres", "bin", "postgres")},
		{name: "an absolute path under Bazel", srcdir: runfiles, value: "/opt/postgres/bin/postgres"},
		{name: "a path that leaves the runfiles", srcdir: runfiles, value: "../postgres/bin/postgres"},
		{name: "no value under Bazel", srcdir: runfiles},
		{name: "an absolute path outside Bazel", value: "/opt/postgres/bin/postgres", want: "/opt/postgres/bin/postgres"},
		{name: "an absolute path with only RUNFILES_DIR set", runfilesDir: runfiles, value: "/opt/postgres/bin/postgres"},
		{name: "a relative path outside Bazel", value: "postgres/bin/postgres"},
		{name: "no value outside Bazel"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("TEST_SRCDIR", row.srcdir)
			t.Setenv("RUNFILES_DIR", row.runfilesDir)
			t.Setenv(variable, row.value)
			got, err := ownedPostgresBinary(variable)
			if row.want == "" {
				if err == nil || !strings.Contains(err.Error(), variable+"=") {
					t.Fatalf("ownedPostgresBinary() = %q, %v; want a refusal naming %s", got, err, variable)
				}
				return
			}
			if err != nil || got != row.want {
				t.Fatalf("ownedPostgresBinary() = %q, %v; want %q", got, err, row.want)
			}
		})
	}
}
