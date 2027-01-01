package gcp_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

const (
	existingClusterIssuer    = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-existing"
	existingClusterPrincipal = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-project.svc.id.goog/subject/ns/dispatch/sa/example-dispatch"
)

func exampleExistingCluster() *gcp.DispatchClusterArgs {
	return &gcp.DispatchClusterArgs{Name: "example-existing", Location: "us-central1"}
}

func existingClusterArgs() *gcp.DispatchArgs {
	args := dispatchArgs()
	args.ExistingCluster = exampleExistingCluster()
	return args
}

func existingClusterConstructInput() property.Value {
	return property.New(property.NewMap(map[string]property.Value{
		"name":     property.New("example-existing"),
		"location": property.New("us-central1"),
	}))
}

func existingClusterKubeconfig() string {
	return gcp.DispatchKubeconfig("example-existing-endpoint", "ZXhhbXBsZS1leGlzdGluZy1jYQ==", "example-existing")
}

func existingClusterMocks(answer func(cluster resource.PropertyMap) error) *pulumitest.Mocks {
	m := newMocks()
	call := m.CallResult
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		out, err := call(args)
		if err != nil || args.Token != getClusterToken {
			return out, err
		}
		if err := answer(out); err != nil {
			return nil, err
		}
		return out, nil
	}
	return m
}

func runExistingClusterOnMocks(t *testing.T, m *pulumitest.Mocks) error {
	t.Helper()
	return runDispatchOnMocks(t, m, "example-dispatch", existingClusterArgs(), newGCPProvider, newRandomProvider, newTailscaleProvider)
}

// If this test fails because it is brittle, delete it.
func TestDispatchExistingClusterRegistersNoClusterOfItsOwn(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, existingClusterArgs(), true)
	require.NoError(t, err)
	require.Equal(t, dispatchGoldenWithout(t, dispatchResourceName{clusterType, "example-dispatch"}), dispatchRegistrations(m))
}

// If this test fails because it is brittle, delete it.
func TestDispatchExistingClusterProviderTakesTheLookedUpCluster(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, existingClusterArgs(), true)
	require.NoError(t, err)
	provider := m.Named(t, kubernetesProviderType, "example-dispatch-kubernetes")
	kubeconfig := unwrappedProperty(provider.Inputs["kubeconfig"])
	require.True(t, kubeconfig.IsString(), "the kubeconfig is a known string, not %s", kubeconfig.TypeString())
	require.Equal(t, existingClusterKubeconfig(), kubeconfig.StringValue())
	identifier := unwrappedProperty(provider.Inputs["clusterIdentifier"])
	require.True(t, identifier.IsString(), "the clusterIdentifier is a known string, not %s", identifier.TypeString())
	require.Equal(t, existingClusterIssuer, identifier.StringValue())

	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	_, identified := defaults.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["clusterIdentifier"]
	require.False(t, identified, "the provider on the component's own cluster carries no clusterIdentifier")

	preview := newMocks()
	preview.Preview = true
	require.NoError(t, runExistingClusterOnMocks(t, preview))
	previewed := preview.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["kubeconfig"]
	known := unwrappedProperty(previewed)
	require.True(t, known.IsString(), "the previewed kubeconfig is a known string, not %s", known.TypeString())
	require.Equal(t, existingClusterKubeconfig(), known.StringValue())
}

