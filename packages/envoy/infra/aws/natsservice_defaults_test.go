package aws_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// The types of what a component makes when the consumer names nothing.
const (
	vpcType                   = "aws:ec2/vpc:Vpc"
	subnetType                = "aws:ec2/subnet:Subnet"
	internetGatewayType       = "aws:ec2/internetGateway:InternetGateway"
	eipType                   = "aws:ec2/eip:Eip"
	natGatewayType            = "aws:ec2/natGateway:NatGateway"
	routeTableType            = "aws:ec2/routeTable:RouteTable"
	routeTableAssociationType = "aws:ec2/routeTableAssociation:RouteTableAssociation"
	clusterType               = "aws:ecs/cluster:Cluster"
	roleType                  = "aws:iam/role:Role"
	rolePolicyAttachmentType  = "aws:iam/rolePolicyAttachment:RolePolicyAttachment"
	namespaceType             = "aws:servicediscovery/privateDnsNamespace:PrivateDnsNamespace"
	topicType                 = "aws:sns/topic:Topic"
	secretType                = "aws:secretsmanager/secret:Secret"
	secretVersionType         = "aws:secretsmanager/secretVersion:SecretVersion"
	randomPasswordType        = "random:index/randomPassword:RandomPassword"

	ecsTaskExecutionPolicyArn = "arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"
	exampleBoundary           = "arn:aws:iam::000000000000:policy/example-boundary"
)

// ecsTasksTrust is the trust policy of every role a component makes.
const ecsTasksTrust = `{"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "ecs-tasks.amazonaws.com"}, "Action": "sts:AssumeRole"}]}`

// ecsExecPolicy is the task-role policy that opens ECS Exec channels when enabled.
const ecsExecPolicy = `{"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": ["ssmmessages:CreateControlChannel", "ssmmessages:CreateDataChannel", "ssmmessages:OpenControlChannel", "ssmmessages:OpenDataChannel"], "Resource": "*"}]}`

// minimalNatsArgs are the inputs aws:NatsService requires and nothing else.
func minimalNatsArgs() *envoyaws.NatsServiceArgs {
	full := exampleArgs()
	return &envoyaws.NatsServiceArgs{
		NatsImage:              full.NatsImage,
		TailscaleImage:         full.TailscaleImage,
		TailnetHostname:        full.TailnetHostname,
		TailnetTags:            full.TailnetTags,
		TailnetClientSecretArn: full.TailnetClientSecretArn,
	}
}

// runNats constructs example-nats from args with an aws provider and returns what the mocks saw,
// failing the test on an error.
func runNats(t *testing.T, args *envoyaws.NatsServiceArgs) (*pulumitest.Mocks, map[string]pulumitest.Registration) {
	t.Helper()
	m, _, err := run(t, args, true)
	require.NoError(t, err)
	return m, childrenOf(t, m)
}

// inputsOf returns the inputs of the child named name, failing the test when there is none.
func inputsOf(t *testing.T, children map[string]pulumitest.Registration, name string) map[string]any {
	t.Helper()
	c, ok := children[name]
	require.True(t, ok, "%s is registered", name)
	return c.Inputs.Mappable()
}

// requireRegistered requires a child of type typ named name.
func requireRegistered(t *testing.T, children map[string]pulumitest.Registration, typ, name string) {
	t.Helper()
	c, ok := children[name]
	require.True(t, ok, "%s is registered", name)
	require.Equal(t, typ, c.Type, "%s's type", name)
}

// requireNoneOf requires no child of any of types.
func requireNoneOf(t *testing.T, children map[string]pulumitest.Registration, types ...string) {
	t.Helper()
	for name, c := range children {
		require.NotContains(t, types, c.Type, "%s is registered", name)
	}
}

// requireInputError requires err to be a core.InputError refusing input.
func requireInputError(t *testing.T, err error, input string) {
	t.Helper()
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, input, refused.Input, "the refused input: %v", err)
}

// containerDefinitions returns the task definition's containers.
func containerDefinitions(t *testing.T, children map[string]pulumitest.Registration, task string) []map[string]any {
	t.Helper()
	var containers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, task)["containerDefinitions"].(string)), &containers))
	return containers
}

