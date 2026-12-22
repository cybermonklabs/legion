package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// minimalListenerArgs are the inputs aws:WebhookListener requires and nothing else: a listener that
// serves no webhook.
func minimalListenerArgs() *envoyaws.WebhookListenerArgs {
	full := exampleListenerArgs()
	return &envoyaws.WebhookListenerArgs{
		MachineID: full.MachineID,
		NatsUrls:  full.NatsUrls,
		Image:     full.Image,
		Webhooks:  []string{},
	}
}

// runListenerWithRandom constructs example-listener from args with an aws and a random provider,
// which a listener that makes its API token needs, and returns what the mocks saw, failing the test
// on an error.
func runListenerWithRandom(t *testing.T, args *envoyaws.WebhookListenerArgs) map[string]pulumitest.Registration {
	t.Helper()
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		aws, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewWebhookListener(ctx, "example-listener", args, pulumi.Providers(aws, rnd))
		return err
	})
	require.NoError(t, err)
	return childrenOf(t, m)
}

// runListenerOK constructs example-listener from args with an aws provider and returns what the
// mocks saw and its outputs, failing the test on an error.
func runListenerOK(t *testing.T, args *envoyaws.WebhookListenerArgs) (map[string]pulumitest.Registration, map[string]string) {
	t.Helper()
	m, out, err := runListener(t, args, true)
	require.NoError(t, err)
	return childrenOf(t, m), out
}

// listenerEnv returns the listener container's environment as a map.
func listenerEnv(t *testing.T, children map[string]pulumitest.Registration) map[string]string {
	t.Helper()
	containers := containerDefinitions(t, children, "example-listener-task")
	require.Len(t, containers, 1)
	env := map[string]string{}
	for _, e := range containers[0]["environment"].([]any) {
		entry := e.(map[string]any)
		env[entry["name"].(string)] = entry["value"].(string)
	}
	return env
}

func TestWebhookListenerWithoutANetworkMakesItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	noWebhooks(args)
	args.SubnetIds, args.SecurityGroupId, args.TargetGroupArn = nil, nil, nil
	children, _ := runListenerOK(t, args)
	requireOwnNetwork(t, children, "example-listener", tags("example-listener"))
	require.Equal(t, "example-listener-vpc-id", inputsOf(t, children, "example-listener-sg")["vpcId"])
	require.Equal(t, "10.0.0.0/16", inputsOf(t, children, "example-listener-sg-ingress-9020")["cidrBlocks"].([]any)[0])
}

// A target group takes tasks only in its own VPC, which the consumer made, so it needs the
// consumer's subnets in it.
func TestWebhookListenerRefusesATargetGroupWithoutItsSubnets(t *testing.T) {
	args := exampleListenerArgs()
	args.SubnetIds, args.SecurityGroupId = nil, nil
	err := args.Validate()
	requireInputError(t, err, "subnetIds")
	require.ErrorContains(t, err, "targetGroupArn's target group takes tasks only in its own VPC")
}

// On a network the component makes, the service waits for the NAT gateway and the private routes.
func TestWebhookListenerWaitsForItsNetworksEgress(t *testing.T) {
	children := runListenerWithRandom(t, minimalListenerArgs())
	deps := children["example-listener-service"].RPC.GetDependencies()
	for _, egress := range []string{
		natGatewayType + "::example-listener-nat", routeTableType + "::example-listener-private-routes",
		routeTableAssociationType + "::example-listener-private-0-routes", routeTableAssociationType + "::example-listener-private-1-routes",
		routeTableType + "::example-listener-public-routes",
		routeTableAssociationType + "::example-listener-public-0-routes", routeTableAssociationType + "::example-listener-public-1-routes",
	} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+webhookListenerType+"$"+egress)
	}
	for name, c := range children {
		if c.Type == subnetType {
			require.NotEqual(t, localZone, c.Inputs["availabilityZone"].StringValue(), "%s's zone", name)
		}
	}
}

// On named subnets the service depends on its inputs' resources alone, as before.
func TestWebhookListenerOnNamedSubnetsWaitsForNoEgress(t *testing.T) {
	children, _ := runListenerOK(t, exampleListenerArgs())
	service := children["example-listener-service"]
	require.ElementsMatch(t, inputDependencies(service), service.RPC.GetDependencies())
}

