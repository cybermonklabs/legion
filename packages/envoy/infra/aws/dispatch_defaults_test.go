package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const exampleDispatchImage = "example.registry/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000"

// minimalDispatchArgs are the inputs aws:Dispatch requires and nothing else: the image, Envoy, and
// the tailnet as its way in.
func minimalDispatchArgs() *envoyaws.DispatchArgs {
	return &envoyaws.DispatchArgs{
		Image:                  exampleDispatchImage,
		NatsUrl:                pulumi.String("nats://example-nats.internal.example:4222"),
		EnvoyUrl:               pulumi.String("http://example-listener.internal.example:9020"),
		EnvoyApiTokenSecretArn: pulumi.String("arn:aws:secretsmanager:example-region-1:000000000000:secret:example/envoy/api-token"),
		Tailnet: &envoyaws.DispatchTailnetArgs{
			Image:           "example.registry/tailscale@sha256:" + strings.Repeat("0", 64),
			ClientSecretArn: pulumi.String(secretArn),
			Tags:            []string{"tag:example"},
			Hostname:        "dispatch",
			DnsName:         "dispatch.example-tailnet.ts.net",
		},
	}
}

// defaultDispatchMocks are the oracle's mocks plus what a made database and network read back.
func defaultDispatchMocks(t *testing.T) *pulumitest.Mocks {
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		switch args.TypeToken {
		case "aws:rds/cluster:Cluster":
			out["endpoint"] = resource.NewProperty(args.Name + ".cluster.example")
			out["masterUserSecrets"] = resource.NewProperty([]resource.PropertyValue{resource.NewObjectProperty(resource.PropertyMap{
				"secretArn": resource.NewProperty("arn:aws:secretsmanager:us-west-2:000000000000:secret:rds!cluster-" + args.Name),
			})})
		case "aws:ec2/eip:Eip":
			out["allocationId"] = resource.NewProperty(args.Name + "-allocation")
		case "aws:ec2/vpc:Vpc":
			out["cidrBlock"] = args.Inputs["cidrBlock"]
		case "aws:cognito/userPoolClient:UserPoolClient":
			out["clientSecret"] = resource.NewProperty("example-client-secret")
		}
		return id, out
	}
	call := m.CallResult
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token == "aws:index/getAvailabilityZones:getAvailabilityZones" {
			return mockAnswer(args)
		}
		return call(args)
	}
	return m
}

func runDefaultDispatch(t *testing.T, args *envoyaws.DispatchArgs) (map[string]pulumitest.Registration, error) {
	t.Helper()
	m := defaultDispatchMocks(t)
	err := runDispatch(t, m, args, false)
	if err != nil {
		return nil, err
	}
	return componentChildren(t, m), nil
}

// The data the component keeps: the children deletionProtection guards.
var dispatchDataChildren = []string{
	"dispatch-database-credentials", "dispatch-files-bucket", "dispatch-backup-bucket",
	"dispatch-backup-kms-key", "dispatch-backup-kms-key-alias", "dispatch-db",
}

// With only the required inputs the component makes what it runs on: its network, cluster,
// database, roles, secrets and alarm topic, and every data resource is protected.
func TestDispatchDefaultsMakeWhatItRunsOn(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	for name, typ := range map[string]string{
		"dispatch-vpc": "aws:ec2/vpc:Vpc", "dispatch-cluster": "aws:ecs/cluster:Cluster",
		"dispatch-db": "aws:rds/cluster:Cluster", "dispatch-db-writer": "aws:rds/clusterInstance:ClusterInstance",
		"dispatch-execution-role": "aws:iam/role:Role", "dispatch-agent-token": "aws:secretsmanager/secret:Secret",
		"dispatch-signing-key": "aws:secretsmanager/secret:Secret", "dispatch-alarms": "aws:sns/topic:Topic",
		"dispatch-task-sg": "aws:ec2/securityGroup:SecurityGroup", "dispatch-service": "aws:ecs/service:Service",
	} {
		require.Contains(t, children, name)
		require.Equal(t, typ, children[name].Type, name)
	}
	for _, name := range dispatchDataChildren {
		require.True(t, children[name].RPC.GetProtect(), "%s is protected", name)
	}
	require.True(t, children["dispatch-db"].Inputs["deletionProtection"].BoolValue())
	require.True(t, children["dispatch-db"].Inputs["storageEncrypted"].BoolValue())
	require.NotContains(t, children, "dispatch-listener-rule", "the tailnet needs no load balancer")
	for name, c := range children {
		if c.Type == "aws:iam/role:Role" && name != "dispatch-backup-schedule-role" {
			require.NotContains(t, c.Inputs, resource.PropertyKey("permissionsBoundary"), name)
		}
	}
	// The service starts once its tasks can reach the internet.
	deps := children["dispatch-service"].RPC.GetDependencies()
	require.Contains(t, strings.Join(deps, " "), "dispatch-private-routes")
}

