package gcp_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration/fake"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

var clusteredResolvedSeedInputs = []string{"kubeconfig", "tailnetAuthKey"}

func constructClustered(t *testing.T, inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	resp, err := pulumitest.Construct(t, m, clusteredHubType, "example-clustered-hub", inputs, dryRun, nil)
	return m, resp, err
}

// A Pulumi CLI that cannot say its version is older than the first one that the hub takes. Some of those run no hook
// that a transform sets, so the hub refuses them all, and before it registers anything.
func TestConstructRefusesAPulumiCLIThatCannotSayItsVersion(t *testing.T) {
	t.Parallel()
	m, inputs := newMocks(), clusteredPlainInputs()
	for _, name := range clusteredResolvedSeedInputs {
		inputs[name] = property.New("example")
	}
	_, err := pulumitest.ConstructOn(t, fake.NewEngineServer(), fake.NewResourceMonitorServer(m), clusteredHubType, "example-clustered-hub", inputs, false, nil)
	require.ErrorContains(t, err, "needs version 3.217.0 or later of the Pulumi CLI")
	require.Empty(t, m.Types())
}

func stringArray(values ...string) property.Value {
	array := make([]property.Value, len(values))
	for i, v := range values {
		array[i] = property.New(v)
	}
	return property.New(property.NewArray(array))
}

func clusteredPlainInputs() map[string]property.Value {
	return map[string]property.Value{
		"namespace":          property.New("envoy"),
		"name":               property.New("envoy-nats"),
		"serviceName":        property.New("example-nats"),
		"natsImage":          property.New(natsImage),
		"reloaderImage":      property.New(reloaderImage),
		"exporterImage":      property.New(exporterImage),
		"clientNamespaces":   stringArray("envoy", "dispatch"),
		"users":              plainInputs()["users"],
		"protectedConsumers": plainInputs()["protectedConsumers"],
		"sessionUser":        plainInputs()["sessionUser"],
		"tailnet": property.New(property.NewMap(map[string]property.Value{
			"serviceName":    property.New("envoy-hub"),
			"tailnetDnsName": property.New("example-tailnet.ts.net"),
			"tags":           stringArray("tag:envoy-hub-host"),
			"tailscaleImage": property.New(tailscaleImage),
			"listener": property.New(property.NewMap(map[string]property.Value{
				"image":          property.New(listenerImage),
				"nkey":           property.New(keyListener),
				"seedSecretName": property.New("envoy-hub-listener-seed"),
				"seedSecretKey":  property.New("seed"),
			})),
		})),
	}
}

func requireClusteredOutputs(t *testing.T, resp p.ConstructResponse, tailnet bool) {
	t.Helper()
	want := map[string]string{
		"serviceUrl":        "nats://example-nats.envoy.svc.cluster.local:4222",
		"statefulSetName":   "envoy-nats",
		"accounts":          "none",
		"fileConfigMapName": "envoy-nats-config",
	}
	if tailnet {
		want["tailnetNatsUrl"] = "nats://envoy-hub.example-tailnet.ts.net:4222"
		want["tailnetEnvoyUrl"] = "http://envoy-hub.example-tailnet.ts.net:9020"
	}
	for key, value := range want {
		got, ok := resp.State.GetOk(key)
		require.True(t, ok, "the hub's state holds %s", key)
		require.False(t, got.IsComputed(), "%s is known: it comes from plain inputs alone", key)
		require.False(t, got.Secret(), "%s is no secret", key)
		require.Equal(t, value, got.AsString(), key)
	}
	if !tailnet {
		for _, key := range []string{"tailnetNatsUrl", "tailnetEnvoyUrl"} {
			got, ok := resp.State.GetOk(key)
			require.True(t, !ok || got.IsNull(), "%s is unset without tailnet, not %v", key, got)
		}
	}
	selector, ok := resp.State.GetOk("podSelector")
	require.True(t, ok, "the hub's state holds podSelector")
	require.False(t, selector.IsComputed())
	labels := map[string]string{}
	for key, value := range selector.AsMap().All {
		labels[key] = value.AsString()
	}
	require.Equal(t, map[string]string{
		"app.kubernetes.io/name": "nats", "app.kubernetes.io/instance": "envoy-nats", "app.kubernetes.io/component": "nats",
	}, labels)
}

