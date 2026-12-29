package gcp_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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
			args.ProtectedConsumers.ListenerMachineIDs = append(args.ProtectedConsumers.ListenerMachineIDs, "example-listener-webhook")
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
			args.ProtectedConsumers.ListenerMachineIDs = append(args.ProtectedConsumers.ListenerMachineIDs, "example-listener-webhook")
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
					_, webhook := testnats.User(t)
					users = append(users,
						gcp.NATSUserArgs{Name: "listener", NKey: keyD, ListenerMachineID: pulumi.StringRef("example-listener-a")},
						gcp.NATSUserArgs{Name: "webhook", NKey: webhook, ListenerMachineID: pulumi.StringRef("example-listener-webhook"), GitHubWebhook: true},
						gcp.NATSUserArgs{Name: "daemon", NKey: daemon, Daemon: true})
					listeners, others = append(listeners, keyD, webhook, keyListener), append(others, daemon)
				}
				rules := publishRules(t, hub.authConf(t, users, inventory))
				require.Len(t, rules, 1+len(listeners)+len(others))
				denied := make(map[string][]string)
				for key, publish := range rules {
					require.Empty(t, core.AdmittedRequiredDenySubjects(&publish), key)
					denied[key] = publish.Deny
				}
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

func publishRules(t *testing.T, conf string) map[string]core.Rules {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats-server.conf")
	require.NoError(t, os.WriteFile(path, []byte(conf), 0o600))
	options, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	rules := make(map[string]core.Rules)
	for _, user := range options.Nkeys {
		require.NotNil(t, user.Permissions, user.Nkey)
		rules[user.Nkey] = core.Rules{Allow: user.Permissions.Publish.Allow, Deny: user.Permissions.Publish.Deny}
	}
	return rules
}
