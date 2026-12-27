package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	dispatchNatsAudience    = "example-nats-audience"
	secretProviderClassType = "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass"
)

func dispatchServiceIdentityArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.NatsSeedSecret = nil
	args.NatsAudience = dispatchNatsAudience
	return args
}

func registered(m *pulumitest.Mocks, typ, name string) bool {
	return slices.Contains(registrationNames(registrationsOf(m, typ)), name)
}

func podVolumes(t *testing.T, template map[string]any) map[string]any {
	t.Helper()
	volumes := map[string]any{}
	for _, item := range template["spec"].(map[string]any)["volumes"].([]any) {
		volume := item.(map[string]any)
		volumes[volume["name"].(string)] = volume
	}
	return volumes
}

// If this test fails because it is brittle, delete it.
func TestDispatchRunsByItsServiceIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		args  func() *gcp.DispatchArgs
		token bool
	}{
		{"natsSeedSecret", dispatchArgs, false},
		{"natsAudience", dispatchServiceIdentityArgs, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			for _, pod := range []struct{ deployment, container string }{
				{"example-dispatch", "envoy-dispatch"},
				{"example-dispatch-listener", "envoy-listener"},
			} {
				template := deploymentPodTemplate(t, m, pod.deployment)
				container := podContainer(t, template, pod.container)
				env := containerEnv(t, container)
				volumes := podVolumes(t, template)
				var mounts []string
				for _, item := range container["volumeMounts"].([]any) {
					mounts = append(mounts, item.(map[string]any)["name"].(string))
				}
				if !row.token {
					require.Equal(t, "/var/run/secrets/envoy/nats-seed", env["NATS_NKEY_SEED_FILE"], "control: %s is handed the seed", pod.container)
					require.Contains(t, volumes, "nats-seed", "control: %s's pod mounts the seed", pod.container)
					require.Contains(t, mounts, "nats-seed", "control: %s mounts the seed", pod.container)
					continue
				}
				require.Equal(t, "/var/run/secrets/envoy/nats-token", env["NATS_SERVICE_TOKEN_FILE"], "%s presents its projected token", pod.container)
				require.NotContains(t, env, "NATS_NKEY_SEED_FILE", "%s connects as one identity, and its bus refuses a seed beside the token", pod.container)
				require.NotContains(t, volumes, "nats-seed", "%s's pod mounts no seed", pod.container)
				require.NotContains(t, mounts, "nats-seed", "%s mounts no seed", pod.container)
				require.Equal(t, map[string]any{"name": "nats-token", "projected": map[string]any{"sources": []any{
					map[string]any{"serviceAccountToken": map[string]any{"audience": dispatchNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token"}},
				}}}, volumes["nats-token"], "%s's pod projects its own account's token for natsAudience, living an hour", pod.container)
				require.Contains(t, container["volumeMounts"], map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true},
					"%s mounts the token read-only where NATS_SERVICE_TOKEN_FILE names it", pod.container)
			}

			seed := []struct{ typ, name string }{{secretProviderClassType, "example-dispatch-nats-seed"}}
			for _, grant := range dispatchSeedAccessors {
				seed = append(seed, struct{ typ, name string }{accessorType, grant})
			}
			for _, resource := range seed {
				require.Equal(t, !row.token, registered(m, resource.typ, resource.name), "%s %s registered", resource.typ, resource.name)
			}
			var seedNames []string
			for _, name := range registrationNames(m.Registrations()) {
				if strings.Contains(name, "nats-seed") {
					seedNames = append(seedNames, name)
				}
			}
			if row.token {
				require.Empty(t, seedNames, "no registered name holds nats-seed")
			} else {
				require.Len(t, seedNames, len(seed), "control: the seed's resources are these five alone")
			}

			noUID := withServiceAccountsAnsweringNoUID(newMocks(), "example-dispatch-listener")
			err = runDispatchOnMocks(t, noUID, "example-dispatch", row.args(), newGCPProvider, newRandomProvider, newTailscaleProvider)
			if row.token {
				require.NoError(t, err, "nothing reads the listener's uid in the token mode")
			} else {
				require.ErrorContains(t, err, "ServiceAccount example-dispatch-listener has no uid", "control: the seeded mode reads it")
			}
		})
	}

	inputs := dispatchConstructBaseInputs()
	delete(inputs, "natsSeedSecret")
	inputs["natsAudience"] = property.New(dispatchNatsAudience)
	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.False(t, registered(m, secretProviderClassType, "example-dispatch-nats-seed"), "the Construct path classes no seed either")
	uid, ok := response.State.GetOk("serviceAccountUid")
	require.True(t, ok, "serviceAccountUid is in the state")
	require.Equal(t, mockServiceAccountUID("example-dispatch"), uid.AsString(),
		"serviceAccountUid is the uid of ServiceAccount example-dispatch, the one the app's pods run as")
}

func TestDispatchServiceIdentityRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		edit       func(*gcp.DispatchArgs)
	}{
		{"beside natsSeedSecret", "natsAudience is set beside natsSeedSecret", func(a *gcp.DispatchArgs) {
			a.NatsSeedSecret = pulumi.String("projects/example-project/secrets/example-nats-seed")
		}},
		{"padded", `natsAudience " example-nats-audience" holds whitespace or a control character`, func(a *gcp.DispatchArgs) {
			a.NatsAudience = " " + dispatchNatsAudience
		}},
		{"a control character", `natsAudience "example-nats\x00audience" holds whitespace or a control character`, func(a *gcp.DispatchArgs) {
			a.NatsAudience = "example-nats\x00audience"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchServiceIdentityArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "natsAudience")
			require.ErrorContains(t, err, row.want)
			m, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, row.want)
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"nothing registered beyond the test's providers")
		})
	}
	args := dispatchServiceIdentityArgs()
	args.NatsUrl = nil
	_, err := gcp.ResolveDispatch(args)
	requireInputError(t, err, "natsUrl")
}

func TestDispatchRefusesAnAudienceAnotherAudienceShares(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, other string
		edit        func(*gcp.DispatchArgs)
	}{
		{"agentSecretsAudience", "agentSecretsAudience", func(a *gcp.DispatchArgs) {
			a.AgentSecretsUrl, a.AgentSecretsAudience = "https://example-broker.internal.example", dispatchNatsAudience
		}},
		{"the listener's own audience", "the listener's own audience, http://example-dispatch-listener.dispatch.svc.cluster.local:9020", func(a *gcp.DispatchArgs) {
			a.NatsAudience = "http://example-dispatch-listener.dispatch.svc.cluster.local:9020"
		}},
		{"the listener's own audience in another namespace", "the listener's own audience, http://example-dispatch-listener.example-namespace.svc.cluster.local:9020", func(a *gcp.DispatchArgs) {
			a.Namespace = pulumi.StringRef("example-namespace")
			a.NatsAudience = "http://example-dispatch-listener.example-namespace.svc.cluster.local:9020"
		}},
		{"oidcAudience", "oidcAudience", func(a *gcp.DispatchArgs) { a.OidcAudience = dispatchNatsAudience }},
		{"oidcIssuer", "oidcIssuer, whose URL a cluster's API server takes as an audience", func(a *gcp.DispatchArgs) {
			a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, dispatchOidcIssuer
			a.NatsAudience = dispatchOidcIssuer
		}},
		{"an issuer URL of oidcIssuer's named entries", "oidcIssuer, whose URL a cluster's API server takes as an audience", func(a *gcp.DispatchArgs) {
			a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "own="+azureIssuer+",other="+dispatchOidcIssuer
			a.NatsAudience = dispatchOidcIssuer
		}},
		{"azureFederationAudience", "azureFederationAudience", func(a *gcp.DispatchArgs) {
			setAzureFederation(a)
			a.AzureFederationAudience = pulumi.StringRef(dispatchNatsAudience)
		}},
		{"the keyless Azure sign-in's default audience", "azureFederationAudience (unset, so api://AzureADTokenExchange)", func(a *gcp.DispatchArgs) {
			setAzureFederation(a)
			a.NatsAudience = "api://AzureADTokenExchange"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchServiceIdentityArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "natsAudience")
			require.ErrorContains(t, err, "natsAudience is also "+row.other+":")
			m, err := runDispatch(t, args, true)
			require.ErrorContains(t, err, "natsAudience is also "+row.other+":")
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"nothing registered beyond the test's providers")
		})
	}
	args := dispatchServiceIdentityArgs()
	args.AgentSecretsUrl, args.AgentSecretsAudience = "https://example-broker.internal.example", "example-broker-audience"
	args.OidcAudience, args.OidcIssuer = dispatchOidcAudience, dispatchOidcIssuer
	setAzureFederation(args)
	_, err := gcp.ResolveDispatch(args)
	require.NoError(t, err, "five distinct audiences and a distinct oidcIssuer, the listener's own audience and the Azure default among them")
}

