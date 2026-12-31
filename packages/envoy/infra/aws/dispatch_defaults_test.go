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

func subnetList(ids ...string) pulumi.StringArray {
	list := make(pulumi.StringArray, len(ids))
	for i, id := range ids {
		list[i] = pulumi.String(id)
	}
	return list
}

func listenerDispatchArgs() *envoyaws.DispatchArgs {
	args := minimalDispatchArgs()
	args.Tailnet = nil
	args.VpcId = pulumi.String("vpc-example")
	args.SubnetIds = subnetList("subnet-a", "subnet-b")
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

var dispatchDataChildren = []string{
	"dispatch-database-credentials", "dispatch-files-bucket", "dispatch-backup-bucket",
	"dispatch-backup-kms-key", "dispatch-backup-kms-key-alias", "dispatch-db",
}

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
	for logical, name := range map[string]string{
		"dispatch-files-bucket":     "dispatch-files-000000000000-us-west-2",
		"dispatch-migration-bucket": "dispatch-migration-000000000000-us-west-2",
		"dispatch-backup-bucket":    "dispatch-pg-backups-000000000000-us-west-2",
	} {
		require.Equal(t, name, children[logical].Inputs["bucket"].StringValue(), logical)
	}
	require.Equal(t, "alias/dispatch-pg-backups-000000000000-us-west-2", children["dispatch-backup-kms-key-alias"].Inputs["name"].StringValue())
	egress := children["dispatch-task-sg-egress"].Inputs
	require.Equal(t, "-1", egress["protocol"].StringValue())
	require.Equal(t, "0.0.0.0/0", egress["cidrBlocks"].ArrayValue()[0].StringValue())
	require.NotContains(t, children, "dispatch-task-egress-https")
	require.Equal(t, "The Fargate tasks of Dispatch dispatch", children["dispatch-task-sg"].Inputs["description"].StringValue())

	t.Run("private database", func(t *testing.T) {
		require.False(t, children["dispatch-db-writer"].Inputs["publiclyAccessible"].BoolValue())
		require.Equal(t, 14.0, children["dispatch-db"].Inputs["backupRetentionPeriod"].NumberValue())
		require.Equal(t, "aurora-postgresql", children["dispatch-db"].Inputs["engine"].StringValue())
	})
	t.Run("bootstrap requires TLS outside RDS", func(t *testing.T) {
		script := children["dispatch-bootstrap-task"].Inputs["containerDefinitions"].StringValue()
		require.Contains(t, script, `export PGSSLMODE=require\n`)
		require.NotContains(t, script, "BEGIN CERTIFICATE", "a host outside RDS gets no RDS root")
	})
	t.Run("password rotation", func(t *testing.T) {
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
	})
	t.Run("persistent tailnet identity", func(t *testing.T) {
		service := children["dispatch-service"].Inputs
		require.Equal(t, 100.0, service["deploymentMaximumPercent"].NumberValue())
		require.Equal(t, 0.0, service["deploymentMinimumHealthyPercent"].NumberValue())
		require.Equal(t, "aws:efs/fileSystem:FileSystem", children["dispatch-tsnet-efs"].Type)
		definitions := children["dispatch-task"].Inputs["containerDefinitions"].StringValue()
		require.Contains(t, definitions, "?ephemeral=false&preauthorized=true")
		require.Contains(t, definitions, `{"name": "TS_STATE_DIR", "value": "/var/lib/tailscale"}`)
		require.Contains(t, definitions, `"sourceVolume": "tsnet-state"`)
		require.Contains(t, children["dispatch-task"].Inputs["volumes"].ArrayValue()[0].ObjectValue(), resource.PropertyKey("efsVolumeConfiguration"))
	})
}

