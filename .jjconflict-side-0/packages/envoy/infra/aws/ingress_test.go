package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func ingressRun(t *testing.T, component string, named, suppliedGroup, sources bool) (map[string]pulumitest.Registration, error) {
	t.Helper()
	clients := []envoyaws.TaskClientArgs{{Key: "client-a", SecurityGroupId: pulumi.String("sg-client-a")}, {Key: "client-b", SecurityGroupId: pulumi.String("sg-client-b")}}
	cidrs := []string{"192.0.2.0/24", "198.51.100.0/24"}
	if component == "nats" {
		args := minimalNatsArgs()
		if named {
			args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), []pulumi.StringInput{pulumi.String("subnet-a")}
		}
		if suppliedGroup {
			args.SecurityGroupId = pulumi.String("sg-existing")
		}
		if sources {
			args.Clients, args.IngressCidrBlocks = clients, cidrs
		}
		m, _, err := run(t, args, true)
		if err != nil {
			return nil, err
		}
		return childrenOf(t, m), nil
	}
	args := minimalListenerArgs()
	args.ApiTokenSecretArn, args.ApiTokenSecretVersionId = pulumi.String("secret-example"), pulumi.String("version-example")
	if named {
		args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), []pulumi.StringInput{pulumi.String("subnet-a")}
	}
	if suppliedGroup {
		args.SecurityGroupId = pulumi.String("sg-existing")
	}
	if sources {
		args.Clients, args.IngressCidrBlocks = clients, cidrs
	}
	m, _, err := runListener(t, args, true)
	if err != nil {
		return nil, err
	}
	return childrenOf(t, m), nil
}

func ingressSources(t *testing.T, children map[string]pulumitest.Registration, port float64) ([]string, []string) {
	t.Helper()
	var groups, cidrs []string
	service := "example-nats-service"
	if port == 9020 {
		service = "example-listener-service"
	}
	group := inputsOf(t, children, service)["networkConfiguration"].(map[string]any)["securityGroups"].([]any)[0]
	for _, r := range children {
		if r.Type == "aws:ec2/securityGroup:SecurityGroup" && r.Name+"-id" == group {
			require.NotContains(t, r.Inputs.Mappable(), "ingress", "task group has no inline ingress")
		}
	}
	for _, r := range children {
		if r.Type != ruleType {
			continue
		}
		v := r.Inputs.Mappable()
		if v["type"] != "ingress" || v["securityGroupId"] != group {
			continue
		}
		require.Equal(t, "tcp", v["protocol"])
		require.Equal(t, port, v["fromPort"])
		require.Equal(t, port, v["toPort"])
		require.Empty(t, v["ipv6CidrBlocks"])
		require.Empty(t, v["prefixListIds"])
		if group, ok := v["sourceSecurityGroupId"].(string); ok {
			groups = append(groups, group)
		}
		for _, cidr := range anySlice(v["cidrBlocks"]) {
			cidrs = append(cidrs, cidr.(string))
		}
	}
	return groups, cidrs
}

func TestIngressInAGivenNetworkAdmitsOnlyNamedClients(t *testing.T) {
	for _, row := range []struct {
		name string
		port float64
	}{{"nats", 4222}, {"listener", 9020}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := ingressRun(t, row.name, true, false, true)
			require.NoError(t, err)
			groups, cidrs := ingressSources(t, children, row.port)
			require.ElementsMatch(t, []string{"sg-client-a", "sg-client-b"}, groups)
			require.ElementsMatch(t, []string{"192.0.2.0/24", "198.51.100.0/24"}, cidrs)
		})
	}
}

func TestIngressRefusesAGivenNetworkWithNoClients(t *testing.T) {
	for _, component := range []string{"nats", "listener"} {
		t.Run(component, func(t *testing.T) {
			_, err := ingressRun(t, component, true, false, false)
			requireInputError(t, err, "clients")
			require.ErrorContains(t, err, "ingressCidrBlocks")
		})
	}
}