// The service waits for the rules of a group the component made, on named subnets too: the
// provider takes the group's own allow-all egress away as it creates the group, so a task that
// starts before <name>-sg-egress exists reaches no registry and no secret.
func TestWebhookListenerWaitsForTheRulesOfTheGroupItMade(t *testing.T) {
	args := exampleListenerArgs()
	args.SecurityGroupId = nil
	args.IngressFromVpcCidr = true
	children, _ := runListenerOK(t, args)
	deps := children["example-listener-service"].RPC.GetDependencies()
	for _, rule := range []string{"example-listener-sg-ingress-9020", "example-listener-sg-egress"} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+webhookListenerType+"$"+ruleType+"::"+rule)
	}
}

func TestWebhookListenerRefusesAVpcWithoutItsSubnets(t *testing.T) {
	args := exampleListenerArgs()
	args.SubnetIds, args.VpcId = nil, pulumi.String("example-vpc")
	requireInputError(t, args.Validate(), "vpcId")
}

// A named security group lives in a network the consumer owns, so its subnets are named too.
func TestWebhookListenerRefusesASecurityGroupWithoutItsSubnets(t *testing.T) {
	args := exampleListenerArgs()
	args.SubnetIds = nil
	err := args.Validate()
	requireInputError(t, err, "subnetIds")
	require.ErrorContains(t, err, "subnetIds names no subnet")
}

func TestWebhookListenerReadsTheVpcOfItsSubnets(t *testing.T) {
	args := exampleListenerArgs()
	args.SecurityGroupId = nil
	args.IngressFromVpcCidr = true
	children, _ := runListenerOK(t, args)
	require.Equal(t, map[string]any{
		"vpcId": subnetsVpc, "description": "The listener task of example-listener", "tags": tags("example-listener"),
	}, inputsOf(t, children, "example-listener-sg"))
	require.Equal(t, map[string]any{
		"type": "ingress", "securityGroupId": "example-listener-sg-id", "protocol": "tcp",
		"fromPort": float64(9020), "toPort": float64(9020), "cidrBlocks": []any{namedVpcCidr},
	}, inputsOf(t, children, "example-listener-sg-ingress-9020"))
	requireRegistered(t, children, ruleType, "example-listener-sg-egress")
	require.Equal(t, []any{"example-listener-sg-id"},
		inputsOf(t, children, "example-listener-service")["networkConfiguration"].(map[string]any)["securityGroups"])
}

// A named vpcId beside subnetIds is the VPC the component makes its group and namespace in.
func TestWebhookListenerTakesANamedVpc(t *testing.T) {
	args := exampleListenerArgs()
	args.VpcId = pulumi.String("example-vpc")
	args.SecurityGroupId, args.CloudMapNamespaceId, args.CloudMapNamespaceName = nil, nil, nil
	args.IngressFromVpcCidr = true
	children, _ := runListenerOK(t, args)
	require.Equal(t, "example-vpc", inputsOf(t, children, "example-listener-sg")["vpcId"])
	require.Equal(t, "example-vpc", inputsOf(t, children, "example-listener-namespace")["vpc"])
}

func TestWebhookListenerWithoutAClusterMakesItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	args.ClusterArn = nil
	children, _ := runListenerOK(t, args)
	requireRegistered(t, children, clusterType, "example-listener-cluster")
	require.Equal(t, "arn:example:example-listener-cluster", inputsOf(t, children, "example-listener-service")["cluster"])
}

