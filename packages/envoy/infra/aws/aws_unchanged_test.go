package aws_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	envoynats "github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/topology"
)

var updateUnchanged = flag.Bool("update", false, "rewrite testdata/aws-unchanged from the components' render")

type unchangedStack struct {
	typ, name string
	mocks     *pulumitest.Mocks
	args      any
}

func unchangedStacks(t *testing.T) map[string]unchangedStack {
	t.Helper()
	hub := func(args *envoyaws.NatsServiceArgs) unchangedStack {
		m := newMocks()
		computed := m.Computed
		m.Computed = func(a pulumi.MockResourceArgs) (string, resource.PropertyMap) {
			id, out := computed(a)
			const ecs = "arn:aws:ecs:example-region-1:" + mockAccount
			switch a.TypeToken {
			case ecsServiceType:
				id = ecs + ":service/example-cluster/" + a.Name
			case taskDefinitionType:
				out["arn"] = resource.NewProperty(ecs + ":task-definition/" + a.Name + ":1")
			}
			return id, out
		}
		return unchangedStack{natsServiceType, "example-nats", m, args}
	}
	listener := func(args *envoyaws.WebhookListenerArgs) unchangedStack {
		return unchangedStack{webhookListenerType, "example-listener", newMocks(), args}
	}
	dispatch := func(args *envoyaws.DispatchArgs) unchangedStack {
		return unchangedStack{dispatchType, "dispatch", defaultDispatchMocks(t), args}
	}
	broker := func(args *envoyaws.SecretsBrokerArgs) unchangedStack {
		return unchangedStack{secretsBrokerType, "agent-secrets", defaultBrokerMocks(t), args}
	}

	tokenHub := topologyNatsArgs(topology.MeasureStream, 200, envoyaws.NatsTopologyArgs{
		NatsAudience: "fixture-topology", TaskRoleArn: pulumi.String("arn:aws:iam::000000000000:role/example-topology"),
	})
	tokenHub.Authorization = &envoyaws.AuthorizationArgs{
		Users:               []envoyaws.UserArgs{authServiceUser()},
		Callout:             &envoynats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		StreamsOperatorMade: true,
	}
	tokenListener := exampleListenerArgs()
	tokenListener.SeedSecretArn, tokenListener.TaskRoleArn = nil, nil
	tokenListener.NatsAudience, tokenListener.AgentSecretsAwsAudience = "fixture-nats-login", "fixture-broker-api"
	tokenListener.AgentSecretsUrl, tokenListener.PublicUrl = "https://broker.example.com", "https://listener.example.com"
	bucketsListener := exampleListenerArgs()
	bucketsListener.BucketsSeedSecretArn = pulumi.String(bucketSeedArn)
	bucketsListener.NatsServiceArn, bucketsListener.NatsTaskDefinitionArn = pulumi.String(bucketNATSService), pulumi.String(bucketNATSTask)
	seededDispatch := seedDispatchArgs()
	seededDispatch.NatsSeedSecretArn = pulumi.String(dispatchNatsSecret)

	return map[string]unchangedStack{
		"nats-service":                  hub(exampleArgs()),
		"nats-service-minimal":          hub(minimalNatsArgs()),
		"nats-service-private-projects": hub(privateNatsService()),
		"nats-service-clustered":        hub(tokenHub),
		"webhook-listener":              listener(exampleListenerArgs()),
		"webhook-listener-minimal":      listener(minimalListenerArgs()),
		"webhook-listener-tokens":       listener(tokenListener),
		"webhook-listener-buckets":      listener(bucketsListener),
		"dispatch":                      dispatch(seededDispatch),
		"dispatch-minimal":              dispatch(minimalDispatchArgs()),
		"secrets-broker":                broker(brokerArgsFromValues(t)),
		"secrets-broker-minimal":        broker(minimalBrokerArgs()),
	}
}

func (s unchangedStack) render(t *testing.T) map[string]any {
	t.Helper()
	providers := map[tokens.Package]p.ProviderReference{"aws": {Urn: providerURN, ID: "example-aws-id"}}
	for _, pkg := range []tokens.Package{"command", "random"} {
		providers[pkg] = p.ProviderReference{Urn: resource.URN("urn:pulumi:s::p::pulumi:providers:" + pkg + "::example-" + pkg), ID: resource.ID("example-" + pkg + "-id")}
	}
	response, err := pulumitest.Construct(t, s.mocks, s.typ, s.name, inputs(t, s.args, fromUpstream), false, providers)
	require.NoError(t, err)
	render := map[string]any{"outputs": resource.ToResourcePropertyValue(property.New(response.State)).Mappable()}
	for _, registration := range s.mocks.Registrations() {
		request := proto.Clone(registration.RPC).(*pulumirpc.RegisterResourceRequest)
		request.Object, request.SourcePosition, request.StackTrace = nil, nil, nil
		request.Version, request.PluginDownloadURL = "", ""
		slices.Sort(request.Dependencies)
		for _, property := range request.PropertyDependencies {
			slices.Sort(property.Urns)
			request.Dependencies = slices.DeleteFunc(request.Dependencies, func(urn string) bool { return slices.Contains(property.Urns, urn) })
		}
		encoded, err := protojson.Marshal(request)
		require.NoError(t, err)
		fields := map[string]any{}
		require.NoError(t, json.Unmarshal(encoded, &fields))
		fields["inputs"] = registration.Inputs.Mappable()
		name := request.Type + " " + request.Name
		require.NotContains(t, render, name)
		render[name] = fields
	}
	return inLines(render).(map[string]any)
}

func inLines(v any) any {
	switch v := v.(type) {
	case string:
		var indented bytes.Buffer
		if strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[") {
			if json.Indent(&indented, []byte(v), "", "  ") == nil {
				v = indented.String()
			}
		}
		if strings.Contains(v, "\n") {
			return map[string]any{"lines": strings.Split(v, "\n")}
		}
		return v
	case []any:
		for i := range v {
			v[i] = inLines(v[i])
		}
		return v
	case map[string]any:
		for key := range v {
			v[key] = inLines(v[key])
		}
		return v
	}
	return v
}

func TestAWSStacksRenderAsBefore(t *testing.T) {
	for name, stack := range unchangedStacks(t) {
		t.Run(name, func(t *testing.T) {
			var encoded bytes.Buffer
			encoder := json.NewEncoder(&encoded)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			require.NoError(t, encoder.Encode(stack.render(t)))
			golden := filepath.Join("aws-unchanged", name+".golden")
			if *updateUnchanged {
				require.NoError(t, os.WriteFile(filepath.Join("testdata", golden), encoded.Bytes(), 0o644))
				return
			}
			var want, got map[string]any
			require.NoError(t, json.Unmarshal([]byte(readGolden(t, golden)), &want))
			require.NoError(t, json.Unmarshal(encoded.Bytes(), &got))
			every := maps.Clone(want)
			maps.Copy(every, got)
			for _, resource := range slices.Sorted(maps.Keys(every)) {
				assert.Equal(t, want[resource], got[resource], "%s: an existing stack changes. If it should, run go test -run '^TestAWSStacksRenderAsBefore$' ./aws/ -update in packages/envoy/infra", resource)
			}
		})
	}
}
