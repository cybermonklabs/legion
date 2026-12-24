package core_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// listenerBasePublish is the publish grant every user that runs a listener holds for
// example-host-a, written out by hand from Envoy's names as they stand: every notification topic
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// (the stream's subjects, the role lanes, every exception lane and any ad-hoc topic) but the two
// lanes listenerDeny names, the stream (its stored-message get, `bus.Client.NextStoredMessage`),
// its own durable, JetStream's account info and stream names (`$JS.API.STREAM.NAMES`), then each
// bucket in turn, then the listener state bucket's stream info,
// create and update and its reads and writes of the machine's own lease, hand-back marks and
// ledger alone, then the last-seen bucket's stream info, create and update and its reads and
// writes of every session's last-seen record, then the interest bucket's purge and the
// known-session bucket's. HostPermissions and DispatchPermissions are built on it, so neither
// holds a session consumer's call, and HostPermissions takes its streams' creates and updates off
// (withoutStreamCalls); the edge set (EdgePermissions) and the auth service's edge answers
// (natsgrant.Edge) hold both purges too. TestSessionPermissions's exact list holds none of it: no
// session gets the stored-message read or a consumer.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// (the stream's subjects, the role lanes, every exception lane and any ad-hoc topic) but the two
// lanes listenerDeny names, the stream (its stored-message get, `bus.Client.NextStoredMessage`),
// its own durable, JetStream's account info and stream names (`$JS.API.STREAM.NAMES`), then each
// bucket in turn, then the listener state bucket's stream info,
// create and update and its reads and writes of the machine's own lease, hand-back marks and
// ledger alone, then the last-seen bucket's stream info, create and update and its reads and
// writes of every session's last-seen record, then the interest bucket's purge and the
// known-session bucket's. HostPermissions and DispatchPermissions are built on it, so neither
// holds a session consumer's call; the edge set (EdgePermissions) and the auth service's edge
// answers (natsgrant.Edge) hold both purges too. TestSessionPermissions's exact list holds none of
// it: no session gets the stored-message read or a consumer.
=======
// (the stream's subjects, the role lanes, every exception lane and any ad-hoc topic) but the
// lanes listenerDeny names, the stream (its info and its stored-message get,
// `bus.Client.NextStoredMessage`), its own durable, JetStream's account info and stream names
// (`$JS.API.STREAM.NAMES`), then each bucket in turn, then the listener state bucket's stream info
// and its reads and writes of the machine's own lease, hand-back marks and ledger alone, then the
// last-seen bucket's stream info and its reads and writes of every session's last-seen record,
// then the interest bucket's purge and the known-session bucket's. It holds no create or update of
// the stream or of any bucket's stream: the topology's provisioning makes each of them.
// HostPermissions and DispatchPermissions are built on it, so neither
// holds a session consumer's call; the edge set (EdgePermissions) and the auth service's edge
// answers (natsgrant.Edge) hold both purges too. TestSessionPermissions's exact list holds none of
// it: no session gets the stored-message read or a consumer.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
var listenerBasePublish = []string{
	"notifications.>",
	"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
	"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
	"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.listener-example-host-a",
	"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-host-a",
	"$JS.ACK.ENVOY_NOTIFICATIONS.listener-example-host-a.>",
	"$JS.API.INFO",
	"$JS.API.STREAM.NAMES",
	"$JS.API.STREAM.INFO.KV_envoy_interests",
	"$JS.API.DIRECT.GET.KV_envoy_interests.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_interests",
	"$KV.envoy_interests.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_interests.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_interests.>",
	"$JS.FC.KV_envoy_interests.>",
	"$JS.API.STREAM.INFO.KV_envoy_roles",
	"$JS.API.DIRECT.GET.KV_envoy_roles.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_roles",
	"$KV.envoy_roles.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_roles.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_roles.>",
	"$JS.FC.KV_envoy_roles.>",
	"$JS.API.STREAM.INFO.KV_envoy_sessions",
	"$JS.API.DIRECT.GET.KV_envoy_sessions.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_sessions",
	"$KV.envoy_sessions.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_sessions.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_sessions.>",
	"$JS.FC.KV_envoy_sessions.>",
	"$JS.API.STREAM.INFO.KV_envoy_known_sessions",
	"$JS.API.DIRECT.GET.KV_envoy_known_sessions.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions",
	"$KV.envoy_known_sessions.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_known_sessions.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_known_sessions.>",
	"$JS.FC.KV_envoy_known_sessions.>",
	"$JS.API.STREAM.INFO.KV_legion_agents",
	"$JS.API.DIRECT.GET.KV_legion_agents.>",
	"$JS.API.STREAM.MSG.GET.KV_legion_agents",
	"$KV.legion_agents.>",
	"$JS.API.CONSUMER.CREATE.KV_legion_agents.>",
	"$JS.API.CONSUMER.DELETE.KV_legion_agents.>",
	"$JS.FC.KV_legion_agents.>",
	"$JS.API.STREAM.INFO.KV_envoy_ci_state",
	"$JS.API.DIRECT.GET.KV_envoy_ci_state.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_ci_state",
	"$KV.envoy_ci_state.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_ci_state.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_ci_state.>",
	"$JS.FC.KV_envoy_ci_state.>",
	"$JS.API.STREAM.INFO.KV_envoy_merge_state",
	"$JS.API.STREAM.CREATE.KV_envoy_merge_state",
	"$JS.API.STREAM.UPDATE.KV_envoy_merge_state",
	"$JS.API.DIRECT.GET.KV_envoy_merge_state.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_merge_state",
	"$KV.envoy_merge_state.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_merge_state.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_merge_state.>",
	"$JS.FC.KV_envoy_merge_state.>",
	"$JS.API.STREAM.INFO.KV_envoy_dpop_proofs",
	"$JS.API.DIRECT.GET.KV_envoy_dpop_proofs.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_dpop_proofs",
	"$KV.envoy_dpop_proofs.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_dpop_proofs.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_dpop_proofs.>",
	"$JS.FC.KV_envoy_dpop_proofs.>",
	"$JS.API.STREAM.INFO.KV_envoy_listener",
	"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.listener-example-host-a",
	"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.handback.listener-example-host-a.*",
	"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.delivery.listener-example-host-a.*.*",
	"$KV.envoy_listener.lease.listener-example-host-a",
	"$KV.envoy_listener.handback.listener-example-host-a.*",
	"$KV.envoy_listener.delivery.listener-example-host-a.*.*",
	"$JS.API.STREAM.INFO.KV_envoy_last_seen",
	"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.*",
	"$KV.envoy_last_seen.seen.*",
	"$JS.API.STREAM.PURGE.KV_envoy_interests",
	"$JS.API.STREAM.PURGE.KV_envoy_known_sessions",
}