func TestAnExistingClusterUpgradesInPlaceAtTheNextUpdate(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)

	t.Run("the cluster", func(t *testing.T) {
		require.Equal(t, "aws:rds/cluster:Cluster", children["dispatch-db"].Type)
		require.Equal(t, map[string]any{
			"engineVersion":            "17.12",
			"allowMajorVersionUpgrade": true,
			"applyImmediately":         true,

			"clusterIdentifier":                "dispatch-db",
			"engine":                           "aurora-postgresql",
			"engineMode":                       "provisioned",
			"masterUsername":                   "dispatch_admin",
			"manageMasterUserPassword":         true,
			"masterUserSecretKmsKeyId":         "arn:aws:test::dispatch-database-master-key",
			"dbSubnetGroupName":                "dispatch-db",
			"vpcSecurityGroupIds":              []any{"dispatch-db-sg_id"},
			"serverlessv2ScalingConfiguration": map[string]any{"minCapacity": 0.5, "maxCapacity": 8.0},
			"storageEncrypted":                 true,
			"deletionProtection":               true,
			"backupRetentionPeriod":            14.0,
			"copyTagsToSnapshot":               true,
			"finalSnapshotIdentifier":          "dispatch-db-final",
			"tags":                             map[string]any{"service": "dispatch-db"},
		}, children["dispatch-db"].Inputs.Mappable())
	})
	t.Run("its writer", func(t *testing.T) {
		require.Equal(t, "aws:rds/clusterInstance:ClusterInstance", children["dispatch-db-writer"].Type)
		require.Equal(t, map[string]any{
			"engineVersion": "17.12",

			"clusterIdentifier":                  "dispatch-db_id",
			"identifier":                         "dispatch-db-writer",
			"instanceClass":                      "db.serverless",
			"engine":                             "aurora-postgresql",
			"publiclyAccessible":                 false,
			"autoMinorVersionUpgrade":            false,
			"performanceInsightsEnabled":         true,
			"performanceInsightsRetentionPeriod": 7.0,
			"tags":                               map[string]any{"service": "dispatch-db"},
		}, children["dispatch-db-writer"].Inputs.Mappable())
	})
	for change, trigger := range map[string]string{"an engine upgrade": "17.12", "a new Dispatch image": exampleDispatchImage} {
		t.Run(change+" runs the bootstrap", func(t *testing.T) {
			require.Contains(t, children["dispatch-database-bootstrap"].Inputs["triggers"].Mappable(), trigger)
		})
	}
	for _, dependent := range []string{"dispatch-service", "dispatch-backup-task", "dispatch-restore-task"} {
		t.Run(dependent+" changes after the bootstrap", func(t *testing.T) {
			requireWaitsFor(t, children, dependent, "dispatch-database-bootstrap")
		})
	}
}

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

// If this test fails because it is brittle, delete it.
func TestDispatchBootstrapTakesTheRootsOfTheServersRegion(t *testing.T) {
	args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	args.ExistingDatabaseServer.Endpoint = pulumi.String("exampledb.cluster-abc123.eu-west-1.rds.amazonaws.com")
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, args, true))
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
		require.Equal(t, 1, adoption, "%s takes over the root-level resource of its own name and type", name)
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchBootstrapNamesEachConnectRoleByItsIndex(t *testing.T) {
	args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	args.ExistingDatabaseServer.ConnectRoles = pulumi.ToStringArray([]string{"dispatch_password", "reader"})
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, args, true))
	children := componentChildren(t, m)
	script := children["dispatch-bootstrap-task"].Inputs["containerDefinitions"].StringValue()
	require.Contains(t, script, `--set=connect_role_0=dispatch_password`)
	require.Contains(t, script, `--set=connect_role_1=reader`)
	require.Contains(t, script, `:'connect_role_0', :'connect_role_1'`)
	require.Equal(t, 1, strings.Count(script, "getenv dispatch_password DISPATCH_DB_PASSWORD"), "the login's password keeps its own variable")
	require.NotContains(t, script, "--set=dispatch_password")
}

// If this test fails because it is brittle, delete it.
func TestDispatchBucketNamesAreExactUnderANamePrefix(t *testing.T) {
	args := minimalDispatchArgs()
	args.NamePrefix = "example-"
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	require.Equal(t, "example-dispatch-files", children["dispatch-files-bucket"].Inputs["bucket"].StringValue())
	require.Equal(t, "example-dispatch-pg-backups", children["dispatch-backup-bucket"].Inputs["bucket"].StringValue())
}