// requireTasksInPrivateSubnets requires the service <name>-service, and each mount target, to be in
// the private subnets the component made, with no public address.
func requireTasksInPrivateSubnets(t *testing.T, children map[string]pulumitest.Registration, name string) {
	t.Helper()
	private := []any{name + "-private-0-id", name + "-private-1-id"}
	network := inputsOf(t, children, name+"-service")["networkConfiguration"].(map[string]any)
	require.Equal(t, private, network["subnets"])
	require.Equal(t, false, network["assignPublicIp"])
	for c, r := range children {
		if r.Type == mountTargetType {
			require.Contains(t, private, r.Inputs["subnetId"].StringValue(), "%s's subnet", c)
		}
	}
}

// requireOwnNetwork requires the network <name> makes: one VPC, two private and two public subnets
// in the provider's first two zones, an internet gateway, one NAT gateway in public subnet 0, and
// the private subnets routed through it.
func requireOwnNetwork(t *testing.T, children map[string]pulumitest.Registration, name string, tagged map[string]any) {
	t.Helper()
	require.Equal(t, map[string]any{
		"cidrBlock": "10.0.0.0/16", "enableDnsSupport": true, "enableDnsHostnames": true, "tags": tagged,
	}, inputsOf(t, children, name+"-vpc"))
	for i, zone := range []string{providerRegion + "a", providerRegion + "b"} {
		for kind, cidrs := range map[string][2]string{
			"private": {"10.0.0.0/19", "10.0.32.0/19"}, "public": {"10.0.128.0/20", "10.0.144.0/20"},
		} {
			subnet := fmt.Sprintf("%s-%s-%d", name, kind, i)
			require.Equal(t, map[string]any{
				"vpcId": name + "-vpc-id", "cidrBlock": cidrs[i], "availabilityZone": zone, "tags": tagged,
			}, inputsOf(t, children, subnet))
			require.Equal(t, map[string]any{"routeTableId": name + "-" + kind + "-routes-id", "subnetId": subnet + "-id"},
				inputsOf(t, children, subnet+"-routes"))
		}
	}
	require.Equal(t, map[string]any{"vpcId": name + "-vpc-id", "tags": tagged}, inputsOf(t, children, name+"-igw"))
	require.Equal(t, map[string]any{"domain": "vpc", "tags": tagged}, inputsOf(t, children, name+"-nat-eip"))
	require.Equal(t, map[string]any{
		"allocationId": name + "-nat-eip-allocation", "subnetId": name + "-public-0-id", "tags": tagged,
	}, inputsOf(t, children, name+"-nat"))
	require.Equal(t, []any{map[string]any{"cidrBlock": "0.0.0.0/0", "gatewayId": name + "-igw-id"}},
		inputsOf(t, children, name+"-public-routes")["routes"])
	require.Equal(t, []any{map[string]any{"cidrBlock": "0.0.0.0/0", "natGatewayId": name + "-nat-id"}},
		inputsOf(t, children, name+"-private-routes")["routes"])
	requireTasksInPrivateSubnets(t, children, name)
}

func TestNatsServiceWithoutANetworkMakesItsOwn(t *testing.T) {
	args := exampleArgs()
	args.VpcId, args.SubnetIds, args.SecurityGroupId = nil, nil, nil
	_, children := runNats(t, args)
	requireRegistered(t, children, vpcType, "example-nats-vpc")
	requireOwnNetwork(t, children, "example-nats", tags("example-nats"))
	require.Equal(t, "example-nats-vpc-id", inputsOf(t, children, "example-nats-efs-sg")["vpcId"])
}

// The network takes Availability Zones alone: an opted-in Local Zone, which sorts first among the
// region's zones, takes no Fargate task or EFS mount target.
func TestNatsServiceNetworkAvoidsLocalZones(t *testing.T) {
	_, children := runNats(t, minimalNatsArgs())
	for name, c := range children {
		if c.Type == subnetType {
			require.NotEqual(t, localZone, c.Inputs["availabilityZone"].StringValue(), "%s's zone", name)
		}
	}
}