// sessionConsumerPublish are the session consumers' calls (create with and without a filter
// subject, info, delete, pull, pause, reset and acknowledgements on any consumer of the stream, and
// the stream's consumer list), which ListenerPermissions alone adds to the base grant.
var sessionConsumerPublish = []string{
	"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*",
	"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*.>",
	"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
	"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.*",
	"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*",
	"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.*",
	"$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.*",
	"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS",
	"$JS.ACK.ENVOY_NOTIFICATIONS.*.>",
}

// selectionBucketPublish are the session consumers' selection bucket's calls, which the fresh
// consumer naming mode keeps and the operator alone creates: the record store's leader read and
// key writes (natsgrant.KVRecordStore), which ListenerPermissions adds after the session consumers'
// calls.
var selectionBucketPublish = []string{
	"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
	"$KV.envoy_session_consumers.>",
}

// mergeStatePurge is the merge-state bucket's purge, with which only a listener retires a record's
// earlier generations: ListenerPermissions adds it to the base grant, and neither
// HostPermissions nor DispatchPermissions holds it, though both users write that bucket.
var mergeStatePurge = []string{"$JS.API.STREAM.PURGE.KV_envoy_merge_state"}

// consumerRepairsPublish are the repair claims' calls on their own bucket (natsgrant.ConsumerRepairs):
// the bucket's info and create, with no update, the leader read of its keys and the writes to them,
// which ListenerPermissions adds after the selection bucket's.
var consumerRepairsPublish = []string{
	"$JS.API.STREAM.INFO.KV_envoy_consumer_repairs",
	"$JS.API.STREAM.CREATE.KV_envoy_consumer_repairs",
	"$JS.API.STREAM.MSG.GET.KV_envoy_consumer_repairs",
	"$KV.envoy_consumer_repairs.>",
}

// listenerPublish is the listener's own publish grant: the base grant, then the merge-state purge,
// then the session consumers' calls, then the selection bucket's, then the repair claims'.
var listenerPublish = slices.Concat(listenerBasePublish, mergeStatePurge, sessionConsumerPublish, selectionBucketPublish, consumerRepairsPublish)

// listenerSubscribe is the listener's subscribe grant for example-host-a: reply inboxes, then the
// role lanes in the machine's queue group and in the one every listener shares.
var listenerSubscribe = []string{"_INBOX.>", "notifications.role.> envoy-listener-example-host-a", "notifications.role.> envoy-roles"}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// listenerDeny is the publish deny of every set built on the base grant: Dispatch's lane, which
// Dispatch's user alone publishes, and GitHub's lane and the CI lane, which the user of the
// listener that receives GitHub's webhook alone publishes. Each of those sets takes its own lanes
// off, and Dispatch's set takes the CI lane off too.
var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}

// listenerSubscribeDeny is the subscribe deny of every set built on the base grant, the CI lane,
// which no program reads but through JetStream.
var listenerSubscribeDeny = []string{"notifications.ci.>"}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// listenerDeny is the publish deny of every set built on the base grant: Dispatch's lane, which
// Dispatch's user alone publishes, and GitHub's lane, which the user of the listener that receives
// GitHub's webhook alone publishes. Each of those two sets takes its own lane off.
var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>"}
=======
// The base grant denies the two publisher-owned lanes and every store-service record.
// Store-service denies remain on Dispatch's and the webhook listener's grants too.
var storeServiceDeny = []string{
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.context.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.>",
	"notifications.envoy.writer.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.agentinput.cut",
}