func TestDispatchRendersAKubeconfigClientGoLoadsWhateverTheClusterName(t *testing.T) {
	t.Parallel()
	for _, name := range append([]string{"example-existing"}, yamlWordClusterNames...) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := existingClusterArgs()
			args.ExistingCluster.Name = name
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["kubeconfig"])
			require.False(t, secret, "the Dispatch provider's kubeconfig is plain")
			require.Equal(t, []byte("example-existing-ca"), requireClientLoads(t, value.StringValue(), "example-existing-endpoint", name))
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchExistingClusterChildrenTakeTheLookedUpCluster(t *testing.T) {
	t.Parallel()
	args := existingClusterArgs()
	args.OidcAudience = dispatchOidcAudience
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	var children int
	for _, r := range m.Registrations() {
		if !strings.HasPrefix(r.Type, "kubernetes:") {
			continue
		}
		children++
	}
	require.Positive(t, children, "the component registers Kubernetes children")
	require.Equal(t, existingClusterIssuer, appEnv(t, m)["DISPATCH_OIDC_ISSUER"])

	defaults, err := runDispatch(t, dispatchArgs(), true)
	require.NoError(t, err)
	member := func(m *pulumitest.Mocks, accessor string) any {
		return normalizedProperty(m.Named(t, accessorType, accessor).Inputs["member"])
	}
	require.Equal(t, existingClusterPrincipal, member(m, "example-dispatch-nats-seed-accessor"))
	require.Equal(t, member(defaults, "example-dispatch-nats-seed-accessor"), member(m, "example-dispatch-nats-seed-accessor"),
		"the seed's grant names the principal the component's own cluster gives")
	require.Equal(t, existingClusterPrincipal+"-listener", member(m, "example-dispatch-listener-nats-seed-accessor"))
	require.Equal(t, member(defaults, "example-dispatch-listener-nats-seed-accessor"), member(m, "example-dispatch-listener-nats-seed-accessor"),
		"the listener's seed grant names the principal the component's own cluster gives it")
	for accessor, account := range dispatchSeedGrantsByUID {
		require.Equal(t, dispatchPoolRoot+"/kubernetes.serviceaccount.uid/"+mockServiceAccountUID(account), member(m, accessor),
			"%s names ServiceAccount %s by its uid, in the pool the looked-up cluster reports", accessor, account)
	}
}

func TestDispatchExistingClusterIssuerTakesTheClustersLocationNotTheRegion(t *testing.T) {
	t.Parallel()
	args := existingClusterArgs()
	args.Region = "us-west1"
	args.OidcAudience = dispatchOidcAudience
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	identifier := unwrappedProperty(m.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["clusterIdentifier"])
	require.True(t, identifier.IsString(), "the clusterIdentifier is a known string, not %s", identifier.TypeString())
	require.Equal(t, existingClusterIssuer, identifier.StringValue())
	require.Equal(t, existingClusterIssuer, appEnv(t, m)["DISPATCH_OIDC_ISSUER"])

	for _, preview := range []bool{false, true} {
		inputs := dispatchConstructBaseInputs()
		inputs["region"] = property.New("us-west1")
		inputs["existingCluster"] = existingClusterConstructInput()
		constructed := newMocks()
		constructed.Preview = preview
		response, err := constructDispatchOnMocks(t, constructed, inputs)
		require.NoError(t, err, "preview %t", preview)
		issuer, ok := response.State.GetOk("serviceAccountIssuer")
		require.True(t, ok, "serviceAccountIssuer is in the state, preview %t", preview)
		require.True(t, issuer.IsString(), "serviceAccountIssuer is a known string, not %s, preview %t", issuer, preview)
		require.Equal(t, existingClusterIssuer, issuer.AsString(), "preview %t", preview)
	}
}