// If this test fails because it is brittle, delete it.
func TestConstructTakesTheKubeconfigAndAuthKeyFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true).WithDependencies([]resource.URN{upstream})
	m, resp, err := constructClustered(t, inputs, false)
	require.NoError(t, err)
	require.ElementsMatch(t, clusteredHubTypes, m.Types())
	value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, "envoy-nats-kubernetes").Inputs["kubeconfig"])
	require.True(t, secret, "the kubeconfig reaches the hub's provider as a secret")
	require.Equal(t, kubeconfig, value.StringValue())
	requireClusteredOutputs(t, resp, true)
}

func TestConstructGivesTheHubsProviderACallersKubeconfigAsASecret(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		value property.Value
		want  string
	}{
		{"a plain kubeconfig holding a token", property.New(tokenKubeconfig).WithDependencies([]resource.URN{upstream}), tokenKubeconfig},
		{"a plain kubeconfig holding a client key", property.New(clientKeyKubeconfig), clientKeyKubeconfig},
		{"a kubeconfig the caller marks secret", property.New(tokenKubeconfig).WithSecret(true).WithDependencies([]resource.URN{upstream}), tokenKubeconfig},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := clusteredPlainInputs()
			inputs["kubeconfig"] = row.value
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			m, _, err := constructClustered(t, inputs, false)
			require.NoError(t, err)
			value, secret := hubProviderKubeconfig(t, m)
			require.True(t, secret, "the caller's kubeconfig reaches the hub's provider as a secret")
			require.Equal(t, row.want, value)
		})
	}
}

func gkeClusterInput(endpoint, ca, name property.Value) property.Value {
	return property.New(property.NewMap(map[string]property.Value{"endpoint": endpoint, "clusterCaCertificate": ca, "name": name}))
}

func TestConstructRendersAPlainKubeconfigFromGkeCluster(t *testing.T) {
	t.Parallel()
	ca := pemBase64(newGkeCA(t).cert)
	deps := []resource.URN{upstream}
	for _, row := range []struct {
		name  string
		input property.Value
	}{
		{"plain values", gkeClusterInput(property.New(exampleGkeEndpoint), property.New(ca), property.New(exampleGkeName))},
		{"a secret CA certificate from another resource", gkeClusterInput(property.New(exampleGkeEndpoint).WithDependencies(deps),
			property.New(ca).WithSecret(true).WithDependencies(deps), property.New(exampleGkeName).WithDependencies(deps))},
		{"every value secret", gkeClusterInput(property.New(exampleGkeEndpoint).WithSecret(true), property.New(ca).WithSecret(true), property.New(exampleGkeName).WithSecret(true))},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := clusteredPlainInputs()
			inputs["gkeCluster"] = row.input
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			m, resp, err := constructClustered(t, inputs, false)
			require.NoError(t, err)
			require.ElementsMatch(t, clusteredHubTypes, m.Types())
			value, secret := hubProviderKubeconfig(t, m)
			require.False(t, secret, "the kubeconfig the hub renders from gkeCluster reaches its provider plain")
			require.Equal(t, gcp.DispatchKubeconfig(exampleGkeEndpoint, ca, exampleGkeName), value)
			requireClusteredOutputs(t, resp, true)
		})
	}
}

func TestConstructTakesUnknownGkeClusterDataUnderPreview(t *testing.T) {
	t.Parallel()
	unknown := property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	inputs := clusteredPlainInputs()
	inputs["gkeCluster"] = gkeClusterInput(unknown, unknown.WithSecret(true), unknown)
	inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	_, resp, err := constructClustered(t, inputs, true)
	require.NoError(t, err)
	requireClusteredOutputs(t, resp, true)
}

func TestConstructRefusesGkeClusterDataBeforeItRendersAKubeconfig(t *testing.T) {
	t.Parallel()
	for _, row := range gkeClusterSeedRefusals(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := clusteredPlainInputs()
			inputs["gkeCluster"] = gkeClusterInput(property.New(row.endpoint),
				property.New(row.ca).WithSecret(true).WithDependencies([]resource.URN{upstream}), property.New(row.cluster))
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			m, _, err := constructClustered(t, inputs, false)
			requireGkeClusterRefusal(t, m, err, row)
		})
	}
}