// On a network the component makes, the service waits for the NAT gateway and the private routes,
// so its first tasks can pull their images and have their secrets injected.
func TestNatsServiceWaitsForItsNetworksEgress(t *testing.T) {
	_, children := runNats(t, minimalNatsArgs())
	deps := children["example-nats-service"].RPC.GetDependencies()
	for _, egress := range []string{
		natGatewayType + "::example-nats-nat", routeTableType + "::example-nats-private-routes",
		routeTableAssociationType + "::example-nats-private-0-routes", routeTableAssociationType + "::example-nats-private-1-routes",
		routeTableType + "::example-nats-public-routes",
		routeTableAssociationType + "::example-nats-public-0-routes", routeTableAssociationType + "::example-nats-public-1-routes",
	} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+natsServiceType+"$"+egress)
	}
}

// The service waits for the rules of a group the component made, on a named network too: the
// provider takes the group's own allow-all egress away as it creates the group, so a task that
// starts before <name>-sg-egress exists reaches no registry, no secret and no tailnet.
func TestNatsServiceWaitsForTheRulesOfTheGroupItMade(t *testing.T) {
	args := exampleArgs()
	args.SecurityGroupId = nil
	args.IngressFromVpcCidr = true
	_, children := runNats(t, args)
	deps := children["example-nats-service"].RPC.GetDependencies()
	for _, rule := range []string{"example-nats-sg-ingress-4222", "example-nats-sg-egress"} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+natsServiceType+"$"+ruleType+"::"+rule)
	}
}

// A component whose name makes a role name longer than the 64 characters IAM takes is refused
// before it registers anything, since pulumi-aws refuses that name in the middle of an apply: an
// autonamed role is its logical name, a hyphen and 7 characters, so 41 letters fit and 42 do not.
// A namePrefix names every role instead, and the component's own name no longer bounds them.
func TestNatsServiceRefusesANameTooLongForItsRoles(t *testing.T) {
	tooLong := strings.Repeat("n", 42)
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		_, err := envoyaws.NewNatsService(ctx, tooLong, minimalNatsArgs())
		return err
	})
	requireInputError(t, err, "namePrefix")
	require.ErrorContains(t, err, tooLong+"-execution-role")
	require.Empty(t, m.Registrations(), "a refused component registers nothing")

	prefixed := minimalNatsArgs()
	prefixed.NamePrefix = "example-"
	for name, args := range map[string]*envoyaws.NatsServiceArgs{
		strings.Repeat("n", 41): minimalNatsArgs(),
		tooLong:                 prefixed,
	} {
		m := newMocks()
		require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
			prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
			if err != nil {
				return err
			}
			_, err = envoyaws.NewNatsService(ctx, name, args, pulumi.Providers(prov))
			return err
		}), "%s registers", name)
	}
}

// NATS bounds the Cloud Map names it derives from its own name as the listener does: 63 characters
// fit and 64 do not, and when it would derive both the service's name and the namespace's, the one
// refusal says to give both. A 64-character name registers once both are given.
func TestNatsServiceBoundsTheCloudMapNamesItDerives(t *testing.T) {
	named := func(args *envoyaws.NatsServiceArgs) *envoyaws.NatsServiceArgs {
		args.NamePrefix = "example-" // lifts the role bound, which is not under test here
		return args
	}
	register := func(name string, args *envoyaws.NatsServiceArgs) (int, error) {
		m := newMocks()
		err := m.Run(func(ctx *pulumi.Context) error {
			prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
			if err != nil {
				return err
			}
			_, err = envoyaws.NewNatsService(ctx, name, args, pulumi.Providers(prov))
			return err
		})
		return len(m.Registrations()), err
	}

	_, err := register(strings.Repeat("n", 63), named(minimalNatsArgs()))
	require.NoError(t, err, "63 characters fit a DNS label")

	tooLong := strings.Repeat("n", 64)
	registered, err := register(tooLong, named(minimalNatsArgs()))
	requireInputError(t, err, "cloudMapServiceName")
	require.ErrorContains(t, err, "name a namespace", "the one refusal says to give both")
	require.Equal(t, 1, registered, "only the provider registers before the refusal")

	given := named(minimalNatsArgs())
	given.CloudMapServiceName = "nats"
	given.CloudMapNamespaceId, given.CloudMapNamespaceName = pulumi.String("ns-x"), pulumi.String("example.internal")
	_, err = register(tooLong, given)
	require.NoError(t, err, "a name the component no longer derives anything from is not bounded")
}

