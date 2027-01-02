package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func deployedDaemonUser(t *testing.T) gcp.NATSUserArgs {
	t.Helper()
	publish := []string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>",
		"$JS.ACK.ENVOY_NOTIFICATIONS.>",
		"notifications.envoy.github_rate.>",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-dispatch-server",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-OTHER2-dispatch-server",
	}
	protected, err := natsgrant.NewProtectedConsumers([]string{"EXAMPLE", "OTHER2"}, []string{"envoy-hub"})
	require.NoError(t, err)
	deny := protected.Deny(natsgrant.Permissions{Publish: publish}, natsgrant.DaemonOwner()).PublishDeny
	whole := len(deny)
	deny = slices.DeleteFunc(deny, func(entry string) bool {
		return strings.Contains(entry, ".listener-ci-repairs") || strings.Contains(entry, ".catchup-retirements")
	})
	require.Less(t, len(deny), whole, "the list leaves two readers' denies out")
	return gcp.NATSUserArgs{Name: "example-daemons", NKey: keyA, Permissions: &gcp.PermissionsArgs{
		Publish: nats.RulesArgs{
			Allow: publish,
			Deny:  deny,
		},
		Subscribe: nats.RulesArgs{Allow: []string{
			"_INBOX.>",
			"notifications.dispatch.engine.>",
		}},
	}}
}

func privateHubWithDaemons(t *testing.T) *gcp.ClusteredNatsHubArgs {
	t.Helper()
	args := privateClusteredHub()
	args.Users = append(args.Users, deployedDaemonUser(t))
	args.PrivateProjectsDaemon = "example-daemons"
	return args
}

func authServiceAndDaemons(t *testing.T, authConf string) []core.ConfUser {
	t.Helper()
	users, err := core.ConfUsers([]byte(authConf))
	require.NoError(t, err)
	require.Len(t, users, 2)
	require.Equal(t, "example-auth", users[0].Name)
	require.Equal(t, "example-daemons", users[1].Name)
	return users
}

func TestPrivateProjectsDaemonStandsInTheClusteredHubsFile(t *testing.T) {
	t.Parallel()
	private := chartAuthConf(chartValues(t, runClusteredHub(t, privateHubWithDaemons(t))))
	users := authServiceAndDaemons(t, private)
	require.Equal(t, deployedDaemonUser(t).Permissions.Publish.Allow, users[1].Publish.Allow)
	require.Equal(t, deployedDaemonUser(t).Permissions.Publish.Deny, users[1].Publish.Deny)
	require.Equal(t, deployedDaemonUser(t).Permissions.Subscribe.Allow, users[1].Subscribe.Allow)

	args := privateHubWithDaemons(t)
	args.PrivateProjects, args.PrivateProjectsDaemon = false, ""
	public := chartAuthConf(chartValues(t, runClusteredHub(t, args)))
	require.Equal(t, 1, strings.Count(private, privateProjectsTagLines), "the hub's file carries the private hub's tag once:\n%s", private)
	require.Equal(t, public, strings.Replace(private, privateProjectsTagLines, "", 1), "the file differs from that of the same hub without both inputs by more than the tag's lines")

	t.Run("as a daemon user of the component", func(t *testing.T) {
		t.Parallel()
		args := privateHubWithDaemons(t)
		args.Users[1].Permissions, args.Users[1].Daemon = nil, true
		text := chartAuthConf(chartValues(t, runClusteredHub(t, args)))
		users := authServiceAndDaemons(t, text)
		require.Equal(t, core.DaemonPermissions().Publish.Allow, users[1].Publish.Allow)
		require.Equal(t, 1, strings.Count(text, privateProjectsTagLines), "%s", text)
	})
	t.Run("on a hub with an account layout", func(t *testing.T) {
		t.Parallel()
		args := privateHubWithDaemons(t)
		args.AccountLayout = string(natslayout.StepFirstHold)
		file := inputsOf(runClusteredHub(t, args).Named(t, configMapType, hubFileResource))
		text := file["data"].(map[string]any)["auth.conf"].(string)
		authServiceAndDaemons(t, text)
		require.Contains(t, text, `server_tags: ["`+natsgrant.PrivateProjectsServerTag+`", "`+natslayout.StepTag(natslayout.StepFirstHold)+`"]`+"\n")
	})
}