// The execution role the component makes pulls the image, writes the logs and reads exactly the
// secrets the container injects, with the read policies that already exist named after it; the
// task role opens ECS Exec's channels and does nothing else.
func TestWebhookListenerWithoutRolesMakesItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	args.ExecutionRoleArn, args.ExecutionRoleName, args.TaskRoleArn = nil, nil, nil
	children, _ := runListenerOK(t, args)
	for _, role := range []string{"example-listener-execution-role", "example-listener-task-role"} {
		require.Equal(t, map[string]any{"assumeRolePolicy": ecsTasksTrust, "path": "/", "tags": tags("example-listener")},
			inputsOf(t, children, role))
	}
	require.Equal(t, map[string]any{"role": "example-listener-execution-role-autonamed", "policyArn": ecsTaskExecutionPolicyArn},
		inputsOf(t, children, "example-listener-execution-role-policy-0"))
	for policy, arn := range map[string]string{
		"example-listener-execution-api-token-read":      listenerSecretArn + "api-token",
		"example-listener-execution-nats-nkey-seed-read": listenerSecretArn + "nats-seed",
		"example-listener-execution-github-webhook-read": listenerSecretArn + "github-webhook",
		"example-listener-execution-slack-signing-read":  listenerSecretArn + "slack-signing",
	} {
		require.Equal(t, map[string]any{"role": "example-listener-execution-role-autonamed", "policy": readPolicy(arn)},
			inputsOf(t, children, policy), policy)
	}
	require.Equal(t, map[string]any{"role": "example-listener-task-role-autonamed", "policy": ecsExecPolicy},
		inputsOf(t, children, "example-listener-task-ecs-exec"))
	n := 0
	for _, c := range children {
		if c.Type == rolePolicyType {
			n++
		}
	}
	require.Equal(t, 5, n, "the four reads and ECS Exec, and no other policy")
	task := inputsOf(t, children, "example-listener-task")
	require.Equal(t, "arn:example:role/example-listener-execution-role", task["executionRoleArn"])
	require.Equal(t, "arn:example:role/example-listener-task-role", task["taskRoleArn"])
}

// With no webhook and no seed, the execution role reads the token alone.
func TestWebhookListenerExecutionRoleReadsOnlyWhatTheContainerInjects(t *testing.T) {
	args := exampleListenerArgs()
	noWebhooks(args)
	args.SeedSecretArn = nil
	args.ExecutionRoleArn, args.ExecutionRoleName, args.TaskRoleArn = nil, nil, nil
	children, _ := runListenerOK(t, args)
	var reads []string
	for name, c := range children {
		if c.Type == rolePolicyType && name != "example-listener-task-ecs-exec" {
			reads = append(reads, name)
		}
	}
	require.Equal(t, []string{"example-listener-execution-api-token-read"}, reads)
}

func TestWebhookListenerRolesTakeTheBoundaryPathAndPrefix(t *testing.T) {
	args := exampleListenerArgs()
	args.ExecutionRoleArn, args.ExecutionRoleName = nil, nil
	args.PermissionsBoundaryArn = pulumi.String(exampleBoundary)
	args.IamPath, args.NamePrefix = "/envoy/", "example-"
	children, _ := runListenerOK(t, args)
	require.Equal(t, map[string]any{
		"assumeRolePolicy": ecsTasksTrust, "path": "/envoy/", "permissionsBoundary": exampleBoundary,
		"namePrefix": "example-", "tags": tags("example-listener"),
	}, inputsOf(t, children, "example-listener-execution-role"))
	require.NotContains(t, children, "example-listener-task-role")
}

// executionRoleName names the role the read policies attach to, so it follows executionRoleArn:
// the two come together, or neither and the component makes the role.
func TestWebhookListenerRefusesHalfAnExecutionRole(t *testing.T) {
	args := exampleListenerArgs()
	args.ExecutionRoleName = nil
	requireInputError(t, args.Validate(), "executionRoleName")
	args = exampleListenerArgs()
	args.ExecutionRoleArn = nil
	requireInputError(t, args.Validate(), "executionRoleArn")
}

func TestWebhookListenerRefusesRoleSettingsWithoutARoleToApplyThemTo(t *testing.T) {
	args := exampleListenerArgs()
	args.IamPath = "/envoy/"
	requireInputError(t, args.Validate(), "iamPath")
}

func TestWebhookListenerWithoutANamespaceMakesItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	args.CloudMapNamespaceId, args.CloudMapNamespaceName = nil, nil
	children, out := runListenerOK(t, args)
	require.Equal(t, map[string]any{"name": "example-listener.internal", "vpc": subnetsVpc, "tags": tags("example-listener")},
		inputsOf(t, children, "example-listener-namespace"))
	require.Equal(t, "example-listener-namespace-id", inputsOf(t, children, "example-listener-cloudmap")["namespaceId"])
	require.Equal(t, "http://example-hooks.example-listener.internal:9020", out["internalUrl"])
}