// If this test fails because it is brittle, delete it.
func TestDispatchStartServiceFalseHoldsBackTheService(t *testing.T) {
	args := listenerDispatchArgs()
	args.EcsExec = true
	on, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	require.Equal(t, 200.0, on["dispatch-service"].Inputs["deploymentMaximumPercent"].NumberValue())
	require.Equal(t, 100.0, on["dispatch-service"].Inputs["deploymentMinimumHealthyPercent"].NumberValue())
	require.NotContains(t, on, "dispatch-tsnet-efs")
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
		"dispatch-execution-policy", "dispatch-execution-secrets-read",
		"dispatch-index-build-failed", "dispatch-index-build-failed-filter", "dispatch-index-build-failed-json-filter",
		"dispatch-index-build-overdue", "dispatch-index-build-overdue-filter", "dispatch-index-build-overdue-json-filter",
		"dispatch-listener-rule", "dispatch-log-group", "dispatch-migrate", "dispatch-migrate-log-group", "dispatch-migrate-task",
		"dispatch-nested-pool-acquire", "dispatch-nested-pool-acquire-filter", "dispatch-nested-pool-acquire-json-filter",
		"dispatch-no-healthy-targets", "dispatch-outbox-inbox-refused", "dispatch-outbox-inbox-refused-filter",
		"dispatch-outbox-inbox-refused-json-filter", "dispatch-roll-on-new-login", "dispatch-search-coverage-reported-filter",
		"dispatch-search-coverage-reported-json-filter", "dispatch-search-coverage-silent",
		"dispatch-service", "dispatch-start-if-stopped", "dispatch-target-group", "dispatch-task",
		"dispatch-task-bedrock-embed-access", "dispatch-task-ecs-exec-session", "dispatch-task-files-access",
		"dispatch-task-role", "dispatch-unhealthy-targets",
	}, missing)
	require.Contains(t, held, "dispatch-signin-client")
	require.Contains(t, held, "dispatch-backup-bucket")
	require.Contains(t, held, "dispatch-internal-cloudmap")
}

