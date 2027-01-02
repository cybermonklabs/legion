package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
	envoynats "github.com/sjawhar/envoy/infra/nats"
)

const (
	keyAuth       = "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4"
	calloutIssuer = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
	calloutXKey   = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
)

func authServiceUser() envoyaws.UserArgs {
	return envoyaws.UserArgs{
		Name:      "example-auth",
		NKey:      keyAuth,
		Publish:   &envoynats.RulesArgs{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: &envoynats.RulesArgs{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		HasSeed:   true,
	}
}

func authCallout() *envoynats.AuthCalloutArgs {
	return &envoynats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"}
}

func privateNatsService() *envoyaws.NatsServiceArgs {
	args := exampleArgs()
	args.Authorization = &envoyaws.AuthorizationArgs{
		Users:           []envoyaws.UserArgs{authServiceUser()},
		Callout:         authCallout(),
		PrivateProjects: true,
	}
	return args
}

func natsContainer(t *testing.T, args *envoyaws.NatsServiceArgs) map[string]any {
	t.Helper()
	m, _, err := run(t, args, true)
	require.NoError(t, err)
	var containers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(m.One(t, taskDefinitionType).Inputs["containerDefinitions"].StringValue()), &containers))
	for _, c := range containers {
		if c["name"] == "nats" {
			return c
		}
	}
	require.Fail(t, "the task definition has no nats container")
	return nil
}

func natsCommand(t *testing.T, args *envoyaws.NatsServiceArgs) []any {
	t.Helper()
	return natsContainer(t, args)["command"].([]any)
}

func TestPrivateProjectsNeedTheAuthService(t *testing.T) {
	for _, row := range []struct {
		name, who string
		edit      func(a *envoyaws.AuthorizationArgs)
		want      string
	}{
		{
			name: "beside a session user", who: `the session user "example-fallback"`,
			edit: func(a *envoyaws.AuthorizationArgs) {
				a.Users = append(a.Users, exampleAuthorization().Users[2])
				a.NoAuthUser = "example-fallback"
			},
			want: `privateProjects: users[1] "example-fallback" is noAuthUser: a client presenting no credential would become it while a project is private`,
		},
		{
			name: "beside a client user with a seed", who: `the user "example-listener", whose seed its host stores`,
			edit: func(a *envoyaws.AuthorizationArgs) { a.Users = append(a.Users, exampleAuthorization().Users[0]) },
			want: `privateProjects: users[1] "example-listener": a stored client seed while a project is private`,
		},
		{
			name: "with a client user as the auth service's user", who: `the user "example-listener" as the auth service's user`,
			edit: func(a *envoyaws.AuthorizationArgs) {
				a.Users = []envoyaws.UserArgs{exampleAuthorization().Users[0]}
				a.Callout.ServiceUser = "example-listener"
			},
			want: `privateProjects: callout.serviceUser "example-listener": publish.allow[0] "envoy.example.>" is wider than the auth service's grant`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := privateNatsService()
			row.edit(args.Authorization)
			err := args.Validate()
			require.ErrorContains(t, err, row.want, "privateProjects was taken beside %s", row.who)
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, "authorization", input.Input, "%v", err)
			m, _, err := run(t, args, true)
			require.ErrorContains(t, err, row.want)
			require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
		})
	}
	t.Run("with the callout and the service's user alone, it registers", func(t *testing.T) {
		require.NoError(t, privateNatsService().Validate())
		m, _, err := run(t, privateNatsService(), true)
		require.NoError(t, err)
		require.Contains(t, m.Types(), taskDefinitionType)
	})
}

func TestNatsServiceWithoutTheAuthServiceIsRefused(t *testing.T) {
	const want = "authorization: callout is required: a session gets its messages only through a login that the auth service gives it, " +
		"so on a hub with no auth service it gets none, and nothing says why; give callout the issuer and the xkey of the auth service, " +
		"and serviceUser, the entry of users that the auth service connects as"
	store, size := boundedTopologyStore(t)
	withTopologyJob := func() *envoyaws.NatsServiceArgs {
		return topologyNatsArgs(store, (2*size)>>30+1, envoyaws.NatsTopologyArgs{
			NatsAudience: "fixture-topology",
			TaskRoleArn:  pulumi.String("arn:aws:iam::000000000000:role/example-topology"),
		})
	}
	noCallout := func(a *envoyaws.NatsServiceArgs) { a.Authorization.Callout = nil }
	for _, row := range []struct {
		name string
		args func() *envoyaws.NatsServiceArgs
		drop func(*envoyaws.NatsServiceArgs)
	}{
		{"static users alone", exampleArgs, noCallout},
		{"no authorization", exampleArgs, noAuthorization},
		{"private projects", privateNatsService, noCallout},
		{"a websocket", websocketNatsArgs, noCallout},
		{"a topology job", withTopologyJob, noCallout},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.NoError(t, row.args().Validate(), "the same hub with the auth service")
			args := row.args()
			row.drop(args)
			err := args.Validate()
			requireInputError(t, err, "authorization")
			require.ErrorContains(t, err, want)
			m, _, err := run(t, args, true)
			require.ErrorContains(t, err, want)
			require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
			for _, preview := range []bool{true, false} {
				m, _, err := construct(t, natsServiceType, "example-nats", inputs(t, args, fromUpstream), preview)
				require.ErrorContains(t, err, want, "preview: %v", preview)
				require.Empty(t, m.Registrations(), "preview: %v", preview)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestNatsServiceRendersTheCallout(t *testing.T) {
	args := privateNatsService()
	script := natsCommand(t, args)[0].(string)
	require.Contains(t, script, "  ]\n  auth_callout {\n")
	require.Contains(t, script, "    xkey: \""+calloutXKey+"\"\n  }\n  timeout: 2\n}\n", "the callout's authorization block holds the two-second authorization timeout")
}