func TestWebhookListenerRefusesHalfANamespace(t *testing.T) {
	args := exampleListenerArgs()
	args.CloudMapNamespaceId = nil
	requireInputError(t, args.Validate(), "cloudMapNamespaceId")
}

func TestWebhookListenerDerivesItsNamesFromItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	args.CloudMapServiceName, args.CloudMapServiceLogicalName, args.Family, args.LogGroupName = "", "", "", ""
	children, out := runListenerOK(t, args)
	require.Equal(t, "example-listener", inputsOf(t, children, "example-listener-cloudmap")["name"])
	require.Equal(t, "example-listener", inputsOf(t, children, "example-listener-task")["family"])
	require.Equal(t, "/ecs/example-listener", inputsOf(t, children, "example-listener-log-group")["name"])
	require.Contains(t, inputsOf(t, children, "example-listener-publish-failure")["alarmDescription"], "Read /ecs/example-listener for")
	require.Equal(t, "http://example-listener.example-namespace.internal.example:9020", out["internalUrl"])
}

// Unset, the size is 256 CPU units and 512 MiB, the service runs Fargate's LATEST platform, and
// the log group keeps 30 days.
func TestWebhookListenerSizesItsTaskByDefault(t *testing.T) {
	args := exampleListenerArgs()
	args.Cpu, args.Memory, args.LogRetentionDays = "", "", nil
	children, _ := runListenerOK(t, args)
	task := inputsOf(t, children, "example-listener-task")
	require.Equal(t, "256", task["cpu"])
	require.Equal(t, "512", task["memory"])
	require.Equal(t, float64(30), inputsOf(t, children, "example-listener-log-group")["retentionInDays"])
	require.NotContains(t, inputsOf(t, children, "example-listener-service"), "platformVersion")
}

func TestWebhookListenerPlatformVersionReachesTheService(t *testing.T) {
	args := exampleListenerArgs()
	args.PlatformVersion = "1.4.0"
	children, _ := runListenerOK(t, args)
	require.Equal(t, "1.4.0", inputsOf(t, children, "example-listener-service")["platformVersion"])
}

func TestWebhookListenerWithoutBaseTagsTagsTheServiceAlone(t *testing.T) {
	args := exampleListenerArgs()
	args.BaseTags = nil
	children, _ := runListenerOK(t, args)
	require.Equal(t, map[string]any{"service": "example-listener"}, inputsOf(t, children, "example-listener-task")["tags"])
}

func TestWebhookListenerMetricNamespaceDefaultsToItsName(t *testing.T) {
	args := exampleListenerArgs()
	args.MetricNamespace = ""
	children, _ := runListenerOK(t, args)
	require.Equal(t, "Envoy/example-listener", inputsOf(t, children, "example-listener-publish-failure")["namespace"])
}

func TestWebhookListenerRegionFallsBackToTheProviders(t *testing.T) {
	args := exampleListenerArgs()
	args.Region = ""
	children, _ := runListenerOK(t, args)
	options := containerDefinitions(t, children, "example-listener-task")[0]["logConfiguration"].(map[string]any)["options"].(map[string]any)
	require.Equal(t, providerRegion, options["awslogs-region"])
}

// Unset, the listener binds every address, so the target group reaches it, and keeps one copy of
// each stream, as aws:NatsService's one server holds.
func TestWebhookListenerEnvironmentDefaults(t *testing.T) {
	args := exampleListenerArgs()
	args.ListenHost, args.NatsReplicas = "", nil
	children, _ := runListenerOK(t, args)
	env := listenerEnv(t, children)
	require.Equal(t, "0.0.0.0", env["ENVOY_LISTEN_HOST"])
	require.Equal(t, "1", env["ENVOY_NATS_REPLICAS"])
}

func TestWebhookListenerWithoutAnAlarmTopicMakesItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	args.AlarmTopicArn = nil
	children, _ := runListenerOK(t, args)
	require.Equal(t, map[string]any{"tags": tags("example-listener"), "kmsMasterKeyId": "arn:example:example-listener-alarms-key"},
		inputsOf(t, children, "example-listener-alarms"))
	requireRegistered(t, children, topicType, "example-listener-alarms")
	alarm := inputsOf(t, children, "example-listener-publish-failure")
	require.Equal(t, []any{"arn:example:example-listener-alarms"}, alarm["alarmActions"])
	require.Equal(t, []any{"arn:example:example-listener-alarms"}, alarm["okActions"])
	requireNoneOf(t, children, "aws:sns/topicSubscription:TopicSubscription")
}