// catchupDelete is the delete of the catch-up service's durable on the notification stream, by its
// exact name, which every set's publish deny begins with: every grant natsgrant builds denies it.
const catchupDelete = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements"

var listenerDeny = slices.Concat([]string{catchupDelete, "notifications.dispatch.>", "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>"})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

func TestListenerPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish:   core.Rules{Allow: listenerPublish, Deny: listenerDeny},
		Subscribe: core.Rules{Allow: listenerSubscribe, Deny: listenerSubscribeDeny},
	}, core.ListenerPermissions("example-host-a"))
}

// The listener-host set is the listener's own, with the subscribe to every notification topic
// after the role lanes, which no reader is left for: a user no session shares, so it holds
// none of the session's publish entries.
func TestListenerHostPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish:   core.Rules{Allow: listenerPublish, Deny: listenerDeny},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...), "notifications.>"), Deny: listenerSubscribeDeny},
	}, core.ListenerHostPermissions("example-host-a"))
}

// The webhook listener's set is the listener-host set with GitHub's lane and the CI lane taken off
// its deny, and last in its publish the CI events stream's info and create and the info and creates
// of ClickHouse's durable, the one the topology table declares on that stream: the listener that
// receives GitHub's webhook publishes every GitHub event and each workflow_job and workflow_run
// delivery, creates that stream and that durable when they are absent and never changes the
// stream, and still publishes no Dispatch event.
func TestWebhookListenerHostPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		Publish: core.Rules{Allow: append(slices.Clone(listenerPublish), "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS", "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci.>"),
			Deny: []string{"notifications.dispatch.>"}},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...), "notifications.>"), Deny: listenerSubscribeDeny},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		Publish:   core.Rules{Allow: listenerPublish, Deny: []string{"notifications.dispatch.>"}},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...), "notifications.>")},
=======
		Publish:   core.Rules{Allow: listenerPublish, Deny: slices.Concat([]string{catchupDelete, "notifications.dispatch.>"}, storeServiceDeny, []string{"notifications.ci.>"})},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...), "notifications.>")},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}, core.WebhookListenerHostPermissions("example-host-a"))
}

// TestOnlyDispatchMayPublishItsLane (lanes_test.go) reads the webhook listener's set through
// webhookListenerGrant, which is set here, so that its file names no symbol a commit before that
// set lacks: there it builds, and fails.
func init() { webhookListenerGrant = core.WebhookListenerHostPermissions }

// The one set a listener may hold with consumer delivery and the plain notifications.>
// subscribe both, which no queue group narrows. The plain host set, which a host's sessions
// share, carries that subscribe and no consumer call, so a listener connecting as it refuses
// every registration that asks for consumer delivery by name and writes nothing.
func TestListenerHostPermissionsHoldTheConsumerCallsAndEveryTopic(t *testing.T) {
	t.Parallel()
	grant := core.ListenerHostPermissions("example-host-a")
	require.Subset(t, grant.Publish.Allow, sessionConsumerPublish)
	require.Contains(t, grant.Subscribe.Allow, "notifications.>")
	host := core.HostPermissions("example-host-a")
	require.Contains(t, host.Subscribe.Allow, "notifications.>")
	for _, entry := range sessionConsumerPublish {
		require.NotContains(t, host.Publish.Allow, entry, "the host set publishes %q", entry)
	}
}

