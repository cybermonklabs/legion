package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	webSearchEndpoint     = "https://search.example.invalid"
	webSearchKeySecret    = "projects/example-project/secrets/example-web-search-key"
	webSearchKeyAccessor  = "example-dispatch-web-search-key-accessor"
	webSearchKeyClass     = "example-dispatch-web-search-key"
	webSearchKeyDirectory = "/var/run/secrets/web-search"
)

var webSearchEnv = []string{"DISPATCH_WEB_SEARCH_KIND", "DISPATCH_WEB_SEARCH_ENDPOINT", "DISPATCH_WEB_SEARCH_KEY_FILE"}

func TestDispatchRendersTheWebSearchProviderAndMountsItsKey(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.WebSearchKind = pulumi.StringRef("parallel")
	args.WebSearchEndpoint = pulumi.String(webSearchEndpoint)
	args.WebSearchKeySecret = pulumi.String(webSearchKeySecret)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)

	env := appEnv(t, m)
	require.Equal(t, "parallel", env["DISPATCH_WEB_SEARCH_KIND"])
	require.Equal(t, webSearchEndpoint, env["DISPATCH_WEB_SEARCH_ENDPOINT"])
	require.Equal(t, webSearchKeyDirectory+"/key", env["DISPATCH_WEB_SEARCH_KEY_FILE"])
	for _, name := range webSearchEnv {
		require.NotContains(t, listenerEnv(t, m), name, "the listener searches nothing")
	}

	require.Equal(t, csiSecretClassSpec(webSearchKeySecret, "key"),
		m.Named(t, secretProviderClassType, webSearchKeyClass).Inputs.Mappable()["spec"])
	template := deploymentPodTemplate(t, m, "example-dispatch")
	require.Equal(t, csiSecretVolume("web-search-key"), podVolumes(t, template)["web-search-key"])
	require.Equal(t, map[string]any{"name": "web-search-key", "mountPath": webSearchKeyDirectory, "readOnly": true},
		mountAt(t, podContainer(t, template, "envoy-dispatch"), webSearchKeyDirectory))

	require.ElementsMatch(t, append(slices.Clone(dispatchSeedAccessors), webSearchKeyAccessor),
		registrationNames(registrationsOf(m, "gcp:secretmanager/secretIamMember:SecretIamMember")))
	grant := m.Named(t, "gcp:secretmanager/secretIamMember:SecretIamMember", webSearchKeyAccessor).Inputs.Mappable()
	require.Equal(t, webSearchKeySecret, grant["secretId"])
	require.Equal(t, "roles/secretmanager.secretAccessor", grant["role"])
	require.Equal(t, "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-project.svc.id.goog/subject/ns/dispatch/sa/example-dispatch", grant["member"])
	grantURN := "urn:pulumi:s::p::" + dispatchType + "$gcp:secretmanager/secretIamMember:SecretIamMember::" + webSearchKeyAccessor
	require.Contains(t, m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch").RPC.GetDependencies(), grantURN,
		"the app waits for the grant its key mount reads under")
	for _, other := range []string{"example-dispatch-listener", "example-dispatch-tailnet"} {
		require.NotContains(t, m.Named(t, "kubernetes:apps/v1:Deployment", other).RPC.GetDependencies(), grantURN, "%s mounts no web search key", other)
	}
}

func TestDispatchGivesEachServerRoleTheWebSearch(t *testing.T) {
	t.Parallel()
	args := dispatchRoleArgs()
	args.WebSearchKind = pulumi.StringRef("parallel")
	args.WebSearchEndpoint = pulumi.String(webSearchEndpoint)
	args.WebSearchKeySecret = pulumi.String(webSearchKeySecret)
	m := renderDispatchRoles(t, args)

	const accessor = roleDispatchName + "-web-search-key-accessor"
	grantURN := "urn:pulumi:s::p::" + dispatchType + "$gcp:secretmanager/secretIamMember:SecretIamMember::" + accessor
	for _, role := range []string{roleDispatchName, roleDispatchWorker} {
		t.Run(role, func(t *testing.T) {
			env := dispatchRoleEnv(t, m, role)
			require.Equal(t, "parallel", env["DISPATCH_WEB_SEARCH_KIND"])
			require.Equal(t, webSearchEndpoint, env["DISPATCH_WEB_SEARCH_ENDPOINT"])
			require.Equal(t, webSearchKeyDirectory+"/key", env["DISPATCH_WEB_SEARCH_KEY_FILE"])
			template := deploymentPodTemplate(t, m, role)
			require.Equal(t, map[string]any{"name": "web-search-key", "csi": map[string]any{
				"driver": "secrets-store-gke.csi.k8s.io", "readOnly": true,
				"volumeAttributes": map[string]any{"secretProviderClass": roleDispatchName + "-web-search-key"},
			}}, podVolumes(t, template)["web-search-key"])
			require.Equal(t, map[string]any{"name": "web-search-key", "mountPath": webSearchKeyDirectory, "readOnly": true},
				mountAt(t, podContainer(t, template, "envoy-dispatch"), webSearchKeyDirectory))
			require.Contains(t, m.Named(t, deploymentType, role).RPC.GetDependencies(), grantURN)
		})
	}
	listener := deploymentPodTemplate(t, m, roleDispatchName+"-listener")
	for _, name := range webSearchEnv {
		require.NotContains(t, containerEnv(t, podContainer(t, listener, "envoy-listener")), name, "the listener searches nothing")
	}
	for _, other := range []string{roleDispatchName + "-listener", roleDispatchName + "-tailnet"} {
		require.NotContains(t, m.Named(t, deploymentType, other).RPC.GetDependencies(), grantURN, "%s mounts no web search key", other)
	}
}

