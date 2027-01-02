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

	dispatchNatsAudienceRequired = "natsAudience is required: the listener signs in to NATS by the projected token of its own ServiceAccount, never by natsSeedSecret, " +
		"because its rights differ from Dispatch's: it asks the role service who holds each role, which Dispatch's user may not; " +
		"set natsAudience to the audience that the hub's NATS auth service accepts, and add the entry dispatch-listener/example-dispatch/* there for the ServiceAccount example-dispatch-listener"
)

func dispatchServiceIdentityArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.NatsSeedSecret = nil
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
		name      string
		args      func() *gcp.DispatchArgs
		appSeeded bool
	}{
		{"natsSeedSecret beside natsAudience", dispatchArgs, true},
		{"natsAudience alone", dispatchServiceIdentityArgs, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := runDispatch(t, row.args(), true)
			require.NoError(t, err)
			for _, pod := range []struct {
				deployment, container string
				seeded                bool
			}{
				{"example-dispatch", "envoy-dispatch", row.appSeeded},
				{"example-dispatch-listener", "envoy-listener", false},
			} {
				template := deploymentPodTemplate(t, m, pod.deployment)
				container := podContainer(t, template, pod.container)
				env := containerEnv(t, container)
				volumes := podVolumes(t, template)
				var mounts []string
				for _, item := range container["volumeMounts"].([]any) {
					mounts = append(mounts, item.(map[string]any)["name"].(string))
				}
				if pod.seeded {
					require.Equal(t, "/var/run/secrets/envoy/nats-seed", env["NATS_NKEY_SEED_FILE"], "%s is handed the seed", pod.container)
					require.Contains(t, volumes, "nats-seed", "%s's pod mounts the seed", pod.container)
					require.Contains(t, mounts, "nats-seed", "%s mounts the seed", pod.container)
					require.NotContains(t, env, "NATS_SERVICE_TOKEN_FILE", "%s connects as one identity, and its bus refuses a token beside the seed", pod.container)
					require.NotContains(t, volumes, "nats-token", "%s's pod projects no token for natsAudience", pod.container)
					continue
				}
				requireNoSeedStat(t, m, pod.deployment)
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
				require.Equal(t, row.appSeeded, registered(m, resource.typ, resource.name), "%s %s registered", resource.typ, resource.name)
			}
			var seedNames []string
			for _, name := range registrationNames(m.Registrations()) {
				if strings.Contains(name, "nats-seed") {
					seedNames = append(seedNames, name)
				}
			}
			if row.appSeeded {
				require.Len(t, seedNames, len(seed), "the seed's resources are these three alone, and none is the listener's")
			} else {
				require.Empty(t, seedNames, "no registered name holds nats-seed")
			}

			noUID := withServiceAccountsAnsweringNoUID(newMocks(), "example-dispatch-listener")
			err = runDispatchOnMocks(t, noUID, "example-dispatch", row.args(), newGCPProvider, newRandomProvider, newTailscaleProvider)
			require.NoError(t, err, "nothing reads the listener's uid")
		})
	}

	inputs := dispatchConstructBaseInputs()
	delete(inputs, "natsSeedSecret")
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
		{"unset beside natsSeedSecret", dispatchNatsAudienceRequired, func(a *gcp.DispatchArgs) {
			a.NatsSeedSecret, a.NatsAudience = pulumi.String("projects/example-project/secrets/example-nats-seed"), ""
		}},
		{"unset without natsSeedSecret", dispatchNatsAudienceRequired, func(a *gcp.DispatchArgs) { a.NatsAudience = "" }},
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

	inputs := dispatchConstructBaseInputs()
	delete(inputs, "natsAudience")
	m, _, err := constructDispatch(t, inputs, true)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+dispatchNatsAudienceRequired)
	require.Empty(t, m.Types(), "a preview registers nothing")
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
