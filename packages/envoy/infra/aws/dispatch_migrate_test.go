package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
)

func TestDispatchRunsMigrationsBeforeServicesTakeTraffic(t *testing.T) {
	t.Parallel()
	children, err := runDefaultDispatch(t, listenerDispatchArgs())
	require.NoError(t, err)
	require.Contains(t, children, "dispatch-migrate-task", "the app is not the migration runner")
	migration := containerDefinitions(t, children, "dispatch-migrate-task")[0]
	app := containerDefinitions(t, children, "dispatch-task")[0]
	require.Equal(t, []any{"migrate"}, migration["command"])
	require.Equal(t, app["image"], migration["image"], "migrations must come from the release being installed")
	require.Equal(t, app["secrets"], migration["secrets"], "the release passes must use the deployed configuration")
	require.NotContains(t, migration, "healthCheck")
	requireWaitsFor(t, children, "dispatch-migrate", "dispatch-database-bootstrap")
	requireWaitsFor(t, children, "dispatch-service", "dispatch-migrate")
	for _, resource := range []string{"dispatch-target-group", "dispatch-listener-rule", "dispatch-internal-cloudmap", "dispatch-internal-cloudmap-instance"} {
		requireWaitsFor(t, children, resource, "dispatch-migrate")
	}
	inputs := inputsOf(t, children, "dispatch-target-group")
	require.Equal(t, "/readyz", inputs["healthCheck"].(map[string]any)["path"])
	env, _ := dispatchContainerOf(t, children)
	require.Equal(t, "on", env["DISPATCH_MIGRATE_STEP"])
}

func TestDispatchMigrationTriggersFollowBootstrapInputs(t *testing.T) {
	t.Parallel()
	triggers := func(bootstrapID, engineVersion string) any {
		m := defaultDispatchMocks(t)
		computed := m.Computed
		m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
			id, outputs := computed(args)
			if args.Name == "dispatch-database-bootstrap" {
				id = bootstrapID
			}
			return id, outputs
		}
		args := listenerDispatchArgs()
		args.DatabaseEngineVersion = engineVersion
		require.NoError(t, runDispatch(t, m, args, false))
		children := componentChildren(t, m)
		requireWaitsFor(t, children, "dispatch-migrate", "dispatch-database-bootstrap")
		return inputsOf(t, children, "dispatch-migrate")["triggers"]
	}
	reviewed := triggers("previous-command", "17.12")
	require.Equal(t, reviewed, triggers("replacement-command", "17.12"),
		"replacing the command with the same inputs must preserve the saved migration plan")
	require.NotEqual(t, reviewed, triggers("replacement-command", "18.3"),
		"changing bootstrap inputs must still request a migration")
}

func TestDispatchDefersMigrationWhenImportedDataWillBeRestored(t *testing.T) {
	t.Parallel()
	args := minimalDispatchArgs()
	stopped := false
	args.StartService = &stopped
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	require.NotContains(t, children, "dispatch-migrate")
	require.Contains(t, children, "dispatch-restore-task")
}
