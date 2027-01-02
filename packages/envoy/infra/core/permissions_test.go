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
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}

func TestSessionPermissionsRefuseASubscribeToReplyInboxes(t *testing.T) {
	t.Parallel()
	publish, subscribe := renderedRules(t, core.SessionPermissions())
	require.Contains(t, publish, "_INBOX.>", "a session publishes the receipt of each relay frame")
	for _, entry := range subscribe {
		require.False(t, admitsInbox(entry), "the session's subscribe entry %q admits a reply inbox", entry)
	}
	_, host := renderedRules(t, core.HostPermissions("example-host-a"))
	require.True(t, slices.ContainsFunc(host, admitsInbox), "the host's set subscribes to the inboxes")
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

func TestOnlyAStreamOwnersSetCreatesUpdatesOrRestoresAStream(t *testing.T) {
	t.Parallel()
	owners := map[string]bool{"listener": true, "webhook listener": true, "dispatch": true}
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

// If this test fails because it is brittle, delete it.
func TestHostPermissionsKeepTheSubscribeToEveryTopicTheSessionsLost(t *testing.T) {
	t.Parallel()
	require.NotContains(t, core.SessionPermissions().Subscribe.Allow, "notifications.>")
	require.Contains(t, core.HostPermissions("example-host-a").Subscribe.Allow, "notifications.>")
}

func TestDispatchMayPublishDirectSendOrigins(t *testing.T) {
	t.Parallel()
	require.Contains(t, core.DispatchPermissions("example-host-a").Publish.Allow, "envoy.private.direct_send.origin.*.*.*")
}

func permissionSets(t *testing.T) map[string]core.Permissions {
	t.Helper()
	return map[string]core.Permissions{
		"listener":         core.ListenerPermissions("example-host-a"),
		"webhook listener": core.WebhookListenerPermissions("example-host-a"),
		"session":          core.SessionPermissions(),
		"host":             core.HostPermissions("example-host-a"),
		"daemon":           core.DaemonPermissions(),
		"dispatch":         core.DispatchPermissions("example-host-a"),
		"clickhouse":       core.ClickHousePermissions(),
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

func TestTheListenersSetsReadTheSessionsListsAndNoSessionsMail(t *testing.T) {
	t.Parallel()
	for name, p := range permissionSets(t) {
		listener := name == "listener" || name == "webhook listener"
		const lists = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.reader.notifications.envoy.list.>"
		require.Equal(t, listener || name == "daemon", publishes(p.Publish, lists), "the %s set publishes %s", name, lists)
		if !listener {
			continue
		}
		for _, call := range []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-ses_a.notifications.agent.ses_a",
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.s-ses_a",
			"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.s-ses_a",
			"$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.s-ses_a",
			"$JS.ACK.ENVOY_NOTIFICATIONS.s-ses_a.1.2.3.4.5",
		} {
			require.False(t, publishes(p.Publish, call), "the %s set publishes %s", name, call)
		}
	}
}

func TestAStaticListenerCallsTheRoleServiceInItsOwnNameAlone(t *testing.T) {
	t.Parallel()
	const own, other = "host.example.internal", "other.example.internal"
	scope := func(machineID string) natsgrant.Permissions {
		of, err := natsgrant.RoleListenerScope(machineID, true, nil)
		require.NoError(t, err)
		rights, err := natsgrant.RoleListener(machineID, of)
		require.NoError(t, err)
		return rights
	}
	for name, set := range map[string]func(string) core.Permissions{
		"listener": core.ListenerPermissions, "webhook listener": core.WebhookListenerPermissions,
	} {
		grant := set(own)
		require.Subset(t, grant.Publish.Allow, scope(own).Publish, name)
		require.Subset(t, grant.Subscribe.Allow, scope(own).Subscribe, name)
		for _, call := range scope(other).Publish {
			require.False(t, publishes(grant.Publish, call), "the %s set of %s publishes %s", name, own, call)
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
	require.Equal(t, "notifications.github.repository_cache", core.DaemonPermissions().Subscribe.Allow[0])
	dispatch := core.DispatchPermissions("example-host-a")
	dispatch.Publish.Allow[0] = "edited"
	dispatch.Publish.Deny[0] = "edited"
	dispatch.Subscribe.Allow[0] = "edited"
	again := core.DispatchPermissions("example-host-a")
	require.Equal(t, "notifications.>", again.Publish.Allow[0])
	require.Equal(t, []string{"notifications.envoy.resume.>"}, again.Publish.Deny)
	require.Equal(t, "_INBOX.>", again.Subscribe.Allow[0])
	listener := core.ListenerPermissions("example-host-a")
	listener.Publish.Allow[0] = "edited"
	listener.Publish.Deny[0] = "edited"
	listener.Subscribe.Allow[0] = "edited"
	own := core.ListenerPermissions("example-host-a")
	require.Equal(t, "notifications.>", own.Publish.Allow[0])
	require.Equal(t, listenerDeny, own.Publish.Deny)
	require.Equal(t, "_INBOX.>", own.Subscribe.Allow[0])
	webhook := core.WebhookListenerPermissions("example-host-a")
	webhook.Publish.Deny[0] = "edited"
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, core.WebhookListenerPermissions("example-host-a").Publish.Deny)
	require.Equal(t, listenerDeny, core.ListenerPermissions("example-host-a").Publish.Deny)
}

// If this test fails because it is brittle, delete it.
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
			"notifications.envoy.github_rate.>",
		}},
		Subscribe: core.Rules{Allow: []string{
			"notifications.github.repository_cache",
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

func TestNoSetReachesTheTaskBucket(t *testing.T) {
	t.Parallel()
	for name, p := range permissionSets(t) {
		t.Run(name, func(t *testing.T) {
			requireNoTaskBucketGrant(t, p)
		})
	}
}