// A space in the machine id is a hyphen in the durable and the queue, as the listener names them,
// and in the listener state bucket's keys (bus.ListenerLeaseKey, bus.ListenerHandBackPrefix,
// bus.ListenerLedgerPrefix).
func TestListenerPermissionsNameTheDurableAndQueueOfAMachineIDWithASpace(t *testing.T) {
	t.Parallel()
	p := core.ListenerPermissions("example host")
	require.Contains(t, p.Publish.Allow, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-host")
	require.Contains(t, p.Publish.Allow, "$JS.ACK.ENVOY_NOTIFICATIONS.listener-example-host.>")
	require.Contains(t, p.Publish.Allow, "$KV.envoy_listener.lease.listener-example-host")
	require.Contains(t, p.Publish.Allow, "$KV.envoy_listener.handback.listener-example-host.*")
	require.Contains(t, p.Publish.Allow, "$KV.envoy_listener.delivery.listener-example-host.*.*")
	require.Contains(t, p.Publish.Allow, "$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.listener-example-host")
	require.Contains(t, p.Subscribe.Allow, "notifications.role.> envoy-listener-example-host")
}

// edgePermissions is core.EdgePermissions(machineID, projects), which must take the list.
func edgePermissions(t *testing.T, machineID string, projects ...string) core.Permissions {
	t.Helper()
	p, err := core.EdgePermissions(machineID, projects)
	require.NoError(t, err, "EdgePermissions(%q, %v)", machineID, projects)
	return p
}

// EdgePermissions refuses what natsgrant.Edge refuses, and renders nothing of it: here a wildcard
// key, which would render every project's role subjects.
func TestEdgePermissionsRefuseWhatTheEdgeGrantRefuses(t *testing.T) {
	t.Parallel()
	p, err := core.EdgePermissions("example-host-a", []string{"*"})
	require.Error(t, err)
	require.Equal(t, core.Permissions{}, p)
}

// A user holding EdgePermissions subscribes to no reply inbox of another client: its replies come
// under its own machine's prefix, which no other client's inbox begins with, another edge
// machine's included. The rules are read from the rendered block, as the server reads them; the
// listener's own set, which the same check reads, subscribes to every reply inbox.
func TestEdgePermissionsRefuseASubscribeToOtherClientsInboxes(t *testing.T) {
	t.Parallel()
	_, subscribe := renderedRules(t, edgePermissions(t, "example-host-a", "PRIV"))
	require.Contains(t, subscribe, "_INBOX_envoy_edge_example-host-a.>")
	for _, entry := range subscribe {
		require.False(t, admitsInbox(entry), "the edge's subscribe entry %q admits a reply inbox", entry)
	}
	_, other := renderedRules(t, edgePermissions(t, "example-host-b", "PRIV"))
	require.NotContains(t, other, "_INBOX_envoy_edge_example-host-a.>")
	_, listener := renderedRules(t, core.ListenerPermissions("example-host-a"))
	require.True(t, slices.ContainsFunc(listener, admitsInbox), "the listener's set subscribes to the inboxes")
}

// EdgePermissions is natsgrant.Edge as the rules a User takes, list for list and in order, its
// publish deny the listener's (Dispatch's lane and GitHub's lane) and no subscribe deny: a rig that
// renders its edge users from natsgrant.Edge, as cmd/listener's and natsgrant's live tests do since
// those packages cannot import this one, holds exactly what a hub renders from this set.
func TestEdgePermissionsAreTheEdgeGrant(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"m", "example-edge-a"} {
		for _, projects := range [][]string{{"PRIV"}, {"OTHER", "PRIV"}} {
			grant, err := natsgrant.Edge(id, projects)
			require.NoError(t, err)
			rules := edgePermissions(t, id, projects...)
			require.Equal(t, grant.Publish, rules.Publish.Allow, "EdgePermissions(%q, %v) publish", id, projects)
			require.Equal(t, grant.Subscribe, rules.Subscribe.Allow, "EdgePermissions(%q, %v) subscribe", id, projects)
			require.Equal(t, listenerDeny, rules.Publish.Deny, "EdgePermissions(%q, %v) publish deny", id, projects)
			require.Empty(t, rules.Subscribe.Deny, "EdgePermissions(%q, %v) subscribe deny", id, projects)
		}
	}
}

// A session subscribes to its own relay subject and its agent stream's control subject, and to no
// notification topic that carries a message: a notification reaches it as a relay frame of its own
// consumer, which the listener owning the session publishes there, or not at all. Its publish deny
// is every set's, the delete of the catch-up service's durable.
func TestSessionPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish: core.Rules{Allow: []string{"_INBOX.>", "agentstream.*.frames"}, Deny: []string{catchupDelete}},
		Subscribe: core.Rules{Allow: []string{
			"notifications.envoy.deliver.*",
			"agentstream.*.control",
		}},
	}, core.SessionPermissions())
}

// A user holding SessionPermissions alone publishes a reply and never subscribes to a reply inbox,
// so it may answer a request but not make one: sessions that share one user holding the set would
// otherwise each receive every other session's replies. The rules are read from the rendered block,
// as the server reads them. A host's user subscribes to the inboxes for its listener, which the same
// check finds.
func TestSessionPermissionsRefuseASubscribeToReplyInboxes(t *testing.T) {
	t.Parallel()
	publish, subscribe := renderedRules(t, core.SessionPermissions())
	require.Contains(t, publish, "_INBOX.>", "a session publishes the receipt of each relay frame")
	for _, entry := range subscribe {
		require.False(t, admitsInbox(entry), "the session's subscribe entry %q admits a reply inbox", entry)
	}
	_, host := renderedRules(t, core.HostPermissions("example-host-a"))
	require.True(t, slices.ContainsFunc(host, admitsInbox), "the host's set subscribes to the inboxes, for its listener")
}

// renderedRules renders one user holding p and returns the publish and subscribe allow lists its
// line of the block holds.
func renderedRules(t *testing.T, p core.Permissions) (publish, subscribe []string) {
	t.Helper()
	const key = "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO"
	text, err := core.Authorization{Users: []core.User{{
		Name: "example-session", NKey: key, Publish: &p.Publish, Subscribe: &p.Subscribe, HasSeed: true,
	}}}.Render(nil)
	require.NoError(t, err)
	var user struct {
		Permissions struct {
			Publish, Subscribe struct{ Allow []string }
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, `"nkey": "`+key+`"`) {
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(line)), &user), line)
			return user.Permissions.Publish.Allow, user.Permissions.Subscribe.Allow
		}
	}
	t.Fatalf("the rendered block holds no line for the user:\n%s", text)
	return nil, nil
}

// admitsInbox reports whether a subscribe allow entry, a subject pattern and an optional queue
// group after a space, admits any subject under _INBOX.: its first token is _INBOX, * or >.
func admitsInbox(entry string) bool {
	first, _, _ := strings.Cut(strings.Fields(entry)[0], ".")
	return first == "_INBOX" || first == "*" || first == ">"
}