func TestConstructTakesGkeClusterAsAnOutputForEachFieldAndNotAsOneOutput(t *testing.T) {
	t.Parallel()
	deps := []resource.URN{upstream}
	ca := pemBase64(newGkeCA(t).cert)
	fields := func(wrap func(property.Value) property.Value) property.Value {
		return gkeClusterInput(wrap(property.New(exampleGkeEndpoint)), wrap(property.New(ca)), wrap(property.New(exampleGkeName)))
	}
	plain := func(v property.Value) property.Value { return v }
	fromUpstream := func(v property.Value) property.Value { return v.WithDependencies(deps) }
	const refused = "expected destination type to implement pulumi.Input"
	for _, row := range []struct {
		name, input string
		value       property.Value
		want        string
	}{
		{"an output for each field", "gkeCluster", fields(fromUpstream), ""},
		{"one output of another resource", "gkeCluster", fields(plain).WithDependencies(deps), refused},
		{"one secret output", "gkeCluster", fields(plain).WithSecret(true), refused},
		{"tailnet as one output of another resource", "tailnet", clusteredPlainInputs()["tailnet"].WithDependencies(deps), refused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := clusteredPlainInputs()
			inputs["gkeCluster"] = fields(plain)
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			inputs[row.input] = row.value
			m, _, err := constructClustered(t, inputs, false)
			if row.want == "" {
				require.NoError(t, err)
				require.ElementsMatch(t, clusteredHubTypes, m.Types())
				return
			}
			require.ErrorContains(t, err, row.want)
			require.NotContains(t, m.Types(), kubernetesProviderType, "the hub builds no provider")
		})
	}
}

func TestConstructRefusesBothOrNeitherOfKubeconfigAndGkeCluster(t *testing.T) {
	t.Parallel()
	gke := gkeClusterInput(property.New(exampleGkeEndpoint), property.New(pemBase64(newGkeCA(t).cert)), property.New(exampleGkeName))
	for _, row := range []struct {
		name string
		edit func(map[string]property.Value)
		want string
	}{
		{"both", func(inputs map[string]property.Value) {
			inputs["kubeconfig"] = property.New(tokenKubeconfig).WithSecret(true)
			inputs["gkeCluster"] = gke
		}, "kubeconfig and gkeCluster are both set"},
		{"neither", func(map[string]property.Value) {}, "kubeconfig or gkeCluster is required"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := clusteredPlainInputs()
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			row.edit(inputs)
			m, _, err := constructClustered(t, inputs, false)
			require.ErrorContains(t, err, clusteredHubType+" example-clustered-hub: "+row.want)
			require.NotContains(t, err.Error(), "explicit-kube-token")
			require.Empty(t, m.Types())
		})
	}
}

func TestConstructTakesClusteredHubWebsocketInputs(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	delete(inputs, "tailnet")
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	inputs["authCallout"] = property.New(property.NewMap(map[string]property.Value{
		"issuer": property.New(calloutIssuer), "xkey": property.New(calloutXKey), "serviceUser": property.New("example-host-a"),
	}))
	inputs["websocket"] = property.New(property.NewMap(map[string]property.Value{
		"hostname": property.New("nats.internal.example"), "tlsSecretName": property.New("nats-websocket-tls"),
	}))
	m, resp, err := constructClustered(t, inputs, false)
	require.NoError(t, err)
	requireClusteredOutputs(t, resp, false)
	config := chartValues(t, m)["config"].(map[string]any)
	ws := config["websocket"].(map[string]any)
	require.Equal(t, "nats-websocket-tls", ws["tls"].(map[string]any)["secretName"])
	require.Equal(t, "nats.internal.example:443", ws["merge"].(map[string]any)["advertise"])
}

func TestConstructTakesAClusteredHubTailnetIdentity(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	inputs["tailnetIdentity"] = property.New(property.NewMap(map[string]property.Value{
		"clientId":             property.New(clusteredTailnetClientID),
		"audience":             property.New(clusteredTailnetAudience),
		"googleServiceAccount": property.New(clusteredTailnetGoogleAccount),
	}))
	m, resp, err := constructClustered(t, inputs, false)
	require.NoError(t, err)
	require.NotContains(t, m.Types(), kubeSecretType)
	template := deploymentPodTemplate(t, m, clusteredTailnetName)
	env := containerEnv(t, podContainer(t, template, "tailscale"))
	require.Equal(t, clusteredTailnetClientID+"?ephemeral=true&preauthorized=true", env["TS_CLIENT_ID"])
	require.Equal(t, clusteredTailnetAudience, env["TS_AUDIENCE"])
	require.NotContains(t, env, "TS_AUTHKEY")
	requireClusteredOutputs(t, resp, true)
}

func TestConstructTakesAnUnknownKubeconfigAndAuthKeyUnderPreview(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(property.Computed).WithSecret(true).WithDependencies([]resource.URN{upstream})
	inputs["tailnetAuthKey"] = property.New(property.Computed).WithSecret(true).WithDependencies([]resource.URN{upstream})
	_, resp, err := constructClustered(t, inputs, true)
	require.NoError(t, err)
	requireClusteredOutputs(t, resp, true)
}

