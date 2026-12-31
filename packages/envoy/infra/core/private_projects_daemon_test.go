package core_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

const deleteReader = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."

func sharedDaemon() core.User {
	u := hubShaped().Users[2]
	grant := explicitDaemonGrant()
	u.Publish = &core.Rules{Allow: append(grant.Publish, deleteReader+"legion-go-OTHER2-dispatch-server"), Deny: grant.PublishDeny}
	u.Subscribe = &core.Rules{Allow: append(grant.Subscribe, "notifications.dispatch.engine.>"), Deny: grant.SubscribeDeny}
	return u
}

func privateWithDaemon() core.Authorization {
	a := privateOnly()
	a.Users = append(a.Users, sharedDaemon())
	a.PrivateProjectsDaemon = "example-daemon"
	return a
}

func TestPrivateProjectsDaemonStandsBesideTheAuthServicesUser(t *testing.T) {
	t.Parallel()
	private, err := privateWithDaemon().Render(hubHeader)
	require.NoError(t, err)
	users, err := core.ConfUsers([]byte(private))
	require.NoError(t, err)
	names := make([]string, 0, len(users))
	for _, u := range users {
		names = append(names, u.Name)
	}
	require.Equal(t, []string{"example-auth", "example-daemon"}, names)

	without := privateWithDaemon()
	without.PrivateProjects, without.PrivateProjectsDaemon = false, ""
	public, err := without.Render(hubHeader)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(private, privateProjectsTagLines), "the hub's file carries the private hub's tag once:\n%s", private)
	requireSameText(t, public, strings.Replace(private, privateProjectsTagLines, "", 1))

	t.Run("with a daemon's rights alone", func(t *testing.T) {
		t.Parallel()
		a := privateWithDaemon()
		grant := core.DaemonPermissions()
		a.Users[1].Publish, a.Users[1].Subscribe = &grant.Publish, &grant.Subscribe
		require.NoError(t, a.Validate())
	})
}

func TestPrivateProjectsDaemonIsTheOnlyOtherUser(t *testing.T) {
	t.Parallel()
	const input, private = "privateProjectsDaemon", "privateProjects"
	const only = ` while a project is private; every other client connects through the auth service, so callout.serviceUser "example-auth" and privateProjectsDaemon "example-daemon" are the only users`
	olderKey := func() core.User {
		u := sharedDaemon()
		u.Name, u.NKey = "example-daemon-old", hubShaped().Users[1].NKey
		return u
	}
	for _, row := range []struct {
		name   string
		change func(a *core.Authorization)
		input  string
		err    string
	}{
		{"an older key of the same daemons", func(a *core.Authorization) { a.Users = append(a.Users, olderKey()) }, private,
			`privateProjects: users[2] "example-daemon-old": a stored client seed` + only},
		{"an older key before the named one", func(a *core.Authorization) { a.Users = append([]core.User{olderKey()}, a.Users...) }, private,
			`privateProjects: users[0] "example-daemon-old": a stored client seed` + only},
		{"a second user with no key yet", func(a *core.Authorization) { a.Users = append(a.Users, hubShaped().Users[3]) }, private,
			`privateProjects: users[2] "example-pending": a stored client seed` + only},
		{"a second user without a seed", func(a *core.Authorization) {
			u := olderKey()
			u.HasSeed = false
			a.Users = append(a.Users, u)
		}, private, `privateProjects: users[2] "example-daemon-old": a static client user` + only},
		{"a name that no user has", func(a *core.Authorization) { a.Users = a.Users[:1] }, input,
			`privateProjectsDaemon "example-daemon" names no user with a key in the hub's file: remove the input once that login is gone`},
		{"a named user with no key yet", func(a *core.Authorization) { a.Users[1] = core.User{Name: "example-daemon", HasSeed: true} }, input,
			`privateProjectsDaemon "example-daemon" names no user with a key in the hub's file`},
		{"the auth service's user as the named one", func(a *core.Authorization) {
			a.Users, a.PrivateProjectsDaemon = a.Users[:1], "example-auth"
		}, input, `privateProjectsDaemon "example-auth" is callout.serviceUser, the auth service's own user`},
		{"the input without privateProjects", func(a *core.Authorization) { a.PrivateProjects = false }, input,
			`privateProjectsDaemon "example-daemon" is set without privateProjects`},
		{"no auth service", func(a *core.Authorization) { a.Callout = nil }, private,
			"privateProjects: a project can be private only while the server admits each client through the auth service, and the authorization has no callout"},
		{"a session user", func(a *core.Authorization) {
			a.Users, a.NoAuthUser = append(a.Users, hubShaped().Users[4]), "example-sessions"
		}, private, `privateProjects: users[2] "example-sessions" is noAuthUser: a client presenting no credential would become it while a project is private`},
		{"an auth service's user with a wider grant", func(a *core.Authorization) { a.Users[0].Publish = &core.Rules{Allow: []string{">"}} }, private,
			`privateProjects: callout.serviceUser "example-auth": publish.allow[0] ">" is wider than the auth service's grant`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := privateWithDaemon()
			require.NoError(t, a.Validate(), "the row's base must be accepted for its refusal to mean anything")
			row.change(&a)
			requireInputError(t, a.Validate(), row.input, row.err)
			_, err := a.Render(hubHeader)
			require.ErrorContains(t, err, row.err, "Render renders only what Validate accepts")
		})
	}
}

