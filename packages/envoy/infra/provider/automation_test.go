//go:build censusautomation

package provider_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optdestroy"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optpreview"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func TestMain(m *testing.M) { os.Exit(pulumitest.Main(m)) }

func automationStack(t *testing.T, program pulumi.RunFunc) auto.Stack {
	t.Helper()
	path := os.Getenv("ENVOY_CENSUS_PLUGIN")
	require.NotEmpty(t, path, "ENVOY_CENSUS_PLUGIN names the prebuilt plugin; this test never builds or downloads it")
	plugin := pulumitest.PluginAt(t, path)
	project := "provider-automation"
	values := map[string]string{
		"PULUMI_BACKEND_URL": "file://" + t.TempDir(), "PULUMI_CONFIG_PASSPHRASE": "fixture",
		"PULUMI_SKIP_UPDATE_CHECK": "true", "PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION": "true",
		"PULUMI_DISABLE_REGISTRY_RESOLVE": "true", "PULUMI_IGNORE_AMBIENT_PLUGINS": "true",
	}
	stack, err := auto.NewStackInlineSource(t.Context(), "test", project, program,
		auto.WorkDir(t.TempDir()), auto.PulumiHome(pulumitest.Home(t)), auto.EnvVars(values),
		auto.Project(workspace.Project{
			Name: tokens.PackageName(project), Runtime: workspace.NewProjectRuntimeInfo("go", nil),
			Plugins: &workspace.Plugins{Providers: []workspace.PluginOptions{{Name: "envoy-infra", Version: "0.0.1", Path: filepath.Dir(plugin)}}},
		}))
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, err := stack.Destroy(ctx, optdestroy.Parallel(1))
		require.NoError(t, err)
		require.NoError(t, stack.Workspace().RemoveStack(ctx, stack.Name()))
	})
	return stack
}

// A preview prints no value of an input that AccountGate refuses, be it of another form or of another type.
func TestAccountGateEnginePrintsNoValueThatItRefuses(t *testing.T) {
	const secret = "example-secret"
	var inputs pulumi.Map
	stack := automationStack(t, func(ctx *pulumi.Context) error {
		var gate pulumi.CustomResourceState
		return ctx.RegisterResource("envoy-infra:index:AccountGate", "accounts", inputs, &gate, pulumi.Version("0.0.1"))
	})
	for _, row := range []struct {
		name, input, refusal string
		value                pulumi.Input
	}{
		{"its own inputs", "chartValuesHash", "", pulumi.String(strings.Repeat("a", 64))},
		{"a value of another form", "chartValuesHash", "chartValuesHash: it is the output chartValuesHash of the hub", pulumi.String(secret)},
		{"a value of another type", "kubeconfig", "AccountGateInputs.kubeconfig", pulumi.Map{"token": pulumi.String(secret)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs = pulumi.Map{
				"kubeconfig": pulumi.String("example"), "namespace": pulumi.String("example"), "statefulSetName": pulumi.String("example"),
				"serviceName": pulumi.String("example"), "accounts": pulumi.String("none"), "fileConfigMapName": pulumi.String("example"),
				"compareJob": pulumi.Map{
					"namespace": pulumi.String("example"), "serviceAccountName": pulumi.String("example"),
					"image": pulumi.String("example.invalid/envoy@sha256:" + strings.Repeat("a", 64)), "podLabels": pulumi.StringMap{},
				},
			}
			inputs[row.input] = pulumi.ToSecret(row.value)
			_, err := stack.Preview(t.Context(), optpreview.Parallel(1))
			if row.refusal == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.NotContains(t, err.Error(), secret)
			require.ErrorContains(t, err, row.refusal)
		})
	}
}
