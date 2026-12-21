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

// dispatchAnswer is the grant this service answers Dispatch's entry for machineID with:
// natsgrant.Dispatch, then the private-projects bucket's writes (natsgrant.PrivateProjectsWrite).
func dispatchAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.Dispatch(machineID)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsWrite()...)
	return grant
}

// listenerAnswer is the grant this service answers a listener's entry for machineID with:
// natsgrant.Listener, then the private-projects bucket's reads (natsgrant.PrivateProjectsRead).
func listenerAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.Listener(machineID)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return grant
}

// webhookListenerAnswer is the grant this service answers a webhook listener's entry for machineID
// with: natsgrant.WebhookListener, then the private-projects bucket's reads.
func webhookListenerAnswer(machineID string) natsgrant.Permissions {
	grant := natsgrant.WebhookListener(machineID)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	return grant
}

// privateProjectsSubjects are a call of each kind on the private-projects bucket, written out:
// its stream's info, create and update, a leader read and a direct get of a key, a write of a
// key, a watch's consumer create and delete, and a flow-control reply.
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

// reachedPrivateProjectsSubjects are the subjects of privateProjectsSubjects that a publish entry of
// grant collides with, by nats-server's rule for two subjects one literal subject could both match.
func reachedPrivateProjectsSubjects(grant natsgrant.Permissions) []string {
	var reached []string
	for _, subject := range privateProjectsSubjects {
		if slices.ContainsFunc(grant.Publish, func(entry string) bool { return natsserver.SubjectsCollide(entry, subject) }) {
			reached = append(reached, subject)
		}
	}
	return reached
}

// The service answers an entry of kind dispatch with the private-projects bucket's writes after
// natsgrant.Dispatch's list, and an entry of kind listener or webhook-listener with its reads after
// natsgrant.Listener's or natsgrant.WebhookListener's. The static grant of each of the three, the
// one a hub renders for a static user of that kind, reaches no call on the bucket, so a hub whose
// clients connect as static users refuses both sides. The answer to every other client the service
// admits (serviceAnswers), the edge listener's among them, reaches no call on the bucket either,
// but for these, which read no key: the measurement job's and the JetStream reader's read of every
// stream's info, and the held operator's delete of any consumer.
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
			require.Equal(t, row.calls, grant.Publish[len(row.static.Publish):], "the answer's last entries are not the bucket's calls")
			require.Empty(t, reachedPrivateProjectsSubjects(row.static), "the static grant of %s reaches the bucket", row.kind)
			reached := reachedPrivateProjectsSubjects(grant)
			if row.reachesAll {
				require.Equal(t, privateProjectsSubjects, reached)
				return
			}
			require.Equal(t, []string{
				"$JS.API.STREAM.INFO.KV_envoy_private_projects",
				"$JS.API.STREAM.MSG.GET.KV_envoy_private_projects",
				"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.watch.$KV.envoy_private_projects.>",
				"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.watch",
				"$JS.FC.KV_envoy_private_projects.watch.1",
			}, reached, "a listener's answer reaches more of the bucket than its reads")
			require.Nil(t, guard(grant))
		})
	}
	t.Run("no other client", func(t *testing.T) {
		t.Parallel()
		listenerReads := reachedPrivateProjectsSubjects(listenerAnswer("m"))
		everyStreamsInfo := []string{"$JS.API.STREAM.INFO.KV_envoy_private_projects"}
		want := map[string][]string{
			string(config.NATSDispatch):        privateProjectsSubjects,
			string(config.NATSListener):        listenerReads,
			string(config.NATSWebhookListener): listenerReads,
			string(config.NATSMeasure):         everyStreamsInfo,
			string(config.NATSJSRead):          everyStreamsInfo,
			string(config.NATSOperator) + "(" + string(natsgrant.OperatorPhaseHeld) + ")": {"$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.watch"},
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