// On a named network the service waits for no egress: only its inputs' resources and what each
// file system needs before the task can mount it, its mount targets and its NFS rules.
func TestNatsServiceOnANamedNetworkWaitsForNoEgress(t *testing.T) {
	_, children := runNats(t, exampleArgs())
	want := inputDependencies(children["example-nats-service"])
	for name, c := range children {
		nfs := c.Type == ruleType && (strings.HasSuffix(name, "-efs-ingress") || strings.HasSuffix(name, "-nfs-egress"))
		if c.Type == mountTargetType || nfs {
			want = append(want, "urn:pulumi:s::p::"+natsServiceType+"$"+c.Type+"::"+name)
		}
	}
	require.ElementsMatch(t, want, children["example-nats-service"].RPC.GetDependencies())
}

// inputDependencies are the resources c's inputs come from, each once.
func inputDependencies(c pulumitest.Registration) []string {
	seen := map[string]bool{}
	var urns []string
	for _, deps := range c.RPC.GetPropertyDependencies() {
		for _, urn := range deps.GetUrns() {
			if !seen[urn] {
				seen[urn] = true
				urns = append(urns, urn)
			}
		}
	}
	return urns
}

func TestNatsServiceRefusesASubnetListWithoutItsVpc(t *testing.T) {
	args := exampleArgs()
	args.VpcId = nil
	requireInputError(t, args.Validate(), "subnetIds")
}

// A named VPC or group lives in a network the consumer owns, so its subnets are named too.
func TestNatsServiceRefusesANamedNetworkWithoutItsSubnets(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(*envoyaws.NatsServiceArgs)
	}{
		{"a vpc", func(a *envoyaws.NatsServiceArgs) { a.SubnetIds, a.SecurityGroupId = nil, nil }},
		{"a security group", func(a *envoyaws.NatsServiceArgs) { a.SubnetIds, a.VpcId = nil, nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleArgs()
			row.mutate(args)
			err := args.Validate()
			requireInputError(t, err, "subnetIds")
			require.ErrorContains(t, err, "subnetIds names no subnet")
		})
	}
}

func TestNatsServiceWithoutASecurityGroupMakesItsOwn(t *testing.T) {
	args := exampleArgs()
	args.SecurityGroupId = nil
	args.IngressFromVpcCidr = true
	_, children := runNats(t, args)
	require.Equal(t, map[string]any{
		"vpcId": "example-vpc", "description": "The NATS task of example-nats", "tags": tags("example-nats"),
	}, inputsOf(t, children, "example-nats-sg"))
	require.Equal(t, map[string]any{
		"type": "ingress", "securityGroupId": "example-nats-sg-id", "protocol": "tcp",
		"fromPort": float64(4222), "toPort": float64(4222), "cidrBlocks": []any{namedVpcCidr},
	}, inputsOf(t, children, "example-nats-sg-ingress-4222"))
	require.Equal(t, map[string]any{
		"type": "egress", "securityGroupId": "example-nats-sg-id", "protocol": "-1",
		"fromPort": float64(0), "toPort": float64(0), "cidrBlocks": []any{"0.0.0.0/0"},
	}, inputsOf(t, children, "example-nats-sg-egress"))
	require.Equal(t, []any{"example-nats-sg-id"},
		inputsOf(t, children, "example-nats-service")["networkConfiguration"].(map[string]any)["securityGroups"])
	require.Equal(t, "example-nats-sg-id", inputsOf(t, children, "example-nats-efs-ingress")["sourceSecurityGroupId"])
	require.Equal(t, "example-nats-sg-id", inputsOf(t, children, "example-nats-nfs-egress")["securityGroupId"])
}

func TestNatsServiceWithoutAClusterMakesItsOwn(t *testing.T) {
	args := exampleArgs()
	args.ClusterArn = nil
	_, children := runNats(t, args)
	require.Equal(t, map[string]any{"tags": tags("example-nats")}, inputsOf(t, children, "example-nats-cluster"))
	requireRegistered(t, children, clusterType, "example-nats-cluster")
	require.Equal(t, "arn:example:example-nats-cluster", inputsOf(t, children, "example-nats-service")["cluster"])
}

