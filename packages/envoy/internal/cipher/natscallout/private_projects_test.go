//go:build unix

package natscallout

import (
	"maps"
	"slices"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

func withOwnRoleSend(grant natsgrant.Permissions, machineID string) natsgrant.Permissions {
	send, err := natsgrant.ListenerSend(machineID)
	if err != nil {
		panic(err)
	}
	grant.Publish = append(grant.Publish, send.Publish...)
	grant.Subscribe = append(grant.Subscribe, send.Subscribe...)
	return grant
}

func dispatchAnswer(machineID string) natsgrant.Permissions {
	grant := withOwnRoleSend(natsgrant.Dispatch(machineID), machineID)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsWrite()...)
	return natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantDispatch)
}

func listenerAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.Listener(machineID)
	executor, err := natsgrant.ListenerExecutor(machineID)
	if err != nil {
		panic(err)
	}
	grant.Publish = append(grant.Publish, executor.Publish...)
	grant.Subscribe = append(grant.Subscribe, executor.Subscribe...)
	grant.PublishDeny = append(grant.PublishDeny, executor.PublishDeny...)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantListener)
}

func webhookListenerAnswer(machineID string) natsgrant.Permissions {
	grant := withOwnRoleSend(natsgrant.WebhookListener(machineID), machineID)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantListener)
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

func TestOnlyTheServiceGrantsDispatchAndTheListenersThePrivateProjectsBucket(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		kind       config.NATSServiceKind
		static     natsgrant.Permissions
		answer     natsgrant.Permissions
		calls      []string
		reachesAll bool
	}{
		{config.NATSDispatch, natsgrant.Dispatch("m"), dispatchAnswer("m"), natsgrant.PrivateProjectsWrite(), true},
		{config.NATSListener, natsgrant.Listener("m"), listenerAnswer("m"), natsgrant.PrivateProjectsRead(), false},
		{config.NATSWebhookListener, natsgrant.WebhookListener("m"), webhookListenerAnswer("m"), natsgrant.PrivateProjectsRead(), false},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			t.Parallel()
			grant := serviceGrant(config.NATSService{Kind: row.kind, MachineID: "m", AllProjects: true})
			require.Equal(t, row.answer, grant)
			require.Equal(t, row.calls, grant.Publish[len(grant.Publish)-len(row.calls):], "the answer's last entries are not the bucket's calls")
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
			string(config.NATSDispatch):        reachedPrivateProjectsSubjects(dispatchAnswer("m")),
			string(config.NATSListener):        listenerReads,
			string(config.NATSWebhookListener): listenerReads,
			string(config.NATSMeasure):         everyStreamsInfo,
			string(config.NATSJSRead):          everyStreamsInfo,
			string(config.NATSRoleStorage): {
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