// The host's user runs a listener and holds every session's entries, and no session consumer's
// call: a listener connecting as it keeps its own durable alone. Its notifications.> subscribe is
// the set's own, and it admits the session's relay subject, which is why the union adds no entry
// for it. It keeps the base grant's publish deny, so no session on the host publishes directly on
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Dispatch's lane, GitHub's or the CI lane, and its subscribe denies the CI lane, so no session on
// the host receives a workflow_job through a subscription or answers the webhook listener's CI
// publish. It holds none of the base grant's stream creates and updates (withoutStreamCalls), so no
// session on the host can have a message stored under a lane by a stream's subject transform or
// republish either.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Dispatch's lane or GitHub's. A session on the host can still have a message stored under either
// lane, by a stream update that adds a subject transform, until the host's sessions connect
// through the auth service (dispatch://INFRA-840); this test checks the deny alone.
=======
// Dispatch's lane or GitHub's, and it holds no create or update of the stream, so no session on the
// host can have a message stored under either lane by a stream update that adds a subject
// transform. A request's reply still can (natsgrant's dispatchLane comment), until the host's
// sessions connect through the auth service (dispatch://INFRA-840); this test checks the lists.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestHostPermissionsAreTheListenersThenTheSessions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish: core.Rules{Allow: append(withoutStreamCalls(t, listenerBasePublish), "_INBOX.>", "agentstream.*.frames"), Deny: listenerDeny},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...),
			"notifications.>", "agentstream.*.control",
		), Deny: listenerSubscribeDeny},
	}, core.HostPermissions("example-host-a"))
}

// withoutStreamCalls is a copy of entries less each stream's create and update. It must take some
// off, so a list the removal does not reach fails here rather than compare unchanged.
func withoutStreamCalls(t *testing.T, entries []string) []string {
	t.Helper()
	kept := slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.")
	})
	require.Less(t, len(kept), len(entries), "the list holds no stream's create or update to take off")
	return kept
}

// Of the sets a hub renders, only those of the users whose listeners own the notification stream
// hold the create, the update or the restore of a stream (testnats.StreamConfigurations):
// ListenerPermissions, ListenerHostPermissions, WebhookListenerHostPermissions and
// DispatchPermissions, each a user that its own listener holds and no session shares.
// HostPermissions, which every session on a host shares, SessionPermissions, DaemonPermissions and
// EdgePermissions hold none, read from each set as a hub renders it (renderedRules): a create,
// update or restore carries a stream's whole configuration, whose republish into notifications.ci.
// the server acts on with no client.
func TestOnlyAStreamOwnersSetCreatesUpdatesOrRestoresAStream(t *testing.T) {
	t.Parallel()
	owners := map[string]bool{"listener": true, "listener host": true, "webhook listener host": true, "dispatch": true}
	for name, p := range permissionSets(t) {
		publish, _ := renderedRules(t, p)
		found := testnats.StreamConfigurations(publish, p.Publish.Deny)
		if owners[name] {
			require.NotEmpty(t, found, "the %s set owns a stream and renders no create, update or restore of one", name)
			continue
		}
		require.Empty(t, found, "the %s set renders a stream's create, update or restore, so its user can give a stream a republish into notifications.ci.", name)
	}
}

// No set a hub renders may subscribe any subject of the CI lane: no subscribe entry of a rendered
// set could match a subject of notifications.ci.> that its subscribe deny leaves open
// (testnats.LaneSubscriptions), so no user of them can give a push consumer aimed at the lane a
// subscriber. A hub's operator user, which `envoy-infra buckets` runs as, subscribes every subject
// and is outside these sets.
func TestNoRenderedSetSubscribesTheCILane(t *testing.T) {
	t.Parallel()
	for name, p := range permissionSets(t) {
		_, subscribe := renderedRules(t, p)
		require.Empty(t, testnats.LaneSubscriptions(subscribe, p.Subscribe.Deny, "notifications.ci.>"), "the %s set may subscribe a subject of the CI lane", name)
	}
}

// Narrowing the session's set to its relay subject does not take notifications.> from the host's
// or the listener-host's: both name it themselves. It is the reach the sessions sharing a host
// user keep until the auth service gives each session a credential of its own, and the host
// listener's own reach over the topics it serves.
func TestHostPermissionsKeepTheSubscribeToEveryTopicTheSessionsLost(t *testing.T) {
	t.Parallel()
	require.NotContains(t, core.SessionPermissions().Subscribe.Allow, "notifications.>")
	require.Contains(t, core.HostPermissions("example-host-a").Subscribe.Allow, "notifications.>")
	require.Contains(t, core.ListenerHostPermissions("example-host-a").Subscribe.Allow, "notifications.>")
}

