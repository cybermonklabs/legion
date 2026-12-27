package gcp_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const clusteredNatsAudience = "example-nats-audience"

func clusteredListenerAt(a *gcp.ClusteredNatsHubArgs) (*gcp.ClusteredHubListenerArgs, string) {
	if a.Listener != nil {
		return a.Listener, "listener"
	}
	return a.Tailnet.Listener, "tailnet.listener"
}

func byToken(l *gcp.ClusteredHubListenerArgs) *gcp.ClusteredHubListenerArgs {
	l.NKey, l.SeedSecretName, l.SeedSecretKey, l.NatsAudience = "", "", "", clusteredNatsAudience
	return l
}

func tokenClusteredHub(placement func(*gcp.ClusteredNatsHubArgs)) *gcp.ClusteredNatsHubArgs {
	args := calloutClusteredHub()
	placement(args)
	l, _ := clusteredListenerAt(args)
	byToken(l)
	return args
}

// If this test fails because it is brittle, delete it.
func TestAClusteredHubsTokenListenerPresentsItsProjectedToken(t *testing.T) {
	t.Parallel()
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			m := runClusteredHub(t, tokenClusteredHub(placement.edit))
			template := deploymentPodTemplate(t, m, clusteredListenerName)
			listener := podContainer(t, template, "listener")
			env := containerEnv(t, listener)
			require.Equal(t, "/var/run/secrets/envoy/nats-token", env["NATS_SERVICE_TOKEN_FILE"])
			require.NotContains(t, env, "NATS_NKEY_SEED_FILE", "the listener is handed no seed")
			require.Equal(t, []any{map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true}}, listener["volumeMounts"],
				"the token's volume alone is mounted, and no nats-seed")
			require.Equal(t, []any{map[string]any{"name": "nats-token", "projected": map[string]any{"sources": []any{
				map[string]any{"serviceAccountToken": map[string]any{"audience": clusteredNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token"}},
			}}}}, template["spec"].(map[string]any)["volumes"], "one volume, the projected token of the listener's own ServiceAccount, and no Secret")
			require.Equal(t, false, m.Named(t, serviceAccountType, clusteredListenerName).Inputs.Mappable()["automountServiceAccountToken"])
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAClusteredHubsTokenListenerHasNoStaticUser(t *testing.T) {
	t.Parallel()
	without, err := gcp.ResolveClusteredNatsHub(calloutClusteredHub())
	require.NoError(t, err)
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			s, err := gcp.ResolveClusteredNatsHub(tokenClusteredHub(placement.edit))
			require.NoError(t, err)
			require.NotContains(t, s.AuthConf, "    # envoy-hub\n", "auth.conf holds a user for the listener")
			require.Contains(t, s.AuthConf, "  ]\n"+calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keySessions)+"}\n",
				"auth_users lists the keyed users of users alone, the auth service's among them")
			require.Equal(t, without.AuthConf, s.AuthConf, "the token-mode listener adds nothing to the hub's authorization")

			args := tokenClusteredHub(placement.edit)
			args.Users[0].MachineID, args.Users[0].ListenerMachineID = nil, pulumi.StringRef("envoy-hub")
			_, err = gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, "users[0].listenerMachineId")
			require.ErrorContains(t, err, "users[0]: listenerMachineId gives the same durable name as the hub's own listener")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAClusteredHubsTokenListenerRollsTheHubOnTheSwitch(t *testing.T) {
	t.Parallel()
	annotation := func(t *testing.T, args *gcp.ClusteredNatsHubArgs) any {
		t.Helper()
		return podAnnotations(chartValues(t, runClusteredHub(t, args)))["envoy-infra.sjawhar.dev/auth-callout"]
	}
	digest := func(lines string) string {
		sum := sha256.Sum256([]byte(lines))
		return hex.EncodeToString(sum[:])
	}
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			seeded := calloutClusteredHub()
			placement.edit(seeded)
			before, after := annotation(t, seeded), annotation(t, tokenClusteredHub(placement.edit))
			require.Equal(t, digest(calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keyListener, keySessions)+calloutPingLines), before)
			require.Equal(t, digest(calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keySessions)+calloutPingLines), after)
			require.NotEqual(t, before, after, "the switch leaves the pods' template as it was, so no server restarts with the listener's key out of auth_users")
		})
	}
}

