package aws_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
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
		case "aws:secretsmanager/secretVersion:SecretVersion":
			// The oracle's own mocks answer no version id; the tests below read one.
			out["versionId"] = resource.NewProperty(args.Name + "-version-id")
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

// A second resource given the network Dispatch made, and not ordered after Dispatch's service, waits
// for that network's egress, as one given NatsService's or WebhookListener's does: the vpcId and
// subnetIds outputs carry it.
func TestDispatchNetworkOutputsCarryTheMadeNetworksEgress(t *testing.T) {
	m := defaultDispatchMocks(t)
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		awsp, err := aws.NewProvider(ctx, "dispatch-aws", &aws.ProviderArgs{Region: pulumi.String("us-west-2")})
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "dispatch-command", nil)
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "dispatch-random", nil)
		if err != nil {
			return err
		}
		d, err := envoyaws.NewDispatch(ctx, "dispatch", minimalDispatchArgs(), pulumi.Providers(awsp, cmd, rnd))
		if err != nil {
			return err
		}
		_, err = ec2.NewSecurityGroup(ctx, "second", &ec2.SecurityGroupArgs{
			VpcId: d.VpcId, Description: d.SubnetIds.Index(pulumi.Int(0)),
		}, pulumi.Provider(awsp))
		return err
	}))
	var second pulumitest.Registration
	for _, r := range m.Registrations() {
		if r.Name == "second" {
			second = r
		}
	}
	deps := strings.Join(second.RPC.GetDependencies(), " ")
	for _, egress := range []string{"::dispatch-nat", "::dispatch-private-routes", "::dispatch-private-0-routes"} {
		require.Contains(t, deps, egress)
	}
}

// Every task the component runs once reaches a public registry and Secrets Manager, so each waits
// for the same way out the service waits for: the egress of a network the component made, and the
// rules of the group it made, which the provider leaves the group without until they exist.
func TestDispatchFirstTasksWaitForTheirWayOut(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	for _, once := range []string{"dispatch-asset-copy-first-run", "dispatch-database-bootstrap", "dispatch-backup-first-run"} {
		deps := strings.Join(children[once].RPC.GetDependencies(), " ")
		require.Contains(t, deps, "dispatch-private-routes", "%s waits for the private routes", once)
		require.Contains(t, deps, "dispatch-nat", "%s waits for the NAT gateway", once)
		require.Contains(t, deps, "dispatch-task-sg-egress", "%s waits for the group's egress", once)
	}
}

// The database the component makes takes no caller from outside its VPC and keeps a week of
// backups: inputs no other test reads, and a change of either is a change of the component.
func TestDispatchMakesAPrivateDatabase(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	require.False(t, children["dispatch-db-writer"].Inputs["publiclyAccessible"].BoolValue())
	require.Equal(t, 7.0, children["dispatch-db"].Inputs["backupRetentionPeriod"].NumberValue())
	require.Equal(t, "aurora-postgresql", children["dispatch-db"].Inputs["engine"].StringValue())
}

// The bootstrap signs in as the master and sends the login's password in its CREATE and ALTER
// ROLE, so on a server the component holds no CA for it still refuses plain text, which psql's
// own default, sslmode=prefer, falls back to. The oracle holds the verified form on an RDS host.
func TestDispatchBootstrapRefusesPlainTextOutsideRDS(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	script := children["dispatch-bootstrap-task"].Inputs["containerDefinitions"].StringValue()
	require.Contains(t, script, `export PGSSLMODE=require\n`)
	require.NotContains(t, script, "BEGIN CERTIFICATE", "a host outside RDS gets no RDS root")
}

// The bootstrap verifies a server only where the RDS CA bundle holds its root, an RDS instance's or
// cluster's endpoint, with the roots of the host's own region. An RDS Proxy serves a certificate
// from AWS Certificate Manager, whose roots the bundle lacks, and an Aurora global writer endpoint
// names no region: each gets sslmode=require as any other host does.
func TestDispatchBootstrapVerifiesOnlyWhatTheRDSBundleCovers(t *testing.T) {
	for host, region := range map[string]string{
		"exampledb.cluster-abc123.us-west-2.rds.amazonaws.com":    "us-west-2",
		"exampledb.cluster-ro-abc123.eu-west-1.rds.amazonaws.com": "eu-west-1",
		"exampledb-1.abc123.ap-southeast-4.rds.amazonaws.com":     "ap-southeast-4",
		"exampledb.proxy-abc123.us-west-2.rds.amazonaws.com":      "",
		"exampledb.global-abc123.global.rds.amazonaws.com":        "",
		"db.example.internal": "",
		"rds.amazonaws.com":   "",
	} {
		require.Equal(t, region, envoyaws.RdsHostRegion(host), host)
	}
}

