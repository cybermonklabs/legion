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

var listenerBasePublish = []string{
	"notifications.>",
	"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
	"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
	"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS",
	"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
	"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.listener-example-host-a",
	"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-host-a",
	"$JS.ACK.ENVOY_NOTIFICATIONS.listener-example-host-a.>",
	"$JS.API.INFO",
	"$JS.API.STREAM.NAMES",
	"$JS.API.STREAM.INFO.KV_envoy_interests",
	"$JS.API.STREAM.CREATE.KV_envoy_interests",
	"$JS.API.STREAM.UPDATE.KV_envoy_interests",
	"$JS.API.DIRECT.GET.KV_envoy_interests.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_interests",
	"$KV.envoy_interests.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_interests.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_interests.>",
	"$JS.FC.KV_envoy_interests.>",
	"$JS.API.STREAM.INFO.KV_envoy_roles",
	"$JS.API.STREAM.CREATE.KV_envoy_roles",
	"$JS.API.STREAM.UPDATE.KV_envoy_roles",
	"$JS.API.DIRECT.GET.KV_envoy_roles.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_roles",
	"$KV.envoy_roles.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_roles.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_roles.>",
	"$JS.FC.KV_envoy_roles.>",
	"$JS.API.STREAM.INFO.KV_envoy_sessions",
	"$JS.API.STREAM.CREATE.KV_envoy_sessions",
	"$JS.API.STREAM.UPDATE.KV_envoy_sessions",
	"$JS.API.DIRECT.GET.KV_envoy_sessions.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_sessions",
	"$KV.envoy_sessions.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_sessions.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_sessions.>",
	"$JS.FC.KV_envoy_sessions.>",
	"$JS.API.STREAM.INFO.KV_envoy_known_sessions",
	"$JS.API.STREAM.CREATE.KV_envoy_known_sessions",
	"$JS.API.STREAM.UPDATE.KV_envoy_known_sessions",
	"$JS.API.DIRECT.GET.KV_envoy_known_sessions.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions",
	"$KV.envoy_known_sessions.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_known_sessions.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_known_sessions.>",
	"$JS.FC.KV_envoy_known_sessions.>",
	"$JS.API.STREAM.INFO.KV_legion_agents",
	"$JS.API.STREAM.CREATE.KV_legion_agents",
	"$JS.API.STREAM.UPDATE.KV_legion_agents",
	"$JS.API.DIRECT.GET.KV_legion_agents.>",
	"$JS.API.STREAM.MSG.GET.KV_legion_agents",
	"$KV.legion_agents.>",
	"$JS.API.CONSUMER.CREATE.KV_legion_agents.>",
	"$JS.API.CONSUMER.DELETE.KV_legion_agents.>",
	"$JS.FC.KV_legion_agents.>",
	"$JS.API.STREAM.INFO.KV_envoy_ci_state",
	"$JS.API.STREAM.CREATE.KV_envoy_ci_state",
	"$JS.API.STREAM.UPDATE.KV_envoy_ci_state",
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
	"$JS.API.STREAM.CREATE.KV_envoy_dpop_proofs",
	"$JS.API.STREAM.UPDATE.KV_envoy_dpop_proofs",
	"$JS.API.DIRECT.GET.KV_envoy_dpop_proofs.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_dpop_proofs",
	"$KV.envoy_dpop_proofs.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_dpop_proofs.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_dpop_proofs.>",
	"$JS.FC.KV_envoy_dpop_proofs.>",
	"$JS.API.STREAM.INFO.KV_envoy_listener",
	"$JS.API.STREAM.CREATE.KV_envoy_listener",
	"$JS.API.STREAM.UPDATE.KV_envoy_listener",
	"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.listener-example-host-a",
	"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.handback.listener-example-host-a.*",
	"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.delivery.listener-example-host-a.*.*",
	"$KV.envoy_listener.lease.listener-example-host-a",
	"$KV.envoy_listener.handback.listener-example-host-a.*",
	"$KV.envoy_listener.delivery.listener-example-host-a.*.*",
	"$JS.API.STREAM.INFO.KV_envoy_last_seen",
	"$JS.API.STREAM.CREATE.KV_envoy_last_seen",
	"$JS.API.STREAM.UPDATE.KV_envoy_last_seen",
	"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.*",
	"$KV.envoy_last_seen.seen.*",
	"$JS.API.STREAM.PURGE.KV_envoy_interests",
	"$JS.API.STREAM.PURGE.KV_envoy_known_sessions",
}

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

