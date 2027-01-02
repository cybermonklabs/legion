package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	awsprovider "github.com/cybermonklabs/legion/packages/envoy/infra/aws-provider"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

func wiredMocks(t *testing.T) *pulumitest.Mocks {
	t.Helper()
	m := newBrokerMocks(t)
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		switch args.TypeToken {
		case "aws:ec2/eip:Eip":
			out["allocationId"] = resource.NewProperty(args.Name + "-allocation")
		case "aws:ec2/vpc:Vpc":
			out["cidrBlock"] = args.Inputs["cidrBlock"]
		case "aws:secretsmanager/secretVersion:SecretVersion":
			out["versionId"] = resource.NewProperty(args.Name + "-version-id")
		}
		return id, out
	}
	call := m.CallResult
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token == "aws:index/getAvailabilityZones:getAvailabilityZones" || args.Token == "aws:ec2/getVpc:getVpc" {
			return mockAnswer(args)
		}
		return call(args)
	}
	return m
}

func requireTailnetMountTargets(t *testing.T, children map[string]pulumitest.Registration, name, vpc string, subnets ...string) {
	t.Helper()
	for i, subnet := range subnets {
		target := children[name+"-tsnet-efs-mt-"+string(rune('0'+i))]
		require.Equal(t, mountTargetType, target.Type, "%s's tailnet mount target %d", name, i)
		require.Equal(t, subnet, target.Inputs["subnetId"].StringValue(), "%s's tailnet mount target %d", name, i)
	}
	require.NotContains(t, children, name+"-tsnet-efs-mt-"+string(rune('0'+len(subnets))), "one mount target per subnet")
	require.Equal(t, vpc, children[name+"-tsnet-efs-sg"].Inputs["vpcId"].StringValue())
}

func TestDispatchTailnetOnANamedNetworkMountsInEachSubnet(t *testing.T) {
	args := minimalDispatchArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), subnetList("subnet-a", "subnet-b")
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	requireTailnetMountTargets(t, children, "dispatch", "vpc-example", "subnet-a", "subnet-b")
	require.NotContains(t, children, "dispatch-vpc")
	service := children["dispatch-service"]
	require.Contains(t, strings.Join(service.RPC.GetDependencies(), " "), "dispatch-tsnet-efs-mt-1")
	require.Equal(t, 0.0, service.Inputs["deploymentMinimumHealthyPercent"].NumberValue())
}

func TestSecretsBrokerTailnetOnANamedNetworkMountsInEachSubnet(t *testing.T) {
	args := minimalBrokerArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), subnetList("subnet-a", "subnet-b")
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	requireTailnetMountTargets(t, children, "agent-secrets", "vpc-named", "subnet-a", "subnet-b")
	require.NotContains(t, children, "agent-secrets-vpc")
	require.NotContains(t, children, "agent-secrets-broker-alb", "the tailnet needs no load balancer")
	require.Contains(t, strings.Join(children["agent-secrets-broker-service"].RPC.GetDependencies(), " "), "agent-secrets-tsnet-efs-mt-1")
}

