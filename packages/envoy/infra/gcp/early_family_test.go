package gcp_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestEarlyFamilyHub(t *testing.T) {
	t.Parallel()
	families := []string{
		"notifications.envoy.mailbox.>", "notifications.envoy.agentinput.cut", "notifications.envoy.context.>",
		"notifications.envoy.retire.>", "notifications.envoy.fanout.>", "notifications.envoy.authority.>",
		"notifications.envoy.deadletter.*.*", "notifications.envoy.deadletter.r.*.*",
		"notifications.envoy.catchup.witness", "notifications.envoy.catchup.visibility",
		"notifications.envoy.control.>", "notifications.envoy.hold.barrier", "notifications.envoy.brokerwake.>",
		"notifications.envoy.mark.*.*", "notifications.envoy.mark.owner.>", "notifications.envoy.ownerwake.>",
		"notifications.envoy.kept.session.>", "notifications.envoy.kept.daemon.>",
	}
	hostOnly := []string{"notifications.envoy.kept.fence.>", "notifications.envoy.notice.>"}
	for _, hub := range []struct {
		name     string
		authConf func(t *testing.T, users []gcp.NATSUserArgs, inventory bool) string
	}{
		{"gcp:NatsHub", func(t *testing.T, users []gcp.NATSUserArgs, inventory bool) string {
			args := exampleArgs()
			args.Users = users
			if !inventory {
				args.ProtectedConsumers, args.Listener = nil, nil
			}
			conf, err := gcp.NatsHubAuthConf(args)
			require.NoError(t, err)
			return conf
		}},
		{"gcp:ClusteredNatsHub", func(t *testing.T, users []gcp.NATSUserArgs, inventory bool) string {
			args := clusteredArgs()
			args.Users = users
			if !inventory {
				args = withoutTailnet(args)
				args.ProtectedConsumers = nil
			}
			settings, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			return settings.AuthConf
		}},
	} {
		for _, inventory := range []bool{true, false} {
			name := hub.name + " with both lists"
			if !inventory {
				name = hub.name + " with neither list"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				users := []gcp.NATSUserArgs{
					{Name: "host", NKey: keyA, MachineID: pulumi.StringRef("example-host-a")},
					{Name: "dispatch", NKey: keyB, DispatchMachineID: pulumi.StringRef("example-dispatch")},
					{Name: "clickhouse", NKey: keyC, ClickHouse: true},
				}
				listeners, others := []string{keyB}, []string{keyC, keySessions}
				if inventory {
					_, daemon := testnats.User(t)
					users = append(users,
						gcp.NATSUserArgs{Name: "listener", NKey: keyD, ListenerMachineID: pulumi.StringRef("example-listener-a")},
						gcp.NATSUserArgs{Name: "daemon", NKey: daemon, Daemon: true})
					listeners, others = append(listeners, keyD, keyListener), append(others, daemon)
				}
				denied := publishDenies(t, hub.authConf(t, users, inventory))
				require.Len(t, denied, 1+len(listeners)+len(others))
				require.Subset(t, denied[keyA], slices.Concat(families, hostOnly))
				for _, key := range listeners {
					require.Subset(t, denied[key], families, key)
					for _, family := range hostOnly {
						require.NotContains(t, denied[key], family, key)
					}
				}
				for _, key := range others {
					require.Contains(t, denied, key)
					for _, family := range slices.Concat(families, hostOnly) {
						require.NotContains(t, denied[key], family, key)
					}
				}
			})
		}
	}
}

func publishDenies(t *testing.T, conf string) map[string][]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats-server.conf")
	require.NoError(t, os.WriteFile(path, []byte(conf), 0o600))
	options, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	denies := make(map[string][]string)
	for _, user := range options.Nkeys {
		require.NotNil(t, user.Permissions, user.Nkey)
		denies[user.Nkey] = user.Permissions.Publish.Deny
	}
	return denies
}