func TestPrivateProjectsDaemonRefusesInThePreview(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, want string
		edit              func(args *gcp.ClusteredNatsHubArgs)
	}{
		{"a second user with the same rights", "privateProjects",
			`privateProjects: users[2] "example-daemons-old": a stored client seed while a project is private`,
			func(args *gcp.ClusteredNatsHubArgs) {
				older := deployedDaemonUser(t)
				older.Name, older.NKey = "example-daemons-old", keyB
				args.Users = append(args.Users, older)
			}},
		{"a name that is not in the file", "privateProjectsDaemon",
			`privateProjectsDaemon "example-daemons" names no user with a key in the hub's file`,
			func(args *gcp.ClusteredNatsHubArgs) { args.Users = args.Users[:1] }},
		{"a user with no key yet", "users", "users[1]: nkey is required",
			func(args *gcp.ClusteredNatsHubArgs) { args.Users[1].NKey = "" }},
		{"the auth service's own user", "privateProjectsDaemon",
			`privateProjectsDaemon "example-auth" is callout.serviceUser`,
			func(args *gcp.ClusteredNatsHubArgs) {
				args.Users, args.PrivateProjectsDaemon = args.Users[:1], "example-auth"
			}},
		{"without privateProjects", "privateProjectsDaemon",
			`privateProjectsDaemon "example-daemons" is set without privateProjects`,
			func(args *gcp.ClusteredNatsHubArgs) { args.PrivateProjects = false }},
		{"one more right to publish", "privateProjectsDaemon",
			`privateProjectsDaemon "example-daemons": publish.allow[9] "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.>" is no right of a daemon`,
			func(args *gcp.ClusteredNatsHubArgs) {
				rules := &args.Users[1].Permissions.Publish
				rules.Allow = append(rules.Allow, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.>")
			}},
		{"one more right to hear", "privateProjectsDaemon",
			`privateProjectsDaemon "example-daemons": subscribe.allow[2] "notifications.>" is no right of a daemon`,
			func(args *gcp.ClusteredNatsHubArgs) {
				rules := &args.Users[1].Permissions.Subscribe
				rules.Allow = append(rules.Allow, "notifications.>")
			}},
		{"a session user", "privateProjects", `privateProjects: sessionUser "example-sessions" is noAuthUser`,
			func(args *gcp.ClusteredNatsHubArgs) {
				args.SessionUser = &gcp.SessionUserArgs{Name: "example-sessions", NKey: keySessions}
			}},
		{"no auth service", "privateProjects", "the authorization has no callout",
			func(args *gcp.ClusteredNatsHubArgs) { args.AuthCallout = nil }},
		{"the hub's own listener with a stored seed", "privateProjects",
			`privateProjects: listener "envoy-hub": a stored client seed while a project is private`,
			func(args *gcp.ClusteredNatsHubArgs) { args.Listener = standaloneListener(clusteredArgs()) }},
		{"a tailnet listener that asks no caller for a credential", "tailnet.listener",
			"tailnet.listener and privateProjects: a tailnet.listener with no clientNamespaces serves /v1 with no credential",
			func(args *gcp.ClusteredNatsHubArgs) {
				full := clusteredArgs()
				args.Tailnet, args.TailnetAuthKey = full.Tailnet, full.TailnetAuthKey
				byToken(args.Tailnet.Listener)
			}},
		{"monitoring open to a namespace", "monitorNamespaces", "monitorNamespaces and privateProjects",
			func(args *gcp.ClusteredNatsHubArgs) { args.MonitorNamespaces = []string{"legion"} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := privateHubWithDaemons(t)
			row.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, row.input)
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.ErrorContains(t, err, row.want)
			require.Empty(t, m.Registrations(), "nothing registered")
		})
	}
}