func TestDispatchResolverRefusesAnExistingClusterGKECannotName(t *testing.T) {
	t.Parallel()
	const (
		nameRule     = " must be a GKE cluster name: a lowercase letter, then lowercase letters, digits and hyphens, ending in a letter or digit, at most 40 characters"
		locationRule = " must be a region or a zone, such as us-central1 or us-central1-a"
	)
	for _, row := range []struct {
		name, cluster, location, input, want string
	}{
		{"an uppercase letter in the name", "Example-existing", "us-central1", "existingCluster.name", `existingCluster.name "Example-existing"` + nameRule},
		{"a name starting with a digit", "1example", "us-central1", "existingCluster.name", `existingCluster.name "1example"` + nameRule},
		{"a name ending in a hyphen", "example-", "us-central1", "existingCluster.name", `existingCluster.name "example-"` + nameRule},
		{"an underscore in the name", "example_existing", "us-central1", "existingCluster.name", `existingCluster.name "example_existing"` + nameRule},
		{"an empty name", "", "us-central1", "existingCluster.name", `existingCluster.name ""` + nameRule},
		{"a name of 41 characters", "a" + strings.Repeat("b", 40), "us-central1", "existingCluster.name",
			`existingCluster.name "a` + strings.Repeat("b", 40) + `"` + nameRule},
		{"a region with no number", "example-existing", "us-central", "existingCluster.location", `existingCluster.location "us-central"` + locationRule},
		{"an empty location", "example-existing", "", "existingCluster.location", `existingCluster.location ""` + locationRule},
		{"a zone of two letters", "example-existing", "us-central1-ab", "existingCluster.location", `existingCluster.location "us-central1-ab"` + locationRule},
		{"an uppercase location", "example-existing", "US-CENTRAL1", "existingCluster.location", `existingCluster.location "US-CENTRAL1"` + locationRule},
		{"a location's resource path", "example-existing", "projects/example-project/locations/us-central1", "existingCluster.location",
			`existingCluster.location "projects/example-project/locations/us-central1"` + locationRule},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.ExistingCluster = &gcp.DispatchClusterArgs{Name: row.cluster, Location: row.location}
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.want)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.input, refused.Input)
		})
	}
	for _, cluster := range []gcp.DispatchClusterArgs{
		{Name: "a", Location: "us-central1"},
		{Name: "a" + strings.Repeat("b", 39), Location: "us-central1-a"},
		{Name: "example-existing-2", Location: "europe-west4"},
		{Name: "example-existing", Location: "northamerica-northeast1-c"},
	} {
		args := dispatchArgs()
		args.ExistingCluster = &cluster
		_, err := gcp.ResolveDispatch(args)
		require.NoError(t, err, "%s in %s", cluster.Name, cluster.Location)
	}
}

