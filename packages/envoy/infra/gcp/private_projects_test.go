package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/nats"
)

const (
	keyAuth       = "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4"
	calloutIssuer = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
	calloutXKey   = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
)

func authServiceUser() gcp.NATSUserArgs {
	return gcp.NATSUserArgs{Name: "example-auth", NKey: keyAuth, Permissions: &gcp.PermissionsArgs{
		Publish:   nats.RulesArgs{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: nats.RulesArgs{Allow: []string{"$SYS.REQ.USER.AUTH"}},
	}}
}

func authCallout() *nats.AuthCalloutArgs {
	return &nats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"}
}

func privateNatsHub() *gcp.NatsHubArgs {
	args := exampleArgs()
	args.Users = []gcp.NATSUserArgs{authServiceUser()}
	args.Listener, args.SessionUser = nil, nil
	args.AuthCallout, args.PrivateProjects = authCallout(), true
	return args
}

func privateClusteredHub() *gcp.ClusteredNatsHubArgs {
	args := withoutTailnet(clusteredArgs())
	args.Users = []gcp.NATSUserArgs{authServiceUser()}
	args.SessionUser = nil
	args.AuthCallout, args.PrivateProjects = authCallout(), true
	return args
}

func floorCensus() *gcp.ClusteredHubFloorCensusArgs {
	return &gcp.ClusteredHubFloorCensusArgs{Image: listenerImage, Namespaces: []string{"observability"}}
}

func requireNoMonitoringPort(t *testing.T, rules []any) {
	t.Helper()
	for _, rule := range rules {
		for _, port := range rule.(map[string]any)["ports"].([]any) {
			require.NotEqual(t, 8222.0, port.(map[string]any)["port"], "the private hub's NetworkPolicy admits the monitoring port: %v", rule)
		}
	}
}

type privateProjectsRefusal struct {
	name, who string
	edit      func(users *[]gcp.NATSUserArgs, session **gcp.SessionUserArgs, callout **nats.AuthCalloutArgs)
	want      string
}

func privateProjectsRefusals() []privateProjectsRefusal {
	return []privateProjectsRefusal{
		{
			name: "beside a session user", who: `the session user "example-sessions"`,
			edit: func(_ *[]gcp.NATSUserArgs, session **gcp.SessionUserArgs, _ **nats.AuthCalloutArgs) {
				*session = &gcp.SessionUserArgs{Name: "example-sessions", NKey: keySessions}
			},
			want: `privateProjects: sessionUser "example-sessions" is noAuthUser: a client presenting no credential would become it while a project is private`,
		},
		{
			name: "beside a client user with a seed", who: `the user "example-host-a", whose seed its host stores`,
			edit: func(users *[]gcp.NATSUserArgs, _ **gcp.SessionUserArgs, _ **nats.AuthCalloutArgs) {
				*users = append(*users, exampleArgs().Users[0])
			},
			want: `privateProjects: users[1] "example-host-a": a stored client seed while a project is private`,
		},
		{
			name: "without authCallout", who: "no callout",
			edit: func(_ *[]gcp.NATSUserArgs, _ **gcp.SessionUserArgs, callout **nats.AuthCalloutArgs) { *callout = nil },
			want: "privateProjects: a project can be private only while the server admits each client through the auth service, and the authorization has no callout",
		},
		{
			name: "with a host user as the auth service's user", who: `the host user "example-host-a" as the auth service's user`,
			edit: func(users *[]gcp.NATSUserArgs, _ **gcp.SessionUserArgs, callout **nats.AuthCalloutArgs) {
				*users = []gcp.NATSUserArgs{exampleArgs().Users[0]}
				(*callout).ServiceUser = "example-host-a"
			},
			want: `privateProjects: authCallout.serviceUser "example-host-a" names users[0], a machineId user, whose seed its client stores; the auth service connects as a permissions user of its own`,
		},
		{
			name: "with a service user granted everything", who: `the service user "example-auth" granted everything`,
			edit: func(users *[]gcp.NATSUserArgs, _ **gcp.SessionUserArgs, _ **nats.AuthCalloutArgs) {
				(*users)[0].Permissions = &gcp.PermissionsArgs{Publish: nats.RulesArgs{Allow: []string{">"}}, Subscribe: nats.RulesArgs{Allow: []string{">"}}}
			},
			want: `privateProjects: callout.serviceUser "example-auth": publish.allow[0] ">" is wider than the auth service's grant`,
		},
	}
}

func requirePrivateProjectsRefusal(t *testing.T, row privateProjectsRefusal, err error) {
	t.Helper()
	require.ErrorContains(t, err, row.want, "privateProjects was taken beside %s", row.who)
	var input *core.InputError
	require.ErrorAs(t, err, &input)
	require.Equal(t, "privateProjects", input.Input, "%v", err)
}

func TestPrivateProjectsNeedTheAuthService(t *testing.T) {
	t.Parallel()
	t.Run("gcp:NatsHub", func(t *testing.T) {
		for _, row := range privateProjectsRefusals() {
			t.Run(row.name, func(t *testing.T) {
				args := privateNatsHub()
				row.edit(&args.Users, &args.SessionUser, &args.AuthCallout)
				requirePrivateProjectsRefusal(t, row, gcp.ResolveNatsHub(args))
				m, err := run(t, args, nil, true)
				require.ErrorContains(t, err, row.want)
				require.Equal(t, []string{gcpProviderType}, m.Types(), "nothing registered beyond the test's provider")
			})
		}
		t.Run("with authCallout and the service's user alone, it registers", func(t *testing.T) {
			require.NoError(t, gcp.ResolveNatsHub(privateNatsHub()))
			m, err := run(t, privateNatsHub(), nil, true)
			require.NoError(t, err)
			require.Contains(t, m.Types(), hubType)
		})
	})
	t.Run("gcp:ClusteredNatsHub", func(t *testing.T) {
		for _, row := range privateProjectsRefusals() {
			t.Run(row.name, func(t *testing.T) {
				args := privateClusteredHub()
				row.edit(&args.Users, &args.SessionUser, &args.AuthCallout)
				_, err := gcp.ResolveClusteredNatsHub(args)
				requirePrivateProjectsRefusal(t, row, err)
				m, err := runClustered(t, "example-clustered-hub", args, nil)
				require.ErrorContains(t, err, row.want)
				require.Empty(t, m.Registrations(), "nothing registered")
			})
		}
		t.Run("beside monitorNamespaces", func(t *testing.T) {
			args := privateClusteredHub()
			args.MonitorNamespaces = []string{"legion"}
			_, err := gcp.ResolveClusteredNatsHub(args)
			const want = `monitorNamespaces and privateProjects: nats-server's monitoring port, 8222, answers /connz, /subsz and /jsz with no authentication`
			require.ErrorContains(t, err, want, `privateProjects was taken beside the monitoring port open to the namespace "legion"`)
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, "monitorNamespaces", input.Input, "%v", err)
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.ErrorContains(t, err, want)
			require.Empty(t, m.Registrations(), "nothing registered")
		})
		t.Run("with authCallout and the service's user alone, it registers, opening no monitoring port", func(t *testing.T) {
			_, err := gcp.ResolveClusteredNatsHub(privateClusteredHub())
			require.NoError(t, err)
			m, err := runClustered(t, "example-clustered-hub", privateClusteredHub(), nil)
			require.NoError(t, err)
			require.Contains(t, m.Types(), clusteredHubType)
			requireNoMonitoringPort(t, clusteredPolicyRules(t, m))
		})
	})
}

