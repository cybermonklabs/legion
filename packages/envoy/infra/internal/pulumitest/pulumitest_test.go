package pulumitest

import (
	"os"
	"path/filepath"
	"testing"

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

// Under Bazel the live tests run the plugin binary their target's data holds and never build one,
// so a target that lost the binary fails them rather than skips them: runfilePlugin refuses a
// missing runfile, naming the target that supplies it, and a runfile that is no executable file.
func TestRunfilePluginRefusesAMissingOrUnrunnableBinary(t *testing.T) {
	srcdir := t.TempDir()
	t.Setenv("TEST_SRCDIR", srcdir)
	t.Setenv("TEST_WORKSPACE", "_main")
	path := filepath.Join(srcdir, "_main", filepath.FromSlash(pluginRunfile))

	_, err := runfilePlugin()
	require.ErrorContains(t, err, "//packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live")

	require.NoError(t, os.MkdirAll(path, 0o755))
	_, err = runfilePlugin()
	require.ErrorContains(t, err, path+", is not an executable file")

	require.NoError(t, os.Remove(path))
	require.NoError(t, os.WriteFile(path, []byte("not a plugin"), 0o600))
	_, err = runfilePlugin()
	require.ErrorContains(t, err, path+", is not an executable file")
}