// Without the token's two inputs the component makes the token: 64 letters and digits in a secret
// of its own, which the container reads and the execution role may read, with the task
// definition after its version.
func TestWebhookListenerWithoutAnAPITokenMakesItsOwn(t *testing.T) {
	args := exampleListenerArgs()
	args.ApiTokenSecretArn, args.ApiTokenSecretVersionId = nil, nil
	children := runListenerWithRandom(t, args)
	require.Equal(t, map[string]any{"length": float64(64), "special": false}, inputsOf(t, children, "example-listener-api-token-value"))
	requireRegistered(t, children, randomPasswordType, "example-listener-api-token-value")
	requireRegistered(t, children, secretType, "example-listener-api-token")
	version := children["example-listener-api-token-version"]
	require.Equal(t, secretVersionType, version.Type)
	require.Equal(t, "example-listener-api-token-id", version.Inputs["secretId"].StringValue())
	value, secret := pulumitest.Plain(version.Inputs["secretString"])
	require.True(t, secret, "the token is a secret in state")
	require.Len(t, value.StringValue(), 64)
	require.Equal(t, readPolicy("arn:example:example-listener-api-token"),
		inputsOf(t, children, "example-listener-execution-api-token-read")["policy"])
	var tokenRef string
	for _, s := range containerDefinitions(t, children, "example-listener-task")[0]["secrets"].([]any) {
		if s.(map[string]any)["name"] == "ENVOY_API_TOKEN" {
			tokenRef = s.(map[string]any)["valueFrom"].(string)
		}
	}
	require.Equal(t, "arn:example:example-listener-api-token", tokenRef)
	require.Contains(t, children["example-listener-task"].RPC.GetDependencies(),
		"urn:pulumi:s::p::"+webhookListenerType+"$"+secretVersionType+"::example-listener-api-token-version")
}

// The token the component makes is a random password, so the component needs a random provider
// then, and refuses before it registers anything without one.
func TestWebhookListenerRefusesToMakeATokenWithoutARandomProvider(t *testing.T) {
	args := exampleListenerArgs()
	args.ApiTokenSecretArn, args.ApiTokenSecretVersionId = nil, nil
	m, _, err := runListener(t, args, true)
	require.ErrorContains(t, err, `envoy-infra:aws:WebhookListener needs a "random" provider in its providers option`)
	require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
}

func TestWebhookListenerRefusesHalfAnAPIToken(t *testing.T) {
	args := exampleListenerArgs()
	args.ApiTokenSecretVersionId = nil
	requireInputError(t, args.Validate(), "apiTokenSecretVersionId")
	args = exampleListenerArgs()
	args.ApiTokenSecretArn = nil
	requireInputError(t, args.Validate(), "apiTokenSecretArn")
}

// An empty webhooks list needs no target group: the service registers in no load balancer.
func TestWebhookListenerWithNoWebhookNeedsNoTargetGroup(t *testing.T) {
	args := exampleListenerArgs()
	noWebhooks(args)
	args.TargetGroupArn = nil
	children, _ := runListenerOK(t, args)
	service := inputsOf(t, children, "example-listener-service")
	require.NotContains(t, service, "loadBalancers")
	require.NotContains(t, service, "healthCheckGracePeriodSeconds", "a grace period is for load-balancer health alone")
}

// A listed webhook needs the consumer's public way in.
func TestWebhookListenerRefusesAWebhookWithoutATargetGroup(t *testing.T) {
	args := exampleListenerArgs()
	args.TargetGroupArn = nil
	err := args.Validate()
	requireInputError(t, err, "targetGroupArn")
	require.ErrorContains(t, err, "targetGroupArn is required while webhooks lists one")
}