func TestTheFourComponentsShareOneNetworkFromTheirDefaults(t *testing.T) {
	m := wiredMocks(t)
	m.ProviderVersions = map[string]string{"aws": awsprovider.Read().Version}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		awsp, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("us-west-2")})
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		opts := pulumi.Providers(awsp, cmd, rnd)
		nats, err := envoyaws.NewNatsService(ctx, "envoy-nats", minimalNatsArgs(), opts)
		if err != nil {
			return err
		}
		subnets := pulumi.StringArray{nats.SubnetIds.Index(pulumi.Int(0)), nats.SubnetIds.Index(pulumi.Int(1))}
		listenerArgs := minimalListenerArgs()
		listenerArgs.NatsUrls = nats.InternalUrl.ApplyT(func(url string) []string { return []string{url} }).(pulumi.StringArrayOutput)
		listenerArgs.VpcId, listenerArgs.SubnetIds = nats.VpcId, subnets
		listenerArgs.ClusterArn = nats.ClusterArn
		listenerArgs.CloudMapNamespaceId, listenerArgs.CloudMapNamespaceName = nats.CloudMapNamespaceId, nats.CloudMapNamespaceName
		listenerArgs.NatsServiceArn = nats.ServiceArn
		listenerArgs.IngressFromVpcCidr = true
		listener, err := envoyaws.NewWebhookListener(ctx, "envoy-listener", listenerArgs, opts)
		if err != nil {
			return err
		}
		dispatch := minimalDispatchArgs()
		dispatch.NatsUrl, dispatch.EnvoyUrl, dispatch.EnvoyApiTokenSecretArn = nats.InternalUrl, listener.InternalUrl, listener.ApiTokenSecretArn
		dispatch.VpcId, dispatch.SubnetIds = nats.VpcId, subnets
		dispatch.Peers = []envoyaws.DispatchPeerArgs{
			{Key: "nats", SecurityGroupId: nats.SecurityGroupId, Port: 4222},
			{Key: "envoy-listener", SecurityGroupId: listener.SecurityGroupId, Port: 9020},
		}
		if _, err := envoyaws.NewDispatch(ctx, "dispatch", dispatch, opts); err != nil {
			return err
		}
		broker := minimalBrokerArgs()
		broker.VpcId, broker.SubnetIds = nats.VpcId, subnets
		_, err = envoyaws.NewSecretsBroker(ctx, "agent-secrets", broker, opts)
		return err
	}))

	byName := map[string]pulumitest.Registration{}
	vpcs := []string{}
	for _, r := range m.Registrations() {
		if r.RPC == nil {
			continue
		}
		byName[r.Name] = r
		if r.Type == "aws:ec2/vpc:Vpc" {
			vpcs = append(vpcs, r.Name)
		}
	}
	require.Equal(t, []string{"envoy-nats-vpc"}, vpcs, "exactly one VPC, NATS's")
	for _, name := range []string{"dispatch", "agent-secrets"} {
		requireTailnetMountTargets(t, byName, name, "envoy-nats-vpc_id", "envoy-nats-private-0_id", "envoy-nats-private-1_id")
	}
	require.Equal(t, "envoy-nats-vpc_id", byName["dispatch-task-sg"].Inputs["vpcId"].StringValue())
	for _, peer := range []struct{ key, group string }{{"nats", "envoy-nats-sg_id"}, {"envoy-listener", "envoy-listener-sg_id"}} {
		port := map[string]float64{"nats": 4222, "envoy-listener": 9020}[peer.key]
		ingress := byName["dispatch-"+peer.key+"-ingress-task"].Inputs
		require.Equal(t, "ingress", ingress["type"].StringValue())
		require.Equal(t, peer.group, ingress["securityGroupId"].StringValue(), "%s's group admits Dispatch's task", peer.key)
		require.Equal(t, "dispatch-task-sg_id", ingress["sourceSecurityGroupId"].StringValue())
		require.Equal(t, port, ingress["fromPort"].NumberValue())
		egress := byName["dispatch-task-egress-"+peer.key].Inputs
		require.Equal(t, "egress", egress["type"].StringValue())
		require.Equal(t, "dispatch-task-sg_id", egress["securityGroupId"].StringValue(), "Dispatch's task reaches %s", peer.key)
		require.Equal(t, peer.group, egress["sourceSecurityGroupId"].StringValue())
		require.Equal(t, port, egress["toPort"].NumberValue())
	}
	definitions := byName["dispatch-task"].Inputs["containerDefinitions"].StringValue()
	require.Contains(t, definitions, "nats://envoy-nats.envoy-nats.internal:4222", "Dispatch's NATS is NATS's internal URL")
	require.Contains(t, definitions, "http://envoy-listener.envoy-nats.internal:9020", "Dispatch's Envoy is the listener's internal URL")
}

