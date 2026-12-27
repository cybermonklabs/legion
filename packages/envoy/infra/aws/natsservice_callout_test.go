package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/buckets"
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

func privateNatsService() *envoyaws.NatsServiceArgs {
	args := exampleArgs()
	args.Authorization = &envoyaws.AuthorizationArgs{
		Users:           []envoyaws.UserArgs{authServiceUser()},
		Callout:         &envoynats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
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
			name: "without a callout", who: "no callout",
			edit: func(a *envoyaws.AuthorizationArgs) { a.Callout = nil },
			want: "privateProjects: a project can be private only while the server admits each client through the auth service, and the authorization has no callout",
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

func TestNatsServiceWithTheBucketsUserWaitsUntilItIsSteady(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(a *envoyaws.NatsServiceArgs)
		want any
	}{
		{"with the buckets user", func(a *envoyaws.NatsServiceArgs) { a.BucketsNkey = keyBuckets }, true},
		{"told not to", func(a *envoyaws.NatsServiceArgs) {
			a.BucketsNkey, a.WaitForSteadyState = keyBuckets, pulumi.BoolRef(false)
		}, false},
		{"without the buckets user", func(*envoyaws.NatsServiceArgs) {}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := calloutNatsService()
			row.edit(args)
			_, children := runNats(t, args)
			require.Equal(t, row.want, inputsOf(t, children, "example-nats-service")["waitForSteadyState"])
		})
	}
}

func TestNatsServiceRefusesANoAuthUserBesideTheCallout(t *testing.T) {
	withFallback := func() *envoyaws.NatsServiceArgs {
		args := privateNatsService()
		args.Authorization.PrivateProjects = false
		args.Authorization.Users = append(args.Authorization.Users, exampleAuthorization().Users[2])
		args.Authorization.NoAuthUser = "example-fallback"
		return args
	}
	args := withFallback()
	err := args.Validate()
	require.ErrorContains(t, err, `authorization.noAuthUser "example-fallback" is given beside authorization.callout`)
	requireInputError(t, err, "authorization")
	m, _, err := run(t, args, true)
	requireInputError(t, err, "authorization")
	require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")

	t.Run("control: the same users with no noAuthUser register", func(t *testing.T) {
		args := withFallback()
		args.Authorization.NoAuthUser = ""
		require.NoError(t, args.Validate())
	})
	t.Run("control: a noAuthUser with no callout registers", func(t *testing.T) {
		args := withFallback()
		args.Authorization.Callout = nil
		require.NoError(t, args.Validate())
	})
}

const keyBuckets = "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO"

func calloutNatsService() *envoyaws.NatsServiceArgs {
	args := privateNatsService()
	args.Authorization.PrivateProjects = false
	return args
}

func TestNatsServiceRendersTheBucketsUserBesideTheCallout(t *testing.T) {
	args := calloutNatsService()
	args.BucketsNkey = keyBuckets
	publish, subscribe := buckets.Grant()
	user := buckets.HubUser(keyBuckets)
	require.Equal(t, core.User{Name: "buckets", NKey: keyBuckets, Publish: &core.Rules{Allow: publish}, Subscribe: &core.Rules{Allow: subscribe}}, user,
		"the buckets user may do what envoy-infra buckets create needs and nothing more")
	user.HasSeed = true
	authorization := core.Authorization{
		Users: []core.User{{Name: "example-auth", NKey: keyAuth, Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}, HasSeed: true}, user},
		Callout: &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
	}
	script, err := authorization.StartScript(args.ConfigHeader, args.ServerArgs, *args.ConfigPath)
	require.NoError(t, err)
	require.Contains(t, script, `auth_users: ["`+keyAuth+`", "`+keyBuckets+`"]`, "the callout does not judge the buckets user")
	require.Equal(t, []any{script}, natsCommand(t, args))

	without := natsCommand(t, calloutNatsService())[0].(string)
	require.NotContains(t, without, keyBuckets, "control: no bucketsNkey, no buckets user")
}

func TestNatsServiceRefusesABucketsNkeyItCannotRender(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(*envoyaws.NatsServiceArgs)
	}{
		{"with no authorization", "bucketsNkey", func(a *envoyaws.NatsServiceArgs) {
			a.Authorization, a.ConfigHeader, a.ConfigPath = nil, nil, nil
			a.BucketsNkey = keyBuckets
		}},
		{"a key that is no user's", "bucketsNkey", func(a *envoyaws.NatsServiceArgs) { a.BucketsNkey = calloutIssuer }},
		{"a user of the same name", "authorization", func(a *envoyaws.NatsServiceArgs) {
			a.BucketsNkey = keyBuckets
			a.Authorization.Users = append(a.Authorization.Users, envoyaws.UserArgs{Name: "buckets", NKey: "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG"})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := calloutNatsService()
			row.edit(args)
			requireInputError(t, args.Validate(), row.input)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestNatsServiceRendersTheCallout(t *testing.T) {
	args := privateNatsService()
	authorization := core.Authorization{
		Users: []core.User{{Name: "example-auth", NKey: keyAuth, Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}, HasSeed: true}},
		Callout:         &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		PrivateProjects: true,
	}
	script, err := authorization.StartScript(args.ConfigHeader, args.ServerArgs, *args.ConfigPath)
	require.NoError(t, err)
	require.Contains(t, script, "  ]\n  auth_callout {\n")
	require.NotContains(t, script, "timeout")
	require.Equal(t, []any{script}, natsCommand(t, args))
}

// If this test fails because it is brittle, delete it.
func TestNatsServiceHealthCheckReadsWhereMonitoringListens(t *testing.T) {
	healthCheck := func(t *testing.T, args *envoyaws.NatsServiceArgs) any {
		t.Helper()
		return natsContainer(t, args)["healthCheck"].(map[string]any)["command"]
	}
	require.Equal(t, []any{"CMD-SHELL", "wget -qO- http://" + core.PrivateMonitorHost + ":8222/healthz || exit 1"}, healthCheck(t, privateNatsService()))
	public := privateNatsService()
	public.Authorization.PrivateProjects = false
	require.Equal(t, []any{"CMD-SHELL", "wget -qO- http://localhost:8222/healthz || exit 1"}, healthCheck(t, public))
	require.Equal(t, []any{"CMD-SHELL", "wget -qO- http://localhost:8222/healthz || exit 1"}, healthCheck(t, exampleArgs()))
}