func TestPrivateProjectsDaemonHoldsADaemonsRightsAlone(t *testing.T) {
	t.Parallel()
	const publish, subscribe = "publish", "subscribe"
	for _, row := range []struct{ name, direction, entry string }{
		{"delete every reader", publish, deleteReader + ">"},
		{"delete any one reader", publish, deleteReader + "*"},
		{"delete another reader of a daemon", publish, deleteReader + "legion-go-EXAMPLE-dispatch"},
		{"delete a reader whose name only begins as the earlier one", publish, deleteReader + "legion-go-EXAMPLE-dispatch-server-2"},
		{"delete the earlier reader under a longer subject", publish, deleteReader + "legion-go-EXAMPLE-dispatch-server.>"},
		{"delete the earlier reader of no project", publish, deleteReader + "legion-go--dispatch-server"},
		{"delete the earlier reader of a name that is no project's key", publish, deleteReader + "legion-go-example-dispatch-server"},
		{"pause the earlier reader", publish, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-dispatch-server"},
		{"delete a reader of another stream", publish, "$JS.API.CONSUMER.DELETE.KV_envoy_roles.legion-go-EXAMPLE-dispatch-server"},
		{"write the list of private projects", publish, "$KV.envoy_private_projects.>"},
		{"publish into every inbox", publish, "_INBOX.>"},
		{"publish what it may only hear", publish, "notifications.dispatch.engine.>"},
		{"publish everything", publish, ">"},
		{"hear every notification", subscribe, "notifications.>"},
		{"hear all that Dispatch says", subscribe, "notifications.dispatch.>"},
		{"hear as one of a queue", subscribe, "notifications.dispatch.engine.> daemons"},
		{"hear what it may only publish", subscribe, "$JS.ACK.ENVOY_NOTIFICATIONS.>"},
		{"hear the delete of the earlier reader", subscribe, deleteReader + "legion-go-EXAMPLE-dispatch-server"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := privateWithDaemon()
			rules := a.Users[1].Publish
			if row.direction == subscribe {
				rules = a.Users[1].Subscribe
			}
			rules.Allow = append(rules.Allow, row.entry)
			field := row.direction + ".allow"
			requireInputError(t, a.Validate(), "privateProjectsDaemon", `privateProjectsDaemon "example-daemon": `+field)
			require.ErrorContains(t, a.Validate(), `] "`+row.entry+`" is no right of a daemon`)
			a.PrivateProjects, a.PrivateProjectsDaemon = false, ""
			require.NoError(t, a.Validate(), "the same users without private projects")
		})
	}
}