var selectionBucketPublish = []string{
	"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
	"$KV.envoy_session_consumers.>",
}

var mergeStatePurge = []string{"$JS.API.STREAM.PURGE.KV_envoy_merge_state"}

var consumerRepairsPublish = []string{
	"$JS.API.STREAM.INFO.KV_envoy_consumer_repairs",
	"$JS.API.STREAM.CREATE.KV_envoy_consumer_repairs",
	"$JS.API.STREAM.MSG.GET.KV_envoy_consumer_repairs",
	"$KV.envoy_consumer_repairs.>",
}

var listenerPublish = slices.Concat(listenerBasePublish, mergeStatePurge, sessionConsumerPublish, selectionBucketPublish, consumerRepairsPublish)

var listenerSubscribe = []string{"_INBOX.>", "notifications.role.> envoy-listener-example-host-a", "notifications.role.> envoy-roles"}

var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}

var listenerSubscribeDeny = []string{"notifications.ci.>"}

func TestListenerPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish:   core.Rules{Allow: listenerPublish, Deny: listenerDeny},
		Subscribe: core.Rules{Allow: listenerSubscribe, Deny: listenerSubscribeDeny},
	}, core.ListenerPermissions("example-host-a"))
}

func TestListenerHostPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish:   core.Rules{Allow: listenerPublish, Deny: listenerDeny},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...), "notifications.>"), Deny: listenerSubscribeDeny},
	}, core.ListenerHostPermissions("example-host-a"))
}

func TestWebhookListenerHostPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish: core.Rules{Allow: append(slices.Clone(listenerPublish), "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS", "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS",
			"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci.>"),
			Deny: []string{"notifications.dispatch.>"}},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...), "notifications.>"), Deny: listenerSubscribeDeny},
	}, core.WebhookListenerHostPermissions("example-host-a"))
}

func init() { webhookListenerGrant = core.WebhookListenerHostPermissions }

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

func edgePermissions(t *testing.T, machineID string, projects ...string) core.Permissions {
	t.Helper()
	p, err := core.EdgePermissions(machineID, projects)
	require.NoError(t, err, "EdgePermissions(%q, %v)", machineID, projects)
	return p
}

func TestEdgePermissionsRefuseWhatTheEdgeGrantRefuses(t *testing.T) {
	t.Parallel()
	p, err := core.EdgePermissions("example-host-a", []string{"*"})
	require.Error(t, err)
	require.Equal(t, core.Permissions{}, p)
}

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

func TestSessionPermissions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish: core.Rules{Allow: []string{"_INBOX.>", "agentstream.*.frames"}},
		Subscribe: core.Rules{Allow: []string{
			"notifications.envoy.deliver.*",
			"agentstream.*.control",
		}},
	}, core.SessionPermissions())
}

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

func admitsInbox(entry string) bool {
	first, _, _ := strings.Cut(strings.Fields(entry)[0], ".")
	return first == "_INBOX" || first == "*" || first == ">"
}

func TestHostPermissionsAreTheListenersThenTheSessions(t *testing.T) {
	t.Parallel()
	require.Equal(t, core.Permissions{
		Publish: core.Rules{Allow: append(withoutStreamCalls(t, listenerBasePublish), "_INBOX.>", "agentstream.*.frames"), Deny: listenerDeny},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...),
			"notifications.>", "agentstream.*.control",
		), Deny: listenerSubscribeDeny},
	}, core.HostPermissions("example-host-a"))
}

func withoutStreamCalls(t *testing.T, entries []string) []string {
	t.Helper()
	kept := slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.")
	})
	require.Less(t, len(kept), len(entries), "the list holds no stream's create or update to take off")
	return kept
}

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

func TestNoRenderedSetSubscribesTheCILane(t *testing.T) {
	t.Parallel()
	for name, p := range permissionSets(t) {
		_, subscribe := renderedRules(t, p)
		require.Empty(t, testnats.LaneSubscriptions(subscribe, p.Subscribe.Deny, "notifications.ci.>"), "the %s set may subscribe a subject of the CI lane", name)
	}
}

