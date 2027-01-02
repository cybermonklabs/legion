//go:build unix

package natscallout

import (
	"maps"
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func dispatchAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.Dispatch(machineID, natslayout.StoreAccountWords())
	staged := natsgrant.DispatchStaged()
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsWrite()...)
	grant.Publish = append(grant.Publish, staged.Publish...)
	grant.Publish = append(grant.Publish, "envoy.roles.v1.send.dispatch."+machineID, "envoy.roles.v1.read.dispatch."+machineID)
	grant.Subscribe = append(grant.Subscribe, staged.Subscribe...)
	grant.Subscribe = append(grant.Subscribe, "_INBOX_envoy.dispatch."+machineID+".roles.>")
	return grant
}

func roleListenerAnswer(machineID string, projects ...string) natsgrant.Permissions {
	return roleCallsAnswer(natsgrant.RoleListener, machineID, projects...)
}

func roleDispatchListenerAnswer(machineID string) natsgrant.Permissions {
	return roleCallsAnswer(natsgrant.RoleDispatchListener, machineID)
}

func roleCallsAnswer(grant func(string, native.CanonicalScope) (natsgrant.Permissions, error), machineID string, projects ...string) natsgrant.Permissions {
	scope, err := natsgrant.RoleListenerScope(machineID, len(projects) == 0, projects)
	if err != nil {
		panic(err)
	}
	calls, err := grant(machineID, scope)
	if err != nil {
		panic(err)
	}
	return calls
}

func edgeAnswer(t testing.TB, machineID string, projects ...string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Edge(machineID, projects)
	require.NoError(t, err)
	return joined(grant, roleListenerAnswer(machineID, projects...))
}

func listenerAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.Listener(machineID, natslayout.StoreAccountWords())
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return joined(joined(grant, natsgrant.RolePassListener()), roleListenerAnswer(machineID))
}

func webhookListenerAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.WebhookListener(machineID, natslayout.StoreAccountWords())
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return joined(joined(grant, natsgrant.RolePassListener()), roleListenerAnswer(machineID))
}

func dispatchListenerAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.DispatchListener(machineID, natslayout.StoreAccountWords())
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return joined(grant, roleDispatchListenerAnswer(machineID))
}

var privateProjectsSubjects = []string{
	"$JS.API.STREAM.INFO.KV_envoy_private_projects",
	"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
	"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
	"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
	"$JS.API.DIRECT.GET.KV_envoy_private_projects.$KV.envoy_private_projects.PRIV",
	"$KV.envoy_private_projects.PRIV",
	"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.watch.$KV.envoy_private_projects.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.watch",
	"$JS.FC.KV_envoy_private_projects.watch.1",
}

func reachedPrivateProjectsSubjects(grant natsgrant.Permissions) []string {
	var reached []string
	for _, subject := range privateProjectsSubjects {
		if slices.ContainsFunc(grant.Publish, func(entry string) bool { return natsserver.SubjectsCollide(entry, subject) }) {
			reached = append(reached, subject)
		}
	}
	return reached
}