func TestAClusteredHubsListenerAudienceRefusals(t *testing.T) {
	t.Parallel()
	type (
		A = gcp.ClusteredNatsHubArgs
		L = gcp.ClusteredHubListenerArgs
	)
	rows := []struct {
		name, input string
		edit        func(a *A, l *L)
		want        []string
	}{
		{"without authCallout", "natsAudience", func(a *A, _ *L) { a.AuthCallout = nil },
			[]string{"%[1]s.natsAudience is set without authCallout"}},
		{"beside nkey", "natsAudience", func(_ *A, l *L) { l.NKey = keyListener },
			[]string{"%[1]s.natsAudience is set beside %[1]s.nkey"}},
		{"beside seedSecretName", "natsAudience", func(_ *A, l *L) { l.SeedSecretName = "envoy-hub-listener-seed" },
			[]string{"%[1]s.natsAudience is set beside %[1]s.seedSecretName"}},
		{"beside seedSecretKey", "natsAudience", func(_ *A, l *L) { l.SeedSecretKey = "seed" },
			[]string{"%[1]s.natsAudience is set beside %[1]s.seedSecretKey"}},
		{"padded audience", "natsAudience", func(_ *A, l *L) { l.NatsAudience = " " + clusteredNatsAudience },
			[]string{`%[1]s.natsAudience " example-nats-audience" holds whitespace or a control character`}},
		{"a control character", "natsAudience", func(_ *A, l *L) { l.NatsAudience = "example-nats\x00audience" },
			[]string{`%[1]s.natsAudience "example-nats\x00audience" holds whitespace or a control character`}},
		{"the listener's own oidcAudience", "natsAudience", func(a *A, l *L) {
			if a.Listener == nil {
				withCredential(l).ClientNamespaces = []string{"legion"}
			}
			l.NatsAudience = l.OidcAudience
		}, []string{"%[1]s.natsAudience is %[1]s.oidcAudience's audience"}},
		{"the listener's own oidcIssuer", "natsAudience", func(a *A, l *L) {
			if a.Listener == nil {
				withCredential(l).ClientNamespaces = []string{"legion"}
			}
			l.NatsAudience = l.OidcIssuer
		}, []string{"%[1]s.natsAudience is %[1]s.oidcIssuer's URL"}},
		{"a machine id holding a space", "machineId", func(_ *A, l *L) { l.MachineID = pulumi.StringRef("envoy hub") },
			[]string{`%[1]s.machineId "envoy hub" holds a space`}},
		{"a machine id holding a slash", "machineId", func(_ *A, l *L) { l.MachineID = pulumi.StringRef("a/b") },
			[]string{`%[1]s.machineId "a/b" holds a space, '*', '>', '/', '=' or a control character, or is '-', which no BROKER_NATS_SERVICES entry can name`}},
		{"a machine id holding an equals sign", "machineId", func(_ *A, l *L) { l.MachineID = pulumi.StringRef("a=b") },
			[]string{`%[1]s.machineId "a=b" holds a space, '*', '>', '/', '=' or a control character, or is '-', which no BROKER_NATS_SERVICES entry can name`}},
		{"the machine id '-'", "machineId", func(_ *A, l *L) { l.MachineID = pulumi.StringRef("-") },
			[]string{`%[1]s.machineId "-" holds a space, '*', '>', '/', '=' or a control character, or is '-', which no BROKER_NATS_SERVICES entry can name`}},
	}
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					args := tokenClusteredHub(placement.edit)
					l, path := clusteredListenerAt(args)
					row.edit(args, l)
					_, err := gcp.ResolveClusteredNatsHub(args)
					requireInputError(t, err, path+"."+row.input)
					for _, want := range row.want {
						require.ErrorContains(t, err, fmt.Sprintf(want, path))
					}
					m, err := runClustered(t, "example-clustered-hub", args, nil)
					require.ErrorContains(t, err, fmt.Sprintf(row.want[0], path))
					require.Empty(t, m.Registrations(), "nothing registered")
				})
			}
		})
	}
}

func TestAClusteredHubsTokenListenerTakesADottedMachineID(t *testing.T) {
	t.Parallel()
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			args := tokenClusteredHub(placement.edit)
			l, path := clusteredListenerAt(args)
			l.MachineID = pulumi.StringRef("envoy.hub")
			s, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			require.Equal(t, "envoy.hub", s.Listener.MachineID)
			require.Contains(t, s.Listener.Env, "ENVOY_MACHINE_ID=envoy.hub")
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.NoError(t, err)
			require.Contains(t, m.Types(), clusteredHubType)

			seeded := calloutClusteredHub()
			placement.edit(seeded)
			l, _ = clusteredListenerAt(seeded)
			l.MachineID = pulumi.StringRef("envoy.hub")
			_, err = gcp.ResolveClusteredNatsHub(seeded)
			requireInputError(t, err, path)
			require.ErrorContains(t, err, `listener "envoy.hub": name must match`)
		})
	}
}