// Without natsServiceArn the service waits for nothing but the resources its own inputs come from:
// the ordering is a resource option, which the service's inputs do not carry.
func TestWebhookListenerWithoutANatsServiceArnOrdersNothing(t *testing.T) {
	args := exampleListenerArgs()
	args.NatsServiceArn = nil
	children, _ := runListenerOK(t, args)
	service := children["example-listener-service"]
	require.ElementsMatch(t, inputDependencies(service), service.RPC.GetDependencies())
	require.Equal(t, exampleListenerChildren(t, true)["example-listener-service"].inputs,
		inputsOf(t, children, "example-listener-service"))
}

// With the required inputs alone, the listener makes everything it runs on.
func TestWebhookListenerWithTheRequiredInputsAloneMakesEverything(t *testing.T) {
	m := newMocks()
	var outputs map[string]any
	err := m.Run(func(ctx *pulumi.Context) error {
		prov, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		l, err := envoyaws.NewWebhookListener(ctx, "example-listener", minimalListenerArgs(), pulumi.Providers(prov, rnd))
		if err != nil {
			return err
		}
		outputs, err = awaitAny(ctx, map[string]pulumi.Output{
			"vpcId": l.VpcId, "subnetIds": l.SubnetIds, "securityGroupId": l.SecurityGroupId, "clusterArn": l.ClusterArn,
			"cloudMapNamespaceId": l.CloudMapNamespaceId, "cloudMapNamespaceName": l.CloudMapNamespaceName,
			"executionRoleArn": l.ExecutionRoleArn, "taskRoleArn": l.TaskRoleArn, "apiTokenSecretArn": l.ApiTokenSecretArn,
			"internalUrl": l.InternalUrl, "alarmTopicArn": l.AlarmTopicArn,
		})
		return err
	})
	require.NoError(t, err)
	children := childrenOf(t, m)
	requireOwnNetwork(t, children, "example-listener", map[string]any{"service": "example-listener"})
	require.Equal(t, map[string]any{
		"vpcId": "example-listener-vpc-id", "subnetIds": []string{"example-listener-private-0-id", "example-listener-private-1-id"},
		"securityGroupId": "example-listener-sg-id", "clusterArn": "arn:example:example-listener-cluster",
		"cloudMapNamespaceId": "example-listener-namespace-id", "cloudMapNamespaceName": "example-listener.internal",
		"executionRoleArn": "arn:example:role/example-listener-execution-role", "taskRoleArn": "arn:example:role/example-listener-task-role",
		"apiTokenSecretArn": "arn:example:example-listener-api-token",
		"internalUrl":       "http://example-listener.example-listener.internal:9020",
		"alarmTopicArn":     "arn:example:example-listener-alarms",
	}, outputs)
	env := listenerEnv(t, children)
	require.Equal(t, "0.0.0.0", env["ENVOY_LISTEN_HOST"])
	require.NotContains(t, env, "ENVOY_WEBHOOKS")
}

// A listener given a NATS service's own network, and not ordered after that service, still waits
// for that network's egress: the vpcId and subnetIds outputs of a network a component made carry
// it, so its first task can pull its image.
func TestWebhookListenerOnAnotherComponentsNetworkWaitsForItsEgress(t *testing.T) {
	m := newMocks()
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		prov, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		nats, err := envoyaws.NewNatsService(ctx, "example-nats", minimalNatsArgs(), pulumi.Providers(prov))
		if err != nil {
			return err
		}
		args := minimalListenerArgs()
		args.VpcId = nats.VpcId
		args.SubnetIds = []pulumi.StringInput{nats.SubnetIds.Index(pulumi.Int(0)), nats.SubnetIds.Index(pulumi.Int(1))}
		args.Clients = []envoyaws.TaskClientArgs{{Key: "nats", SecurityGroupId: nats.SecurityGroupId}}
		_, err = envoyaws.NewWebhookListener(ctx, "example-listener", args, pulumi.Providers(prov, rnd))
		return err
	}))
	deps := childrenOf(t, m)["example-listener-service"].RPC.GetDependencies()
	for _, egress := range []string{
		natGatewayType + "::example-nats-nat", routeTableAssociationType + "::example-nats-private-0-routes",
		routeTableAssociationType + "::example-nats-public-0-routes",
	} {
		require.Contains(t, deps, "urn:pulumi:s::p::"+natsServiceType+"$"+egress)
	}
}

