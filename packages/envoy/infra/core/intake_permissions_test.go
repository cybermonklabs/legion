package core_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

// Each intake program's static set is its natsgrant grant entry for entry, the golden in
// testdata, and the allow lists the hub renders from it, so a change to either grant fails here
// until its golden changes with it.
func TestIntakePermissionsAreTheirGrantsAndGoldens(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		permissions core.Permissions
		grant       natsgrant.Permissions
	}{
		{"receiver", core.IntakeReceiverPermissions(), natsgrant.IntakeReceiver()},
		{"processor", core.IntakeProcessorPermissions(), natsgrant.IntakeProcessor()},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.grant.Publish, row.permissions.Publish.Allow)
			require.Equal(t, row.grant.PublishDeny, row.permissions.Publish.Deny)
			require.Equal(t, row.grant.Subscribe, row.permissions.Subscribe.Allow)
			require.Equal(t, row.grant.SubscribeDeny, row.permissions.Subscribe.Deny)
			data, err := os.ReadFile("testdata/intake-" + row.name + "-permissions.golden.json")
			require.NoError(t, err)
			var golden core.Permissions
			require.NoError(t, json.Unmarshal(data, &golden))
			require.Equal(t, golden, row.permissions)
			publish, subscribe := renderedRules(t, row.permissions)
			require.Equal(t, golden.Publish.Allow, publish)
			require.Equal(t, golden.Subscribe.Allow, subscribe)
		})
	}
}