// The roles the component makes: the execution role pulls the images, writes the logs and reads
// the one secret the task injects; the task role writes the service's own two file systems and
// opens ECS Exec's channels.
func TestNatsServiceWithoutRolesMakesItsOwn(t *testing.T) {
	args := exampleArgs()
	args.ExecutionRoleArn, args.TaskRoleArn = nil, nil
	_, children := runNats(t, args)
	for _, role := range []string{"example-nats-execution-role", "example-nats-task-role"} {
		require.Equal(t, map[string]any{"assumeRolePolicy": ecsTasksTrust, "path": "/", "tags": tags("example-nats")},
			inputsOf(t, children, role))
	}
	require.Equal(t, map[string]any{"role": "example-nats-execution-role-autonamed", "policyArn": ecsTaskExecutionPolicyArn},
		inputsOf(t, children, "example-nats-execution-role-policy-0"))
	require.Equal(t, map[string]any{"role": "example-nats-execution-role-autonamed", "policy": readPolicy(secretArn)},
		inputsOf(t, children, "example-nats-execution-tailnet-oauth-read"))
	require.Equal(t, map[string]any{
		"role":   "example-nats-task-role-autonamed",
		"policy": `{"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": ["elasticfilesystem:ClientMount", "elasticfilesystem:ClientWrite", "elasticfilesystem:ClientRootAccess"], "Resource": ["arn:example:example-nats-efs", "arn:example:example-nats-tsnet-efs"]}]}`,
	}, inputsOf(t, children, "example-nats-task-efs-write"))
	require.Equal(t, map[string]any{"role": "example-nats-task-role-autonamed", "policy": ecsExecPolicy},
		inputsOf(t, children, "example-nats-task-ecs-exec"))
	task := inputsOf(t, children, "example-nats-task")
	require.Equal(t, "arn:example:role/example-nats-execution-role", task["executionRoleArn"])
	require.Equal(t, "arn:example:role/example-nats-task-role", task["taskRoleArn"])
	// The task starts only once its roles may do what it does.
	deps := children["example-nats-task"].RPC.GetDependencies()
	for _, policy := range []string{"rolePolicyAttachment:RolePolicyAttachment::example-nats-execution-role-policy-0",
		"rolePolicy:RolePolicy::example-nats-execution-tailnet-oauth-read", "rolePolicy:RolePolicy::example-nats-task-efs-write",
		"rolePolicy:RolePolicy::example-nats-task-ecs-exec"} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+natsServiceType+"$aws:iam/"+policy)
	}
}

// A role the component makes carries permissionsBoundaryArn, iamPath and namePrefix; the role the
// consumer names keeps its own.
func TestNatsServiceRolesTakeTheBoundaryPathAndPrefix(t *testing.T) {
	args := exampleArgs()
	args.TaskRoleArn = nil
	args.PermissionsBoundaryArn = pulumi.String(exampleBoundary)
	args.IamPath, args.NamePrefix = "/envoy/", "example-"
	_, children := runNats(t, args)
	require.Equal(t, map[string]any{
		"assumeRolePolicy": ecsTasksTrust, "path": "/envoy/", "permissionsBoundary": exampleBoundary,
		"namePrefix": "example-", "tags": tags("example-nats"),
	}, inputsOf(t, children, "example-nats-task-role"))
	requireNoneOf(t, children, rolePolicyAttachmentType)
	require.NotContains(t, children, "example-nats-execution-role")
	require.Equal(t, "example-execution-role-arn", inputsOf(t, children, "example-nats-task")["executionRoleArn"])
}

