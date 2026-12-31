//go:build censusautomation

package provider_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/natsproof"
)

// A program of its own deploys a login service on the hub of another one. The resource that stands for its
// Deployment, a gate of the census that reads nothing, gets a new setting only in an update that
// AccountKindsGate let go.
func TestAccountGateKindsEngineKeepsTheDeploymentUntilItsSettingMayGo(t *testing.T) {
	hub := accountgatetest.StartKinds(t)
	hub.SetProof(natsproof.LayoutKey, hub.Digest(hub.File()))
	hub.Login(0, accountgatetest.Program, "", false)
	given := censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)
	program := func(kinds string) pulumi.RunFunc {
		return func(ctx *pulumi.Context) error {
			var gate, deployment pulumi.CustomResourceState
			if err := ctx.RegisterResource("envoy-infra:index:AccountKindsGate", "login", pulumi.Map{
				"kubeconfig": pulumi.ToSecret(pulumi.String(hub.Kubeconfig)), "namespace": pulumi.String(accountgatetest.Namespace),
				"statefulSetName": pulumi.String(accountgatetest.StatefulSet), "serviceName": pulumi.String(accountgatetest.Service),
				"job": pulumi.Map{
					"namespace": pulumi.String(accountgatetest.JobNamespace), "serviceAccountName": pulumi.String(accountgatetest.JobAccount),
					"image": pulumi.String(accountgatetest.Image), "podLabels": pulumi.ToStringMap(accountgatetest.JobPodLabels),
				},
				"program": pulumi.String(accountgatetest.Program), "kinds": pulumi.String(kinds),
				"offersNative": pulumi.Bool(false), "admitsSharedLogins": pulumi.Bool(false),
			}, &gate, pulumi.Version("0.0.1")); err != nil {
				return err
			}
			inputs := censusAutomationProperties(nil, "output", given)
			inputs["dropUsers"] = pulumi.StringArray{pulumi.String(kinds)}
			return ctx.RegisterResource(censusGateToken, "login-deployment", inputs, &deployment, pulumi.Version("0.0.1"), pulumi.DependsOn([]pulumi.Resource{&gate}))
		}
	}
	stack := censusAutomationStack(t, nil, program("jsread"))
	for _, update := range []struct{ kinds, refusal, want string }{
		{"jsread", "", `["jsread"]`},
		{"jsread topology", "One update takes one step of an order", `["jsread"]`},
		{"jsread audit-read", "", `["jsread audit-read"]`},
	} {
		stack.Workspace().SetProgram(program(update.kinds))
		hub.Requests()
		_, err := stack.Preview(t.Context())
		require.NoError(t, err)
		require.Empty(t, hub.Requests(), "the requests of a preview")
		_, err = stack.Up(t.Context(), optup.ContinueOnError(), optup.Parallel(1))
		if update.refusal == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, update.refusal)
		}
		require.Equal(t, update.want, storedDropUsers(t, &stack, "login-deployment"), update.kinds)
	}
}
