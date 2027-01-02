package gcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	fanoutType      = "envoy-infra:gcp:Fanout"
	fanoutLogURL    = "nats://example-nats.envoy.svc.cluster.local:4222"
	fanoutNativeURL = "nats://example-mailboxes.envoy.svc.cluster.local:4222"
)

func fanoutArgs() *gcp.FanoutArgs {
	return &gcp.FanoutArgs{
		Kubeconfig: pulumi.String(kubeconfig), Namespace: "envoy", Name: "example", Image: listenerImage,
		NatsUrls: pulumi.ToStringArray([]string{fanoutLogURL}), NatsAudience: clusteredNatsAudience,
	}
}

func runFanout(args *gcp.FanoutArgs) (*pulumitest.Mocks, error) {
	m := newMocks()
	return m, m.Run(func(ctx *pulumi.Context) error {
		_, err := gcp.NewFanout(ctx, "example-fanout", args)
		return err
	})
}

func TestFanoutObjectsMatchTheGolden(t *testing.T) {
	t.Parallel()
	m, err := runFanout(fanoutArgs())
	require.NoError(t, err)
	objects := map[string]any{}
	for _, r := range m.Registrations() {
		if !strings.HasPrefix(r.Type, "kubernetes:") {
			continue
		}
		require.Contains(t, r.RPC.GetProvider(), "::example-fanout-kubernetes::", "%s runs on the component's own provider", r.Type)
		require.Equal(t, "urn:pulumi:s::p::"+fanoutType+"::example-fanout", r.RPC.GetParent(), r.Type)
		objects[r.Type+" "+r.Name] = normalizedProperty(resource.NewProperty(r.Inputs))
	}
	got, err := json.MarshalIndent(objects, "", "  ")
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "fanout-objects.golden"), string(got)+"\n")
}

func TestFanoutTakesWhatTheOperatorNames(t *testing.T) {
	t.Parallel()
	args := fanoutArgs()
	args.NativeNatsUrls = pulumi.ToStringArray([]string{fanoutNativeURL})
	args.InstructionsFrom, args.QuietCopies = pulumi.StringRef("2030-01-31T09:00:00Z"), pulumi.IntRef(64)
	args.SourceCheck = true
	args.Replicas, args.Cpu, args.Memory = pulumi.IntRef(1), pulumi.StringRef("1"), pulumi.StringRef("2Gi")
	args.MetricsNamespaces = []string{"example-metrics"}
	m, err := runFanout(args)
	require.NoError(t, err)
	spec := normalizedProperty(m.Named(t, deploymentType, "example-fanout").Inputs["spec"]).(map[string]any)
	require.EqualValues(t, 1, spec["replicas"])
	container := podContainer(t, deploymentPodTemplate(t, m, "example-fanout"), "fanout")
	size := map[string]any{"cpu": "1", "memory": "2Gi"}
	require.Equal(t, map[string]any{"requests": size, "limits": size}, container["resources"])
	env := containerEnv(t, container)
	require.Equal(t, fanoutNativeURL, env["NATIVE_NATS_URLS"])
	require.Equal(t, "2030-01-31T09:00:00Z", env["ENVOY_FANOUT_INSTRUCTIONS_FROM"])
	require.Equal(t, "64", env["ENVOY_FANOUT_QUIET_COPIES"])
	require.Equal(t, "true", env["ENVOY_FANOUT_SOURCE_CHECK"])
	policy := normalizedProperty(m.Named(t, networkPolicyType, "example-fanout").Inputs["spec"]).(map[string]any)
	require.Equal(t, []any{map[string]any{
		"from":  []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "example-metrics"}}}},
		"ports": []any{map[string]any{"port": 8080.0}},
	}}, policy["ingress"], "the one way into a pod is the scrape")
}