func TestNatsServiceRefusesRoleSettingsWithoutARoleToApplyThemTo(t *testing.T) {
	for _, row := range []struct {
		input  string
		mutate func(*envoyaws.NatsServiceArgs)
	}{
		{"permissionsBoundaryArn", func(a *envoyaws.NatsServiceArgs) { a.PermissionsBoundaryArn = pulumi.String(exampleBoundary) }},
		{"iamPath", func(a *envoyaws.NatsServiceArgs) { a.IamPath = "/envoy/" }},
		{"namePrefix", func(a *envoyaws.NatsServiceArgs) { a.NamePrefix = "example-" }},
	} {
		t.Run(row.input, func(t *testing.T) {
			args := exampleArgs()
			row.mutate(args)
			requireInputError(t, args.Validate(), row.input)
		})
	}
	t.Run("an iamPath IAM refuses", func(t *testing.T) {
		args := exampleArgs()
		args.TaskRoleArn, args.IamPath = nil, "envoy"
		requireInputError(t, args.Validate(), "iamPath")
	})
	t.Run("a namePrefix IAM refuses", func(t *testing.T) {
		args := exampleArgs()
		args.TaskRoleArn, args.NamePrefix = nil, "example prefix"
		requireInputError(t, args.Validate(), "namePrefix")
	})
}

func TestNatsServiceWithoutANamespaceMakesItsOwn(t *testing.T) {
	args := exampleArgs()
	args.CloudMapNamespaceId, args.CloudMapNamespaceName = nil, nil
	m, out, err := run(t, args, true)
	require.NoError(t, err)
	children := childrenOf(t, m)
	require.Equal(t, map[string]any{"name": "example-nats.internal", "vpc": "example-vpc", "tags": tags("example-nats")},
		inputsOf(t, children, "example-nats-namespace"))
	requireRegistered(t, children, namespaceType, "example-nats-namespace")
	cloudMap := inputsOf(t, children, "example-nats-cloudmap")
	require.Equal(t, "example-nats-namespace-id", cloudMap["namespaceId"])
	require.Equal(t, "nats://example-bus.example-nats.internal:4222", out["internalUrl"])
}

func TestNatsServiceRefusesHalfANamespace(t *testing.T) {
	args := exampleArgs()
	args.CloudMapNamespaceName = nil
	requireInputError(t, args.Validate(), "cloudMapNamespaceName")
	args = exampleArgs()
	args.CloudMapNamespaceId = nil
	requireInputError(t, args.Validate(), "cloudMapNamespaceId")
}

// Each name left out is derived from the component's.
func TestNatsServiceDerivesItsNamesFromItsOwn(t *testing.T) {
	args := exampleArgs()
	args.CloudMapServiceName, args.CloudMapServiceLogicalName, args.Family, args.LogGroupName = "", "", "", ""
	args.MetricFilterLogicalNamePrefix = ""
	m, out, err := run(t, args, true)
	require.NoError(t, err)
	children := childrenOf(t, m)
	require.Equal(t, "example-nats", inputsOf(t, children, "example-nats-cloudmap")["name"])
	require.Equal(t, "example-nats", inputsOf(t, children, "example-nats-task")["family"])
	require.Equal(t, "/ecs/example-nats", inputsOf(t, children, "example-nats-log-group")["name"])
	for _, filter := range []string{"route-disconnect", "slow-consumer", "jetstream-error", "auth-error"} {
		requireRegistered(t, children, metricFilterType, "example-nats-"+filter+"-filter")
	}
	require.Equal(t, "/ecs/example-nats", out["logGroupName"])
	require.Equal(t, "nats://example-nats.example-namespace.internal.example:4222", out["internalUrl"])
}

func TestNatsServiceSizesItsTaskByDefault(t *testing.T) {
	args := exampleArgs()
	args.Cpu, args.Memory, args.PlatformVersion, args.LogRetentionDays = "", "", "", nil
	_, children := runNats(t, args)
	task := inputsOf(t, children, "example-nats-task")
	require.Equal(t, "512", task["cpu"])
	require.Equal(t, "1024", task["memory"])
	require.Equal(t, "LATEST", inputsOf(t, children, "example-nats-service")["platformVersion"])
	require.Equal(t, float64(30), inputsOf(t, children, "example-nats-log-group")["retentionInDays"])
}

func TestNatsServiceWithoutBaseTagsTagsTheServiceAlone(t *testing.T) {
	args := exampleArgs()
	args.BaseTags = nil
	_, children := runNats(t, args)
	require.Equal(t, map[string]any{"service": "example-nats"}, inputsOf(t, children, "example-nats-task")["tags"])
	require.Equal(t, map[string]any{"service": "example-nats-efs"}, inputsOf(t, children, "example-nats-efs-sg")["tags"])
}