// A listener's name too long for the roles it makes is refused, as a NATS service's is
// (TestNatsServiceRefusesANameTooLongForItsRoles), and one too long for a Cloud Map name too, which
// namePrefix does not shorten.
func TestWebhookListenerRefusesANameTooLongForItsRolesOrItsCloudMapNames(t *testing.T) {
	for _, row := range []struct {
		name, input string
		args        func() *envoyaws.WebhookListenerArgs
	}{
		{strings.Repeat("l", 42), "namePrefix", minimalListenerArgs},
		{strings.Repeat("l", 64), "cloudMapServiceName", func() *envoyaws.WebhookListenerArgs {
			a := minimalListenerArgs()
			a.NamePrefix = "example-"
			return a
		}},
		// With its own short service name, the namespace the component makes, <name>.internal, is
		// still refused on a first label of 64 characters.
		{strings.Repeat("l", 64), "cloudMapNamespaceName", func() *envoyaws.WebhookListenerArgs {
			a := minimalListenerArgs()
			a.NamePrefix, a.CloudMapServiceName = "example-", "hooks"
			return a
		}},
		// In a namespace the operator names, the service's name the component derives is still
		// refused on 64 characters.
		{strings.Repeat("l", 64), "cloudMapServiceName", func() *envoyaws.WebhookListenerArgs {
			a := minimalListenerArgs()
			a.NamePrefix = "example-"
			a.CloudMapNamespaceId, a.CloudMapNamespaceName = pulumi.String("ns-x"), pulumi.String("example.internal")
			return a
		}},
	} {
		m := newMocks()
		err := m.Run(func(ctx *pulumi.Context) error {
			_, err := envoyaws.NewWebhookListener(ctx, row.name, row.args())
			return err
		})
		requireInputError(t, err, row.input)
		require.Empty(t, m.Registrations(), "a refused component registers nothing")
	}
}

// The default log group /ecs/<name> is refused past 100 characters and not at exactly 100.
func TestWebhookListenerRefusesANameTooLongForItsDefaultLogGroup(t *testing.T) {
	args := exampleListenerArgs()
	args.LogGroupName = ""
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		_, err := envoyaws.NewWebhookListener(ctx, strings.Repeat("l", 96), args)
		return err
	})
	requireInputError(t, err, "logGroupName")
	require.Empty(t, m.Registrations(), "a refused component registers nothing")

	name := strings.Repeat("l", 95)
	m = newMocks()
	err = m.Run(func(ctx *pulumi.Context) error {
		provider, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewWebhookListener(ctx, name, args, pulumi.Providers(provider))
		return err
	})
	require.NoError(t, err)
	require.Equal(t, "/ecs/"+name, inputsOf(t, childrenOf(t, m), name+"-log-group")["name"])
}

// A cloudMapServiceName the operator gives is theirs: Cloud Map takes a dotted name of up to 127
// characters, as an SRV-style _name._tcp is, so the component bounds only the names it derives.
func TestWebhookListenerTakesALongDottedCloudMapServiceName(t *testing.T) {
	args := minimalListenerArgs()
	args.CloudMapServiceName = strings.Repeat("a", 31) + "." + strings.Repeat("b", 32)
	children := runListenerWithRandom(t, args)
	require.Contains(t, children, "example-listener-service")
}

// The listener's subnets may be another resource's outputs, unknown under preview: the VPC read
// from them is then unknown too, and the read is skipped rather than refused.
func TestWebhookListenerConstructTakesUnknownSubnetsUnderPreview(t *testing.T) {
	args := exampleListenerArgs()
	args.SecurityGroupId = nil
	args.IngressFromVpcCidr = true
	_, resp, err := construct(t, webhookListenerType, "example-listener", listenerInputsOf(t, args, unknownFromUpstream), true)
	require.NoError(t, err)
	require.True(t, resp.State.Get("vpcId").HasComputed(), "the vpcId output is unknown")
}

// With known subnets, vpcId is the first subnet's VPC, read through the provider.
func TestWebhookListenerConstructOutputsTheSubnetsVpc(t *testing.T) {
	_, resp, err := construct(t, webhookListenerType, "example-listener", listenerInputs(t, fromUpstream), true)
	require.NoError(t, err)
	require.Equal(t, subnetsVpc, resp.State.Get("vpcId").AsString())
}
