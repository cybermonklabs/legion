package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const (
	dispatchNatsAudience    = "example-nats-audience"
	secretProviderClassType = "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass"
)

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
	m, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	for _, pod := range []struct{ deployment, container string }{
		{"example-dispatch", "envoy-dispatch"},
		{"example-dispatch-listener", "envoy-listener"},
	} {
		template := deploymentPodTemplate(t, m, pod.deployment)
		container := podContainer(t, template, pod.container)
		env := containerEnv(t, container)
		require.Equal(t, "/var/run/secrets/envoy/nats-token", env["NATS_SERVICE_TOKEN_FILE"], "%s presents its projected token", pod.container)
		require.NotContains(t, env, "NATS_NKEY_SEED_FILE", "%s connects as one identity, and its bus refuses a seed beside the token", pod.container)
		require.Equal(t, map[string]any{"name": "nats-token", "projected": map[string]any{"sources": []any{
			map[string]any{"serviceAccountToken": map[string]any{"audience": dispatchNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token"}},
		}}}, podVolumes(t, template)["nats-token"], "%s's pod projects its own account's token for natsAudience, living an hour", pod.container)
		require.Contains(t, container["volumeMounts"], map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true},
			"%s mounts the token read-only where NATS_SERVICE_TOKEN_FILE names it", pod.container)
	}
}

func TestDispatchServiceIdentityRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		edit       func(*gcp.DispatchArgs)
	}{
		{"padded", `natsAudience " example-nats-audience" holds whitespace or a control character`, func(a *gcp.DispatchArgs) {
			a.NatsAudience = " " + dispatchNatsAudience
		}},
		{"a control character", `natsAudience "example-nats\x00audience" holds whitespace or a control character`, func(a *gcp.DispatchArgs) {
			a.NatsAudience = "example-nats\x00audience"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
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
	args := dispatchArgs()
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
			args := dispatchArgs()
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
	args := dispatchArgs()
	args.AgentSecretsUrl, args.AgentSecretsAudience = "https://example-broker.internal.example", "example-broker-audience"
	args.OidcAudience, args.OidcIssuer = dispatchOidcAudience, dispatchOidcIssuer
	setAzureFederation(args)
	_, err := gcp.ResolveDispatch(args)
	require.NoError(t, err, "five distinct audiences and a distinct oidcIssuer, the listener's own audience and the Azure default among them")
}