func TestNatsServiceMetricNamespaceDefaultsToItsName(t *testing.T) {
	args := exampleArgs()
	args.MetricNamespace = ""
	m, out, err := run(t, args, true)
	require.NoError(t, err)
	require.Equal(t, "Envoy/example-nats", out["metricNamespace"])
	children := childrenOf(t, m)
	transformation := inputsOf(t, children, "example-bus-auth-error-filter")["metricTransformation"].(map[string]any)
	require.Equal(t, "Envoy/example-nats", transformation["namespace"])
}

// The containers log to the region of the aws provider the component was given, read through it.
func TestNatsServiceRegionFallsBackToTheProviders(t *testing.T) {
	args := exampleArgs()
	args.Region = ""
	_, children := runNats(t, args)
	for _, c := range containerDefinitions(t, children, "example-nats-task") {
		options := c["logConfiguration"].(map[string]any)["options"].(map[string]any)
		require.Equal(t, providerRegion, options["awslogs-region"], "%s's log region", c["name"])
	}
}

// Unset, serverArgs are the ones the README's example gives, which use the store the component
// mounts at /data: the container is the one those arguments render.
func TestNatsServiceServerArgsDefaultToJetStreamOnItsStore(t *testing.T) {
	args := exampleArgs()
	args.ServerArgs = nil
	_, children := runNats(t, args)
	require.Equal(t, readGolden(t, "nats-authorized.golden"), inputsOf(t, children, "example-nats-task")["containerDefinitions"])
}

// With the required inputs alone, the component makes everything it runs on, and every output
// names what it made.
func TestNatsServiceWithTheRequiredInputsAloneMakesEverything(t *testing.T) {
	m := newMocks()
	var outputs map[string]any
	err := m.Run(func(ctx *pulumi.Context) error {
		prov, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		n, err := envoyaws.NewNatsService(ctx, "example-nats", minimalNatsArgs(), pulumi.Providers(prov))
		if err != nil {
			return err
		}
		outputs, err = awaitAny(ctx, map[string]pulumi.Output{
			"vpcId": n.VpcId, "subnetIds": n.SubnetIds, "securityGroupId": n.SecurityGroupId, "clusterArn": n.ClusterArn,
			"cloudMapNamespaceId": n.CloudMapNamespaceId, "cloudMapNamespaceName": n.CloudMapNamespaceName,
			"executionRoleArn": n.ExecutionRoleArn, "taskRoleArn": n.TaskRoleArn, "internalUrl": n.InternalUrl,
		})
		return err
	})
	require.NoError(t, err)
	children := childrenOf(t, m)
	requireOwnNetwork(t, children, "example-nats", map[string]any{"service": "example-nats"})
	for name, typ := range map[string]string{
		"example-nats-sg": securityGroupType, "example-nats-cluster": clusterType, "example-nats-namespace": namespaceType,
		"example-nats-execution-role": roleType, "example-nats-task-role": roleType,
	} {
		requireRegistered(t, children, typ, name)
	}
	require.Equal(t, map[string]any{
		"vpcId": "example-nats-vpc-id", "subnetIds": []string{"example-nats-private-0-id", "example-nats-private-1-id"},
		"securityGroupId": "example-nats-sg-id", "clusterArn": "arn:example:example-nats-cluster",
		"cloudMapNamespaceId": "example-nats-namespace-id", "cloudMapNamespaceName": "example-nats.internal",
		"executionRoleArn": "arn:example:role/example-nats-execution-role", "taskRoleArn": "arn:example:role/example-nats-task-role",
		"internalUrl": "nats://example-nats.example-nats.internal:4222",
	}, outputs)
	require.Equal(t, providerRegion, containerDefinitions(t, children, "example-nats-task")[0]["logConfiguration"].(map[string]any)["options"].(map[string]any)["awslogs-region"])
}

