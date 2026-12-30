package gcp

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func protectedHubArgs() *ProtectedConsumersArgs {
	return &ProtectedConsumersArgs{
		Projects:           []string{"INFRA"},
		ListenerMachineIDs: []string{"envoy-hub", "dispatch", "gke", "host-a", "edge-a"},
	}
}

func protectedHubUser(t *testing.T, name string) NATSUserArgs {
	t.Helper()
	_, key := testnats.User(t)
	return NATSUserArgs{Name: name, NKey: key}
}

func protectedHubKind(t *testing.T, kind core.UserKind, machineID string) core.Permissions {
	t.Helper()
	grant, ok := core.KindGrant(kind, machineID, false)
	require.True(t, ok, "%s has no grant", kind)
	return grant
}

func protectedHubRules(t *testing.T, auth core.Authorization, name string) core.Permissions {
	t.Helper()
	for _, user := range auth.Users {
		if user.Name == name {
			return core.Permissions{Publish: *user.Publish, Subscribe: *user.Subscribe}
		}
	}
	t.Fatalf("authorization has no user %q", name)
	return core.Permissions{}
}

func TestProtectedConsumerHubDeniesEachNatsgrantUser(t *testing.T) {
	t.Parallel()
	listener := protectedHubUser(t, "gke")
	listener.ListenerMachineID, listener.GitHubWebhook = pulumi.StringRef("gke"), true
	plainListener := protectedHubUser(t, "edge-a")
	plainListener.ListenerMachineID = pulumi.StringRef("edge-a")
	daemon := protectedHubUser(t, "daemon")
	daemon.Daemon = true
	dispatch := protectedHubUser(t, "dispatch")
	dispatch.DispatchMachineID = pulumi.StringRef("dispatch")
	host := protectedHubUser(t, "host-a")
	host.MachineID = pulumi.StringRef("host-a")
	clickhouse := protectedHubUser(t, "clickhouse")
	clickhouse.ClickHouse = true
	explicit := protectedHubUser(t, "explicit")
	explicit.Permissions = &PermissionsArgs{
		Publish:   nats.RulesArgs{Allow: []string{">"}, Deny: append(core.RequiredDenySubjects(), "example.blocked.>")},
		Subscribe: nats.RulesArgs{Allow: []string{"_INBOX.>"}},
	}
	_, seedKey := testnats.User(t)
	_, sessionKey := testnats.User(t)
	users := []NATSUserArgs{listener, plainListener, daemon, dispatch, host, clickhouse, explicit}
	auth, err := authorization(users, &listenerUser{path: "listener", machineID: "envoy-hub", nkey: seedKey},
		&SessionUserArgs{Name: "sessions", NKey: sessionKey}, nil, false, nil, protectedHubArgs())
	require.NoError(t, err)
	_, err = auth.Render(nil)
	require.NoError(t, err)

	gke := protectedHubRules(t, auth, "gke")
	require.Contains(t, gke.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-edge-a")
	require.Contains(t, gke.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-INFRA-wake-project%2")
	require.NotContains(t, gke.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-gke")
	require.NotContains(t, gke.Publish.Deny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications")
	require.NotContains(t, gke.Publish.Deny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-ci-repairs")
	require.Equal(t, core.WebhookListenerHostPermissions("gke").Publish.Allow, gke.Publish.Allow)
	require.Equal(t, core.WebhookListenerHostPermissions("gke").Subscribe.Allow, gke.Subscribe.Allow)
	require.Equal(t, append(core.WebhookListenerHostPermissions("gke").Subscribe.Deny, "notifications.envoy.list.>"), gke.Subscribe.Deny)
	plain := protectedHubRules(t, auth, "edge-a")
	require.Contains(t, plain.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-gke")
	require.NotContains(t, plain.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-edge-a")
	require.NotContains(t, plain.Publish.Deny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications")
	require.Contains(t, plain.Publish.Deny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-ci-repairs")
	require.Equal(t, core.ListenerHostPermissions("edge-a").Publish.Allow, plain.Publish.Allow)
	require.Contains(t, protectedHubRules(t, auth, "envoy-hub").Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-gke")

	daemonRules := protectedHubRules(t, auth, "daemon")
	require.Contains(t, daemonRules.Publish.Deny, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.dispatch-ci")
	for _, name := range []string{"legion-go-INFRA-dispatch", "legion-go-INFRA-dispatch%2", "legion-go-INFRA-wake-project", "legion-go-INFRA-wake-project%2"} {
		for _, subject := range []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + name,
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + name + ".notifications.legion.wake",
			"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS." + name,
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS." + name,
			"$JS.ACK.ENVOY_NOTIFICATIONS." + name + ".1.1.1.1.1",
			"$JS.ACK._.hash.ENVOY_NOTIFICATIONS." + name + ".1.1.1.1.1",
		} {
			require.False(t, slices.ContainsFunc(daemonRules.Publish.Deny, func(deny string) bool {
				return natsserver.SubjectMatchesFilter(subject, deny)
			}), "daemon must keep %s", subject)
		}
	}
	for name, want := range map[string]core.Permissions{
		"dispatch":   protectedHubKind(t, core.KindDispatch, "dispatch"),
		"host-a":     protectedHubKind(t, core.KindHost, "host-a"),
		"clickhouse": core.ClickHousePermissions(),
		"explicit":   {Publish: *explicit.Permissions.Publish.Core(), Subscribe: *explicit.Permissions.Subscribe.Core()},
	} {
		require.Equal(t, want, protectedHubRules(t, auth, name), name)
	}
	require.Equal(t, core.SessionPermissions(), protectedHubRules(t, auth, "sessions"))
}

func TestProtectedConsumerHubRefusesAConsumerNamingUserWithout(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"listenerMachineId", "daemon", "seed listener"} {
		t.Run(kind, func(t *testing.T) {
			user := protectedHubUser(t, "example")
			var own *listenerUser
			switch kind {
			case "listenerMachineId":
				user.ListenerMachineID = pulumi.StringRef("gke")
			case "daemon":
				user.Daemon = true
			case "seed listener":
				own = &listenerUser{path: "listener", machineID: "envoy-hub", nkey: user.NKey}
			}
			users := []NATSUserArgs{user}
			if own != nil {
				users = nil
			}
			_, err := authorization(users, own, nil, nil, false, nil, nil)
			requireProtectedHubInput(t, err, "protectedConsumers")
		})
	}
	for _, kind := range []string{"dispatchMachineId", "machineId", "clickHouse", "permissions"} {
		t.Run(kind, func(t *testing.T) {
			user := protectedHubUser(t, "example")
			var want core.Permissions
			switch kind {
			case "dispatchMachineId":
				user.DispatchMachineID, want = pulumi.StringRef("dispatch"), protectedHubKind(t, core.KindDispatch, "dispatch")
			case "machineId":
				user.MachineID, want = pulumi.StringRef("host-a"), protectedHubKind(t, core.KindHost, "host-a")
			case "clickHouse":
				user.ClickHouse, want = true, core.ClickHousePermissions()
			case "permissions":
				user.Permissions = &PermissionsArgs{Publish: nats.RulesArgs{Allow: []string{">"}, Deny: core.RequiredDenySubjects()}, Subscribe: nats.RulesArgs{Allow: []string{">"}}}
				want = core.Permissions{Publish: *user.Permissions.Publish.Core(), Subscribe: *user.Permissions.Subscribe.Core()}
			}
			auth, err := authorization([]NATSUserArgs{user}, nil, nil, nil, false, nil, nil)
			require.NoError(t, err)
			require.Equal(t, want, protectedHubRules(t, auth, "example"))
		})
	}
	t.Run("a token listener adds no static wildcard grant", func(t *testing.T) {
		user := protectedHubUser(t, "clickhouse")
		user.ClickHouse = true
		auth, err := authorization([]NATSUserArgs{user}, &listenerUser{path: "listener", machineID: "envoy-hub", byToken: true}, nil, nil, false, nil, nil)
		require.NoError(t, err)
		require.Len(t, auth.Users, 1)
		require.Equal(t, core.ClickHousePermissions(), protectedHubRules(t, auth, user.Name))
	})
	t.Run("an unknown kind needs an inventory and keeps no protected calls", func(t *testing.T) {
		kind := userKind{input: "future", grant: func(string) core.Permissions { return core.ListenerPermissions("gke") }}
		_, err := protectedUserPermissions(kind, "gke", nil)
		requireProtectedHubInput(t, err, "protectedConsumers")
		pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"gke"}, nil)
		require.NoError(t, err)
		got, err := protectedUserPermissions(kind, "gke", pc)
		require.NoError(t, err)
		require.Contains(t, got.Publish.Deny, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.listener-gke")
	})
}

func TestProtectedConsumerHubRefusesAnInputItCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		projects, machines []string
		input              string
	}{
		{"empty projects", nil, []string{"gke"}, "protectedConsumers.projects"},
		{"empty machine ids", []string{"INFRA"}, nil, "protectedConsumers.listenerMachineIds"},
		{"machine id holding a tab", []string{"INFRA"}, []string{"gke\thost"}, "protectedConsumers.listenerMachineIds"},
		{"two machine ids of one durable", []string{"INFRA"}, []string{"a b", "a-b"}, "protectedConsumers.listenerMachineIds"},
		{"machine id of the CI repair durable", []string{"INFRA"}, []string{"ci-repairs"}, "protectedConsumers.listenerMachineIds"},
		{"invalid project", []string{"infra"}, []string{"gke"}, "protectedConsumers.projects"},
		{"duplicate project", []string{"INFRA", "INFRA"}, []string{"gke"}, "protectedConsumers.projects"},
		{"duplicate machine id", []string{"INFRA"}, []string{"gke", "gke"}, "protectedConsumers.listenerMachineIds"},
		{"machine id holding an escape", []string{"INFRA"}, []string{"gke%2A"}, "protectedConsumers.listenerMachineIds"},
	} {
		t.Run(row.name, func(t *testing.T) {
			user := protectedHubUser(t, "explicit")
			user.Permissions = &PermissionsArgs{Publish: nats.RulesArgs{Allow: []string{">"}, Deny: core.RequiredDenySubjects()}, Subscribe: nats.RulesArgs{Allow: []string{">"}}}
			_, err := authorization([]NATSUserArgs{user}, nil, nil, nil, false, nil, &ProtectedConsumersArgs{Projects: row.projects, ListenerMachineIDs: row.machines})
			requireProtectedHubInput(t, err, row.input)
		})
	}
	for _, kind := range []string{"listenerMachineId", "dispatchMachineId", "seed listener", "token listener"} {
		t.Run("unlisted "+kind, func(t *testing.T) {
			user := protectedHubUser(t, "unlisted")
			var own *listenerUser
			switch kind {
			case "listenerMachineId":
				user.ListenerMachineID = pulumi.StringRef("gke-b")
			case "dispatchMachineId":
				user.DispatchMachineID = pulumi.StringRef("dispatch-b")
			default:
				own = &listenerUser{path: "listener", machineID: "hub-b", nkey: user.NKey, byToken: kind == "token listener"}
				user.ClickHouse = true
			}
			_, err := authorization([]NATSUserArgs{user}, own, nil, nil, false, nil, protectedHubArgs())
			requireProtectedHubInput(t, err, "protectedConsumers.listenerMachineIds")
		})
	}
	t.Run("an unlisted host is exempt", func(t *testing.T) {
		user := protectedHubUser(t, "host-b")
		user.MachineID = pulumi.StringRef("host-b")
		auth, err := authorization([]NATSUserArgs{user}, nil, nil, nil, false, nil, protectedHubArgs())
		require.NoError(t, err)
		require.Equal(t, protectedHubKind(t, core.KindHost, "host-b"), protectedHubRules(t, auth, "host-b"))
	})
	for id, durable := range map[string]string{
		"example host": "listener-example-host",
		"example/host": "listener-example%2Fhost",
		"hub.*":        "listener-hub%2E%2A",
		"[":            "listener-[",
	} {
		t.Run("static listener id "+id, func(t *testing.T) {
			listener, daemon := protectedHubUser(t, "listener"), protectedHubUser(t, "daemon")
			listener.ListenerMachineID, daemon.Daemon = pulumi.StringRef(id), true
			auth, err := authorization([]NATSUserArgs{listener, daemon}, nil, nil, nil, false, nil,
				&ProtectedConsumersArgs{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{id}})
			require.NoError(t, err)
			create := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + durable
			require.NotContains(t, protectedHubRules(t, auth, "listener").Publish.Deny, create)
			require.Contains(t, protectedHubRules(t, auth, "daemon").Publish.Deny, create)
		})
	}
	for _, id := range []string{"ci-repairs", "ci repairs"} {
		for _, inventory := range []*ProtectedConsumersArgs{nil, protectedHubArgs()} {
			t.Run(fmt.Sprintf("reserved durable %q inventory %t", id, inventory != nil), func(t *testing.T) {
				user := protectedHubUser(t, "host")
				user.MachineID = pulumi.StringRef(id)
				_, err := authorization([]NATSUserArgs{user}, nil, nil, nil, false, nil, inventory)
				requireProtectedHubInput(t, err, "users[0].machineId")
				require.ErrorContains(t, err, "listener-ci-repairs")
			})
		}
	}
	for _, path := range []string{"projects", "listenerMachineIds", "markOwners"} {
		t.Run("seed in "+path, func(t *testing.T) {
			seed, _ := testnats.User(t)
			args := protectedHubArgs()
			switch path {
			case "projects":
				args.Projects[0] = seed
			case "listenerMachineIds":
				args.ListenerMachineIDs[0] = strings.ToLower(seed)
			default:
				args.MarkOwners = []string{seed}
			}
			want := "protectedConsumers." + path + "[0]"
			got, ok := seededInput(&NatsHubArgs{ProtectedConsumers: args})
			require.True(t, ok)
			require.Equal(t, want, got)
			got, ok = clusteredHubSeededInput(&ClusteredNatsHubArgs{ProtectedConsumers: args})
			require.True(t, ok)
			require.Equal(t, want, got)
		})
	}
}

// protectedConsumers.markOwners, the stack's ENVOY_MARK_OWNERS, reaches the hub's authorization
// (core.Authorization.MarkOwners, which its render hands to the account layout's inputs): two owners
// stand there in their order, and with the input left out none does. An owner that is no owner token
// is refused as that input.
func TestProtectedConsumerHubPassesTheMarkOwnersToTheRender(t *testing.T) {
	t.Parallel()
	daemon := protectedHubUser(t, "daemon")
	daemon.Daemon = true
	for _, owners := range [][]string{{"alpha", "beta"}, nil} {
		args := protectedHubArgs()
		args.MarkOwners = owners
		auth, err := authorization([]NATSUserArgs{daemon}, nil, nil, nil, false, nil, args)
		require.NoError(t, err)
		require.Equal(t, owners, auth.MarkOwners)
	}
	args := protectedHubArgs()
	args.MarkOwners = []string{"alpha.*"}
	_, err := authorization([]NATSUserArgs{daemon}, nil, nil, nil, false, nil, args)
	requireProtectedHubInput(t, err, "protectedConsumers.markOwners")
}

func requireProtectedHubInput(t *testing.T, err error, input string) {
	t.Helper()
	require.Error(t, err)
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, input, refused.Input)
	require.ErrorContains(t, err, input)
}
