package gcp_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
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
			require.Contains(t, s.AuthConf, "  ]\n"+calloutBlock(keyA, keyB, keyC, keyD, keyAuth, keySessions)+"  timeout: 2\n}\n",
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
			args.ProtectedConsumers.ListenerMachineIDs = append(args.ProtectedConsumers.ListenerMachineIDs, "envoy.hub")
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
			seeded.ProtectedConsumers.ListenerMachineIDs = append(seeded.ProtectedConsumers.ListenerMachineIDs, "envoy.hub")
			_, err = gcp.ResolveClusteredNatsHub(seeded)
			requireInputError(t, err, path)
			require.ErrorContains(t, err, `listener "envoy.hub": name must match`)
		})
	}
}

func TestProtectedConsumerHubRefusesAnUnlistedClusteredTokenListener(t *testing.T) {
	t.Parallel()
	for _, placement := range clusteredListenerPlacements() {
		t.Run(placement.name, func(t *testing.T) {
			args := tokenClusteredHub(placement.edit)
			listener, _ := clusteredListenerAt(args)
			listener.MachineID = pulumi.StringRef("unlisted-listener")
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, "protectedConsumers.listenerMachineIds")
			require.ErrorContains(t, err, "unlisted-listener")
		})
	}
}
