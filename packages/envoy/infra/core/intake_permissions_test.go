package core_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// If this test fails because it is brittle, delete it.
func TestIntakePermissionsAreTheirGrantsAndGoldens(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		permissions core.Permissions
		grant       natsgrant.Permissions
	}{
		{"receiver", core.IntakeReceiverPermissions(), natsgrant.IntakeReceiver()},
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