// With every piece named, the new outputs are the named pieces.
func TestNatsServiceOutputsTheNamedPieces(t *testing.T) {
	m := newMocks()
	var outputs map[string]any
	err := m.Run(func(ctx *pulumi.Context) error {
		prov, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		n, err := envoyaws.NewNatsService(ctx, "example-nats", exampleArgs(), pulumi.Providers(prov))
		if err != nil {
			return err
		}
		outputs, err = awaitAny(ctx, map[string]pulumi.Output{
			"vpcId": n.VpcId, "subnetIds": n.SubnetIds, "securityGroupId": n.SecurityGroupId, "clusterArn": n.ClusterArn,
			"cloudMapNamespaceId": n.CloudMapNamespaceId, "cloudMapNamespaceName": n.CloudMapNamespaceName,
			"executionRoleArn": n.ExecutionRoleArn, "taskRoleArn": n.TaskRoleArn,
		})
		return err
	})
	require.NoError(t, err)
	require.Equal(t, namedNatsOutputs, outputs)
	requireNoneOf(t, childrenOf(t, m), vpcType, clusterType, roleType, namespaceType)
}

// namedNatsOutputs are the outputs naming the pieces exampleArgs name.
var namedNatsOutputs = map[string]any{
	"vpcId": "example-vpc", "subnetIds": []string{"example-subnet-a", "example-subnet-b"},
	"securityGroupId": "example-nats-sg", "clusterArn": "example-cluster-arn",
	"cloudMapNamespaceId": "example-namespace-id", "cloudMapNamespaceName": "example-namespace.internal.example",
	"executionRoleArn": "example-execution-role-arn", "taskRoleArn": "example-task-role-arn",
}

// A second component takes the first's network through its outputs.
func TestNatsServiceNetworkOutputsFeedAListener(t *testing.T) {
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		prov, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		n, err := envoyaws.NewNatsService(ctx, "example-nats", minimalNatsArgs(), pulumi.Providers(prov))
		if err != nil {
			return err
		}
		listener := minimalListenerArgs()
		listener.VpcId = n.VpcId
		listener.SubnetIds = []pulumi.StringInput{n.SubnetIds.Index(pulumi.Int(0)), n.SubnetIds.Index(pulumi.Int(1))}
		listener.Clients = []envoyaws.TaskClientArgs{{Key: "nats", SecurityGroupId: n.SecurityGroupId}}
		listener.ClusterArn = n.ClusterArn
		listener.CloudMapNamespaceId, listener.CloudMapNamespaceName = n.CloudMapNamespaceId, n.CloudMapNamespaceName
		listener.NatsUrls = n.InternalUrl.ApplyT(func(url string) []string { return []string{url} }).(pulumi.StringArrayOutput)
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewWebhookListener(ctx, "example-listener", listener, pulumi.Providers(prov, rnd))
		return err
	})
	require.NoError(t, err)
	children := childrenOf(t, m)
	require.NotContains(t, children, "example-listener-vpc")
	require.NotContains(t, children, "example-listener-cluster")
	require.NotContains(t, children, "example-listener-namespace")
	service := inputsOf(t, children, "example-listener-service")
	require.Equal(t, "arn:example:example-nats-cluster", service["cluster"])
	require.Equal(t, []any{"example-nats-private-0-id", "example-nats-private-1-id"},
		service["networkConfiguration"].(map[string]any)["subnets"])
	require.Equal(t, "example-nats-vpc-id", inputsOf(t, children, "example-listener-sg")["vpcId"])
	require.Equal(t, "example-nats-namespace-id", inputsOf(t, children, "example-listener-cloudmap")["namespaceId"])
	clientRule := children["example-listener-sg-ingress-client-nats"]
	require.Equal(t, "example-nats-sg-id", clientRule.Inputs["sourceSecurityGroupId"].StringValue())
	require.Contains(t, clientRule.RPC.GetPropertyDependencies()["sourceSecurityGroupId"].GetUrns(),
		"urn:pulumi:s::p::"+natsServiceType+"$aws:ec2/securityGroup:SecurityGroup::example-nats-sg")
}

// newAWSProvider registers the aws provider a test passes a component.
func newAWSProvider(ctx *pulumi.Context) (*aws.Provider, error) {
	return aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
}

// awaitAny awaits each of outputs inside the program and returns its value under its name.
func awaitAny(ctx *pulumi.Context, outputs map[string]pulumi.Output) (map[string]any, error) {
	values := map[string]any{}
	for name, output := range outputs {
		result, err := internals.UnsafeAwaitOutput(ctx.Context(), output)
		if err != nil {
			return nil, err
		}
		values[name] = result.Value
	}
	return values, nil
}