// The bootstrap writes the RDS roots of its server's own region, which may differ from the
// provider's: a server in eu-west-1 that a us-west-2 stack names is verified against eu-west-1's
// roots, and us-west-2's would refuse its certificate.
func TestDispatchBootstrapTakesTheRootsOfTheServersRegion(t *testing.T) {
	c := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	c.args.ExistingDatabaseServer.Endpoint = pulumi.String("exampledb.cluster-abc123.eu-west-1.rds.amazonaws.com")
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, c.args, true))
	var containers []struct {
		Command []string `json:"command"`
	}
	require.NoError(t, json.Unmarshal([]byte(componentChildren(t, m)["dispatch-bootstrap-task"].Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 1)
	script := strings.Join(containers[0].Command, "\n")

	server, err := envoyaws.RegionCABundle("test", "eu-west-1")
	require.NoError(t, err)
	provider, err := envoyaws.RegionCABundle("test", "us-west-2")
	require.NoError(t, err)
	require.Contains(t, script, server)
	require.NotContains(t, script, strings.SplitAfter(provider, "-----END CERTIFICATE-----")[0])
	require.Contains(t, script, "PGSSLMODE=verify-full")
}

// Each child of an adopted component takes over the root-level resource of its own name and type,
// which is what moves a deployment onto the component without replacing what it already runs.
func TestDispatchAdoptAliasesEachChildToItsRootLevelName(t *testing.T) {
	args := minimalDispatchArgs()
	args.Adopt = true
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	require.NotEmpty(t, children)
	for name, c := range children {
		adoption := 0
		for _, a := range c.RPC.GetAliases() {
			spec := a.GetSpec()
			if spec != nil && spec.GetNoParent() && spec.GetName() == "" && spec.GetType() == "" {
				adoption++
			}
		}
		// A child may carry an alias of its own beside this one, as the versioning resources carry
		// the type they had before the provider renamed them.
		require.Equal(t, 1, adoption, "%s takes over the root-level resource of its own name and type", name)
	}
}

// A new password changes no input of the bootstrap task, which names the credentials' secret and
// never its value. So the secret's version is among the bootstrap's triggers, and the bootstrap runs
// again and sets it on the login. The running tasks hold the old password, since ECS injects a
// secret only as a task starts, so <name>-roll-on-new-login, after the bootstrap, starts a new
// deployment whenever the version changes, and does nothing when it is first made.
func TestDispatchANewPasswordReachesTheLoginAndTheTasks(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	got := []string{}
	for _, v := range children["dispatch-database-bootstrap"].Inputs["triggers"].ArrayValue() {
		got = append(got, v.StringValue())
	}
	require.Contains(t, got, "dispatch-database-credentials-value-version-id")

	roll := children["dispatch-roll-on-new-login"]
	require.Equal(t, "true", roll.Inputs["create"].StringValue(), "a new or adopted deployment starts no extra rollout")
	update := roll.Inputs["update"].StringValue()
	require.Contains(t, update, "dispatch-database-credentials-value-version-id", "a new version changes the script, so the apply runs it")
	require.Contains(t, update, "--service dispatch-service --force-new-deployment")
	require.Contains(t, strings.Join(roll.RPC.GetDependencies(), " "), "dispatch-database-bootstrap", "the tasks start again once the login has the new password")
}

// Each CONNECT role is a psql variable named by its index, so a role whose own name is one of the
// template's variables takes none of them. Named by the role, a CONNECT role called
// dispatch_password would be overwritten by the login's password, and the GRANT would name that
// password as a role, which PostgreSQL prints back in the error the bootstrap's log keeps.
func TestDispatchBootstrapNamesEachConnectRoleByItsIndex(t *testing.T) {
	c := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	c.args.ExistingDatabaseServer.ConnectRoles = pulumi.ToStringArray([]string{"dispatch_password", "reader"})
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, c.args, true))
	children := componentChildren(t, m)
	script := children["dispatch-bootstrap-task"].Inputs["containerDefinitions"].StringValue()
	require.Contains(t, script, `--set=connect_role_0=dispatch_password`)
	require.Contains(t, script, `--set=connect_role_1=reader`)
	require.Contains(t, script, `:'connect_role_0', :'connect_role_1'`)
	require.Equal(t, 1, strings.Count(script, "--set=dispatch_password="), "the login's password keeps its own variable")
	require.NotContains(t, script, `--set=dispatch_password=dispatch_password`)
}

