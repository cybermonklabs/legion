package liveprogram

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A program missing from the runfiles is named in the error that fails the test running it: one
// whose variable names no runfiles path, as under a plain go test, one whose path holds no file,
// one whose file is not executable, and every program when no runfiles directory is set. A
// program that is there is found at its path, and the control finds every program once each is
// there.
func TestAProgramMissingFromTheRunfilesIsNamed(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "repo", "bin")
	present := Program{"present-program", "LIVEPROGRAM_TEST_PRESENT"}
	unnamed := Program{"unnamed-program", "LIVEPROGRAM_TEST_UNNAMED"}
	absent := Program{"absent-program", "LIVEPROGRAM_TEST_ABSENT"}
	t.Setenv("RUNFILES_DIR", root)
	t.Setenv("TEST_SRCDIR", "")
	t.Setenv(present.Env, "repo/bin/present")
	t.Setenv(unnamed.Env, "")
	t.Setenv(absent.Env, "repo/bin/absent")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "present"), []byte("#!/bin/sh\n"), 0o755))

	paths, err := Paths(present, unnamed, absent)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unnamed-program is missing from the runfiles: LIVEPROGRAM_TEST_UNNAMED names no runfiles path")
	require.Contains(t, err.Error(), "absent-program is missing from the runfiles")
	require.NotContains(t, err.Error(), "present-program")
	require.Equal(t, filepath.Join(bin, "present"), paths[0])

	require.NoError(t, os.WriteFile(filepath.Join(bin, "absent"), []byte("#!/bin/sh\n"), 0o644))
	_, err = Paths(absent)
	require.ErrorContains(t, err, "absent-program is missing from the runfiles: "+filepath.Join(bin, "absent")+" is not an executable file")

	t.Setenv("RUNFILES_DIR", "")
	_, err = Paths(present)
	require.ErrorContains(t, err, "present-program is missing from the runfiles: neither RUNFILES_DIR nor TEST_SRCDIR is set")

	t.Setenv("TEST_SRCDIR", root)
	require.NoError(t, os.Chmod(filepath.Join(bin, "absent"), 0o755))
	t.Setenv(unnamed.Env, "repo/bin/present")
	paths, err = Paths(present, unnamed, absent)
	require.NoError(t, err, "control: every program is in the runfiles")
	require.Equal(t, []string{filepath.Join(bin, "present"), filepath.Join(bin, "present"), filepath.Join(bin, "absent")}, paths)
}
