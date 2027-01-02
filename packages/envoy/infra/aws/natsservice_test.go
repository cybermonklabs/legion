package aws_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	awsprovider "github.com/sjawhar/envoy/infra/aws-provider"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	envoynats "github.com/sjawhar/envoy/infra/nats"
)

const (
	natsServiceType     = "envoy-infra:aws:NatsService"
	awsProviderType     = "pulumi:providers:aws"
	fileSystemType      = "aws:efs/fileSystem:FileSystem"
	securityGroupType   = "aws:ec2/securityGroup:SecurityGroup"
	ruleType            = "aws:ec2/securityGroupRule:SecurityGroupRule"
	mountTargetType     = "aws:efs/mountTarget:MountTarget"
	accessPointType     = "aws:efs/accessPoint:AccessPoint"
	logGroupType        = "aws:cloudwatch/logGroup:LogGroup"
	taskDefinitionType  = "aws:ecs/taskDefinition:TaskDefinition"
	cloudMapServiceType = "aws:servicediscovery/service:Service"
	ecsServiceType      = "aws:ecs/service:Service"
	metricFilterType    = "aws:cloudwatch/logMetricFilter:LogMetricFilter"

	componentURN = "urn:pulumi:s::p::" + natsServiceType + "::example-nats"
	providerURN  = "urn:pulumi:s::p::" + awsProviderType + "::example-aws"
	secretArn    = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/tailnet-oauth"
)

func newMocks() *pulumitest.Mocks {
	return &pulumitest.Mocks{ProviderVersions: map[string]string{"aws": awsprovider.Read().Version}, Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		switch args.TypeToken {
		case taskDefinitionType, cloudMapServiceType, fileSystemType, clusterType, topicType, secretType, kmsKeyType:
			return "", resource.PropertyMap{"arn": resource.NewProperty("arn:example:" + args.Name)}
		case roleType:
			return "", resource.PropertyMap{
				"arn":  resource.NewProperty("arn:example:role/" + args.Name),
				"name": resource.NewProperty(args.Name + "-autonamed"),
			}
		case secretVersionType:
			return "", resource.PropertyMap{"versionId": resource.NewProperty(args.Name + "-version-id")}
		case eipType:
			return "", resource.PropertyMap{"allocationId": resource.NewProperty(args.Name + "-allocation")}
		case randomPasswordType:
			return "", resource.PropertyMap{"result": resource.NewProperty(strings.Repeat("x", 64))}
		case ecsServiceType:
			return "arn:example:" + args.Name, resource.PropertyMap{"name": resource.NewProperty(args.Name + "-autonamed")}
		case "aws:lb/loadBalancer:LoadBalancer":
			return "", resource.PropertyMap{"arn": resource.NewProperty("arn:example:" + args.Name), "dnsName": resource.NewProperty("nlb.internal.example")}
		case "aws:lb/targetGroup:TargetGroup":
			return "", resource.PropertyMap{"arn": resource.NewProperty("arn:example:" + args.Name)}
		}
		return "", nil
	}, CallResult: mockAnswer}
}

const (
	providerRegion = "example-region-9"
	namedVpcCidr   = "10.9.0.0/16"
	subnetsVpc     = "example-subnet-vpc"
	mockAccount    = "000000000000"
	mockCallerArn  = "arn:aws:sts::" + mockAccount + ":assumed-role/example-applier/session"
)

const localZone = providerRegion + "-lax-1a"

func availabilityZonesOnly(args resource.PropertyMap) bool {
	filters, ok := args["filters"]
	if !ok || !filters.IsArray() {
		return false
	}
	for _, f := range filters.ArrayValue() {
		filter := f.ObjectValue()
		if filter["name"].StringValue() != "opt-in-status" {
			continue
		}
		for _, v := range filter["values"].ArrayValue() {
			if v.StringValue() == "opt-in-not-required" {
				return true
			}
		}
	}
	return false
}

func mockAnswer(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	switch args.Token {
	case "aws:index/getRegion:getRegion":
		return resource.PropertyMap{"region": resource.NewProperty(providerRegion), "name": resource.NewProperty(providerRegion)}, nil
	case "aws:index/getAvailabilityZones:getAvailabilityZones":
		names := []string{localZone, providerRegion + "a", providerRegion + "b", providerRegion + "c"}
		if availabilityZonesOnly(args.Args) {
			names = names[1:]
		}
		values := make([]resource.PropertyValue, len(names))
		for i, n := range names {
			values[i] = resource.NewProperty(n)
		}
		return resource.PropertyMap{"names": resource.NewProperty(values)}, nil
	case "aws:ec2/getVpc:getVpc":
		return resource.PropertyMap{"id": args.Args["id"], "cidrBlock": resource.NewProperty(namedVpcCidr)}, nil
	case "aws:ec2/getSubnet:getSubnet":
		return resource.PropertyMap{"id": args.Args["id"], "vpcId": resource.NewProperty(subnetsVpc)}, nil
	case "aws:vpc/getSecurityGroupRules:getSecurityGroupRules":
		return resource.PropertyMap{"ids": resource.NewProperty([]resource.PropertyValue{resource.NewProperty("example-rule")})}, nil
	case "aws:vpc/getSecurityGroupRule:getSecurityGroupRule":
		return resource.PropertyMap{
			"securityGroupRuleId": args.Args["securityGroupRuleId"], "ipProtocol": resource.NewProperty("tcp"),
			"fromPort": resource.NewProperty(4222.0), "toPort": resource.NewProperty(4222.0),
		}, nil
	case "aws:index/getCallerIdentity:getCallerIdentity":
		return resource.PropertyMap{
			"accountId": resource.NewProperty(mockAccount), "arn": resource.NewProperty(mockCallerArn),
			"userId": resource.NewProperty("AROAEXAMPLE:session"), "id": resource.NewProperty(mockAccount),
		}, nil
	}
	return args.Args, nil
}