// The bootstrap makes the two roles Dispatch's row security names, dispatch_app and
// dispatch_row_limited, each only where it is missing, and grants dispatch_app to the login WITH
// SET TRUE, INHERIT FALSE where the login cannot set it yet. The login is NOCREATEROLE, and
// Postgres checks CREATEROLE before it checks whether a role exists, so Dispatch's migrations,
// which make each role and the grant only where they are missing, find both made
// (cmd/dispatch/README.md, "Database migrations").
func TestDispatchBootstrapMakesTheRowSecurityRolesAndTheGrant(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	var containers []struct {
		Command []string `json:"command"`
	}
	require.NoError(t, json.Unmarshal([]byte(children["dispatch-bootstrap-task"].Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 1)
	script := strings.Join(containers[0].Command, "\n")
	for _, statement := range []string{
		"SELECT 'CREATE ROLE dispatch_app NOLOGIN NOBYPASSRLS NOINHERIT'\n" +
			"WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'dispatch_app') \\gexec\n",
		"SELECT 'CREATE ROLE dispatch_row_limited NOLOGIN'\n" +
			"WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'dispatch_row_limited') \\gexec\n",
		"SELECT format('GRANT dispatch_app TO %I WITH SET TRUE, INHERIT FALSE', :'dispatch_username')\n" +
			"WHERE NOT pg_has_role(:'dispatch_username', 'dispatch_app', 'SET') \\gexec\n",
	} {
		require.Contains(t, script, statement, "the bootstrap makes what Dispatch's migrations, run as a login without CREATEROLE, cannot")
	}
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
	args := listenerDispatchArgs()
	args.EcsExec = true
	on, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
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
		"dispatch-execution-policy", "dispatch-execution-secrets-read", "dispatch-listener-rule",
		"dispatch-log-group", "dispatch-nested-pool-acquire", "dispatch-nested-pool-acquire-filter",
		"dispatch-no-healthy-targets", "dispatch-roll-on-new-login", "dispatch-service", "dispatch-start-if-stopped",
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
		// The bootstrap would set the master's own password to Dispatch's.
		{"a login that is the made database's master", "databaseUser", func(a *envoyaws.DispatchArgs) { a.DatabaseUser = "dispatch_admin" }},
		{"a login that is the named server's master", "databaseUser", func(a *envoyaws.DispatchArgs) {
			*a = *listenerDispatchArgs()
			a.ExistingDatabaseServer, a.DatabaseUser = server, server.MasterUsername
		}},
		// <name>-task-egress-https is the task's own HTTPS egress.
		{"a peer keyed https", "peers[0].key", func(a *envoyaws.DispatchArgs) {
			*a = *listenerDispatchArgs()
			a.Peers = []envoyaws.DispatchPeerArgs{{Key: "https", SecurityGroupId: pulumi.String("sg-x"), Port: 8443}}
		}},
		// The provider reads back each secret value it writes, which only a reader may.
		{"administrators without deployers", "secretDeployers", func(a *envoyaws.DispatchArgs) {
			a.SecretAdministrators = []string{"arn:aws:iam::000000000000:role/example-admin"}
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

// Once deployers or administrators are named, each secret the component holds is readable only by
// the roles whose tasks inject it and by the deployers: the execution role for each secret the
// component generates, and the five execution roles whose tasks read the database's credentials. A
// reader left out of a policy keeps its task from starting.
func TestDispatchSecretPoliciesLetTheirReadersRead(t *testing.T) {
	args := minimalDispatchArgs()
	const deployer = "arn:aws:iam::000000000000:role/example-deployer"
	args.SecretDeployers = []string{deployer}
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	execution := "/" + children["dispatch-execution-role"].Inputs["name"].StringValue()
	readersOf := func(name string) []string {
		c, ok := children[name]
		require.True(t, ok, "%s is registered", name)
		var policy struct {
			Statement []struct {
				Sid       string
				Condition map[string]map[string]any
			}
		}
		require.NoError(t, json.Unmarshal([]byte(c.Inputs["policy"].StringValue()), &policy))
		for _, s := range policy.Statement {
			if s.Sid == "BrokerReads" {
				readers := []string{}
				for _, r := range s.Condition["ArnLike"]["aws:PrincipalArn"].([]any) {
					readers = append(readers, r.(string))
				}
				return readers
			}
		}
		t.Fatalf("%s has no BrokerReads statement", name)
		return nil
	}
	for _, generated := range []string{"dispatch-agent-token-policy", "dispatch-signing-key-policy"} {
		readers := readersOf(generated)
		require.Len(t, readers, 2, generated)
		require.True(t, strings.HasSuffix(readers[0], execution), "%s: the execution role reads it, not %s", generated, readers[0])
		require.Equal(t, deployer, readers[1], generated)
	}
	credentials := readersOf("dispatch-database-credentials-policy")
	require.Len(t, credentials, 6, "the five execution roles and the deployer")
	require.True(t, strings.HasSuffix(credentials[0], execution))
	require.Equal(t, deployer, credentials[5])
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