func TestIngressInAMadeNetworkKeepsTheVpcCidr(t *testing.T) {
	for _, row := range []struct {
		name string
		port float64
	}{{"nats", 4222}, {"listener", 9020}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := ingressRun(t, row.name, false, false, true)
			require.NoError(t, err)
			groups, cidrs := ingressSources(t, children, row.port)
			require.ElementsMatch(t, []string{"sg-client-a", "sg-client-b"}, groups)
			require.ElementsMatch(t, []string{"10.0.0.0/16", "192.0.2.0/24", "198.51.100.0/24"}, cidrs)
		})
	}
}

func TestIngressOnANamedGroupMakesNoRules(t *testing.T) {
	for _, row := range []struct {
		name string
		port float64
	}{{"nats", 4222}, {"listener", 9020}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := ingressRun(t, row.name, true, true, false)
			require.NoError(t, err)
			groups, cidrs := ingressSources(t, children, row.port)
			require.Empty(t, groups)
			require.Empty(t, cidrs)
		})
	}
}

func TestIngressRefusesSourcesBesideNamedGroup(t *testing.T) {
	for _, component := range []string{"nats", "listener"} {
		for _, input := range []string{"clients", "ingressCidrBlocks", "ingressFromVpcCidr"} {
			t.Run(component+"/"+input, func(t *testing.T) {
				clients := []envoyaws.TaskClientArgs{{Key: "caller", SecurityGroupId: pulumi.String("sg-caller")}}
				if component == "nats" {
					args := exampleArgs()
					switch input {
					case "clients":
						args.Clients = clients
					case "ingressCidrBlocks":
						args.IngressCidrBlocks = []string{"192.0.2.0/24"}
					case "ingressFromVpcCidr":
						args.IngressFromVpcCidr = true
					}
					err := args.Validate()
					requireInputError(t, err, input)
					require.ErrorContains(t, err, "securityGroupId")
				} else {
					args := exampleListenerArgs()
					switch input {
					case "clients":
						args.Clients = clients
					case "ingressCidrBlocks":
						args.IngressCidrBlocks = []string{"192.0.2.0/24"}
					case "ingressFromVpcCidr":
						args.IngressFromVpcCidr = true
					}
					err := args.Validate()
					requireInputError(t, err, input)
					require.ErrorContains(t, err, "securityGroupId")
				}
			})
		}
	}
}

func TestIngressSourcesKeepIndependentDependencies(t *testing.T) {
	m := newMocks()
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		provider, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		vpc, err := ec2.NewVpc(ctx, "upstream-vpc", &ec2.VpcArgs{CidrBlock: pulumi.String("10.9.0.0/16")}, pulumi.Provider(provider))
		if err != nil {
			return err
		}
		group, err := ec2.NewSecurityGroup(ctx, "upstream-client", &ec2.SecurityGroupArgs{VpcId: vpc.ID()}, pulumi.Provider(provider))
		if err != nil {
			return err
		}
		args := minimalNatsArgs()
		args.VpcId, args.SubnetIds = vpc.ID(), []pulumi.StringInput{pulumi.String("subnet-a")}
		args.Clients = []envoyaws.TaskClientArgs{{Key: "upstream", SecurityGroupId: group.ID()}, {Key: "literal", SecurityGroupId: pulumi.String("sg-literal")}}
		args.IngressCidrBlocks = []string{"192.0.2.0/24"}
		args.IngressFromVpcCidr = true
		_, err = envoyaws.NewNatsService(ctx, "example-nats", args, pulumi.Providers(provider))
		return err
	}))
	children := childrenOf(t, m)
	upstream := "urn:pulumi:s::p::aws:ec2/securityGroup:SecurityGroup::upstream-client"
	first := children["example-nats-sg-ingress-client-upstream"]
	second := children["example-nats-sg-ingress-client-literal"]
	cidr := children["example-nats-sg-ingress-cidr-192-0-2-0-24"]
	require.Contains(t, first.RPC.GetPropertyDependencies()["sourceSecurityGroupId"].GetUrns(), upstream)
	require.NotContains(t, second.RPC.GetPropertyDependencies()["sourceSecurityGroupId"].GetUrns(), upstream)
	require.NotContains(t, cidr.RPC.GetPropertyDependencies()["cidrBlocks"].GetUrns(),
		"urn:pulumi:s::p::aws:ec2/vpc:Vpc::upstream-vpc")
}