// deletionProtection false protects nothing, and disposable lets a destroy empty every bucket.
func TestDispatchWithoutDeletionProtectionProtectsNothing(t *testing.T) {
	args := minimalDispatchArgs()
	off := false
	args.DeletionProtection = &off
	args.Disposable = true
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	for name, c := range children {
		require.False(t, c.RPC.GetProtect(), "%s is protected", name)
	}
	require.False(t, children["dispatch-db"].Inputs["deletionProtection"].BoolValue())
	require.True(t, children["dispatch-db"].Inputs["skipFinalSnapshot"].BoolValue())
	for _, b := range []string{"dispatch-files-bucket", "dispatch-backup-bucket", "dispatch-migration-bucket"} {
		require.True(t, children[b].Inputs["forceDestroy"].BoolValue(), b)
	}
}

// Every role but the schedule's, which takes the boundary the component makes, carries
// permissionsBoundaryArn.
func TestDispatchRolesCarryTheBoundary(t *testing.T) {
	args := minimalDispatchArgs()
	args.PermissionsBoundaryArn = pulumi.String("arn:aws:iam::000000000000:policy/example-boundary")
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	roles := 0
	for name, c := range children {
		if c.Type != "aws:iam/role:Role" {
			continue
		}
		roles++
		want := "arn:aws:iam::000000000000:policy/example-boundary"
		if name == "dispatch-backup-schedule-role" {
			want = "arn:aws:test::dispatch-backup-schedule-boundary"
		}
		require.Equal(t, want, children[name].Inputs["permissionsBoundary"].StringValue(), name)
	}
	require.Equal(t, 12, roles)
}

// What the resolver refuses, each naming its input.
func TestDispatchRefusals(t *testing.T) {
	listener := &envoyaws.DispatchListenerArgs{
		ListenerArn: pulumi.String("arn:l"), LoadBalancerArnSuffix: pulumi.String("app/x/1"),
		LoadBalancerDnsName: pulumi.String("x.elb"), LoadBalancerSecurityGroupId: pulumi.String("sg-x"),
		RulePriority: 10, Hostname: "dispatch.internal.example",
	}
	server := &envoyaws.DispatchDatabaseServerArgs{
		Endpoint: pulumi.String("db.example"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
		SecurityGroupId: pulumi.String("sg-db"),
	}
	capacity := 2.0
	for _, row := range []struct {
		name, input string
		mutate      func(*envoyaws.DispatchArgs)
	}{
		{"listener and tailnet", "tailnet", func(a *envoyaws.DispatchArgs) { a.Listener = listener }},
		{"neither way in", "listener", func(a *envoyaws.DispatchArgs) { a.Tailnet = nil }},
		{"server beside a capacity", "databaseMaxCapacity", func(a *envoyaws.DispatchArgs) {
			a.ExistingDatabaseServer, a.DatabaseMaxCapacity = server, &capacity
		}},
		{"an image by tag", "image", func(a *envoyaws.DispatchArgs) { a.Image = "example.registry/envoy:latest" }},
		{"no envoy url", "envoyUrl", func(a *envoyaws.DispatchArgs) { a.EnvoyUrl = nil }},
		{"subnets without a vpc", "vpcId", func(a *envoyaws.DispatchArgs) { a.SubnetIds = []pulumi.StringInput{pulumi.String("s")} }},
		{"app pem without a client id", "githubAppClientId", func(a *envoyaws.DispatchArgs) { a.GithubAppPemSecretArn = pulumi.String("arn:p") }},
		{"privateDns without a listener", "privateDns", func(a *envoyaws.DispatchArgs) {
			a.PrivateDns = &envoyaws.DispatchPrivateDnsArgs{NamespaceId: pulumi.String("ns")}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			row.mutate(args)
			_, err := runDefaultDispatch(t, args)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.input, refused.Input)
		})
	}
}