func TestOnlyDispatchTheListenersAndTheSessionWatchReachThePrivateProjectsBucket(t *testing.T) {
	t.Parallel()
	listenerCalls := slices.Concat(natsgrant.PrivateProjectsRead(), []string{"_INBOX_envoy.role-service.>"}, roleListenerAnswer("m").Publish)
	for _, row := range []struct {
		kind       config.NATSServiceKind
		static     natsgrant.Permissions
		answer     natsgrant.Permissions
		calls      []string
		reachesAll bool
	}{
		{config.NATSDispatch, natsgrant.Dispatch("m", natslayout.StoreAccountWords()), dispatchAnswer("m"), slices.Concat(natsgrant.PrivateProjectsWrite(), natsgrant.DispatchStaged().Publish, []string{"envoy.roles.v1.send.dispatch.m", "envoy.roles.v1.read.dispatch.m"}), true},
		{config.NATSListener, natsgrant.Listener("m", natslayout.StoreAccountWords()), listenerAnswer("m"), listenerCalls, false},
		{config.NATSWebhookListener, natsgrant.WebhookListener("m", natslayout.StoreAccountWords()), webhookListenerAnswer("m"), listenerCalls, false},
		{config.NATSDispatchListener, natsgrant.DispatchListener("m", natslayout.StoreAccountWords()), dispatchListenerAnswer("m"), slices.Concat(natsgrant.PrivateProjectsRead(), roleDispatchListenerAnswer("m").Publish), false},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			t.Parallel()
			grant := serviceGrant(config.NATSService{Kind: row.kind, MachineID: "m", AllProjects: true})
			require.Equal(t, row.answer, grant)
			require.Equal(t, row.calls, grant.Publish[len(row.static.Publish):], "what the answer publishes beside the static grant")
			require.Empty(t, reachedPrivateProjectsSubjects(row.static), "the static grant of %s reaches the bucket", row.kind)
			reached := reachedPrivateProjectsSubjects(grant)
			if row.reachesAll {
				require.Equal(t, []string{
					"$JS.API.STREAM.INFO.KV_envoy_private_projects",
					"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
					"$KV.envoy_private_projects.PRIV",
					"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.watch.$KV.envoy_private_projects.>",
					"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.watch",
					"$JS.FC.KV_envoy_private_projects.watch.1",
				}, reached)
				return
			}
			require.Equal(t, []string{
				"$JS.API.STREAM.INFO.KV_envoy_private_projects",
				"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
				"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.watch.$KV.envoy_private_projects.>",
				"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.watch",
				"$JS.FC.KV_envoy_private_projects.watch.1",
			}, reached, "a listener's answer reaches more of the bucket than its reads")
			require.Nil(t, guard(config.GlobalNATSAccount, Decision{Grant: grant}))
		})
	}
	t.Run("no other client", func(t *testing.T) {
		t.Parallel()
		listenerReads := reachedPrivateProjectsSubjects(listenerAnswer("m"))
		everyStreamsInfo := []string{"$JS.API.STREAM.INFO.KV_envoy_private_projects"}
		want := map[string][]string{
			string(config.NATSDispatch):         reachedPrivateProjectsSubjects(dispatchAnswer("m")),
			string(config.NATSListener):         listenerReads,
			string(config.NATSWebhookListener):  listenerReads,
			string(config.NATSDispatchListener): listenerReads,
			string(config.NATSSessionWatch):     {"$JS.API.STREAM.INFO.KV_envoy_private_projects", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects"},
			string(config.NATSMeasure):          everyStreamsInfo,
			string(config.NATSJSRead):           everyStreamsInfo,
			string(config.NATSRoleStorage):      {"$JS.API.STREAM.INFO.KV_envoy_private_projects", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects"},
			string(config.NATSRoleMove):         {"$JS.API.STREAM.INFO.KV_envoy_private_projects", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects"},
			string(config.NATSFanout):           {"$JS.API.STREAM.INFO.KV_envoy_private_projects", "$JS.API.STREAM.MSG.GET.KV_envoy_private_projects"},
			string(config.NATSCatchupStore): {
				"$JS.API.STREAM.INFO.KV_envoy_private_projects",
				"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
			},
			string(config.NATSOperator) + "(" + string(natsgrant.OperatorPhaseHeld) + ")": {"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.watch"},
			string(config.NATSTopology): {
				"$JS.API.STREAM.INFO.KV_envoy_private_projects",
				"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
				"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
			},
		}
		got := map[string][]string{}
		answers := serviceAnswers(t)
		require.Contains(t, answers, string(config.NATSEdgeListener), "the walk reads no answer to the edge listener")
		for name, grant := range answers {
			if reached := reachedPrivateProjectsSubjects(grant); len(reached) > 0 {
				got[name] = reached
			}
		}
		require.Equal(t, want, got, "the clients whose answer reaches the bucket: %v", slices.Sorted(maps.Keys(got)))
	})
}