func TestIngressPreviewKeepsKnownClientWhenAnotherIsUnknown(t *testing.T) {
	args := minimalNatsArgs()
	args.Clients = []envoyaws.TaskClientArgs{{Key: "unknown", SecurityGroupId: pulumi.String("sg-unknown")}, {Key: "known", SecurityGroupId: pulumi.String("sg-known")}}
	values := inputs(t, args, func(value string) property.Value {
		if value == "sg-unknown" {
			return unknownFromUpstream(value)
		}
		return property.New(value)
	})
	m, _, err := construct(t, natsServiceType, "example-nats", values, true)
	require.NoError(t, err)
	children := childrenOf(t, m)
	unknown := children["example-nats-sg-ingress-client-unknown"]
	known := children["example-nats-sg-ingress-client-known"]
	require.True(t, unknown.Inputs["sourceSecurityGroupId"].ContainsUnknowns())
	require.Equal(t, "sg-known", known.Inputs["sourceSecurityGroupId"].StringValue())
	require.NotContains(t, known.RPC.GetPropertyDependencies()["sourceSecurityGroupId"].GetUrns(), string(upstream))
}

func TestIngressRulesAreNamedBySource(t *testing.T) {
	for _, component := range []string{"nats", "listener"} {
		t.Run(component, func(t *testing.T) {
			children, err := ingressRun(t, component, false, false, true)
			require.NoError(t, err)
			prefix, port := "example-nats-sg-ingress-", "4222"
			if component == "listener" {
				prefix, port = "example-listener-sg-ingress-", "9020"
			}
			for _, suffix := range []string{port, "client-client-a", "client-client-b", "cidr-192-0-2-0-24", "cidr-198-51-100-0-24"} {
				require.Contains(t, children, prefix+suffix)
			}
			require.Equal(t, "sg-client-a", inputsOf(t, children, prefix+"client-client-a")["sourceSecurityGroupId"])
			require.Equal(t, "sg-client-b", inputsOf(t, children, prefix+"client-client-b")["sourceSecurityGroupId"])
			require.Equal(t, []any{"192.0.2.0/24"}, inputsOf(t, children, prefix+"cidr-192-0-2-0-24")["cidrBlocks"])
			require.Equal(t, []any{"198.51.100.0/24"}, inputsOf(t, children, prefix+"cidr-198-51-100-0-24")["cidrBlocks"])
			baseline := children
			changed := func(clients []envoyaws.TaskClientArgs, blocks []string) map[string]pulumitest.Registration {
				if component == "nats" {
					args := minimalNatsArgs()
					args.Clients, args.IngressCidrBlocks = clients, blocks
					_, got := runNats(t, args)
					return got
				}
				args := minimalListenerArgs()
				args.Clients, args.IngressCidrBlocks = clients, blocks
				return runListenerWithRandom(t, args)
			}
			clients := []envoyaws.TaskClientArgs{{Key: "client-b", SecurityGroupId: pulumi.String("sg-client-b")}, {Key: "client-a", SecurityGroupId: pulumi.String("sg-client-a")}}
			reordered := changed(clients, []string{"198.51.100.0/24", "192.0.2.0/24"})
			removed := changed(clients[1:], []string{"192.0.2.0/24"})
			for _, suffix := range []string{"client-client-a", "cidr-192-0-2-0-24"} {
				require.Equal(t, inputsOf(t, baseline, prefix+suffix), inputsOf(t, reordered, prefix+suffix))
				require.Equal(t, inputsOf(t, baseline, prefix+suffix), inputsOf(t, removed, prefix+suffix))
				require.False(t, removed[prefix+suffix].RPC.GetDeleteBeforeReplace())
			}
			require.NotContains(t, removed, prefix+"client-client-b")
			require.NotContains(t, removed, prefix+"cidr-198-51-100-0-24")
			// A key equal to the service port is distinct from the VPC CIDR rule.
			if component == "nats" {
				args := minimalNatsArgs()
				args.Clients = []envoyaws.TaskClientArgs{{Key: port, SecurityGroupId: pulumi.String("sg-client")}}
				_, children = runNats(t, args)
			} else {
				args := minimalListenerArgs()
				args.Clients = []envoyaws.TaskClientArgs{{Key: port, SecurityGroupId: pulumi.String("sg-client")}}
				children = runListenerWithRandom(t, args)
			}
			require.Contains(t, children, prefix+port)
			require.Contains(t, children, prefix+"client-"+port)
		})
	}
}