func TestTheFloorCensusReadsAHubFromInsideEachPod(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args func() *gcp.ClusteredNatsHubArgs
	}{
		{"with privateProjects", privateClusteredHub},
		{"without privateProjects", clusteredArgs},
	} {
		t.Run(row.name, func(t *testing.T) {
			without := runClusteredHub(t, row.args())
			args := row.args()
			args.FloorCensus = floorCensus()
			with := runClusteredHub(t, args)
			require.ElementsMatch(t, without.Types(), with.Types(), "floorCensus registers no resource of its own")

			values := chartValues(t, with)
			podTemplate := values["podTemplate"].(map[string]any)
			require.Equal(t, []any{map[string]any{"op": "add", "path": "/spec/containers/-", "value": map[string]any{
				"name":    "floor-census",
				"image":   listenerImage,
				"command": []any{"/usr/local/bin/envoy-floor-census"},
				"env": []any{
					map[string]any{"name": "ENVOY_FLOOR_CENSUS_SERVERS", "value": "http://localhost:8222"},
					map[string]any{"name": "ENVOY_FLOOR_CENSUS_READER_ADDR", "value": ":7778"},
				},
				"ports":     []any{map[string]any{"name": "floor-census", "containerPort": 7778.0}},
				"resources": appResources("50m", "64Mi"),
				"securityContext": map[string]any{
					"runAsUser": 999.0, "runAsGroup": 999.0, "runAsNonRoot": true, "allowPrivilegeEscalation": false,
					"capabilities":   map[string]any{"drop": []any{"ALL"}},
					"seccompProfile": map[string]any{"type": "RuntimeDefault"},
				},
			}}}, podTemplate["patch"], "each hub pod reads its own server's monitoring port, at localhost")
			delete(podTemplate, "patch")
			require.Equal(t, chartValues(t, without), values, "floorCensus changes the chart's values by the reader alone")

			rules := clusteredPolicyRules(t, with)
			requireNoMonitoringPort(t, rules)
			require.Equal(t, append(clusteredPolicyRules(t, without), namespaceRule(7778, "observability")), rules,
				"floorCensus opens the readers' port to its namespaces, and no other port to anybody")
		})
	}
}