// Dispatch's user is built on the same base grant, so it holds its own durables' per-durable
// entries and no session consumer's call. Its publish deny is the base grant's with Dispatch's
// lane taken off, envoy-dispatch publishing every event there and nothing on GitHub's lane, then
// the listener's resume lane, which only a listener holding the session consumers' calls writes.
func TestDispatchPermissions(t *testing.T) {
	t.Parallel()
	dispatchPublish := append(append([]string{}, listenerBasePublish...),
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.delivery-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-events",
		"$JS.ACK.ENVOY_NOTIFICATIONS.delivery-events.>",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.delivery-jobs",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-jobs.>",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.delivery-jobs",
		"$JS.ACK.ENVOY_NOTIFICATIONS.delivery-jobs.>",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-state-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-state-events.>",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-state-events",
		"$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-events.>",
		"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
		"$JS.API.DIRECT.GET.KV_envoy_webhook_redelivery.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_webhook_redelivery",
		"$KV.envoy_webhook_redelivery.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_webhook_redelivery.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_webhook_redelivery.>",
		"$JS.FC.KV_envoy_webhook_redelivery.>",
		"agentstream.*.control",
		"dispatch.rooms.>",
	)
	// Dispatch's subscribe holds no deny: its allow list reaches no subject of the CI lane, and the
	// pin mover moves the broker only to a release whose Dispatch grant contains every serving
	// Dispatch build's, which a new subscribe deny breaks (natsgrant.Dispatch).
	want := core.Permissions{
		Publish: core.Rules{Allow: dispatchPublish, Deny: slices.Concat([]string{catchupDelete, "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>", "notifications.envoy.resume.>"})},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...),
			"agentstream.*.frames",
			"dispatch.rooms.>",
		)},
	}
	got := core.DispatchPermissions("example-host-a")
	require.Equal(t, want, got)
}

func permissionSets(t *testing.T) map[string]core.Permissions {
	t.Helper()
	return map[string]core.Permissions{
		"listener":              core.ListenerPermissions("example-host-a"),
		"listener host":         core.ListenerHostPermissions("example-host-a"),
		"webhook listener host": core.WebhookListenerHostPermissions("example-host-a"),
		"session":               core.SessionPermissions(),
		"host":                  core.HostPermissions("example-host-a"),
		"daemon":                core.DaemonPermissions(),
		"dispatch":              core.DispatchPermissions("example-host-a"),
		"edge":                  edgePermissions(t, "example-host-a", "OTHER", "PRIV"),
	}
}

func TestOnlyDispatchsSetReachesTheRoomSubjects(t *testing.T) {
	t.Parallel()
	for name, p := range permissionSets(t) {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, roomSetProblem(name, p, name == "dispatch"))
		})
	}

	for _, row := range []struct {
		name               string
		publish, subscribe []string
		direction          string
	}{
		{"empty publish", nil, []string{"_INBOX.>"}, "publish"},
		{"empty subscribe", []string{"notifications.>"}, nil, "subscribe"},
		{"blank entry", []string{"notifications.>"}, []string{"_INBOX.>", " \t"}, "subscribe"},
	} {
		t.Run("control/"+row.name, func(t *testing.T) {
			p := core.Permissions{
				Publish:   core.Rules{Allow: row.publish},
				Subscribe: core.Rules{Allow: row.subscribe},
			}
			require.EqualError(t, roomSetProblem(row.name, p, false), row.name+": open "+row.direction+" direction")
		})
	}
}

func roomSetProblem(name string, p core.Permissions, dispatch bool) error {
	if direction, open := natsgrant.OpenDirection(natsgrant.Permissions{Publish: p.Publish.Allow, Subscribe: p.Subscribe.Allow}); open {
		return fmt.Errorf("%s: open %s direction", name, direction)
	}
	reaches := func(entry string) bool {
		fields := strings.Fields(entry)
		return len(fields) > 0 && natsserver.SubjectsCollide(fields[0], "dispatch.rooms.>")
	}
	for _, direction := range []struct {
		name  string
		rules core.Rules
	}{
		{"publish", p.Publish},
		{"subscribe", p.Subscribe},
	} {
		for _, entry := range direction.rules.Deny {
			if reaches(entry) {
				return fmt.Errorf("%s: %s deny entry %q overlaps dispatch.rooms.>", name, direction.name, entry)
			}
		}
		entry := slices.IndexFunc(direction.rules.Allow, reaches)
		switch {
		case dispatch && entry == -1:
			return fmt.Errorf("%s: %s has no allow entry overlapping dispatch.rooms.>", name, direction.name)
		case !dispatch && entry != -1:
			return fmt.Errorf("%s: %s allow entry %q overlaps dispatch.rooms.>", name, direction.name, direction.rules.Allow[entry])
		}
	}
	return nil
}

// The session consumers' calls belong to the sets of a user no session shares, the listener's, the
// listener-host and the edge listener's: a user built on the same base grant, Dispatch's or a
// host's, holds none of them, nor does a session's, so a listener connecting as one of those users
// keeps its own durable alone and serves its sessions over core NATS.
func TestOnlyTheListenersOwnSetsHoldTheSessionConsumersCalls(t *testing.T) {
	t.Parallel()
	require.Subset(t, core.ListenerPermissions("example-host-a").Publish.Allow, sessionConsumerPublish)
	require.Subset(t, core.ListenerHostPermissions("example-host-a").Publish.Allow, sessionConsumerPublish)
	require.Subset(t, core.WebhookListenerHostPermissions("example-host-a").Publish.Allow, sessionConsumerPublish)
	require.Subset(t, edgePermissions(t, "example-host-a", "PRIV").Publish.Allow, sessionConsumerPublish)
	for name, p := range map[string]core.Permissions{
		"host":     core.HostPermissions("example-host-a"),
		"dispatch": core.DispatchPermissions("example-host-a"),
		"session":  core.SessionPermissions(),
	} {
		for _, entry := range sessionConsumerPublish {
			require.NotContains(t, p.Publish.Allow, entry, "the %s set publishes %q", name, entry)
		}
	}
}