func TestConstructTakesAHubWithoutTailnet(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	delete(inputs, "tailnet")
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true).WithDependencies([]resource.URN{upstream})
	_, resp, err := constructClustered(t, inputs, false)
	require.NoError(t, err)
	requireClusteredOutputs(t, resp, false)

	inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	m, _, err := constructClustered(t, inputs, false)
	require.ErrorContains(t, err, "envoy-infra:gcp:ClusteredNatsHub example-clustered-hub: tailnetAuthKey is given without tailnet")
	require.Empty(t, m.Types())
}

func TestConstructRefusesAClusteredHubPlainFieldFromAnotherResource(t *testing.T) {
	t.Parallel()
	for input, value := range map[string]property.Value{
		"name":         property.New("envoy-nats"),
		"natsReplicas": property.New(3.0),
		"natsMemory":   property.New("4Gi"),
	} {
		t.Run(input, func(t *testing.T) {
			inputs := clusteredPlainInputs()
			inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			inputs[input] = value.WithDependencies([]resource.URN{upstream})
			m, _, err := constructClustered(t, inputs, false)
			require.ErrorContains(t, err, input)
			require.Empty(t, m.Types())
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestConstructRefusesAFractionalTailnetReplicaCount(t *testing.T) {
	t.Parallel()
	for value, want := range map[float64]string{2.5: "tailnet.replicas 2.5 must be a whole number", 3.0: ""} {
		inputs := clusteredPlainInputs()
		inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
		inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
		inputs["tailnet"] = property.New(inputs["tailnet"].AsMap().Set("replicas", property.New(value)))
		m, _, err := constructClustered(t, inputs, false)
		if want == "" {
			require.NoError(t, err)
			continue
		}
		require.EqualError(t, err, clusteredHubType+" example-clustered-hub: "+want)
		require.Empty(t, m.Types())
	}
}

func TestClusteredNatsHubRefusesABlankOrSeededSecretOnceItResolves(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, input := range clusteredResolvedSeedInputs {
		for _, row := range []struct{ name, value, want string }{
			{"empty", "", input + " is blank, which no credential is"},
			{"whitespace only", " \n\t", input + " is blank, which no credential is"},
			{"a seed", seed, input + " holds an nkey seed (not echoed)"},
			{"a lowercase seed", strings.ToLower(seed), input + " holds an nkey seed (not echoed)"},
			{"a seed split by hyphens", splitSeed(seed, "-"), input + " holds an nkey seed (not echoed)"},
		} {
			t.Run(input+", "+row.name, func(t *testing.T) {
				m := newMocks()
				var awaited error
				require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
					_, awaited = internals.UnsafeAwaitOutput(t.Context(), gcp.RefuseClusteredHubSecret(pulumi.String(row.value), "example-clustered-hub", input))
					return nil
				}))
				require.EqualError(t, awaited, "envoy-infra:gcp:ClusteredNatsHub example-clustered-hub: "+row.want)
				require.NotContains(t, strings.ToUpper(awaited.Error()), seed)
				requireInputError(t, awaited, input)
			})
		}
		t.Run(input+", a usable value", func(t *testing.T) {
			m := newMocks()
			require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
				out, err := internals.UnsafeAwaitOutput(t.Context(), gcp.RefuseClusteredHubSecret(pulumi.String(authKey), "example-clustered-hub", input))
				require.NoError(t, err)
				require.True(t, out.Secret, "the value stays secret")
				require.Equal(t, authKey, out.Value)
				return nil
			}))
		})
	}
}

func TestConstructRefusesABlankOrSeededKubeconfig(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct{ name, value, want string }{
		{"blank", " \n\t", "kubeconfig is blank, which no credential is"},
		{"a seed inside it", kubeconfig + "# " + strings.ToLower(seed) + "\n", "kubeconfig holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := clusteredPlainInputs()
			inputs["kubeconfig"] = property.New(row.value).WithSecret(true).WithDependencies([]resource.URN{upstream})
			inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
			m, _, err := constructClustered(t, inputs, false)
			require.ErrorContains(t, err, clusteredHubType+" example-clustered-hub: "+row.want)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.NotContains(t, m.Types(), kubernetesProviderType, "no provider is built from it")
			for _, r := range m.Registrations() {
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
				}
			}
		})
	}
}