func constructWithSubnets(t *testing.T, typ, name string, args any, subnets property.Value, dryRun bool) (*pulumitest.Mocks, error) {
	t.Helper()
	in := inputs(t, args, fromUpstream)
	in["subnetIds"] = subnets
	m := wiredMocks(t)
	m.Preview = dryRun
	_, err := pulumitest.Construct(t, m, typ, name, in, dryRun, map[tokens.Package]p.ProviderReference{
		"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
		"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
		"random":  {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
	})
	return m, err
}

func wholeSubnetList(secret bool) property.Value {
	return property.New(property.NewArray([]property.Value{property.New("subnet-a"), property.New("subnet-b")})).
		WithDependencies([]resource.URN{upstream}).WithSecret(secret)
}

func TestTailnetComponentsTakeAKnownSubnetListSentWhole(t *testing.T) {
	dispatch := minimalDispatchArgs()
	dispatch.VpcId = pulumi.String("vpc-example")
	broker := minimalBrokerArgs()
	broker.VpcId = pulumi.String("vpc-example")
	for _, c := range []struct {
		typ, name string
		args      any
	}{{dispatchType, "dispatch", *dispatch}, {secretsBrokerType, "agent-secrets", *broker}} {
		for _, secret := range []bool{false, true} {
			t.Run(c.typ+map[bool]string{false: "", true: "/secret"}[secret], func(t *testing.T) {
				m, err := constructWithSubnets(t, c.typ, c.name, c.args, wholeSubnetList(secret), false)
				require.NoError(t, err)
				children := map[string]pulumitest.Registration{}
				for _, r := range m.Registrations() {
					children[r.Name] = r
				}
				for i, subnet := range []string{"subnet-a", "subnet-b"} {
					target := children[c.name+"-tsnet-efs-mt-"+string(rune('0'+i))]
					got, wasSecret := pulumitest.Plain(target.Inputs["subnetId"])
					require.Equal(t, subnet, got.StringValue())
					require.Equal(t, secret, wasSecret, "the list's secret flag reaches its entries")
					require.Contains(t, target.RPC.GetPropertyDependencies()["subnetId"].GetUrns(), string(upstream))
				}
				require.NotContains(t, children, c.name+"-tsnet-efs-mt-2")
			})
		}
	}
}

func TestTailnetComponentsRefuseASubnetListNotKnownUntilTheUpdate(t *testing.T) {
	dispatch := minimalDispatchArgs()
	dispatch.VpcId = pulumi.String("vpc-example")
	broker := minimalBrokerArgs()
	broker.VpcId = pulumi.String("vpc-example")
	for _, c := range []struct {
		typ, name string
		args      any
	}{{dispatchType, "dispatch", *dispatch}, {secretsBrokerType, "agent-secrets", *broker}} {
		t.Run(c.typ, func(t *testing.T) {
			unknown := property.New(property.Computed).WithDependencies([]resource.URN{upstream})
			m, err := constructWithSubnets(t, c.typ, c.name, c.args, unknown, true)
			require.ErrorContains(t, err, c.typ+" "+c.name+": subnetIds is a list not known until the update")
			require.Empty(t, m.Types(), "nothing is registered")
		})
	}
}

func tailnetComponents(withVpc bool) []struct {
	typ, name string
	args      any
} {
	dispatch, broker := minimalDispatchArgs(), minimalBrokerArgs()
	if withVpc {
		dispatch.VpcId, broker.VpcId = pulumi.String("vpc-example"), pulumi.String("vpc-example")
	}
	return []struct {
		typ, name string
		args      any
	}{{dispatchType, "dispatch", *dispatch}, {secretsBrokerType, "agent-secrets", *broker}}
}

func TestTailnetComponentsRefuseASubnetListNamingNoSubnet(t *testing.T) {
	empty := property.New(property.NewArray(nil))
	for _, withVpc := range []bool{false, true} {
		for _, c := range tailnetComponents(withVpc) {
			for _, sent := range []struct {
				how   string
				value property.Value
			}{{"an empty list", empty}, {"an empty list sent whole", empty.WithDependencies([]resource.URN{upstream})}} {
				t.Run(c.typ+"/"+sent.how+map[bool]string{false: "", true: "/with vpcId"}[withVpc], func(t *testing.T) {
					m, err := constructWithSubnets(t, c.typ, c.name, c.args, sent.value, false)
					require.ErrorContains(t, err, c.typ+" "+c.name+": subnetIds names no subnet")
					for _, typ := range m.Types() {
						require.NotEqual(t, "aws:ec2/vpc:Vpc", typ, "no network is made")
					}
				})
			}
		}
	}
}

func TestTailnetComponentsRefuseASeededNameWithAWholeSubnetList(t *testing.T) {
	for _, c := range tailnetComponents(true) {
		for _, sent := range []struct {
			how    string
			value  property.Value
			dryRun bool
		}{
			{"known, from another resource", wholeSubnetList(false), false},
			{"not known until the update", property.New(property.Computed).WithDependencies([]resource.URN{upstream}), true},
		} {
			t.Run(c.typ+"/"+sent.how, func(t *testing.T) {
				m, err := constructWithSubnets(t, c.typ, "d"+lowerSeed, c.args, sent.value, sent.dryRun)
				require.ErrorContains(t, err, c.typ+": the component's name holds an nkey seed (not echoed)")
				require.False(t, holdsTestSeed(err.Error()), "the refusal quotes the seed: %v", err)
				require.Empty(t, m.Types(), "nothing is registered")
			})
		}
	}
}
