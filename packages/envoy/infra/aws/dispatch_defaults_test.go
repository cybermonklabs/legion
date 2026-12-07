package aws_test

import (
	"encoding/json"
	"slices"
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

// listenerDispatchArgs are the minimal inputs served behind a load balancer in the operator's VPC,
// with sign-in, the broker and Cloud Map, so every optional piece of the service is registered.
func listenerDispatchArgs() *envoyaws.DispatchArgs {
	args := minimalDispatchArgs()
	args.Tailnet = nil
	args.VpcId = pulumi.String("vpc-example")
	args.SubnetIds = pulumi.ToStringArray([]string{"subnet-a", "subnet-b"})
	args.Listener = &envoyaws.DispatchListenerArgs{
		ListenerArn:           pulumi.String("arn:aws:elasticloadbalancing:us-west-2:000000000000:listener/app/example/1/2"),
		LoadBalancerArnSuffix: pulumi.String("app/example/1"), LoadBalancerDnsName: pulumi.String("example.elb.internal.example"),
		LoadBalancerSecurityGroupId: pulumi.String("sg-alb"), RulePriority: 10, Hostname: "dispatch.internal.example",
	}
	args.PrivateDns = &envoyaws.DispatchPrivateDnsArgs{NamespaceId: pulumi.String("ns-example")}
	args.SignIn = &envoyaws.DispatchSignInArgs{
		UserPoolId: pulumi.String("us-west-2_example"), IdentityProviderName: pulumi.String("Google"),
		Issuer: pulumi.String("https://cognito-idp.us-west-2.amazonaws.com/us-west-2_example"), Group: "dispatch-users",
	}
	args.Broker = &envoyaws.DispatchBrokerArgs{
		Url: "https://broker.internal.example", Namespace: "example", ServiceAccount: "dispatch", Audience: "example",
		EksClusterName: pulumi.String("example"), EksClusterEndpoint: pulumi.String("https://eks.internal.example"),
		EksClusterCaData: pulumi.String("ca"),
	}
	return args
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
	// Bucket names are unique across the partition: with no namePrefix each carries the account
	// and region, and the backup key's alias follows its bucket.
	for logical, name := range map[string]string{
		"dispatch-files-bucket":       "dispatch-files-000000000000-us-west-2",
		"dispatch-asset-store-bucket": "dispatch-assets-000000000000-us-west-2",
		"dispatch-migration-bucket":   "dispatch-migration-000000000000-us-west-2",
		"dispatch-backup-bucket":      "dispatch-pg-backups-000000000000-us-west-2",
	} {
		require.Equal(t, name, children[logical].Inputs["bucket"].StringValue(), logical)
	}
	require.Equal(t, "alias/dispatch-pg-backups-000000000000-us-west-2", children["dispatch-backup-kms-key-alias"].Inputs["name"].StringValue())
	// In its own VPC the task may reach any address: Envoy's ports are whatever its URLs name.
	egress := children["dispatch-task-sg-egress"].Inputs
	require.Equal(t, "-1", egress["protocol"].StringValue())
	require.Equal(t, "0.0.0.0/0", egress["cidrBlocks"].ArrayValue()[0].StringValue())
	require.NotContains(t, children, "dispatch-task-egress-https")
	require.Equal(t, "The Fargate tasks of Dispatch dispatch", children["dispatch-task-sg"].Inputs["description"].StringValue())
}

// With a namePrefix, which a deployment that names its own pieces sets, bucket names are exact.
func TestDispatchBucketNamesAreExactUnderANamePrefix(t *testing.T) {
	args := minimalDispatchArgs()
	args.NamePrefix = "example-"
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	require.Equal(t, "example-dispatch-files", children["dispatch-files-bucket"].Inputs["bucket"].StringValue())
	require.Equal(t, "example-dispatch-pg-backups", children["dispatch-backup-bucket"].Inputs["bucket"].StringValue())
}

// On the tailnet the node keeps its state on EFS and joins once, not ephemerally, and the service
// runs one task at a time, so a deploy never starts a second node that takes a suffixed name.
func TestDispatchTailnetNodeOutlivesItsTask(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	service := children["dispatch-service"].Inputs
	require.Equal(t, 100.0, service["deploymentMaximumPercent"].NumberValue())
	require.Equal(t, 0.0, service["deploymentMinimumHealthyPercent"].NumberValue())
	require.Equal(t, "aws:efs/fileSystem:FileSystem", children["dispatch-tsnet-efs"].Type)
	definitions := children["dispatch-task"].Inputs["containerDefinitions"].StringValue()
	require.Contains(t, definitions, "?ephemeral=false&preauthorized=true")
	require.Contains(t, definitions, `{"name": "TS_STATE_DIR", "value": "/var/lib/tailscale"}`)
	require.Contains(t, definitions, `"sourceVolume": "tsnet-state"`)
	require.Contains(t, children["dispatch-task"].Inputs["volumes"].ArrayValue()[0].ObjectValue(), resource.PropertyKey("efsVolumeConfiguration"))
}

// Behind a listener the service keeps ECS's rolling deployment.
func TestDispatchListenerKeepsTheRollingDeployment(t *testing.T) {
	children, err := runDefaultDispatch(t, listenerDispatchArgs())
	require.NoError(t, err)
	service := children["dispatch-service"].Inputs
	require.NotContains(t, service, resource.PropertyKey("deploymentMaximumPercent"))
	require.NotContains(t, service, resource.PropertyKey("deploymentMinimumHealthyPercent"))
	require.NotContains(t, children, "dispatch-tsnet-efs")
}

// startService false holds back exactly what runs or watches Dispatch's own task, and registers
// everything a deployment needs to seed its secrets, the sign-in client included.
func TestDispatchStartServiceFalseHoldsBackTheService(t *testing.T) {
	on, err := runDefaultDispatch(t, listenerDispatchArgs())
	require.NoError(t, err)
	args := listenerDispatchArgs()
	off := false
	args.StartService = &off
	held, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	var missing []string
	for name := range on {
		if _, ok := held[name]; !ok {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	require.Equal(t, []string{
		"dispatch-backup-dump-absent", "dispatch-backup-execution-policy", "dispatch-backup-execution-secrets-read",
		"dispatch-backup-first-run", "dispatch-backup-log-group", "dispatch-backup-schedule",
		"dispatch-backup-schedule-boundary", "dispatch-backup-schedule-role", "dispatch-backup-schedule-run-task",
		"dispatch-backup-target", "dispatch-backup-task", "dispatch-backup-task-role", "dispatch-backup-task-write-dumps",
		"dispatch-broker-caller-token-stale", "dispatch-broker-caller-token-written-filter",
		"dispatch-census", "dispatch-census-log-group", "dispatch-census-task",
		"dispatch-execution-policy", "dispatch-execution-secrets-read", "dispatch-listener-rule",
		"dispatch-log-group", "dispatch-nested-pool-acquire", "dispatch-nested-pool-acquire-filter",
		"dispatch-no-healthy-targets", "dispatch-service", "dispatch-start-if-stopped",
		"dispatch-stream-subject-dropped", "dispatch-stream-subject-dropped-filter",
		"dispatch-target-group", "dispatch-task", "dispatch-task-asset-read", "dispatch-task-bedrock-embed-access",
		"dispatch-task-ecs-exec-session", "dispatch-task-files-access", "dispatch-task-role", "dispatch-unhealthy-targets",
	}, missing)
	require.Contains(t, held, "dispatch-signin-client")
	require.Contains(t, held, "dispatch-backup-bucket")
	require.Contains(t, held, "dispatch-internal-cloudmap")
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
			*a = *listenerDispatchArgs()
			a.ExistingDatabaseServer, a.DatabaseMaxCapacity = server, &capacity
		}},
		{"a listener in a VPC the component makes", "listener", func(a *envoyaws.DispatchArgs) { a.Tailnet, a.Listener = nil, listener }},
		{"a database server in a VPC the component makes", "existingDatabaseServer", func(a *envoyaws.DispatchArgs) { a.ExistingDatabaseServer = server }},
		{"peers in a VPC the component makes", "peers", func(a *envoyaws.DispatchArgs) {
			a.Peers = []envoyaws.DispatchPeerArgs{{Key: "nats", SecurityGroupId: pulumi.String("sg-nats"), Port: 4222}}
		}},
		{"tailnet in the operator's VPC", "tailnet", func(a *envoyaws.DispatchArgs) {
			a.VpcId, a.SubnetIds = pulumi.String("vpc-example"), pulumi.ToStringArray([]string{"subnet-a"})
		}},
		{"a client id of no GitHub shape", "githubAppClientId", func(a *envoyaws.DispatchArgs) {
			a.GithubAppPemSecretArn, a.GithubAppClientId = pulumi.String("arn:p"), "Iv1example0000000000"
		}},
		{"an image by tag", "image", func(a *envoyaws.DispatchArgs) { a.Image = "example.registry/envoy:latest" }},
		{"no envoy url", "envoyUrl", func(a *envoyaws.DispatchArgs) { a.EnvoyUrl = nil }},
		{"subnets without a vpc", "vpcId", func(a *envoyaws.DispatchArgs) { a.SubnetIds = pulumi.ToStringArray([]string{"s"}) }},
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

// A secret's mutation is refused to everyone but the administrators, then each deployer not
// already among them, in that order: the order the deployment's own policies write.
func TestDispatchSecretAdministratorsLeadTheDeployers(t *testing.T) {
	args := minimalDispatchArgs()
	args.SecretDeployers = []string{"arn:aws:iam::000000000000:role/example-deployer", "arn:aws:iam::000000000000:role/example-shared"}
	args.SecretAdministrators = []string{"arn:aws:iam::000000000000:role/example-shared", "arn:aws:iam::000000000000:role/example-admin"}
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	var policy struct {
		Statement []struct {
			Sid       string
			Condition map[string]map[string]any
		}
	}
	require.NoError(t, json.Unmarshal([]byte(children["dispatch-agent-token-policy"].Inputs["policy"].StringValue()), &policy))
	for _, s := range policy.Statement {
		if s.Sid == "DenyMutationToNonAdministrators" {
			require.Equal(t, []any{
				"arn:aws:iam::000000000000:role/example-shared", "arn:aws:iam::000000000000:role/example-admin",
				"arn:aws:iam::000000000000:role/example-deployer",
			}, s.Condition["ArnNotLike"]["aws:PrincipalArn"])
			return
		}
	}
	t.Fatal("no DenyMutationToNonAdministrators statement")
}

// With no namePrefix, a bucket name carries a suffix of up to 28 characters, so the resolver
// measures the longest bucket it makes: pg-backups, unless backupBucketName names the backup
// bucket, and then migration.
func TestDispatchRefusesABucketNameTooLongForItsSuffix(t *testing.T) {
	const name = "dispatch-0123456789abcdef" // 25 characters: <name>-pg-backups-<suffix> is 64
	_, _, err := constructDispatch(t, name, minimalDispatchArgs())
	require.ErrorContains(t, err, `"`+name+`-pg-backups" with its account-and-region suffix is longer than the 63 characters`)

	args := minimalDispatchArgs()
	args.BackupBucketName = "example-backups"
	_, _, err = constructDispatch(t, name, args)
	require.NoError(t, err, "<name>-migration-<suffix> is 63 characters")
}