func TestDispatchWiresOwnListenerWhenOidcAudienceIsSet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		args              func() *gcp.DispatchArgs
		wantWired         bool
		wantDispatchURL   string
		wantAccounts      string
		wantAudience      string
		wantSandboxPolicy bool
		wantNatsToken     bool
	}{
		{
			name:      "oidcAudience unset leaves render unchanged",
			args:      dispatchArgs,
			wantWired: false,
		},
		{
			name: "oidcAudience alone wires own listener with bare cluster issuer",
			args: func() *gcp.DispatchArgs {
				a := dispatchArgs()
				a.OidcAudience = dispatchOidcAudience
				return a
			},
			wantWired:       true,
			wantDispatchURL: "http://example-dispatch.dispatch.svc.cluster.local:8766",
			wantAccounts:    "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener",
			wantAudience:    dispatchOidcAudience,
		},
		{
			name: "oidcAudience with custom namespace",
			args: func() *gcp.DispatchArgs {
				a := dispatchArgs()
				a.Namespace = pulumi.StringRef("custom-ns")
				a.OidcAudience = dispatchOidcAudience
				return a
			},
			wantWired:       true,
			wantDispatchURL: "http://example-dispatch.custom-ns.svc.cluster.local:8766",
			wantAccounts:    "example-dispatch/system:serviceaccount:custom-ns:example-dispatch-listener",
			wantAudience:    dispatchOidcAudience,
		},
		{
			name: "oidcAudience with bare oidcIssuer matching own cluster",
			args: func() *gcp.DispatchArgs {
				a := dispatchArgs()
				a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, azureIssuer
				return a
			},
			wantWired:       true,
			wantDispatchURL: "http://example-dispatch.dispatch.svc.cluster.local:8766",
			wantAccounts:    "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener",
			wantAudience:    dispatchOidcAudience,
		},
		{
			name: "oidcAudience with named oidcIssuer including own cluster",
			args: func() *gcp.DispatchArgs {
				a := dispatchArgs()
				a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "other="+dispatchOidcIssuer+",own="+azureIssuer
				return a
			},
			wantWired:       true,
			wantDispatchURL: "http://example-dispatch.dispatch.svc.cluster.local:8766",
			wantAccounts:    "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener=own",
			wantAudience:    dispatchOidcAudience,
		},
		{
			name: "oidcAudience with bare oidcIssuer of another cluster",
			args: func() *gcp.DispatchArgs {
				a := dispatchArgs()
				a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, dispatchOidcIssuer
				return a
			},
			wantWired: false,
		},
		{
			name: "oidcAudience with named oidcIssuer omitting own cluster",
			args: func() *gcp.DispatchArgs {
				a := dispatchArgs()
				a.OidcAudience, a.OidcIssuer = dispatchOidcAudience, "other="+dispatchOidcIssuer
				return a
			},
			wantWired: false,
		},
		{
			name: "sandbox mode with oidcAudience admits own listener in app policy",
			args: func() *gcp.DispatchArgs {
				a := dispatchSandboxArgs()
				a.OidcAudience = dispatchOidcAudience
				return a
			},
			wantWired:         true,
			wantDispatchURL:   "http://example-dispatch.dispatch.svc.cluster.local:8766",
			wantAccounts:      "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener",
			wantAudience:      dispatchOidcAudience,
			wantSandboxPolicy: true,
		},
		{
			name: "natsAudience beside oidcAudience keeps NATS and Dispatch tokens separate",
			args: func() *gcp.DispatchArgs {
				a := dispatchServiceIdentityArgs()
				a.OidcAudience = dispatchOidcAudience
				return a
			},
			wantWired:       true,
			wantDispatchURL: "http://example-dispatch.dispatch.svc.cluster.local:8766",
			wantAccounts:    "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener",
			wantAudience:    dispatchOidcAudience,
			wantNatsToken:   true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)

			app := appEnv(t, m)
			template := deploymentPodTemplate(t, m, "example-dispatch-listener")
			container := podContainer(t, template, "envoy-listener")
			env := containerEnv(t, container)
			volumes := podVolumes(t, template)

			if !row.wantWired {
				require.NotContains(t, app, "DISPATCH_LISTENER_ACCOUNTS")
				require.NotContains(t, env, "ENVOY_DISPATCH_URL")
				require.NotContains(t, env, "ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE")
				require.NotContains(t, volumes, "dispatch-account-token")
				if row.name == "oidcAudience unset leaves render unchanged" {
					requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")
					requirePodGolden(t, m, "example-dispatch-listener", "dispatch-listener-pod.golden")
				}
				require.Equal(t, []string{"example-dispatch-tailnet"}, policyIngressPods(t, m, "example-dispatch", 8766))
				return
			}

			require.Equal(t, row.wantAccounts, app["DISPATCH_LISTENER_ACCOUNTS"])
			require.Equal(t, row.wantDispatchURL, env["ENVOY_DISPATCH_URL"])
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
								"audience":          row.wantAudience,
								"expirationSeconds": 3600.0,
								"path":              "token",
							},
						},
					},
				},
			}, volumes["dispatch-account-token"])
			if row.wantNatsToken {
				require.Equal(t, "/var/run/secrets/envoy/nats-token", env["NATS_SERVICE_TOKEN_FILE"])
				require.Contains(t, volumes, "nats-token")
				require.NotEqual(t, volumes["nats-token"], volumes["dispatch-account-token"])
			}

			if row.wantSandboxPolicy {
				rules := policyIngressRules(t, m, "example-dispatch", 2)
				require.Equal(t, []string{"example-dispatch-listener"}, ingressPods(t, rules[1], 8766))
			} else {
				rules := policyIngressRules(t, m, "example-dispatch", 2)
				require.Equal(t, []string{"example-dispatch-tailnet"}, ingressPods(t, rules[0], 8766))
				require.Equal(t, []string{"example-dispatch-listener"}, ingressPods(t, rules[1], 8766))
			}
		})
	}
}

func TestDispatchRendersListenerAccounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, audience, issuer string
		accounts               []string
		want                   string
	}{
		{name: "unset with oidcAudience unset"},
		{
			name:     "empty list with oidcAudience renders own listener alone",
			audience: dispatchOidcAudience,
			accounts: []string{},
			want:     "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener",
		},
		{
			name:     "bare issuer with k8s and Google numeric subjects",
			audience: dispatchOidcAudience,
			accounts: []string{
				"hub-a/system:serviceaccount:envoy:hub-a-listener",
				"vm-hub/112233445566778899001",
			},
			want: "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener,hub-a/system:serviceaccount:envoy:hub-a-listener,vm-hub/112233445566778899001",
		},
		{
			name:     "named issuers including own cluster with several accounts for one machine",
			audience: dispatchOidcAudience,
			issuer:   "other=" + dispatchOidcIssuer + ",own=" + azureIssuer,
			accounts: []string{
				"hub-a/system:serviceaccount:envoy:hub-a-listener=other",
				"hub-a/112233445566778899001=other",
			},
			want: "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener=own,hub-a/system:serviceaccount:envoy:hub-a-listener=other,hub-a/112233445566778899001=other",
		},
		{
			name:     "named issuers allow same subject as own listener under another issuer",
			audience: dispatchOidcAudience,
			issuer:   "other=" + dispatchOidcIssuer + ",own=" + azureIssuer,
			accounts: []string{
				"other-dispatch/system:serviceaccount:dispatch:example-dispatch-listener=other",
			},
			want: "example-dispatch/system:serviceaccount:dispatch:example-dispatch-listener=own,other-dispatch/system:serviceaccount:dispatch:example-dispatch-listener=other",
		},
		{
			name:     "named issuers omitting own cluster render only other listeners",
			audience: dispatchOidcAudience,
			issuer:   "other=" + dispatchOidcIssuer,
			accounts: []string{
				"hub-a/system:serviceaccount:envoy:hub-a-listener=other",
			},
			want: "hub-a/system:serviceaccount:envoy:hub-a-listener=other",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.OidcAudience, args.OidcIssuer = row.audience, row.issuer
			args.ListenerAccounts = row.accounts
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.want == "" {
				require.NotContains(t, env, "DISPATCH_LISTENER_ACCOUNTS")
				requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")
				requirePodGolden(t, m, "example-dispatch-listener", "dispatch-listener-pod.golden")
				return
			}
			require.Equal(t, row.want, env["DISPATCH_LISTENER_ACCOUNTS"])
		})
	}
}