// nats-server takes a repeated entry, so a duplicate would be noise in every rendered block; none of
// the sets holds one, the union included.
func TestNoSetRepeatsAnEntry(t *testing.T) {
	t.Parallel()
	for name, p := range permissionSets(t) {
		for direction, entries := range map[string][]string{
			"publish": p.Publish.Allow, "publish deny": p.Publish.Deny, "subscribe": p.Subscribe.Allow,
		} {
			seen := map[string]bool{}
			for _, entry := range entries {
				require.False(t, seen[entry], "%s %s repeats %q", name, direction, entry)
				seen[entry] = true
			}
		}
	}
}

// Each call returns lists of its own, so a caller that edits one, as a consumer narrowing a grant
// does, changes no later call's.
func TestASetIsTheCallersToChange(t *testing.T) {
	t.Parallel()
	first := core.HostPermissions("example-host-a")
	first.Publish.Allow[0] = "edited"
	first.Publish.Deny[0] = "edited"
	first.Subscribe.Allow[0] = "edited"
	second := core.HostPermissions("example-host-a")
	require.Equal(t, "notifications.>", second.Publish.Allow[0])
	require.Equal(t, catchupDelete, second.Publish.Deny[0])
	require.Equal(t, "_INBOX.>", second.Subscribe.Allow[0])
	session := core.SessionPermissions()
	session.Publish.Allow[0] = "edited"
	require.Equal(t, "_INBOX.>", core.SessionPermissions().Publish.Allow[0])
	daemon := core.DaemonPermissions()
	daemon.Publish.Allow[0] = "edited"
	daemon.Subscribe.Allow[0] = "edited"
	require.Equal(t, "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", core.DaemonPermissions().Publish.Allow[0])
	require.Equal(t, "notifications.envoy.exceptions.notifications.role.>", core.DaemonPermissions().Subscribe.Allow[0])
	dispatch := core.DispatchPermissions("example-host-a")
	dispatch.Publish.Allow[0] = "edited"
	dispatch.Publish.Deny[0] = "edited"
	dispatch.Subscribe.Allow[0] = "edited"
	again := core.DispatchPermissions("example-host-a")
	require.Equal(t, "notifications.>", again.Publish.Allow[0])
	require.Equal(t, slices.Concat([]string{catchupDelete, "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>", "notifications.envoy.resume.>"}), again.Publish.Deny)
	require.Equal(t, "_INBOX.>", again.Subscribe.Allow[0])
	listenerHost := core.ListenerHostPermissions("example-host-a")
	listenerHost.Publish.Allow[0] = "edited"
	listenerHost.Publish.Deny[0] = "edited"
	listenerHost.Subscribe.Allow[0] = "edited"
	own := core.ListenerHostPermissions("example-host-a")
	require.Equal(t, "notifications.>", own.Publish.Allow[0])
	require.Equal(t, listenerDeny, own.Publish.Deny)
	require.Equal(t, "_INBOX.>", own.Subscribe.Allow[0])
	// The webhook listener's set takes GitHub's lane and the CI lane off a deny of its own: the
	// next call of either listener-host set still has its whole deny.
	webhook := core.WebhookListenerHostPermissions("example-host-a")
	webhook.Publish.Deny[0] = "edited"
	require.Equal(t, slices.Concat([]string{catchupDelete, "notifications.dispatch.>"}, storeServiceDeny, []string{"notifications.ci.>"}), core.WebhookListenerHostPermissions("example-host-a").Publish.Deny)
	require.Equal(t, listenerDeny, core.ListenerHostPermissions("example-host-a").Publish.Deny)
}

// A set drops into a User as its rules, and the authorization renders it.
func TestASetIsAUsersRules(t *testing.T) {
	t.Parallel()
	p := core.HostPermissions("example-host-a")
	a := core.Authorization{Users: []core.User{{
		Name:      "example-host-a",
		NKey:      "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO",
		Publish:   &p.Publish,
		Subscribe: &p.Subscribe,
		HasSeed:   true,
	}}}
	_, err := a.Render(nil)
	require.NoError(t, err)
}

// The expected daemon grant is written out literally rather than built from Envoy's subject names,
// so a change to the grant or to the names it is built from fails here until reviewed.
func TestDaemonPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish: core.Rules{Allow: []string{
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>",
			"$JS.ACK.ENVOY_NOTIFICATIONS.>",
		}, Deny: []string{catchupDelete}},
		Subscribe: core.Rules{Allow: []string{
			"notifications.envoy.exceptions.notifications.role.>",
			"_INBOX.>",
		}},
	}, core.DaemonPermissions())
}

