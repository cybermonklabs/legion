//go:build gcpautomation

package gcp_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
)

func kubernetesPluginHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	install := exec.CommandContext(t.Context(), "pulumi", "plugin", "install", "resource", "kubernetes", "v4.35.0",
		"--file", declaredFile(t, "ENVOY_INFRA_KUBERNETES_PLUGIN"))
	install.Env = append(os.Environ(), "PULUMI_HOME="+home, "PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true", "PULUMI_SKIP_UPDATE_CHECK=true")
	output, err := install.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return home
}

func newAutomationStack(t *testing.T, home string, program pulumi.RunFunc) auto.Stack {
	t.Helper()
	ws, err := auto.NewLocalWorkspace(t.Context(), auto.Program(program), auto.WorkDir(t.TempDir()),
		auto.Project(workspace.Project{Name: tokens.PackageName("clustered-hub"), Runtime: workspace.NewProjectRuntimeInfo("go", nil)}),
		auto.EnvVars(map[string]string{
			"PULUMI_HOME": home, "PULUMI_BACKEND_URL": "file://" + t.TempDir(), "PULUMI_CONFIG_PASSPHRASE": "test",
			"PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION": "true", "PULUMI_DISABLE_REGISTRY_RESOLVE": "true",
			"PULUMI_IGNORE_AMBIENT_PLUGINS": "true", "PULUMI_SKIP_UPDATE_CHECK": "true",
		}))
	require.NoError(t, err)
	stack, err := auto.NewStack(t.Context(), "test", ws)
	require.NoError(t, err)
	return stack
}