func TestDispatchRefusesInvalidListenerAccounts(t *testing.T) {
	t.Parallel()
	const (
		subject  = "system:serviceaccount:envoy:hub-listener"
		sentinel = "do-not-print-this"
	)
	namedIssuer := "other=" + dispatchOidcIssuer + ",own=" + azureIssuer
	for _, row := range []struct {
		name, audience, issuer string
		entries                []string
		atRender               bool
	}{
		{"no audience", "", "", []string{"hub/" + subject}, false},
		{"blank audience", " \t", "", []string{"hub/" + subject}, false},
		{"empty entry", dispatchOidcAudience, "", []string{""}, false},
		{"missing slash", dispatchOidcAudience, "", []string{subject}, false},
		{"empty machine id", dispatchOidcAudience, "", []string{"/" + subject}, false},
		{"dot machine id", dispatchOidcAudience, "", []string{"./" + subject}, false},
		{"dot-dot machine id", dispatchOidcAudience, "", []string{"../" + subject}, false},
		{"machine id with space", dispatchOidcAudience, "", []string{"hub a/" + subject}, false},
		{"machine id with percent", dispatchOidcAudience, "", []string{"hub%20a/" + subject}, false},
		{"machine id with question mark", dispatchOidcAudience, "", []string{"hub?a/" + subject}, false},
		{"machine id with hash", dispatchOidcAudience, "", []string{"hub#a/" + subject}, false},
		{"machine id with equals", dispatchOidcAudience, "", []string{"hub=a/" + subject}, false},
		{"empty subject bare", dispatchOidcAudience, "", []string{"hub/"}, false},
		{"empty subject named", dispatchOidcAudience, namedIssuer, []string{"hub/=other"}, false},
		{"subject with space", dispatchOidcAudience, "", []string{"hub/system:serviceaccount:envoy:hub listener"}, false},
		{"entry with comma", dispatchOidcAudience, "", []string{"hub/" + subject + ",hub2/" + subject}, false},
		{"entry with control character", dispatchOidcAudience, "", []string{"hub/" + subject + "\x00"}, false},
		{"issuer name when oidcIssuer unset", dispatchOidcAudience, "", []string{"hub/" + subject + "=other"}, false},
		{"issuer name with bare oidcIssuer", dispatchOidcAudience, dispatchOidcIssuer, []string{"hub/" + subject + "=other"}, false},
		{"missing issuer name with named oidcIssuer", dispatchOidcAudience, namedIssuer, []string{"hub/" + subject}, false},
		{"unknown issuer name", dispatchOidcAudience, namedIssuer, []string{"hub/" + subject + "=" + sentinel}, false},
		{"empty issuer name after equals", dispatchOidcAudience, namedIssuer, []string{"hub/" + subject + "="}, false},
		{"extra equals in issuer", dispatchOidcAudience, namedIssuer, []string{"hub/" + subject + "=other=extra"}, false},
		{"repeated account naming two machines", dispatchOidcAudience, "", []string{"hub-a/" + subject, "hub-b/" + subject}, false},
		{"repeated account naming same machine", dispatchOidcAudience, "", []string{"hub-a/" + subject, "hub-a/" + subject}, false},
		{"repeated account with named issuers", dispatchOidcAudience, namedIssuer, []string{"hub-a/" + subject + "=other", "hub-b/" + subject + "=other"}, false},
		{"repeats own listener account with bare issuer", dispatchOidcAudience, "", []string{"other-machine/system:serviceaccount:dispatch:example-dispatch-listener"}, false},
		{"repeats own listener account with named issuer", dispatchOidcAudience, namedIssuer, []string{"other-machine/system:serviceaccount:dispatch:example-dispatch-listener=own"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.OidcAudience, args.OidcIssuer = row.audience, row.issuer
			args.ListenerAccounts = row.entries
			if row.atRender {
				_, err := runDispatch(t, args, true)
				requireInputError(t, err, "listenerAccounts")
				require.NotContains(t, err.Error(), sentinel)
				return
			}
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "listenerAccounts")
			require.NotContains(t, err.Error(), sentinel)
		})
	}
}