// taskBucketCalls are subjects of every call a client makes on the task bucket, one of each: its
// stream's info, create, update and purge, a key's direct and stored-message gets, a key's write
// or delete, a watch's consumer create and delete, and a flow-control reply.
var taskBucketCalls = []string{
	"$JS.API.STREAM.INFO.KV_legion_tasks",
	"$JS.API.STREAM.CREATE.KV_legion_tasks",
	"$JS.API.STREAM.UPDATE.KV_legion_tasks",
	"$JS.API.STREAM.PURGE.KV_legion_tasks",
	"$JS.API.DIRECT.GET.KV_legion_tasks.$KV.legion_tasks.legion-example-infra-1-implementer",
	"$JS.API.STREAM.MSG.GET.KV_legion_tasks",
	"$KV.legion_tasks.legion-example-infra-1-implementer",
	"$JS.API.CONSUMER.CREATE.KV_legion_tasks.example.$KV.legion_tasks.>",
	"$JS.API.CONSUMER.DELETE.KV_legion_tasks.example",
	"$JS.FC.KV_legion_tasks.example.1.2",
}

// subjectAdmits reports whether pattern, a grant's entry with any queue group after a space cut
// off, admits subject as NATS matches them (routing.Match): token by token, `*` taking any one
// token and a last `>` the one or more that are left.
func subjectAdmits(pattern, subject string) bool {
	return routing.Match(strings.Fields(pattern)[0], subject)
}

// requireNoTaskBucketGrant requires that no entry of p names the task bucket or its stream and
// that no publish entry admits any call on the bucket, a wildcard's included.
func requireNoTaskBucketGrant(t *testing.T, p core.Permissions) {
	t.Helper()
	for _, entry := range slices.Concat(p.Publish.Allow, p.Subscribe.Allow) {
		require.NotContains(t, entry, "legion_tasks", "the entry %q names the task bucket", entry)
	}
	for _, entry := range p.Publish.Allow {
		for _, call := range taskBucketCalls {
			require.False(t, subjectAdmits(entry, call), "the publish entry %q admits %q", entry, call)
		}
	}
}

// The matcher the no-grant tests read every entry with admits what NATS admits, so a set passes
// them for holding no entry that reaches the bucket and not for a matcher that admits nothing.
func TestTheTaskBucketMatcherAdmitsWhatNATSAdmits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pattern, subject string
		want             bool
	}{
		{"$KV.legion_tasks.>", "$KV.legion_tasks.legion-example-infra-1-implementer", true},
		{"$KV.>", "$KV.legion_tasks.legion-example-infra-1-implementer", true},
		{">", "$KV.legion_tasks.legion-example-infra-1-implementer", true},
		{"$KV.*.*", "$KV.legion_tasks.legion-example-infra-1-implementer", true},
		{"$JS.API.STREAM.INFO.KV_legion_tasks", "$JS.API.STREAM.INFO.KV_legion_tasks", true},
		{"$JS.API.STREAM.INFO.* envoy-roles", "$JS.API.STREAM.INFO.KV_legion_tasks", true},
		{"$JS.API.STREAM.INFO.KV_legion_tasks.>", "$JS.API.STREAM.INFO.KV_legion_tasks", false},
		{"$KV.envoy_roles.>", "$KV.legion_tasks.legion-example-infra-1-implementer", false},
		{"$KV.*", "$KV.legion_tasks.legion-example-infra-1-implementer", false},
		{"$JS.API.STREAM.INFO.KV_legion_tasks.x", "$JS.API.STREAM.INFO.KV_legion_tasks", false},
	} {
		require.Equal(t, c.want, subjectAdmits(c.pattern, c.subject), "%q admits %q", c.pattern, c.subject)
	}
}

func TestListenerPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]core.Permissions{
		"listener":              core.ListenerPermissions("example-host-a"),
		"listener host":         core.ListenerHostPermissions("example-host-a"),
		"webhook listener host": core.WebhookListenerHostPermissions("example-host-a"),
	} {
		t.Run(name, func(t *testing.T) {
			requireNoTaskBucketGrant(t, p)
		})
	}
}

// A host's user is shared by its sessions, so it holds nothing of the task bucket: no session reads
// another claim's value.
func TestHostPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.HostPermissions("example-host-a"))
}

// Dispatch's user, which envoy-dispatch and the listener beside it share, holds nothing of the task
// bucket.
func TestDispatchPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.DispatchPermissions("example-host-a"))
}

// A session's user holds nothing of the task bucket.
func TestSessionPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.SessionPermissions())
}

func TestEdgePermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	for _, projects := range [][]string{{"PRIV"}, {"OTHER", "PRIV"}} {
		requireNoTaskBucketGrant(t, edgePermissions(t, "example-host-a", projects...))
	}
}

// The daemon's user holds nothing of the task bucket.
func TestDaemonPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.DaemonPermissions())
}

// The task bucket is not one of the buckets the listener keeps and raises, so the listener grant
// every user that runs a listener holds grants it nothing.
func TestListenerBucketsHoldNoTaskBucket(t *testing.T) {
	t.Parallel()
	require.NotContains(t, bus.ListenerBuckets(), legiontasks.Bucket)
}