func TestDispatchRendersAWebSearchKindThatNeedsNoKey(t *testing.T) {
	t.Parallel()
	args := dispatchArgs()
	args.WebSearchKind = pulumi.StringRef("model")
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	env := appEnv(t, m)
	require.Equal(t, "model", env["DISPATCH_WEB_SEARCH_KIND"])
	require.NotContains(t, env, "DISPATCH_WEB_SEARCH_ENDPOINT")
	require.NotContains(t, env, "DISPATCH_WEB_SEARCH_KEY_FILE")
	for _, r := range m.Registrations() {
		require.NotContains(t, r.Name, "web-search", "%s %s: a kind without a key secret mounts and grants nothing", r.Type, r.Name)
	}
}

func TestDispatchRendersNoWebSearchUnset(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	for _, name := range webSearchEnv {
		require.NotContains(t, appEnv(t, m), name)
	}
	for _, r := range m.Registrations() {
		require.NotContains(t, r.Name, "web-search")
	}
}

func TestDispatchRefusesWebSearchInputsWithoutAKind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input, want string
		edit        func(*gcp.DispatchArgs)
	}{
		{"webSearchEndpoint", "webSearchKind is required when webSearchEndpoint is set: it names the search service that the other web search inputs configure",
			func(a *gcp.DispatchArgs) { a.WebSearchEndpoint = pulumi.String(webSearchEndpoint) }},
		{"webSearchKeySecret", "webSearchKind is required when webSearchKeySecret is set: it names the search service that the other web search inputs configure",
			func(a *gcp.DispatchArgs) { a.WebSearchKeySecret = pulumi.String(webSearchKeySecret) }},
		{"webSearchKind", "webSearchKind is empty; leave it unset for a Dispatch with no web search",
			func(a *gcp.DispatchArgs) { a.WebSearchKind = pulumi.StringRef("") }},
	} {
		t.Run(row.input, func(t *testing.T) {
			args := dispatchArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
}

func TestConstructRendersWebSearchInputsFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["webSearchKind"] = property.New("parallel")
	inputs["webSearchEndpoint"] = property.New(webSearchEndpoint).WithDependencies([]resource.URN{upstream})
	inputs["webSearchKeySecret"] = property.New(webSearchKeySecret).WithSecret(true).WithDependencies([]resource.URN{upstream})
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.Equal(t, webSearchEndpoint, appEnv(t, m)["DISPATCH_WEB_SEARCH_ENDPOINT"])
	require.Equal(t, webSearchKeyDirectory+"/key", appEnv(t, m)["DISPATCH_WEB_SEARCH_KEY_FILE"])
	secretID := m.Named(t, "gcp:secretmanager/secretIamMember:SecretIamMember", webSearchKeyAccessor).Inputs["secretId"]
	require.True(t, secretID.IsSecret(), "the grant keeps the key secret's id secret, as the input was")
	require.Equal(t, webSearchKeySecret, secretID.SecretValue().Element.StringValue())
}

func TestConstructRefusesASeedInAWebSearchInput(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	lower := strings.ToLower(seed)
	for _, row := range []struct {
		name, input string
		value       property.Value
	}{
		{"a seed inside the search service's address", "webSearchEndpoint", property.New("https://" + lower + ".example.invalid")},
		{"a seed inside the key secret's id", "webSearchKeySecret", property.New("projects/example-project/secrets/" + seed).WithSecret(true)},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["webSearchKind"] = property.New("parallel")
			inputs["webSearchKeySecret"] = property.New(webSearchKeySecret)
			inputs[row.input] = row.value.WithDependencies([]resource.URN{upstream})
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.input+" holds an nkey seed (not echoed)")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			for _, r := range m.Registrations() {
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
				}
			}
		})
	}
}