func childrenOf(t *testing.T, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	children := map[string]pulumitest.Registration{}
	for _, r := range m.Registrations() {
		if strings.HasPrefix(r.Type, "pulumi:providers:") || strings.HasPrefix(r.Type, "envoy-infra:") {
			continue
		}
		_, dup := children[r.Name]
		require.False(t, dup, "%s is registered twice", r.Name)
		children[r.Name] = r
	}
	return children
}

func awaitOutputs(ctx *pulumi.Context, outputs map[string]pulumi.StringOutput) (map[string]string, error) {
	values := map[string]string{}
	for name, output := range outputs {
		result, err := internals.UnsafeAwaitOutput(ctx.Context(), output)
		if err != nil {
			return nil, err
		}
		values[name] = result.Value.(string)
	}
	return values, nil
}

var exampleOutputs = map[string]string{
	"serviceArn":        "arn:example:example-nats-service",
	"serviceName":       "example-nats-service-autonamed",
	"efsId":             "example-nats-efs-id",
	"logGroupName":      "/ecs/envoy-nats",
	"taskDefinitionArn": "arn:example:example-nats-task",
	"internalUrl":       "nats://example-bus.example-namespace.internal.example:4222",
	"metricNamespace":   "example/NATS",
}

func run(t *testing.T, args *envoyaws.NatsServiceArgs, withProvider bool) (*pulumitest.Mocks, map[string]string, error) {
	t.Helper()
	m := newMocks()
	var out map[string]string
	err := m.Run(func(ctx *pulumi.Context) error {
		var opts []pulumi.ResourceOption
		if withProvider {
			prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
			if err != nil {
				return err
			}
			opts = append(opts, pulumi.Providers(prov))
		}
		n, err := envoyaws.NewNatsService(ctx, "example-nats", args, opts...)
		if err != nil {
			return err
		}
		out, err = awaitOutputs(ctx, map[string]pulumi.StringOutput{
			"serviceArn": n.ServiceArn, "serviceName": n.ServiceName, "efsId": n.EfsId,
			"logGroupName": n.LogGroupName, "taskDefinitionArn": n.TaskDefinitionArn,
			"internalUrl": n.InternalUrl, "metricNamespace": n.MetricNamespace,
		})
		return err
	})
	return m, out, err
}

