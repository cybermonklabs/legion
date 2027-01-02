//go:build unix

package natscallout

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	dispatchListenerAccount = "system:serviceaccount:example-ns:example-dispatch-listener"
	dispatchListenerContext = "e5014332fb838622764eaccf795f1b063b8b6af246ef9eb85a80beb887139d73"
)

// Dispatch's app and the listener beside it sign in for one machine id, each under an entry of its own
// kind. The other program's answer is each row's control: it shows that the server passes on what this
// one is refused.
func TestDispatchsAppAndTheListenerBesideItEachHoldTheirOwnRightsAlone(t *testing.T) {
	t.Parallel()
	hub := startRoleHub(t, natsgrant.Permissions{})
	app, listener := hub.service(t, roleDispatchAccount), hub.service(t, dispatchListenerAccount)

	calls := func(stream string, verbs ...string) []string {
		var subjects []string
		for _, verb := range verbs {
			subjects = append(subjects, "$JS.API.STREAM."+verb+"."+stream)
		}
		return subjects
	}
	keys := func(bucket string) []string {
		return []string{"$KV." + bucket + ".k1", "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + ".k1", "$JS.API.CONSUMER.CREATE.KV_" + bucket + ".w1.$KV." + bucket + ".>"}
	}
	reader := func(stream, name string, verbs ...string) []string {
		subjects := []string{"$JS.ACK." + stream + "." + name + ".1.1.1.1.0"}
		for _, verb := range verbs {
			subjects = append(subjects, "$JS.API.CONSUMER."+verb+"."+stream+"."+name)
		}
		return subjects
	}
	dispatchsLane := []string{"notifications.dispatch.issue.INFRA-1.comment"}
	for _, family := range append(contracts.SubjectProjectFamilies(), natsgrant.DaemonEngineSubjects) {
		if prefix := strings.TrimSuffix(family, ">"); strings.HasPrefix(prefix, bus.DispatchTopicPrefix) && prefix != native.DispatchAgentPrefix {
			dispatchsLane = append(dispatchsLane, prefix+"a", prefix+"a.b", prefix+"a.b.c")
		}
	}
	for _, row := range []struct {
		name          string
		subjects      []string
		app, listener bool
	}{
		{"messages-to-sessions-roles-and-teams", []string{
			"notifications.agent.ses_a", "notifications.role.INFRA.controller", "notifications.team.t1", "notifications.envoy.deliver.ses_a",
		}, true, true},
		{"delivery-exceptions", []string{
			"notifications.envoy.exceptions.notifications.role.INFRA.controller", "notifications.envoy.exceptions.notifications.agent.ses_a",
		}, true, true},
		{"kept-role-messages", []string{
			"notifications.envoy.kept.role.INFRA.controller", "notifications.envoy.kept.for.5.INFRA.controller",
			"notifications.envoy.kept.cursor.INFRA.controller", "notifications.envoy.kept.expired.INFRA.controller",
			"notifications.envoy.takeover.INFRA.controller.ses_a.ses_b",
		}, true, true},
		{"legion-wakes-and-reports", []string{"notifications.legion.wake", "notifications.legion.INFRA.wake", "notifications.legion.INFRA.reports"}, true, true},
		{"dispatchs-copy-for-one-session", []string{"notifications.dispatch.agent.INFRA.ses_a", "notifications.dispatch.agent._.ses_a"}, true, true},
		{"the-origin-of-a-direct-send", []string{"envoy.private.direct_send.origin.ses_a.message.1"}, true, true},
		{"the-stream", append(calls("ENVOY_NOTIFICATIONS", "INFO", "CREATE", "UPDATE", "MSG.GET"),
			"$JS.API.INFO", "$JS.API.STREAM.NAMES", "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS"), true, true},
		{"the-listeners-own-reader", reader("ENVOY_NOTIFICATIONS", "listener-example-dispatch", "INFO", "CREATE"), true, true},
		{"the-delivery-lease", append(calls("KV_envoy_listener", "INFO", "CREATE", "UPDATE"), "$KV.envoy_listener.lease.listener-example-dispatch"), true, true},
		{"the-last-seen-records", append(calls("KV_envoy_last_seen", "INFO", "UPDATE"),
			"$KV.envoy_last_seen.seen.ses_a", "$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.ses_a"), true, true},
		{"the-copied-buckets", slices.Concat(
			calls("KV_envoy_interests", "INFO", "UPDATE", "PURGE"), keys("envoy_interests"),
			calls("KV_envoy_roles", "INFO", "UPDATE"), keys("envoy_roles"),
			calls("KV_envoy_sessions", "INFO", "UPDATE"), keys("envoy_sessions"),
			calls("KV_envoy_known_sessions", "INFO", "UPDATE", "PURGE"), keys("envoy_known_sessions"),
			calls("KV_legion_agents", "INFO", "CREATE", "UPDATE"), keys("legion_agents"),
		), true, true},
		{"the-copies-of-the-buckets-it-does-not-read", slices.Concat(
			calls("KV_envoy_ci_state", "INFO", "UPDATE"), calls("KV_envoy_merge_state", "INFO", "UPDATE"), calls("KV_envoy_dpop_proofs", "INFO", "CREATE", "UPDATE"),
		), true, true},
		{"the-reads-of-the-private-projects", append(calls("KV_envoy_private_projects", "INFO", "MSG.GET"),
			"$JS.API.CONSUMER.CREATE.KV_envoy_private_projects.w1.$KV.envoy_private_projects.>", "$JS.API.CONSUMER.DELETE.KV_envoy_private_projects.w1", "$JS.FC.KV_envoy_private_projects.w1.1",
		), true, true},

		{"dispatchs-lane", dispatchsLane, true, false},
		{"dispatchs-lane-in-no-form-of-a-known-family", []string{
			"notifications.dispatch.agent", "notifications.dispatch.agent.ses_a", "notifications.dispatch.agent.INFRA.ses_a.more",
			"notifications.dispatch.unknown", "notifications.dispatch.unknown.a", "notifications.dispatch.unknown.a.b.c",
		}, true, false},
		{"dispatchs-lane-in-a-family-that-nobody-names-with-the-tokens-of-a-copy", []string{"notifications.dispatch.unknown.a.b"}, true, true},
		{"githubs-lane", []string{"notifications.github.acme.widgets.ci.repair"}, true, false},
		{"the-ci-lane", []string{"notifications.ci.acme.widgets.1"}, true, false},
		{"dispatchs-voice-at-the-role-service", []string{
			"envoy.roles.v1.send.dispatch.example-dispatch", "envoy.roles.v1.read.dispatch.example-dispatch", "envoy.roles.v1.holders.dispatch.example-dispatch",
		}, true, false},
		{"the-write-of-the-private-projects", []string{"$KV.envoy_private_projects.INFRA"}, true, false},
		{"the-document-rooms", []string{"dispatch.rooms.doc-1.relay"}, true, false},
		{"the-live-view-of-agents", []string{"agentstream.ses_a.control"}, true, false},
		{"dispatchs-readers", slices.Concat(
			reader("ENVOY_NOTIFICATIONS", "delivery-events", "CREATE", "DELETE"),
			reader("ENVOY_NOTIFICATIONS", "delivery-jobs", "DELETE"),
			reader("ENVOY_NOTIFICATIONS", "legion-state-events", "DELETE"),
			reader("ENVOY_NOTIFICATIONS", "dispatch-ci", "CREATE", "MSG.NEXT"),
			reader("ENVOY_NOTIFICATIONS", "dispatch-ci-notifications", "CREATE", "MSG.NEXT"),
			reader("ENVOY_CI_COPIES", "dispatch-ci", "INFO", "MSG.NEXT"), calls("ENVOY_CI_COPIES", "INFO"),
			reader("ENVOY_CI_RECEIPTS", "dispatch-ci-receipts", "INFO", "MSG.NEXT"), calls("ENVOY_CI_RECEIPTS", "INFO"),
		), true, false},
		{"the-merge-bots-reader", reader("ENVOY_NOTIFICATIONS", "merge-bot-runner-events", "CREATE", "MSG.NEXT"), true, false},
		{"the-webhook-redelivery-sweep", append(calls("KV_envoy_webhook_redelivery", "INFO", "CREATE", "UPDATE"), keys("envoy_webhook_redelivery")...), true, false},
		{"the-reads-of-presence", append(calls("KV_envoy_presence", "INFO", "MSG.GET"), "$JS.API.DIRECT.GET.KV_envoy_presence"), true, true},
		{"the-state-of-dispatchs-readers", []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.delivery-events", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.delivery-jobs",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-state-events", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.dispatch-ci",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.dispatch-ci-notifications", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.merge-bot-runner-events",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
		}, true, true},
		{"the-records-of-ci-and-merges", slices.Concat(keys("envoy_ci_state"), keys("envoy_merge_state")), true, false},
		{"the-spent-proofs", keys("envoy_dpop_proofs"), true, false},
		{"the-refusal-history", append(calls("KV_envoy_refusals", "INFO", "CREATE", "UPDATE"), "$KV.envoy_refusals.refusal.listener-example-dispatch.digest.ses_a"), true, false},
		{"the-create-of-the-last-seen-records", calls("KV_envoy_last_seen", "CREATE"), true, false},

		{"a-listeners-calls-to-the-role-service", []string{
			"envoy.roles.v1.send.listener.example-dispatch." + dispatchListenerContext, "envoy.roles.v1.claim.listener.example-dispatch." + dispatchListenerContext,
			"envoy.roles.v1.release.listener.example-dispatch." + dispatchListenerContext, "envoy.roles.v1.read.listener.example-dispatch." + dispatchListenerContext,
			"envoy.roles.v1.holders.listener.example-dispatch." + dispatchListenerContext, "envoy.roles.v1.successors.listener.example-dispatch",
		}, false, true},
		{"the-mail-of-a-role-that-a-session-of-a-listener-holds", []string{
			"envoy.roles.v1.catchup.listener.example-dispatch." + dispatchListenerContext, "envoy.roles.v1.receipt.listener.example-dispatch." + dispatchListenerContext,
			"envoy.roles.v1.refuse.listener.example-dispatch." + dispatchListenerContext,
		}, false, false},
		{"who-serves-a-role", roleGroupReads, false, true},
		{"whether-the-role-service-has-its-stores", roleStoreLooks, false, true},
		{"a-reader-of-the-session-lists", []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.l1.notifications.envoy.list.>", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.l1",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.l1",
		}, false, true},
		{"the-reader-of-a-session-or-of-a-ci-wait-turned-onto-the-session-lists", []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a.notifications.envoy.list.>", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.s-ses_a",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-ses_a",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ci-wait-a.notifications.envoy.list.>", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ci-wait-a",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ci-wait-a",
		}, false, true},

		{"the-hold-barriers", []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, false, false},
		{"the-resume-lane", []string{"notifications.envoy.resume.ses_a"}, false, false},
		{"a-sessions-presence", []string{"$KV.envoy_presence.ses_a.p1"}, false, false},
		{"an-answer-to-a-hand-over", []string{natsgrant.RoleServiceInbox + ".reply"}, false, false},
		{"the-acknowledgement-and-the-end-of-a-sessions-reader-and-its-create-on-other-subjects", append(
			reader("ENVOY_NOTIFICATIONS", "s-ses_a", "CREATE", "DELETE"), "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a.notifications.agent.ses_a",
		), false, false},
		{"a-reader-of-other-subjects-than-the-session-lists", []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.l1.notifications.agent.>", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.l1.notifications.envoy.>",
		}, false, false},
	} {
		t.Run("publish/"+row.name, func(t *testing.T) {
			for _, subject := range row.subjects {
				require.Equal(t, row.app, hub.publishes(t, app, subject), "the app publishes %s", subject)
				require.Equal(t, row.listener, hub.publishes(t, listener, subject), "the listener publishes %s", subject)
			}
		})
	}

	const replies = "_INBOX_envoy.listener.example-dispatch.roles." + dispatchListenerContext
	for _, row := range []struct {
		name, subject, queue, probe string
		app, listener               bool
	}{
		{"answers", "_INBOX.>", "", "_INBOX.reply", true, true},
		{"the-role-lane-of-its-machine", "notifications.role.>", "envoy-listener-example-dispatch", "notifications.role.INFRA.controller", true, true},
		{"the-role-lane-of-all-listeners", "notifications.role.>", "envoy-roles", "notifications.role.INFRA.controller", true, true},

		{"dispatchs-replies", "_INBOX_envoy.dispatch.example-dispatch.>", "", "_INBOX_envoy.dispatch.example-dispatch.outbox.reply", true, false},
		{"the-document-rooms", "dispatch.rooms.>", "", "dispatch.rooms.doc-1.relay", true, false},
		{"the-live-view-of-agents", "agentstream.*.frames", "", "agentstream.ses_a.frames", true, false},

		{"a-listeners-replies-from-the-role-service", replies + ".>", "", replies + ".reply", false, true},

		{"a-hand-over", native.RolePassSubject, native.RolePassQueue, native.RolePassSubject, false, false},
		{"a-question-who-holds-a-role", native.RolePassReadSubject, native.RolePassQueue, native.RolePassReadSubject, false, false},
		{"the-ci-lane", "notifications.ci.>", "", "notifications.ci.acme.widgets.1", false, false},
	} {
		t.Run("subscribe/"+row.name, func(t *testing.T) {
			require.Equal(t, row.app, hub.receives(t, app, row.subject, row.queue, row.probe), "the app hears %s", row.subject)
			require.Equal(t, row.listener, hub.receives(t, listener, row.subject, row.queue, row.probe), "the listener hears %s", row.subject)
		})
	}
}