func TestIngressRefusesInvalidSources(t *testing.T) {
	for _, component := range []string{"nats", "listener"} {
		for _, invalid := range []string{"duplicate-key", "invalid-key", "missing-group", "invalid-cidr", "duplicate-cidr", "noncanonical-cidr", "ipv6-cidr"} {
			t.Run(component+"/"+invalid, func(t *testing.T) {
				clients := []envoyaws.TaskClientArgs{{Key: "valid", SecurityGroupId: pulumi.String("sg-a")}}
				var blocks []string
				switch invalid {
				case "duplicate-key":
					clients = append(clients, clients[0])
				case "invalid-key":
					clients[0].Key = "Bad Key"
				case "missing-group":
					clients[0].SecurityGroupId = nil
				case "invalid-cidr":
					blocks = []string{"not-a-cidr"}
				case "duplicate-cidr":
					blocks = []string{"192.0.2.0/24", "192.0.2.0/24"}
				case "noncanonical-cidr":
					blocks = []string{"192.0.2.1/24"}
				case "ipv6-cidr":
					blocks = []string{"2001:db8::/32"}
				}
				if component == "nats" {
					args := minimalNatsArgs()
					args.Clients, args.IngressCidrBlocks = clients, blocks
					_, _, err := run(t, args, true)
					require.Error(t, err)
				} else {
					args := minimalListenerArgs()
					args.Clients, args.IngressCidrBlocks = clients, blocks
					require.Error(t, args.Validate())
				}
			})
		}
	}
}

func TestIngressRefusesNonNetworkAddressWithCanonicalSpelling(t *testing.T) {
	args := minimalNatsArgs()
	args.IngressCidrBlocks = []string{"192.0.2.1/24"}
	_, _, err := run(t, args, true)
	requireInputError(t, err, "ingressCidrBlocks")
	require.ErrorContains(t, err, "192.0.2.0/24")
}

func TestIngressRefusesDuplicateLiteralSources(t *testing.T) {
	for _, scenario := range []string{"duplicate-clients", "made-vpc-cidr"} {
		t.Run(scenario, func(t *testing.T) {
			args := minimalNatsArgs()
			if scenario == "duplicate-clients" {
				args.Clients = []envoyaws.TaskClientArgs{{Key: "one", SecurityGroupId: pulumi.String("sg-same")}, {Key: "two", SecurityGroupId: pulumi.String("sg-same")}}
			} else {
				args.IngressCidrBlocks = []string{"10.0.0.0/16"}
			}
			_, _, err := run(t, args, true)
			require.ErrorContains(t, err, "duplicates")
		})
	}
}

// AWS checks duplicate values that the component cannot know before outputs resolve.
func TestIngressLeavesResolvedDuplicatesForAWS(t *testing.T) {
	t.Run("clients", func(t *testing.T) {
		args := minimalNatsArgs()
		args.Clients = []envoyaws.TaskClientArgs{{Key: "one", SecurityGroupId: pulumi.String("sg-same").ToStringOutput()}, {Key: "two", SecurityGroupId: pulumi.String("sg-same").ToStringOutput()}}
		_, children := runNats(t, args)
		for _, key := range []string{"one", "two"} {
			require.Equal(t, "sg-same", inputsOf(t, children, "example-nats-sg-ingress-client-"+key)["sourceSecurityGroupId"])
		}
	})
	t.Run("vpc-cidr", func(t *testing.T) {
		args := minimalNatsArgs()
		args.VpcId = pulumi.String("vpc-example")
		args.SubnetIds = []pulumi.StringInput{pulumi.String("subnet-a")}
		args.IngressFromVpcCidr = true
		args.IngressCidrBlocks = []string{namedVpcCidr}
		_, children := runNats(t, args)
		for _, name := range []string{"example-nats-sg-ingress-4222", "example-nats-sg-ingress-cidr-10-9-0-0-16"} {
			require.Equal(t, []any{namedVpcCidr}, inputsOf(t, children, name)["cidrBlocks"])
		}
	})
}
