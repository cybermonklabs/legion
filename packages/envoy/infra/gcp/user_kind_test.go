package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/testnats"
)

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
	protected := exampleArgs().ProtectedConsumers
	protected.ListenerMachineIDs = append(protected.ListenerMachineIDs, "example-webhook")
	auth, err := gcp.HubAuthorization(users, "envoy-hub", keyListener, &gcp.SessionUserArgs{Name: "example-sessions", NKey: keySessions}, protected)
	require.NoError(t, err)

	want := []struct {
		name string
		kind core.UserKind
	}{
		{"example-host-a", core.KindHost},
		{"example-listener-a", core.KindListenerHost},
		{"example-webhook", core.KindListenerHost},
		{"example-dispatch", core.KindDispatch},
		{"example-daemon", core.KindDaemon},
		{"example-clickhouse", core.KindClickHouse},
		{"example-operator", core.KindPermissions},
		{"envoy-hub", core.KindListener},
		{"example-sessions", core.KindSession},
	}
	require.Len(t, auth.Users, len(want))
	for i, w := range want {
		u := auth.Users[i]
		require.Equal(t, w.name, u.Name)
		require.Equal(t, w.kind, u.Kind, "%s's kind", u.Name)
	}
}