func TestDispatchRefusesAnExistingClusterDispatchCannotRunIn(t *testing.T) {
	t.Parallel()
	none := resource.NewArrayProperty([]resource.PropertyValue{})
	const refused = "envoy-infra:gcp:Dispatch example-dispatch: existingCluster: cluster example-existing in us-central1 "
	for _, row := range []struct {
		name   string
		answer func(cluster resource.PropertyMap) error
		want   []string
	}{
		{"a lookup that fails", func(resource.PropertyMap) error { return errors.New("example lookup failure") },
			[]string{"envoy-infra:gcp:Dispatch example-dispatch: existingCluster: look up cluster example-existing in us-central1: ", "example lookup failure"}},
		{"no endpoint", func(c resource.PropertyMap) error { c["endpoint"] = resource.NewProperty(""); return nil },
			[]string{refused + "has no endpoint, which the component's Kubernetes provider reaches it at"}},
		{"no master auth", func(c resource.PropertyMap) error { c["masterAuths"] = none; return nil },
			[]string{refused + "has no CA certificate, which the component's Kubernetes provider trusts its endpoint by"}},
		{"an empty CA certificate", func(c resource.PropertyMap) error {
			c["masterAuths"] = oneBlock(resource.PropertyMap{"clusterCaCertificate": resource.NewProperty("")})
			return nil
		}, []string{refused + "has no CA certificate, which the component's Kubernetes provider trusts its endpoint by"}},
		{"no Workload Identity config", func(c resource.PropertyMap) error { c["workloadIdentityConfigs"] = none; return nil },
			[]string{refused + "has no Workload Identity pool: the pods' principal, and the NATS seed's grant to it, live in that pool"}},
		{"an empty Workload Identity pool", func(c resource.PropertyMap) error {
			c["workloadIdentityConfigs"] = oneBlock(resource.PropertyMap{"workloadPool": resource.NewProperty("")})
			return nil
		}, []string{refused + "has no Workload Identity pool: the pods' principal, and the NATS seed's grant to it, live in that pool"}},
		{"no Secret Manager config", func(c resource.PropertyMap) error { c["secretManagerConfigs"] = none; return nil },
			[]string{refused + "has the Secret Manager add-on off: every pod mounts the NATS seed through it"}},
		{"the Secret Manager add-on off", func(c resource.PropertyMap) error {
			c["secretManagerConfigs"] = oneBlock(resource.PropertyMap{"enabled": resource.NewProperty(false)})
			return nil
		}, []string{refused + "has the Secret Manager add-on off: every pod mounts the NATS seed through it"}},
		{"the legacy datapath with no network policy", func(c resource.PropertyMap) error {
			c["datapathProvider"] = resource.NewProperty("LEGACY_DATAPATH")
			return nil
		}, []string{refused + `enforces no NetworkPolicy: its datapathProvider is "LEGACY_DATAPATH", not ADVANCED_DATAPATH, and its network policy is off; the component's NetworkPolicies are its only fence`}},
		{"the legacy datapath with network policy off", func(c resource.PropertyMap) error {
			c["datapathProvider"] = resource.NewProperty("LEGACY_DATAPATH")
			c["networkPolicies"] = oneBlock(resource.PropertyMap{"enabled": resource.NewProperty(false), "provider": resource.NewProperty("CALICO")})
			return nil
		}, []string{refused + `enforces no NetworkPolicy: its datapathProvider is "LEGACY_DATAPATH", not ADVANCED_DATAPATH, and its network policy is off; the component's NetworkPolicies are its only fence`}},
		{"the legacy datapath with network policy on", func(c resource.PropertyMap) error {
			c["datapathProvider"] = resource.NewProperty("LEGACY_DATAPATH")
			c["networkPolicies"] = oneBlock(resource.PropertyMap{"enabled": resource.NewProperty(true), "provider": resource.NewProperty("CALICO")})
			return nil
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := existingClusterMocks(row.answer)
			err := runExistingClusterOnMocks(t, m)
			if row.want == nil {
				require.NoError(t, err)
				kubeconfig := unwrappedProperty(m.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["kubeconfig"])
				require.True(t, kubeconfig.IsString(), "the kubeconfig is a known string, not %s", kubeconfig.TypeString())
				require.Equal(t, existingClusterKubeconfig(), kubeconfig.StringValue())
				return
			}
			for _, want := range row.want {
				require.ErrorContains(t, err, want)
			}
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"the program's own three providers registered and nothing of the component's")
		})
	}
}

func TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds(t *testing.T) {
	t.Parallel()
	none := resource.NewArrayProperty([]resource.PropertyValue{})
	addOnOff := func(c resource.PropertyMap) error {
		c["secretManagerConfigs"] = oneBlock(resource.PropertyMap{"enabled": resource.NewProperty(false)})
		return nil
	}
	seedless := func(*gcp.DispatchArgs) {}
	const refused = "envoy-infra:gcp:Dispatch example-dispatch: existingCluster: cluster example-existing in us-central1 "
	for _, row := range []struct {
		name   string
		set    func(*gcp.DispatchArgs)
		answer func(cluster resource.PropertyMap) error
		want   string
	}{
		{"no Workload Identity config", seedless, func(c resource.PropertyMap) error { c["workloadIdentityConfigs"] = none; return nil },
			refused + "has no Workload Identity pool: the pods' principal lives in that pool"},
		{"an empty Workload Identity pool", seedless, func(c resource.PropertyMap) error {
			c["workloadIdentityConfigs"] = oneBlock(resource.PropertyMap{"workloadPool": resource.NewProperty("")})
			return nil
		}, refused + "has no Workload Identity pool: the pods' principal lives in that pool"},
		{"no Secret Manager config and no mounted secret", seedless, func(c resource.PropertyMap) error { c["secretManagerConfigs"] = none; return nil }, ""},
		{"the Secret Manager add-on off and no mounted secret", seedless, addOnOff, ""},
		{"the Secret Manager add-on off and the keyless Azure sign-in", setAzureFederation, addOnOff, ""},
		{"the Secret Manager add-on off and legionStateTokens", setLegionStateToken, addOnOff,
			refused + "has the Secret Manager add-on off: the app's pod mounts legionStateTokens through it"},
		{"the Secret Manager add-on off and azureEmbedKeySecret", setAzureKey, addOnOff,
			refused + "has the Secret Manager add-on off: the app's pod mounts azureEmbedKeySecret through it"},
		{"the Secret Manager add-on off and chatTokenSecret", func(a *gcp.DispatchArgs) {
			a.ChatEndpoint = pulumi.String("https://example.invalid/v1")
			a.ChatModel = pulumi.StringRef("example-chat-model")
			a.ChatTokenSecret = pulumi.String("projects/example-project/secrets/dispatch-chat")
		}, addOnOff, refused + "has the Secret Manager add-on off: the app's pod mounts chatTokenSecret through it"},
		{"the Secret Manager add-on off and webSearchKeySecret", func(a *gcp.DispatchArgs) {
			a.WebSearchKind = pulumi.StringRef("parallel")
			a.WebSearchKeySecret = pulumi.String("projects/example-project/secrets/dispatch-web-search")
		}, addOnOff, refused + "has the Secret Manager add-on off: the app's pod mounts webSearchKeySecret through it"},
		{"the Secret Manager add-on off and a web search with no key", func(a *gcp.DispatchArgs) {
			a.WebSearchKind = pulumi.StringRef("model")
		}, addOnOff, ""},
		{"the Secret Manager add-on off, azureEmbedKeySecret and legionStateTokens", func(a *gcp.DispatchArgs) { setAzureKey(a); setLegionStateToken(a) }, addOnOff,
			refused + "has the Secret Manager add-on off: the app's pod mounts azureEmbedKeySecret and legionStateTokens through it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchServiceIdentityArgs()
			args.ExistingCluster = exampleExistingCluster()
			row.set(args)
			m := existingClusterMocks(row.answer)
			err := runDispatchOnMocks(t, m, "example-dispatch", args, newGCPProvider, newRandomProvider, newTailscaleProvider)
			if row.want == "" {
				require.NoError(t, err)
				kubeconfig := unwrappedProperty(m.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["kubeconfig"])
				require.True(t, kubeconfig.IsString(), "the kubeconfig is a known string, not %s", kubeconfig.TypeString())
				require.Equal(t, existingClusterKubeconfig(), kubeconfig.StringValue())
				require.Empty(t, registrationsOf(m, secretProviderClassType), "no pod mounts anything through the Secret Manager add-on")
				return
			}
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, "existingCluster")
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"the program's own three providers registered and nothing of the component's")
		})
	}
}

func setLegionStateToken(a *gcp.DispatchArgs) {
	a.LegionStateTokens = []gcp.DispatchLegionStateTokenArgs{legionStateToken("LEGION", "http://legion-legion.legion.svc:13370")}
}

func TestDispatchRefusesAnExistingClusterOnAnotherNetwork(t *testing.T) {
	t.Parallel()
	m := existingClusterMocks(func(c resource.PropertyMap) error {
		c["network"] = resource.NewProperty("projects/example-project/global/networks/example-other-network")
		return nil
	})
	err := runExistingClusterOnMocks(t, m)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: existingCluster: cluster example-existing in us-central1 "+
		"runs on network example-other-network, not on the component's own network example-dispatch-network: "+
		"the Cloud SQL proxy reaches the instance's private address on the component's network")
}