func TestHostPermissionsKeepTheSubscribeToEveryTopicTheSessionsLost(t *testing.T) {
	t.Parallel()
	require.NotContains(t, core.SessionPermissions().Subscribe.Allow, "notifications.>")
	require.Contains(t, core.HostPermissions("example-host-a").Subscribe.Allow, "notifications.>")
	require.Contains(t, core.ListenerHostPermissions("example-host-a").Subscribe.Allow, "notifications.>")
}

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
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.dispatch-ci",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.dispatch-ci",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.dispatch-ci",
		"$JS.ACK.ENVOY_NOTIFICATIONS.dispatch-ci.>",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.merge-bot-runner-events.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
		"$JS.ACK.ENVOY_NOTIFICATIONS.merge-bot-runner-events.>",
		"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.CREATE.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery",
		"$JS.API.DIRECT.GET.KV_envoy_webhook_redelivery.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_webhook_redelivery",
		"$KV.envoy_webhook_redelivery.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_webhook_redelivery.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_webhook_redelivery.>",
		"$JS.FC.KV_envoy_webhook_redelivery.>",
		"agentstream.*.control",
		"dispatch.rooms.>",
	)
	want := core.Permissions{
		Publish: core.Rules{Allow: dispatchPublish, Deny: []string{"notifications.envoy.resume.>"}},
		Subscribe: core.Rules{Allow: append(append([]string{}, listenerSubscribe...),
			"agentstream.*.frames",
			"dispatch.rooms.>",
		)},
	}
	got := core.DispatchPermissions("example-host-a")
	require.Equal(t, want, got)
	for _, durable := range []string{"dispatch-ci", "merge-bot-runner-events"} {
		require.NotContains(t, core.DispatchDurables(), durable)
		require.NotContains(t, got.Publish.Allow, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."+durable)
	}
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
		"clickhouse":            core.ClickHousePermissions(),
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

func TestASetIsTheCallersToChange(t *testing.T) {
	t.Parallel()
	first := core.HostPermissions("example-host-a")
	first.Publish.Allow[0] = "edited"
	first.Publish.Deny[0] = "edited"
	first.Subscribe.Allow[0] = "edited"
	second := core.HostPermissions("example-host-a")
	require.Equal(t, "notifications.>", second.Publish.Allow[0])
	require.Equal(t, "notifications.dispatch.>", second.Publish.Deny[0])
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
	require.Equal(t, []string{"notifications.envoy.resume.>"}, again.Publish.Deny)
	require.Equal(t, "_INBOX.>", again.Subscribe.Allow[0])
	listenerHost := core.ListenerHostPermissions("example-host-a")
	listenerHost.Publish.Allow[0] = "edited"
	listenerHost.Publish.Deny[0] = "edited"
	listenerHost.Subscribe.Allow[0] = "edited"
	own := core.ListenerHostPermissions("example-host-a")
	require.Equal(t, "notifications.>", own.Publish.Allow[0])
	require.Equal(t, listenerDeny, own.Publish.Deny)
	require.Equal(t, "_INBOX.>", own.Subscribe.Allow[0])
	webhook := core.WebhookListenerHostPermissions("example-host-a")
	webhook.Publish.Deny[0] = "edited"
	require.Equal(t, []string{"notifications.dispatch.>"}, core.WebhookListenerHostPermissions("example-host-a").Publish.Deny)
	require.Equal(t, listenerDeny, core.ListenerHostPermissions("example-host-a").Publish.Deny)
}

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
		}},
		Subscribe: core.Rules{Allow: []string{
			"notifications.envoy.exceptions.notifications.role.>",
			"_INBOX.>",
		}},
	}, core.DaemonPermissions())
}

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

func subjectAdmits(pattern, subject string) bool {
	return routing.Match(strings.Fields(pattern)[0], subject)
}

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

func TestHostPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.HostPermissions("example-host-a"))
}

func TestDispatchPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.DispatchPermissions("example-host-a"))
}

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

func TestDaemonPermissionsHoldNoTaskBucketGrant(t *testing.T) {
	t.Parallel()
	requireNoTaskBucketGrant(t, core.DaemonPermissions())
}

func TestListenerBucketsHoldNoTaskBucket(t *testing.T) {
	t.Parallel()
	require.NotContains(t, bus.ListenerBuckets(), legiontasks.Bucket)
}
