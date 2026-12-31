package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestDispatchRolloutDoesNotCopyPackagedDashboardAssets(t *testing.T) {
	t.Parallel()
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	for _, name := range []string{"dispatch-asset-copy-task", "dispatch-asset-copy-first-run", "dispatch-task-asset-read"} {
		_, registered := children[name]
		require.False(t, registered, "%s makes the deployment depend on an external copy of the dashboard", name)
	}
	require.Contains(t, children, "dispatch-files-bucket", "user uploads remain in the files bucket")
}

func TestDispatchBootsWithItsOwnStableVAPIDSecret(t *testing.T) {
	t.Parallel()
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	_, secrets := dispatchContainerOf(t, children)
	_, got := secrets["DISPATCH_PUSH_VAPID_KEY"]
	require.True(t, got, "browser push must keep its identity when the task is replaced")
	requireWaitsFor(t, children, "dispatch-task", "dispatch-push-vapid-key-version")
}

func TestDispatchSealsLegionStateTokensIntoOneFilePerProject(t *testing.T) {
	t.Parallel()
	in := inputs(t, *minimalDispatchArgs(), fromUpstream)
	in["legionStateTokens"] = property.New([]property.Value{
		property.New(map[string]property.Value{
			"project": property.New("APP"), "stateUrl": property.New("https://daemon.example.com"),
			"secret": fromUpstream("arn:aws:secretsmanager:us-west-2:000000000000:secret:example/state-reader-a1b2c3"),
		}),
	})
	m, _, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	env, appSecrets := dispatchContainerOf(t, children)
	require.Equal(t, "APP=https://daemon.example.com", env["DISPATCH_LEGION_STATE_TOKEN_URLS"])
	require.Equal(t, "/var/run/secrets/legion-state-tokens", env["DISPATCH_LEGION_STATE_TOKEN_DIR"])
	require.NotContains(t, appSecrets, "LEGION_STATE_TOKEN_0")
	containers := containerDefinitions(t, children, "dispatch-task")
	require.Contains(t, containers[0]["dependsOn"], map[string]any{"containerName": "legion-state-tokens", "condition": "SUCCESS"})
	writer := renderedContainerOf(t, children, "dispatch-task", "legion-state-tokens")
	require.Len(t, writer.Secrets, 1)
	require.Equal(t, "LEGION_STATE_TOKEN_0", writer.Secrets[0].Name)
	require.Equal(t, "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/state-reader-a1b2c3", writer.Secrets[0].ValueFrom)
}
