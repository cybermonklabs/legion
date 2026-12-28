package gcp_test

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// Each user the hub's authorization builds carries its kind, never rendered: one of each kind of
// NATSUserArgs, the webhook listener's host user among them, the hub's own listener and the session
// user. Each builder kind's grant is the one core.KindGrant gives that kind, and an explicit
// permissions user, whose grant is its own rules, has none there. The held render and the snapshot
// harness read the kind from here, so a user left without one fails this test.
func TestTheHubSetsEachUsersKind(t *testing.T) {
	t.Parallel()
	_, clickHouseKey := testnats.User(t)
	users := []gcp.NATSUserArgs{
		{Name: "example-host-a", NKey: keyA, MachineID: pulumi.StringRef("example-host-a")},
		{Name: "example-listener-a", NKey: keyD, ListenerMachineID: pulumi.StringRef("example-listener-a")},
		{Name: "example-webhook", NKey: "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", ListenerMachineID: pulumi.StringRef("example-webhook"), GitHubWebhook: true},
		{Name: "example-dispatch", NKey: keyC, DispatchMachineID: pulumi.StringRef("example-dispatch")},
		{Name: "example-daemon", NKey: "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", Daemon: true},
		{Name: "example-clickhouse", NKey: clickHouseKey, ClickHouse: true},
		{Name: "example-operator", NKey: keyB, Permissions: &gcp.PermissionsArgs{
			Publish:   nats.RulesArgs{Allow: []string{">"}, Deny: core.RequiredDenySubjects()},
			Subscribe: nats.RulesArgs{Allow: []string{">"}, Deny: []string{"$SYS.>"}},
		}},
	}
	auth, err := gcp.HubAuthorization(users, "envoy-hub", keyListener, &gcp.SessionUserArgs{Name: "example-sessions", NKey: keySessions})
	require.NoError(t, err)

	want := []struct {
		name          string
		kind          core.UserKind
		machineID     string
		githubWebhook bool
	}{
		{"example-host-a", core.KindHost, "example-host-a", false},
		{"example-listener-a", core.KindListenerHost, "example-listener-a", false},
		{"example-webhook", core.KindListenerHost, "example-webhook", true},
		{"example-dispatch", core.KindDispatch, "example-dispatch", false},
		{"example-daemon", core.KindDaemon, "", false},
		{"example-clickhouse", core.KindClickHouse, "", false},
		{"example-operator", core.KindPermissions, "", false},
		{"envoy-hub", core.KindListener, "envoy-hub", false},
		{"example-sessions", core.KindSession, "", false},
	}
	require.Len(t, auth.Users, len(want))
	for i, w := range want {
		u := auth.Users[i]
		require.Equal(t, w.name, u.Name)
		require.Equal(t, w.kind, u.Kind, "%s's kind", u.Name)
		grant, ok := core.KindGrant(u.Kind, w.machineID, w.githubWebhook)
		if u.Kind == core.KindPermissions {
			require.False(t, ok, "an explicit permissions user's grant is its own rules")
			continue
		}
		require.True(t, ok, "%s's kind has no grant", u.Name)
		require.Equal(t, grant.Publish.Allow, u.Publish.Allow, "%s's publish allow", u.Name)
		require.True(t, slices.Equal(grant.Publish.Deny, u.Publish.Deny[:len(grant.Publish.Deny)]), "%s's publish deny before the protected consumers'", u.Name)
		require.Equal(t, grant.Subscribe, *u.Subscribe, "%s's subscribe", u.Name)
	}
}