func TestClusteredHubListenerDispatchReporting(t *testing.T) {
	t.Parallel()
	const (
		dispatchURL      = "http://example-dispatch.dispatch.svc.cluster.local:8766"
		dispatchAudience = "example-dispatch-audience"
	)
	for _, placement := range clusteredListenerPlacements() {
		for _, natsMode := range []struct {
			name  string
			token bool
		}{
			{"seeded", false},
			{"natsAudience", true},
		} {
			t.Run(placement.name+"/"+natsMode.name, func(t *testing.T) {
				base := func() *gcp.ClusteredNatsHubArgs {
					if natsMode.token {
						return tokenClusteredHub(placement.edit)
					}
					args := withoutTailnet(clusteredArgs())
					placement.edit(args)
					return args
				}

				unset := runClusteredHub(t, base())
				unsetTemplate := deploymentPodTemplate(t, unset, clusteredListenerName)
				unsetContainer := podContainer(t, unsetTemplate, "listener")
				unsetEnv := containerEnv(t, unsetContainer)
				require.NotContains(t, unsetEnv, "ENVOY_DISPATCH_URL")
				require.NotContains(t, unsetEnv, "ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE")
				require.NotContains(t, podVolumes(t, unsetTemplate), "dispatch-account-token")
				if _, path := clusteredListenerAt(base()); path == "tailnet.listener" && !natsMode.token {
					requirePodGolden(t, unset, clusteredListenerName, "clustered-hub-listener-pod.golden")
				}

				args := base()
				l, _ := clusteredListenerAt(args)
				l.DispatchUrl = dispatchURL + "/"
				l.DispatchAudience = dispatchAudience
				set := runClusteredHub(t, args)
				template := deploymentPodTemplate(t, set, clusteredListenerName)
				container := podContainer(t, template, "listener")
				env := containerEnv(t, container)
				volumes := podVolumes(t, template)

				require.Equal(t, dispatchURL, env["ENVOY_DISPATCH_URL"])
				require.Equal(t, "/var/run/secrets/dispatch/token", env["ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE"])
				require.Contains(t, container["volumeMounts"], map[string]any{
					"name": "dispatch-account-token", "mountPath": "/var/run/secrets/dispatch", "readOnly": true,
				})
				require.Equal(t, map[string]any{
					"name": "dispatch-account-token",
					"projected": map[string]any{
						"sources": []any{
							map[string]any{
								"serviceAccountToken": map[string]any{
									"audience":          dispatchAudience,
									"expirationSeconds": 3600.0,
									"path":              "token",
								},
							},
						},
					},
				}, volumes["dispatch-account-token"])

				if natsMode.token {
					require.Equal(t, "/var/run/secrets/envoy/nats-token", env["NATS_SERVICE_TOKEN_FILE"])
					require.Contains(t, volumes, "nats-token")
					require.Contains(t, container["volumeMounts"], map[string]any{
						"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true,
					})
				} else {
					require.Equal(t, "/var/run/secrets/envoy/nats-seed", env["NATS_NKEY_SEED_FILE"])
					require.Contains(t, volumes, "nats-seed")
					inits := template["spec"].(map[string]any)["initContainers"].([]any)
					require.Len(t, inits, 1)
					require.Equal(t, []any{map[string]any{
						"name": "nats-seed", "mountPath": "/var/run/secrets/envoy", "readOnly": true,
					}}, inits[0].(map[string]any)["volumeMounts"])
				}
				require.Equal(t, false, set.Named(t, serviceAccountType, clusteredListenerName).Inputs.Mappable()["automountServiceAccountToken"])
			})
		}
	}

	args := clusteredArgs()
	args.Tailnet.Listener.DispatchUrl = "https://dispatch.example/sub/"
	args.Tailnet.Listener.DispatchAudience = dispatchAudience
	m := runClusteredHub(t, args)
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredListenerName), "listener"))
	require.Equal(t, "https://dispatch.example/sub", env["ENVOY_DISPATCH_URL"])
}