func exampleAuthorization() *envoyaws.AuthorizationArgs {
	return &envoyaws.AuthorizationArgs{
		Users: []envoyaws.UserArgs{
			{
				Name:      "example-listener",
				NKey:      "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO",
				Publish:   &envoynats.RulesArgs{Allow: []string{"envoy.example.>"}, Deny: []string{"envoy.example.private"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX.>", "notifications.café.>"}},
				HasSeed:   true,
			},
			{
				Name:      "example-daemon",
				NKey:      "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG",
				Publish:   &envoynats.RulesArgs{Allow: []string{"$JS.API.>"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX.>", "legion.work workers"}},
				HasSeed:   true,
			},
			{
				Name:      "example-fallback",
				NKey:      "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD",
				Publish:   &envoynats.RulesArgs{Allow: []string{"envoy.public.request"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"envoy.public.reply"}},
			},
			{Name: "example-pending", HasSeed: true},
			authServiceUser(),
		},
		NoAuthUser: "example-fallback",
		Callout:    authCallout(),
	}
}

func exampleArgs() *envoyaws.NatsServiceArgs {
	return &envoyaws.NatsServiceArgs{
		EcsExec:       true,
		Authorization: exampleAuthorization(),
		NatsReplicas:  pulumi.IntRef(1),
		ConfigHeader:  []string{"Rendered by envoy-infra from placeholder inputs.", "Public keys only."},
		ServerArgs:    []string{"--jetstream", "--store_dir", "/data", "--port", "4222", "--http_port", "8222"},
		ConfigPath:    pulumi.StringRef("/tmp/nats-server.conf"),

		NatsImage:              "example.registry/nats@sha256:" + strings.Repeat("1", 64),
		TailscaleImage:         "example.registry/tailscale@sha256:" + strings.Repeat("0", 64),
		TailnetHostname:        "envoy-nats",
		TailnetTags:            []string{"tag:example-a", "tag:example-b"},
		TailnetClientSecretArn: pulumi.String(secretArn),

		Region:           "example-region-1",
		VpcId:            pulumi.String("example-vpc"),
		SubnetIds:        []pulumi.StringInput{pulumi.String("example-subnet-a"), pulumi.String("example-subnet-b")},
		SecurityGroupId:  pulumi.String("example-nats-sg"),
		ClusterArn:       pulumi.String("example-cluster-arn"),
		ExecutionRoleArn: pulumi.String("example-execution-role-arn"),
		TaskRoleArn:      pulumi.String("example-task-role-arn"),

		CloudMapNamespaceId:        pulumi.String("example-namespace-id"),
		CloudMapNamespaceName:      pulumi.String("example-namespace.internal.example"),
		CloudMapServiceName:        "example-bus",
		CloudMapServiceLogicalName: "example-nats-cloudmap",

		Family:           "example-nats-family",
		LogGroupName:     "/ecs/envoy-nats",
		LogRetentionDays: pulumi.IntRef(7),
		Cpu:              "256",
		Memory:           "1024",
		PlatformVersion:  "LATEST",

		BaseTags:                      map[string]string{"project": "example-project", "env": "example-env"},
		MetricNamespace:               "example/NATS",
		MetricFilterLogicalNamePrefix: "example-bus",
	}
}

func noAuthorization(a *envoyaws.NatsServiceArgs) {
	a.Authorization, a.ConfigHeader, a.ConfigPath = nil, nil, nil
}

func readGolden(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(text)
}

func tags(service string) map[string]any {
	return map[string]any{"project": "example-project", "env": "example-env", "service": service}
}

type child struct {
	typ    string
	inputs map[string]any
}

func fileSystem(service string) child {
	return child{fileSystemType, map[string]any{
		"encrypted": true, "performanceMode": "generalPurpose", "throughputMode": "elastic", "tags": tags(service),
	}}
}

func securityGroup(description, service string) child {
	return child{securityGroupType, map[string]any{"vpcId": "example-vpc", "description": description, "tags": tags(service)}}
}

func nfsRule(direction, group, source string) child {
	return child{ruleType, map[string]any{
		"type": direction, "securityGroupId": group, "fromPort": float64(2049), "toPort": float64(2049),
		"protocol": "tcp", "sourceSecurityGroupId": source,
	}}
}

func mountTarget(fileSystem, subnet, group string) child {
	return child{mountTargetType, map[string]any{
		"fileSystemId": fileSystem, "subnetId": subnet, "securityGroups": []any{group},
	}}
}

func accessPoint(fileSystem string, id float64, path, permissions, service string) child {
	return child{accessPointType, map[string]any{
		"fileSystemId": fileSystem,
		"posixUser":    map[string]any{"uid": id, "gid": id},
		"rootDirectory": map[string]any{
			"path":         path,
			"creationInfo": map[string]any{"ownerUid": id, "ownerGid": id, "permissions": permissions},
		},
		"tags": tags(service),
	}}
}

func efsVolume(name, fileSystem, accessPoint string) map[string]any {
	return map[string]any{"name": name, "efsVolumeConfiguration": map[string]any{
		"fileSystemId": fileSystem, "transitEncryption": "ENABLED",
		"authorizationConfig": map[string]any{"accessPointId": accessPoint, "iam": "DISABLED"},
	}}
}

func metricFilter(pattern, metric string) child {
	return child{metricFilterType, map[string]any{
		"logGroupName": "/ecs/envoy-nats",
		"pattern":      pattern,
		"metricTransformation": map[string]any{
			"name": metric, "namespace": "example/NATS", "value": "1", "defaultValue": "0",
		},
	}}
}

func exampleChildren() map[string]child {
	return map[string]child{
		"example-nats-efs":         fileSystem("example-nats"),
		"example-nats-efs-sg":      securityGroup("EFS mount targets for NATS JetStream storage", "example-nats-efs"),
		"example-nats-efs-ingress": nfsRule("ingress", "example-nats-efs-sg-id", "example-nats-sg"),
		"example-nats-nfs-egress":  nfsRule("egress", "example-nats-sg", "example-nats-efs-sg-id"),
		"example-nats-efs-mt-0":    mountTarget("example-nats-efs-id", "example-subnet-a", "example-nats-efs-sg-id"),
		"example-nats-efs-mt-1":    mountTarget("example-nats-efs-id", "example-subnet-b", "example-nats-efs-sg-id"),
		"example-nats-efs-ap":      accessPoint("example-nats-efs-id", 1000, "/nats-data", "755", "example-nats"),
		"example-nats-log-group": {logGroupType, map[string]any{
			"name": "/ecs/envoy-nats", "retentionInDays": float64(7), "tags": tags("example-nats"),
		}},
		"example-nats-tsnet-efs":         fileSystem("example-nats-tsnet"),
		"example-nats-tsnet-efs-sg":      securityGroup("EFS mount targets for example-nats tsnet state", "example-nats-tsnet-efs"),
		"example-nats-tsnet-efs-ingress": nfsRule("ingress", "example-nats-tsnet-efs-sg-id", "example-nats-sg"),
		"example-nats-tsnet-nfs-egress":  nfsRule("egress", "example-nats-sg", "example-nats-tsnet-efs-sg-id"),
		"example-nats-tsnet-efs-mt-0":    mountTarget("example-nats-tsnet-efs-id", "example-subnet-a", "example-nats-tsnet-efs-sg-id"),
		"example-nats-tsnet-efs-mt-1":    mountTarget("example-nats-tsnet-efs-id", "example-subnet-b", "example-nats-tsnet-efs-sg-id"),
		"example-nats-tsnet-efs-ap":      accessPoint("example-nats-tsnet-efs-id", 0, "/tsnet-state", "700", "example-nats-tsnet-ap"),
		"example-nats-task": {taskDefinitionType, map[string]any{
			"family":                  "example-nats-family",
			"cpu":                     "256",
			"memory":                  "1024",
			"networkMode":             "awsvpc",
			"requiresCompatibilities": []any{"FARGATE"},
			"executionRoleArn":        "example-execution-role-arn",
			"taskRoleArn":             "example-task-role-arn",
			"volumes": []any{
				efsVolume("nats-data", "example-nats-efs-id", "example-nats-efs-ap-id"),
				efsVolume("tsnet-state", "example-nats-tsnet-efs-id", "example-nats-tsnet-efs-ap-id"),
			},
			"tags": tags("example-nats"),
		}},
		"example-nats-cloudmap": {cloudMapServiceType, map[string]any{
			"name":        "example-bus",
			"namespaceId": "example-namespace-id",
			"dnsConfig": map[string]any{
				"namespaceId":   "example-namespace-id",
				"routingPolicy": "MULTIVALUE",
				"dnsRecords":    []any{map[string]any{"type": "A", "ttl": float64(10)}},
			},
			"healthCheckCustomConfig": map[string]any{},
			"tags":                    tags("example-nats"),
		}},
		"example-nats-service": {ecsServiceType, map[string]any{
			"name":                            "example-nats-service",
			"waitForSteadyState":              true,
			"deploymentCircuitBreaker":        map[string]any{"enable": true, "rollback": true},
			"cluster":                         "example-cluster-arn",
			"taskDefinition":                  "arn:example:example-nats-task",
			"desiredCount":                    float64(1),
			"launchType":                      "FARGATE",
			"platformVersion":                 "LATEST",
			"availabilityZoneRebalancing":     "DISABLED",
			"deploymentMaximumPercent":        float64(100),
			"deploymentMinimumHealthyPercent": float64(0),
			"enableExecuteCommand":            true,
			"healthCheckGracePeriodSeconds":   float64(90 * 60),
			"networkConfiguration": map[string]any{
				"subnets":        []any{"example-subnet-a", "example-subnet-b"},
				"securityGroups": []any{"example-nats-sg"},
				"assignPublicIp": false,
			},
			"serviceRegistries": map[string]any{"registryArn": "arn:example:example-nats-cloudmap"},
			"tags":              tags("example-nats"),
		}},
		"example-bus-route-disconnect-filter": metricFilter(`"Router connection closed"`, "RouteDisconnections"),
		"example-bus-slow-consumer-filter":    metricFilter(`"Slow Consumer Detected"`, "SlowConsumers"),
		"example-bus-jetstream-error-filter": metricFilter(
			`?"JetStream out of" ?"JetStream failed to store" ?"JetStream being DISABLED" ?"NO quorum, stalled" ?"JetStream file resource limits exceeded for server"`,
			"JetStreamErrors"),
		"example-bus-auth-error-filter": metricFilter(
			`?"authentication error" ?"Subscription Violation" ?"Publish Violation"`, "AuthErrors"),
	}
}

func referenceNatsChildren(t *testing.T, children map[string]pulumitest.Registration) map[string]pulumitest.Registration {
	t.Helper()
	released := make(map[string]pulumitest.Registration)
	for name, expected := range exampleChildren() {
		r, ok := children[name]
		require.True(t, ok, "the released child %s must still be registered", name)
		require.Equal(t, expected.typ, r.Type)
		if name == "example-nats-task" {
			r.Inputs = maps.Clone(r.Inputs)
			delete(r.Inputs, "containerDefinitions")
		}
		released[name] = r
	}
	return released
}

func requireChildren(t *testing.T, want map[string]child, got map[string]pulumitest.Registration) {
	t.Helper()
	require.ElementsMatch(t, slices.Collect(maps.Keys(want)), slices.Collect(maps.Keys(got)), "children's names")
	for name, w := range want {
		require.Equal(t, w.typ, got[name].Type, "%s's type", name)
		require.Equal(t, w.inputs, got[name].Inputs.Mappable(), "%s's inputs", name)
	}
}

func requireWaitsFor(t *testing.T, children map[string]pulumitest.Registration, dependent string, prerequisites ...string) {
	t.Helper()
	service := children[dependent]
	require.NotNil(t, service.RPC, "%s must be registered", dependent)
	for _, name := range prerequisites {
		r := children[name]
		require.NotNil(t, r.RPC, "%s must be registered", name)
		parent := resource.URN(r.RPC.GetParent())
		urn := resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), tokens.Type(r.Type), r.Name)
		require.Contains(t, service.RPC.GetDependencies(), string(urn), "%s must wait for %s", dependent, name)
	}
}

func requireWaitsForNetwork(t *testing.T, children map[string]pulumitest.Registration, dependent, network string) {
	t.Helper()
	requireWaitsFor(t, children, dependent,
		network+"-nat",
		network+"-private-routes", network+"-private-0-routes", network+"-private-1-routes",
		network+"-public-routes", network+"-public-0-routes", network+"-public-1-routes")
}

// If this test fails because it is brittle, delete it.
func TestNatsServiceRegistersTheReferenceChildren(t *testing.T) {
	t.Run("scoped authorization", func(t *testing.T) {
		m, out, err := run(t, exampleArgs(), true)
		require.NoError(t, err)

		require.Equal(t, "example-nats", m.One(t, natsServiceType).Name)
		children := childrenOf(t, m)
		requireChildren(t, exampleChildren(), referenceNatsChildren(t, children))
		require.Contains(t, children["example-nats-service"].RPC.GetIgnoreChanges(), "name")
		for name, c := range children {
			require.Equal(t, componentURN, c.RPC.GetParent(), "%s's parent is the component", name)
			require.Contains(t, c.RPC.GetProvider(), providerURN+"::", "%s uses the aws provider the component was given", name)
			require.Empty(t, c.RPC.GetAliases(), "%s is adopted from nothing", name)
		}
		var mounts, nfs []string
		for name, child := range children {
			switch {
			case child.Type == mountTargetType:
				mounts = append(mounts, name)
			case child.Type == ruleType && (strings.HasSuffix(name, "-efs-ingress") || strings.HasSuffix(name, "-nfs-egress")):
				nfs = append(nfs, name)
			}
		}
		require.Len(t, mounts, 4)
		require.Len(t, nfs, 4)
		require.Equal(t, exampleOutputs, out)
	})
	t.Run("absent authorization", func(t *testing.T) {
		args := exampleArgs()
		noAuthorization(args)
		m, _, err := run(t, args, true)
		require.ErrorContains(t, err, "authorization")
		require.Equal(t, []string{awsProviderType}, m.Types())
	})
}

func TestNatsServiceWaitForSteadyState(t *testing.T) {
	t.Run("unset waits for the service", func(t *testing.T) {
		m, _, err := run(t, exampleArgs(), true)
		require.NoError(t, err)
		require.True(t, m.One(t, ecsServiceType).Inputs["waitForSteadyState"].BoolValue())
	})
	for _, v := range []bool{true, false} {
		t.Run(fmt.Sprintf("%v reaches the service", v), func(t *testing.T) {
			args := exampleArgs()
			args.WaitForSteadyState = pulumi.BoolRef(v)
			m, _, err := run(t, args, true)
			require.NoError(t, err)
			require.Equal(t, resource.NewProperty(v), m.One(t, ecsServiceType).Inputs["waitForSteadyState"])
		})
	}
}

func TestNatsServiceAdoptAliasesEachChildToItsRootLevelName(t *testing.T) {
	args := exampleArgs()
	args.Adopt = true
	m, _, err := run(t, args, true)
	require.NoError(t, err)
	requireAdopted(t, exampleChildren(), referenceNatsChildren(t, childrenOf(t, m)))
}

func requireAdopted(t *testing.T, want map[string]child, children map[string]pulumitest.Registration) {
	t.Helper()
	require.ElementsMatch(t, slices.Collect(maps.Keys(want)), slices.Collect(maps.Keys(children)), "children's names")
	for name, c := range children {
		aliases := c.RPC.GetAliases()
		require.Len(t, aliases, 1, "aliases of %s", name)
		spec := aliases[0].GetSpec()
		require.NotNil(t, spec, "%s's alias is a spec", name)
		require.Empty(t, spec.GetName(), "%s's alias keeps its own name", name)
		require.Empty(t, spec.GetType(), "%s's alias keeps its own type", name)
		require.True(t, spec.GetNoParent(), "%s's alias has no parent", name)
	}
}

// If this test fails because it is brittle, delete it.
func TestNatsServiceEphemeralTailnetKey(t *testing.T) {
	args := exampleArgs()
	args.TailnetEphemeral = true
	m, _, err := run(t, args, true)
	require.NoError(t, err)
	definitions := containerDefinitions(t, childrenOf(t, m), "example-nats-task")
	require.Equal(t, "tailscale-sidecar", definitions[1]["name"])
	require.Contains(t, definitions[1]["command"].([]any)[0], "?ephemeral=true&")
}

func TestNatsServiceRefusesWithoutAnAWSProviderBeforeRegistering(t *testing.T) {
	m, _, err := run(t, exampleArgs(), false)
	require.ErrorContains(t, err, `envoy-infra:aws:NatsService needs a "aws" provider in its providers option`)
	require.Empty(t, m.Types())
}

func TestNatsServiceValidate(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(*envoyaws.NatsServiceArgs)
		err    string
	}{
		{
			name:   "an authorization core refuses",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.Authorization.Users[0].NKey = "UNOTAKEY" },
			err:    `authorization: users[0] "example-listener"`,
		},
		{
			name:   "an authorization with no config header",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.ConfigHeader = nil },
			err:    "configHeader is required with authorization",
		},
		{
			name:   "an authorization with no config path",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.ConfigPath = nil },
			err:    "configPath is required with authorization",
		},
		{
			name:   "an authorization with a blank config path",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.ConfigPath = pulumi.StringRef("") },
			err:    "configPath is required with authorization",
		},
		{
			name:   "a config header with no authorization",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.Authorization = nil },
			err:    "configHeader is given for authorization, which is not given",
		},
		{
			name:   "a config path with no authorization",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.Authorization, a.ConfigHeader = nil, nil },
			err:    "configPath is given for authorization, which is not given",
		},
		{
			name:   "a config header line holding a line break",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.ConfigHeader = []string{"one\ntwo"} },
			err:    "configHeader: header[0] holds a line break",
		},
		{
			name:   "a server argument that loads another configuration, with authorization",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.ServerArgs = append(a.ServerArgs, "-c", "/tmp/other.conf") },
			err:    "serverArgs[7] sets nats-server's -c, which loads another configuration file in place of the rendered one",
		},
		{
			name:   "no subnet",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.SubnetIds = nil },
			err:    "subnetIds names no subnet",
		},
		{
			name:   "no tailnet tag",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.TailnetTags = nil },
			err:    "tailnetTags names no tag",
		},
		{
			name:   "base tags holding service",
			mutate: func(a *envoyaws.NatsServiceArgs) { a.BaseTags["service"] = "example" },
			err:    `baseTags holds "service"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleArgs()
			row.mutate(args)
			require.ErrorContains(t, args.Validate(), row.err)
		})
	}
	require.NoError(t, exampleArgs().Validate())
	unauthorized := exampleArgs()
	noAuthorization(unauthorized)
	require.Error(t, unauthorized.Validate())
}

func TestNatsServiceRefusesAnInvalidInputBeforeRegistering(t *testing.T) {
	args := exampleArgs()
	args.SubnetIds = nil
	m, _, err := run(t, args, true)
	require.ErrorContains(t, err, "envoy-infra:aws:NatsService example-nats: subnetIds names no subnet")
	require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
}

var upstream = resource.URN("urn:pulumi:s::p::example:index:Network::network")

const constructedURN = "urn:pulumi:stack::project::" + natsServiceType + "::example-nats"

var (
	stringInputType    = reflect.TypeFor[pulumi.StringInput]()
	stringPtrInputType = reflect.TypeFor[pulumi.StringPtrInput]()
)

func literal(t *testing.T, in pulumi.StringInput) string {
	t.Helper()
	s, ok := in.(pulumi.String)
	require.True(t, ok, "an example Input field holds a pulumi.String, not %T", in)
	return string(s)
}

func inputs(t *testing.T, args any, input func(string) property.Value) map[string]property.Value {
	t.Helper()
	return propertyValue(t, reflect.ValueOf(args), input).AsMap().AsMap()
}

func propertyValue(t *testing.T, v reflect.Value, input func(string) property.Value) property.Value {
	t.Helper()
	if v.Type() == stringInputType || v.Type() == stringPtrInputType {
		return input(literal(t, v.Interface().(pulumi.StringInput)))
	}
	switch v.Kind() {
	case reflect.Interface:
		return propertyValue(t, v.Elem(), input)
	case reflect.Pointer:
		return propertyValue(t, v.Elem(), input)
	case reflect.String:
		return property.New(v.String())
	case reflect.Bool:
		return property.New(v.Bool())
	case reflect.Int:
		return property.New(float64(v.Int()))
	case reflect.Slice:
		items := make([]property.Value, v.Len())
		for i := range items {
			items[i] = propertyValue(t, v.Index(i), input)
		}
		return property.New(property.NewArray(items))
	case reflect.Map:
		m := make(map[string]property.Value, v.Len())
		for iter := v.MapRange(); iter.Next(); {
			m[iter.Key().String()] = propertyValue(t, iter.Value(), input)
		}
		return property.New(property.NewMap(m))
	case reflect.Struct:
		m := map[string]property.Value{}
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				continue
			}
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("pulumi"), ",")
			m[name] = propertyValue(t, v.Field(i), input)
		}
		return property.New(property.NewMap(m))
	}
	t.Fatalf("no property value for a %s", v.Type())
	return property.Value{}
}

func fromUpstream(v string) property.Value {
	return property.New(v).WithDependencies([]resource.URN{upstream})
}

func unknownFromUpstream(string) property.Value {
	return property.New(property.Computed).WithDependencies([]resource.URN{upstream})
}

func construct(t *testing.T, typ, name string, inputs map[string]property.Value, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	resp, err := pulumitest.Construct(t, m, typ, name, inputs, dryRun, map[tokens.Package]p.ProviderReference{
		"aws": {Urn: resource.URN(providerURN), ID: "example-aws-id"},
	})
	return m, resp, err
}

// If this test fails because it is brittle, delete it.
func TestConstructTakesEveryInputFieldFromAnotherResource(t *testing.T) {
	m, _, err := construct(t, natsServiceType, "example-nats", inputs(t, exampleArgs(), fromUpstream), false)
	require.NoError(t, err)

	children := childrenOf(t, m)
	requireChildren(t, exampleChildren(), referenceNatsChildren(t, children))
	for name, c := range children {
		require.Equal(t, constructedURN, c.RPC.GetParent(), "%s's parent is the component", name)
		require.Contains(t, c.RPC.GetProvider(), providerURN+"::", "%s uses the aws provider the component was given", name)
	}
	for _, dep := range []struct{ child, input string }{
		{"example-nats-efs-sg", "vpcId"},
		{"example-nats-tsnet-efs-sg", "vpcId"},
		{"example-nats-efs-ingress", "sourceSecurityGroupId"},
		{"example-nats-tsnet-nfs-egress", "securityGroupId"},
		{"example-nats-efs-mt-0", "subnetId"},
		{"example-nats-tsnet-efs-mt-1", "subnetId"},
		{"example-nats-task", "executionRoleArn"},
		{"example-nats-task", "taskRoleArn"},
		{"example-nats-task", "containerDefinitions"},
		{"example-nats-cloudmap", "namespaceId"},
		{"example-nats-service", "cluster"},
		{"example-nats-service", "networkConfiguration"},
	} {
		require.Contains(t, children[dep.child].RPC.GetPropertyDependencies()[dep.input].GetUrns(), string(upstream),
			"%s's %s depends on the resource its input comes from", dep.child, dep.input)
	}
}

func TestNatsServiceConstructRefusesOpenAuthorization(t *testing.T) {
	for _, test := range []struct {
		name, want string
		edit       func(map[string]property.Value)
	}{
		{"omitted authorization", "authorization: callout is required", func(in map[string]property.Value) {
			delete(in, "authorization")
			delete(in, "configHeader")
			delete(in, "configPath")
		}},
		{"empty authorization", "authorization", func(in map[string]property.Value) {
			in["authorization"] = property.New(property.NewMap(map[string]property.Value{}))
		}},
		{"empty static user list", "authorization: users: at least one user is required", func(in map[string]property.Value) {
			args := exampleArgs()
			args.Authorization.Users = []envoyaws.UserArgs{}
			args.Authorization.NoAuthUser = ""
			in["authorization"] = inputs(t, args, fromUpstream)["authorization"]
		}},
		{"pending users only", "every user is pending", func(in map[string]property.Value) {
			args := exampleArgs()
			args.Authorization.Users = []envoyaws.UserArgs{{Name: "pending", HasSeed: true}}
			args.Authorization.NoAuthUser = ""
			in["authorization"] = inputs(t, args, fromUpstream)["authorization"]
		}},
		{"unrestricted anonymous user", "authorization", func(in map[string]property.Value) {
			args := exampleArgs()
			for i := range args.Authorization.Users {
				if u := &args.Authorization.Users[i]; u.Name == args.Authorization.NoAuthUser {
					u.Publish = &envoynats.RulesArgs{Allow: []string{">"}}
					u.Subscribe = &envoynats.RulesArgs{Allow: []string{">"}}
				}
			}
			in["authorization"] = inputs(t, args, fromUpstream)["authorization"]
		}},
		{"anonymous wildcard with unrelated deny", "authorization", func(in map[string]property.Value) {
			args := exampleArgs()
			for i := range args.Authorization.Users {
				if u := &args.Authorization.Users[i]; u.Name == args.Authorization.NoAuthUser {
					u.Publish = &envoynats.RulesArgs{Allow: []string{">"}, Deny: []string{"example.unrelated"}}
				}
			}
			in["authorization"] = inputs(t, args, fromUpstream)["authorization"]
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			in := inputs(t, exampleArgs(), fromUpstream)
			test.edit(in)
			m, _, err := construct(t, natsServiceType, "example-nats", in, true)
			require.ErrorContains(t, err, test.want)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestNatsServiceConstructChecksAnonymousSubjectScope(t *testing.T) {
	t.Parallel()
	protectedDenies := []string{
		"notifications.envoy.hold.barrier",
		"notifications.envoy.mailbox.hold.barrier",
		"notifications.envoy.mailbox.role.*.hold.barrier",
		"$JS.FC.KV_envoy_context_records.>",
		"$JS.FC._.*.KV_envoy_context_records.>",
	}
	for _, row := range []struct {
		name      string
		publish   *envoynats.RulesArgs
		subscribe *envoynats.RulesArgs
		refuse    string
	}{
		{
			name:      "wildcards covering all subject lengths",
			publish:   &envoynats.RulesArgs{Allow: []string{"*", "*.>"}, Deny: protectedDenies},
			subscribe: &envoynats.RulesArgs{Allow: []string{"envoy.public.reply"}},
			refuse:    "publish.allow[0]",
		},
		{
			name:      "unscoped queue subscription with a wildcard deny",
			publish:   &envoynats.RulesArgs{Allow: []string{"envoy.public.request"}},
			subscribe: &envoynats.RulesArgs{Allow: []string{"*.> workers"}, Deny: []string{"private.>"}},
			refuse:    "subscribe.allow[0]",
		},
		{
			name:      "scoped anonymous subjects with a wildcard deny",
			publish:   &envoynats.RulesArgs{Allow: []string{"public.>"}, Deny: []string{"*.private.>"}},
			subscribe: &envoynats.RulesArgs{Allow: []string{"public.* workers"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleArgs()
			for i := range args.Authorization.Users {
				u := &args.Authorization.Users[i]
				switch u.Name {
				case "example-listener":
					u.Publish = &envoynats.RulesArgs{Allow: []string{">"}, Deny: protectedDenies}
				case "example-fallback":
					u.Publish, u.Subscribe = row.publish, row.subscribe
				}
			}
			m, _, err := construct(t, natsServiceType, "example-nats", inputs(t, args, fromUpstream), row.refuse != "")
			if row.refuse != "" && err != nil {
				require.ErrorContains(t, err, "authorization.noAuthUser")
				require.ErrorContains(t, err, row.refuse)
				require.Empty(t, m.Registrations())
				return
			}
			require.NoError(t, err)
			command := renderedContainerOf(t, childrenOf(t, m), "example-nats-task", "nats").Command
			require.Len(t, command, 1)
			if row.refuse != "" {
				t.Fatalf("Construct accepted anonymous %s and registered this command:\n%s", row.refuse, command[0])
			}
			require.Contains(t, command[0], `no_auth_user: "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD"`)
			require.Contains(t, command[0], `"publish": {"allow": ["public.>"], "deny": ["*.private.>"]}`)
			require.Contains(t, command[0], `"subscribe": {"allow": ["public.* workers"]}`)
			require.Contains(t, command[0], `"publish": {"allow": [">"], "deny": [`)
		})
	}
}

func TestNatsServiceAllowsJetStreamRecoveryBeforeStoppingTheTask(t *testing.T) {
	m, _, err := run(t, exampleArgs(), true)
	require.NoError(t, err)
	var containers []struct {
		Name        string
		HealthCheck struct {
			Interval    int
			Retries     int
			StartPeriod int
		}
	}
	require.NoError(t, json.Unmarshal([]byte(m.One(t, taskDefinitionType).Inputs["containerDefinitions"].StringValue()), &containers))
	for _, c := range containers {
		if c.Name != "nats" {
			continue
		}
		require.LessOrEqual(t, c.HealthCheck.StartPeriod, 300)
		require.LessOrEqual(t, c.HealthCheck.Interval, 300)
		require.LessOrEqual(t, c.HealthCheck.Retries, 10)
		require.Greater(t, c.HealthCheck.StartPeriod+c.HealthCheck.Retries*c.HealthCheck.Interval, 120)
		service := m.One(t, ecsServiceType)
		require.GreaterOrEqual(t, service.Inputs["healthCheckGracePeriodSeconds"].V, float64(90*60))
		timeouts := service.RPC.GetCustomTimeouts()
		for _, timeout := range []string{timeouts.GetCreate(), timeouts.GetUpdate()} {
			wait, err := time.ParseDuration(timeout)
			require.NoError(t, err)
			require.Greater(t, wait, 90*time.Minute)
		}
		return
	}
	t.Fatal("the ECS task has no NATS container")
}

// If this test fails because it is brittle, delete it.
func TestConstructTakesUnknownInputFieldsUnderPreview(t *testing.T) {
	m, _, err := construct(t, natsServiceType, "example-nats", inputs(t, exampleArgs(), unknownFromUpstream), true)
	require.NoError(t, err)

	children := childrenOf(t, m)
	want := exampleChildren()
	for name, c := range referenceNatsChildren(t, children) {
		require.Equal(t, want[name].typ, c.Type, "%s's type", name)
		require.Equal(t, constructedURN, c.RPC.GetParent(), "%s's parent is the component", name)
	}
	for _, unknown := range []struct{ child, input string }{
		{"example-nats-efs-sg", "vpcId"},
		{"example-nats-efs-mt-0", "subnetId"},
		{"example-nats-task", "executionRoleArn"},
		{"example-nats-task", "containerDefinitions"},
		{"example-nats-service", "cluster"},
	} {
		v := children[unknown.child].Inputs[resource.PropertyKey(unknown.input)]
		require.True(t, v.ContainsUnknowns(), "%s's %s from an unknown input is unknown, not %s",
			unknown.child, unknown.input, v.TypeString())
	}
	require.Equal(t, want["example-nats-log-group"].inputs, children["example-nats-log-group"].Inputs.Mappable())
	require.Equal(t, want["example-nats-efs"].inputs, children["example-nats-efs"].Inputs.Mappable())
}

func TestConstructOutputsAreKnownInAPreviewWithKnownInputs(t *testing.T) {
	_, resp, err := construct(t, natsServiceType, "example-nats", inputs(t, exampleArgs(), fromUpstream), true)
	require.NoError(t, err)

	got := map[string]any{}
	for k, v := range resp.State.All {
		require.False(t, v.HasComputed(), "output %s is unknown in a preview with known inputs", k)
		got[k] = outputValue(v)
	}
	want := map[string]any{}
	maps.Copy(want, namedNatsOutputs)
	for k, v := range exampleOutputs {
		want[k] = v
	}
	want["internalUrls"] = []string{"nats://example-bus.example-namespace.internal.example:4222"}
	want["natsReplicas"] = float64(1)
	want["websocketUrl"] = ""
	want["websocketDnsName"] = ""
	want["alarmTopicArn"] = "arn:example:example-nats-alarms"
	require.Equal(t, want, got)
}

func outputValue(v property.Value) any {
	if v.IsArray() {
		var items []string
		for _, item := range v.AsArray().All {
			items = append(items, item.AsString())
		}
		return items
	}
	if v.IsNumber() {
		return v.AsNumber()
	}
	return v.AsString()
}

func TestConstructRefusesAPlainFieldFromAnotherResource(t *testing.T) {
	args := exampleArgs()
	in := inputs(t, args, fromUpstream)
	in["region"] = fromUpstream(args.Region)
	m, _, err := construct(t, natsServiceType, "example-nats", in, false)
	require.ErrorContains(t, err, "region")
	require.Empty(t, m.Types())
}