func TestFanoutRefusesAWrongInputByItsName(t *testing.T) {
	t.Parallel()
	type A = gcp.FanoutArgs
	str := pulumi.StringRef
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name  string
		edit  func(*A)
		input string
		says  string
	}{
		{"no cluster", func(a *A) { a.Kubeconfig = nil }, "kubeconfig", "kubeconfig or gkeCluster is required: fan-out builds its own Kubernetes provider"},
		{"no servers", func(a *A) { a.NatsUrls = nil }, "natsUrls", "natsUrls is required"},
		{"a name with an uppercase letter", func(a *A) { a.Name = "Example" }, "name", `name "Example" must be a DNS-1035 label of at most 45 bytes`},
		{"a name too long for its Deployment", func(a *A) { a.Name = strings.Repeat("a", 46) }, "name", "at most 45 bytes"},
		{"no namespace", func(a *A) { a.Namespace = "" }, "namespace", `namespace "" must be a DNS label`},
		{"an image without a digest", func(a *A) { a.Image = "example.invalid/envoy:latest" }, "image", `image "example.invalid/envoy:latest" must be pinned by digest`},
		{"no audience", func(a *A) { a.NatsAudience = "" }, "natsAudience", "natsAudience is empty"},
		{"an audience with a space", func(a *A) { a.NatsAudience = "an audience" }, "natsAudience", "holds whitespace"},
		{"a cpu that is no quantity", func(a *A) { a.Cpu = str("two") }, "cpu", `cpu "two" is not a Kubernetes quantity`},
		{"more memory than the cpu may have", func(a *A) { a.Cpu, a.Memory = str("1"), str("16Gi") }, "cpu", `cpu "1" and memory "16Gi": a replica must hold between 1 and 6.5 GiB`},
		{"no replica", func(a *A) { a.Replicas = pulumi.IntRef(0) }, "replicas", "replicas 0 must be between 1 and 8"},
		{"a day without a time", func(a *A) { a.InstructionsFrom = str("2030-01-31") }, "instructionsFrom", "must be one RFC 3339 time"},
		{"no quiet copy", func(a *A) { a.QuietCopies = pulumi.IntRef(0) }, "quietCopies", "quietCopies 0 must be between 1 and"},
		{"a metrics namespace twice", func(a *A) { a.MetricsNamespaces = []string{"example", "example"} }, "metricsNamespaces", "repeats metricsNamespaces[0]"},
		{"a seed", func(a *A) { a.MetricsNamespaces = []string{strings.ToLower(seed)} }, "metricsNamespaces", "metricsNamespaces[0] holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := fanoutArgs()
			row.edit(args)
			m, err := runFanout(args)
			require.ErrorContains(t, err, fanoutType+" example-fanout: ")
			require.ErrorContains(t, err, row.says)
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.Empty(t, m.Types(), "nothing is registered")
			requireInputError(t, gcp.ResolveFanout(args), row.input)
		})
	}
}

func TestFanoutRefusesAWrongServerBeforeItDeploys(t *testing.T) {
	t.Parallel()
	for input, edit := range map[string]func(*gcp.FanoutArgs, pulumi.StringArray){
		"natsUrls":       func(a *gcp.FanoutArgs, urls pulumi.StringArray) { a.NatsUrls = urls },
		"nativeNatsUrls": func(a *gcp.FanoutArgs, urls pulumi.StringArray) { a.NativeNatsUrls = urls },
	} {
		t.Run(input, func(t *testing.T) {
			args := fanoutArgs()
			edit(args, pulumi.ToStringArray([]string{"nats://someone:word@example.invalid:4222"}))
			m, err := runFanout(args)
			require.ErrorContains(t, err, fanoutType+" example-fanout: "+input+"[0] holds a credential (not echoed)")
			require.NotContains(t, err.Error(), "word")
			require.Empty(t, registrationsOf(m, deploymentType))
		})
	}
}

func TestConstructTakesFanoutsClusterAndServersFromAnotherResource(t *testing.T) {
	t.Parallel()
	ca := pemBase64(newGkeCA(t).cert)
	deps := []resource.URN{upstream}
	inputs := map[string]property.Value{
		"gkeCluster": gkeClusterInput(property.New(exampleGkeEndpoint).WithDependencies(deps), property.New(ca).WithSecret(true), property.New(exampleGkeName)),
		"namespace":  property.New("envoy"), "name": property.New("example"), "image": property.New(listenerImage),
		"natsUrls": stringArray(fanoutLogURL).WithDependencies(deps), "natsAudience": property.New(clusteredNatsAudience),
	}
	build := func(inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse) {
		m := newMocks()
		resp, err := pulumitest.Construct(t, m, fanoutType, "example-fanout", inputs, dryRun, nil)
		require.NoError(t, err)
		account, ok := resp.State.GetOk("serviceAccount")
		require.True(t, ok)
		require.Equal(t, "system:serviceaccount:envoy:example-fanout", account.AsString())
		return m, resp
	}
	m, _ := build(inputs, false)
	value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, "example-fanout-kubernetes").Inputs["kubeconfig"])
	require.False(t, secret)
	require.Equal(t, gcp.DispatchKubeconfig(exampleGkeEndpoint, ca, exampleGkeName), value.StringValue())
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, "example-fanout"), "fanout"))
	require.Equal(t, fanoutLogURL, env["NATS_URLS"])
	require.NotContains(t, env, "NATIVE_NATS_URLS")

	inputs["natsUrls"] = property.New(property.Computed).WithDependencies(deps)
	build(inputs, true)
}