func TestClusteredHubListenerDispatchReportingRefusals(t *testing.T) {
	t.Parallel()
	const (
		dispatchURL      = "http://example-dispatch.dispatch.svc.cluster.local:8766"
		dispatchAudience = "example-dispatch-audience"
		secret           = "secret-do-not-echo"
	)
	type (
		A = gcp.ClusteredNatsHubArgs
		L = gcp.ClusteredHubListenerArgs
	)
	rows := []struct {
		name, input string
		token       bool
		edit        func(a *A, l *L)
		want        []string
	}{
		{"dispatchUrl without dispatchAudience", "dispatchAudience", false, func(_ *A, l *L) {
			l.DispatchUrl = dispatchURL
		}, []string{"%[1]s.dispatchAudience is required when %[1]s.dispatchUrl is set"}},
		{"dispatchAudience without dispatchUrl", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchAudience = dispatchAudience
		}, []string{"%[1]s.dispatchUrl is required when %[1]s.dispatchAudience is set"}},
		{"dispatchUrl without scheme", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "dispatch.example", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "absolute http(s) URL", "(not echoed)"}},
		{"dispatchUrl with non-http scheme", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "nats://dispatch.example:4222", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "absolute http(s) URL"}},
		{"dispatchUrl without host", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https:///api", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "absolute http(s) URL"}},
		{"dispatchUrl with user and password", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https://user:" + secret + "@dispatch.example", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "no user, password, query or fragment", "(not echoed)"}},
		{"dispatchUrl with query", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https://dispatch.example?token=" + secret, dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "no user, password, query or fragment", "(not echoed)"}},
		{"dispatchUrl with empty query", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https://dispatch.example?", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "no user, password, query or fragment"}},
		{"dispatchUrl with fragment", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https://dispatch.example#" + secret, dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "no user, password, query or fragment", "(not echoed)"}},
		{"dispatchUrl with empty fragment", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https://dispatch.example#", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "no user, password, query or fragment"}},
		{"dispatchUrl with whitespace", "dispatchUrl", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = "https://dispatch.example ", dispatchAudience
		}, []string{"%[1]s.dispatchUrl", "whitespace or a control character"}},
		{"dispatchAudience with whitespace", "dispatchAudience", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = dispatchURL, " " + dispatchAudience
		}, []string{"%[1]s.dispatchAudience", "holds whitespace or a control character"}},
		{"dispatchAudience with control character", "dispatchAudience", false, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = dispatchURL, "dispatch\x00aud"
		}, []string{"%[1]s.dispatchAudience", "holds whitespace or a control character"}},
		{"dispatchAudience equal to natsAudience", "dispatchAudience", true, func(_ *A, l *L) {
			l.DispatchUrl, l.DispatchAudience = dispatchURL, l.NatsAudience
		}, []string{"%[1]s.dispatchAudience", "%[1]s.natsAudience"}},
		{"dispatchAudience equal to oidcAudience", "dispatchAudience", false, func(a *A, l *L) {
			if a.Listener == nil {
				withCredential(l).ClientNamespaces = []string{"legion"}
			}
			l.DispatchUrl, l.DispatchAudience = dispatchURL, l.OidcAudience
		}, []string{"%[1]s.dispatchAudience", "%[1]s.oidcAudience"}},
		{"dispatchAudience equal to oidcIssuer", "dispatchAudience", false, func(a *A, l *L) {
			if a.Listener == nil {
				withCredential(l).ClientNamespaces = []string{"legion"}
			}
			l.DispatchUrl, l.DispatchAudience = dispatchURL, l.OidcIssuer
		}, []string{"%[1]s.dispatchAudience", "%[1]s.oidcIssuer"}},
	}
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					var args *A
					if row.token {
						args = tokenClusteredHub(placement.edit)
					} else {
						args = withoutTailnet(clusteredArgs())
						placement.edit(args)
					}
					l, path := clusteredListenerAt(args)
					row.edit(args, l)
					_, err := gcp.ResolveClusteredNatsHub(args)
					requireInputError(t, err, path+"."+row.input)
					formatWant := func(pattern string) string {
						if strings.Contains(pattern, "%") {
							return fmt.Sprintf(pattern, path)
						}
						return pattern
					}
					for _, want := range row.want {
						require.ErrorContains(t, err, formatWant(want))
					}
					require.NotContains(t, err.Error(), secret)
					m, err := runClustered(t, "example-clustered-hub", args, nil)
					require.ErrorContains(t, err, formatWant(row.want[0]))
					require.Empty(t, m.Registrations(), "nothing registered")
				})
			}
		})
	}
}
