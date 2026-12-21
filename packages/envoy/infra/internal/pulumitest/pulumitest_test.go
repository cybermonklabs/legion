package pulumitest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/stretchr/testify/require"
)

// The live programs pin DockerPluginVersion, so a tarball of another version would leave the CLI
// downloading the pinned one unchecked. newHome refuses it by its name before it runs anything.
func TestNewHomeRefusesATarballOfAnotherVersion(t *testing.T) {
	t.Setenv(DockerPluginEnv, "/tmp/pulumi-resource-docker-v4.10.0-linux-amd64.tar.gz")
	dir, err := newHome()
	require.Empty(t, dir, "no PULUMI_HOME made")
	require.ErrorContains(t, err, DockerPluginEnv+"=/tmp/pulumi-resource-docker-v4.10.0-linux-amd64.tar.gz")
	require.ErrorContains(t, err, "v"+DockerPluginVersion)
}

// Under Bazel the live tests run the plugin their target's data holds and never build one, so a
// target that lost the binary fails them rather than builds it: runfilePlugin refuses a missing
// runfile and a runfile that is no executable file, and each refusal names the target that
// supplies it.
func TestRunfilePluginRefusesAMissingOrUnrunnableBinary(t *testing.T) {
	const target = "//packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live"
	path := fakeRunfiles(t)

	_, err := runfilePlugin()
	require.ErrorContains(t, err, target)

	require.NoError(t, os.MkdirAll(path, 0o755))
	_, err = runfilePlugin()
	require.ErrorContains(t, err, path+", is not an executable file")
	require.ErrorContains(t, err, target)

	require.NoError(t, os.Remove(path))
	require.NoError(t, os.WriteFile(path, []byte("not a plugin"), 0o600))
	_, err = runfilePlugin()
	require.ErrorContains(t, err, path+", is not an executable file")
	require.ErrorContains(t, err, target)
}

// The control: an executable file at the runfile path is the plugin the tests run.
func TestRunfilePluginReturnsTheTargetsBinary(t *testing.T) {
	path := fakeRunfiles(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, testexec.WriteFile(path, []byte("#!/bin/sh\n"), 0o700))

	got, err := runfilePlugin()
	require.NoError(t, err)
	require.Equal(t, path, got)
	require.Equal(t, PluginName, filepath.Base(got), "Pulumi looks for the plugin by this name in its directory")
}

// fakeRunfiles points Bazel's runfiles environment at a temporary tree and returns where the
// plugin's runfile sits in it.
func fakeRunfiles(t *testing.T) string {
	t.Helper()
	srcdir := t.TempDir()
	t.Setenv("TEST_SRCDIR", srcdir)
	t.Setenv("TEST_WORKSPACE", "_main")
	return filepath.Join(srcdir, "_main", filepath.FromSlash(pluginRunfile))
}