func TestPrivateProjectsRefuseTheSeededListener(t *testing.T) {
	t.Parallel()
	const rest = `: a stored client seed while a project is private; every client connects through the auth service, so callout.serviceUser "example-auth" is the only user`
	t.Run("gcp:NatsHub", func(t *testing.T) {
		row := privateProjectsRefusal{who: `the session listener "example-hub"`, want: `privateProjects: listener "example-hub"` + rest}
		args := privateNatsHub()
		args.Listener = exampleArgs().Listener
		requirePrivateProjectsRefusal(t, row, gcp.ResolveNatsHub(args))
		m, err := run(t, args, nil, true)
		require.ErrorContains(t, err, row.want)
		require.Equal(t, []string{gcpProviderType}, m.Types(), "nothing registered beyond the test's provider")
	})
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			row := privateProjectsRefusal{who: `the session listener "envoy-hub"`, want: `privateProjects: listener "envoy-hub"` + rest}
			args := privateClusteredHub()
			placement.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requirePrivateProjectsRefusal(t, row, err)
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.ErrorContains(t, err, row.want)
			require.Empty(t, m.Registrations(), "nothing registered")
		})
	}
}

func TestPrivateProjectsAcceptATokenListenerThatRequiresACredential(t *testing.T) {
	t.Parallel()
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			args := privateClusteredHub()
			placement.edit(args)
			l, path := clusteredListenerAt(args)
			byToken(l)
			if args.Listener == nil {
				withCredential(l).ClientNamespaces = []string{"legion"}
			}
			_, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err, "privateProjects was refused beside a token-mode %s that requires every caller's token", path)
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.NoError(t, err)
			require.Contains(t, m.Types(), clusteredHubType)
			env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredListenerName), "listener"))
			require.NotContains(t, env, "ENVOY_API_ALLOW_UNAUTHENTICATED", "the private hub's listener serves /v1 with no credential")
			require.Equal(t, clusteredListenerAudience, env["ENVOY_OIDC_AUDIENCE"], "the private hub's listener checks no caller's token")
		})
	}
}

func TestPrivateProjectsRefuseAnOpenTokenListener(t *testing.T) {
	t.Parallel()
	const want = "tailnet.listener and privateProjects: a tailnet.listener with no clientNamespaces serves /v1 with no credential (ENVOY_API_ALLOW_UNAUTHENTICATED)"
	args := privateClusteredHub()
	full := clusteredArgs()
	args.Tailnet, args.TailnetAuthKey = full.Tailnet, full.TailnetAuthKey
	byToken(args.Tailnet.Listener)
	_, err := gcp.ResolveClusteredNatsHub(args)
	require.ErrorContains(t, err, want, "privateProjects was taken beside a token-mode tailnet.listener that serves /v1 with no credential")
	require.ErrorContains(t, err, "declare it as listener, or give it clientNamespaces with oidcIssuer, oidcAudience and oidcAccounts")
	requireInputError(t, err, "tailnet.listener")
	m, err := runClustered(t, "example-clustered-hub", args, nil)
	require.ErrorContains(t, err, want)
	require.Empty(t, m.Registrations(), "nothing registered")

	args.PrivateProjects = false
	_, err = gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err, "the same hub without privateProjects")
}