func TestDispatchProbesReadinessOnBothFrontDoors(t *testing.T) {
	for _, row := range []struct {
		name   string
		args   *envoyaws.DispatchArgs
		behind bool
	}{{"behind a load balancer", listenerDispatchArgs(), true}, {"on a tailnet", minimalDispatchArgs(), false}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := runDefaultDispatch(t, row.args)
			require.NoError(t, err)
			service := children["dispatch-service"].Inputs
			group, behind := children["dispatch-target-group"]
			require.Equal(t, row.behind, behind, "a target group is rendered")
			if behind {
				require.Equal(t, "/readyz", group.Inputs["healthCheck"].ObjectValue()["path"].StringValue())
				require.Equal(t, 100.0, service["deploymentMinimumHealthyPercent"].NumberValue(), "keep the earlier task serving")
			} else {
				require.Equal(t, 0.0, service["deploymentMinimumHealthyPercent"].NumberValue())
			}
			var containers []struct {
				HealthCheck struct {
					Command []string `json:"command"`
				} `json:"healthCheck"`
			}
			require.NoError(t, json.Unmarshal([]byte(children["dispatch-task"].Inputs["containerDefinitions"].StringValue()), &containers))
			require.NotEmpty(t, containers)
			command := strings.Join(containers[0].HealthCheck.Command, " ")
			require.Contains(t, command, ":8766/readyz", "the container must be ready before receiving traffic")
			requireWaitsFor(t, children, "dispatch-service", "dispatch-migrate")
		})
	}
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestDispatchRolesCarryTheBoundary(t *testing.T) {
	args := minimalDispatchArgs()
	args.PermissionsBoundaryArn = pulumi.String("arn:aws:iam::000000000000:policy/example-boundary")
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	var roles []string
	for name, c := range children {
		if c.Type != "aws:iam/role:Role" {
			continue
		}
		roles = append(roles, name)
		want := "arn:aws:iam::000000000000:policy/example-boundary"
		if name == "dispatch-backup-schedule-role" {
			want = "arn:aws:test::dispatch-backup-schedule-boundary"
		}
		require.Equal(t, want, children[name].Inputs["permissionsBoundary"].StringValue(), name)
	}
	require.ElementsMatch(t, []string{
		"dispatch-backfill-files-execution-role", "dispatch-backfill-files-task-role",
		"dispatch-backup-execution-role", "dispatch-backup-schedule-role", "dispatch-backup-task-role",
		"dispatch-bootstrap-execution-role", "dispatch-execution-role",
		"dispatch-restore-execution-role", "dispatch-restore-task-role", "dispatch-task-role",
	}, roles)
}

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
		{"a vpc with an empty subnet list", "subnetIds", func(a *envoyaws.DispatchArgs) {
			a.VpcId, a.SubnetIds = pulumi.String("vpc-example"), pulumi.StringArray{}
		}},
		{"an empty subnet list without a vpc", "subnetIds", func(a *envoyaws.DispatchArgs) { a.SubnetIds = pulumi.StringArray{} }},
		{"a client id of no GitHub shape", "githubAppClientId", func(a *envoyaws.DispatchArgs) {
			a.GithubAppPemSecretArn, a.GithubAppClientId = pulumi.String("arn:p"), "Iv1example0000000000"
		}},
		{"an image by tag", "image", func(a *envoyaws.DispatchArgs) { a.Image = "example.registry/envoy:latest" }},
		{"no envoy url", "envoyUrl", func(a *envoyaws.DispatchArgs) { a.EnvoyUrl = nil }},
		{"subnets without a vpc", "vpcId", func(a *envoyaws.DispatchArgs) { a.SubnetIds = subnetList("s") }},
		{"app pem without a client id", "githubAppClientId", func(a *envoyaws.DispatchArgs) { a.GithubAppPemSecretArn = pulumi.String("arn:p") }},
		{"privateDns without a listener", "privateDns", func(a *envoyaws.DispatchArgs) {
			a.PrivateDns = &envoyaws.DispatchPrivateDnsArgs{NamespaceId: pulumi.String("ns")}
		}},
		{"a login that is the made database's master", "databaseUser", func(a *envoyaws.DispatchArgs) { a.DatabaseUser = "dispatch_admin" }},
		{"a login named as the request role", "databaseUser", func(a *envoyaws.DispatchArgs) { a.DatabaseUser = "dispatch_app" }},
		{"a login named as the open role", "databaseUser", func(a *envoyaws.DispatchArgs) { a.DatabaseUser = "dispatch_open" }},
		{"a login named as the row-limited role", "databaseUser", func(a *envoyaws.DispatchArgs) { a.DatabaseUser = "dispatch_row_limited" }},
		{"a login named as the read role", "databaseUser", func(a *envoyaws.DispatchArgs) { a.DatabaseUser = "dispatch_reader" }},
		{"a login that is the named server's master", "databaseUser", func(a *envoyaws.DispatchArgs) {
			*a = *listenerDispatchArgs()
			a.ExistingDatabaseServer, a.DatabaseUser = server, server.MasterUsername
		}},
		{"a peer keyed https", "peers[0].key", func(a *envoyaws.DispatchArgs) {
			*a = *listenerDispatchArgs()
			a.Peers = []envoyaws.DispatchPeerArgs{{Key: "https", SecurityGroupId: pulumi.String("sg-x"), Port: 8443}}
		}},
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

func TestDispatchRefusesABucketNameTooLongForItsSuffix(t *testing.T) {
	const name = "dispatch-0123456789abcdef"
	_, _, err := constructDispatch(t, name, minimalDispatchArgs())
	require.ErrorContains(t, err, `"`+name+`-pg-backups" with its account-and-region suffix is longer than the 63 characters`)

	args := minimalDispatchArgs()
	args.BackupBucketName = "example-backups"
	_, _, err = constructDispatch(t, name, args)
	require.NoError(t, err, "<name>-migration-<suffix> is 63 characters")
}
