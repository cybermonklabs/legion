package aws_test

import (
	"encoding/json"
	"errors"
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

func minimalBrokerArgs() *envoyaws.SecretsBrokerArgs {
	return &envoyaws.SecretsBrokerArgs{
		Image: exampleDispatchImage,
		Tailnet: &envoyaws.SecretsBrokerTailnetArgs{
			Image:           "example.registry/tailscale@sha256:" + strings.Repeat("0", 64),
			ClientSecretArn: pulumi.String(secretArn),
			Tags:            []string{"tag:example"},
			Hostname:        "secrets",
			DnsName:         "secrets.example-tailnet.ts.net",
		},
	}
}

func certificateBrokerArgs() *envoyaws.SecretsBrokerArgs {
	args := minimalBrokerArgs()
	args.Tailnet = nil
	args.CertificateArn, args.Hostname = pulumi.String("arn:aws:acm:us-west-2:000000000000:certificate/example"), "secrets.internal.example"
	return args
}

func runDefaultBroker(t *testing.T, args *envoyaws.SecretsBrokerArgs) (map[string]pulumitest.Registration, error) {
	t.Helper()
	m := newBrokerMocks(t)
	computed := m.Computed
	m.Computed = func(a pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(a)
		switch a.TypeToken {
		case "aws:ec2/eip:Eip":
			out["allocationId"] = resource.NewProperty(a.Name + "-allocation")
		case "aws:ec2/vpc:Vpc":
			out["cidrBlock"] = a.Inputs["cidrBlock"]
		}
		return id, out
	}
	call := m.CallResult
	m.CallResult = func(a pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if a.Token == "aws:index/getAvailabilityZones:getAvailabilityZones" || a.Token == "aws:ec2/getVpc:getVpc" {
			return mockAnswer(a)
		}
		return call(a)
	}
	if err := runBroker(t, m, args); err != nil {
		return nil, err
	}
	return brokerChildren(t, m), nil
}

var brokerDataChildren = []string{
	"agent-secrets-aurora", "agent-secrets-backup-bucket", "agent-secrets-backup-kms-key",
	"agent-secrets-backup-kms-key-alias", "agent-secrets-kms-key", "agent-secrets-kms-key-alias",
}

func TestSecretsBrokerDefaultsMakeWhatItRunsOn(t *testing.T) {
	children, err := runDefaultBroker(t, minimalBrokerArgs())
	require.NoError(t, err)
	for name, typ := range map[string]string{
		"agent-secrets-vpc": "aws:ec2/vpc:Vpc", "agent-secrets-cluster": "aws:ecs/cluster:Cluster",
		"agent-secrets-aurora": "aws:rds/cluster:Cluster", "agent-secrets-aurora-writer": "aws:rds/clusterInstance:ClusterInstance",
		"agent-secrets-kms-key": "aws:kms/key:Key", "agent-secrets-backup-kms-key": "aws:kms/key:Key",
		"agent-secrets-broker-task-role": "aws:iam/role:Role", "agent-secrets-alarms": "aws:sns/topic:Topic",
		"agent-secrets-broker-service": "aws:ecs/service:Service", "agent-secrets-db-bootstrap": "command:local:Command",
	} {
		require.Contains(t, children, name)
		require.Equal(t, typ, children[name].Type, name)
	}
	for _, name := range brokerDataChildren {
		require.True(t, children[name].RPC.GetProtect(), "%s is protected", name)
	}
	db := children["agent-secrets-aurora"].Inputs
	require.True(t, db["deletionProtection"].BoolValue())
	require.True(t, db["storageEncrypted"].BoolValue())
	require.Equal(t, "arn:aws:test::agent-secrets-kms-key", db["masterUserSecretKmsKeyId"].StringValue())
	require.Equal(t, "arn:aws:test::agent-secrets-kms-key", db["kmsKeyId"].StringValue(), "storage under the component's key")
	require.Equal(t, "agent-secrets-final", db["finalSnapshotIdentifier"].StringValue())
	require.Equal(t, 2.0, db["serverlessv2ScalingConfiguration"].ObjectValue()["maxCapacity"].NumberValue())
	for _, name := range []string{"agent-secrets-broker-alb", "agent-secrets-broker-listener-rule", "agent-secrets-internal-cloudmap"} {
		require.NotContains(t, children, name, "the tailnet needs no load balancer")
	}
	var policy map[string]any
	require.NoError(t, json.Unmarshal([]byte(children["agent-secrets-kms-key"].Inputs["policy"].StringValue()), &policy))
	admins := policy["Statement"].([]any)[0].(map[string]any)["Condition"].(map[string]any)["ArnLike"].(map[string]any)["aws:PrincipalArn"]
	require.Contains(t, admins, "arn:aws:sts::"+oracleAccount+":assumed-role/example-applier/*")
	require.Contains(t, children["agent-secrets-broker-task"].Inputs["containerDefinitions"].StringValue(), `"name": "BROKER_SIGNIN", "value": "off"`)
	require.Contains(t, children["agent-secrets-broker-task"].Inputs["containerDefinitions"].StringValue(), "https://secrets.example-tailnet.ts.net")
	require.Len(t, children["agent-secrets-db-bootstrap"].Inputs["triggers"].ArrayValue(), 3)

	t.Run("persistent tailnet identity", func(t *testing.T) {
		require.Equal(t, "aws:efs/fileSystem:FileSystem", children["agent-secrets-tsnet-efs"].Type)
		require.Contains(t, children, "agent-secrets-task-tsnet-efs-write")
		task := children["agent-secrets-broker-task"].Inputs
		definitions := task["containerDefinitions"].StringValue()
		require.Contains(t, definitions, "?ephemeral=false&preauthorized=true")
		require.Contains(t, definitions, `{"name": "TS_STATE_DIR", "value": "/var/lib/tailscale"}`)
		require.Contains(t, definitions, `{"name": "BROKER_TRUSTED_PROXY_HEADER", "value": "X-Forwarded-For"}`)
		volumes := task["volumes"].ArrayValue()
		tailnet := slices.IndexFunc(volumes, func(volume resource.PropertyValue) bool {
			return volume.ObjectValue()["name"].StringValue() == "tsnet-state"
		})
		require.NotEqual(t, -1, tailnet, "the named Tailnet volume is present")
		require.Contains(t, volumes[tailnet].ObjectValue(), resource.PropertyKey("efsVolumeConfiguration"))
		service := children["agent-secrets-broker-service"]
		require.Equal(t, 100.0, service.Inputs["deploymentMaximumPercent"].NumberValue())
		require.Equal(t, 0.0, service.Inputs["deploymentMinimumHealthyPercent"].NumberValue())
	})
}

// If this test fails because it is brittle, delete it.
func TestSecretsBrokerWithoutDeletionProtectionProtectsNothing(t *testing.T) {
	args := minimalBrokerArgs()
	off := false
	args.DeletionProtection, args.Disposable = &off, true
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	for name, c := range children {
		require.False(t, c.RPC.GetProtect(), "%s is protected", name)
		require.False(t, c.RPC.GetRetainOnDelete(), "%s is retained", name)
	}
	require.False(t, children["agent-secrets-aurora"].Inputs["deletionProtection"].BoolValue())
	require.True(t, children["agent-secrets-aurora"].Inputs["skipFinalSnapshot"].BoolValue())
	require.True(t, children["agent-secrets-backup-bucket"].Inputs["forceDestroy"].BoolValue())
	require.Equal(t, 7.0, children["agent-secrets-kms-key"].Inputs["deletionWindowInDays"].NumberValue())
}

// If this test fails because it is brittle, delete it.
func TestSecretsBrokerRolesCarryTheBoundary(t *testing.T) {
	args := minimalBrokerArgs()
	args.PermissionsBoundaryArn = pulumi.String("arn:aws:iam::000000000000:policy/example-boundary")
	args.RetainRolesOnDelete = true
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	roles := 0
	for name, c := range children {
		if c.Type != "aws:iam/role:Role" {
			continue
		}
		roles++
		want := "arn:aws:iam::000000000000:policy/example-boundary"
		if name == "agent-secrets-backup-schedule-role" {
			want = "arn:aws:test::agent-secrets-backup-schedule-boundary"
		}
		require.Equal(t, want, c.Inputs["permissionsBoundary"].StringValue(), name)
		require.Equal(t, name != "agent-secrets-aurora-monitoring-role", c.RPC.GetRetainOnDelete(), name)
	}
	require.Equal(t, 7, roles)
}

func TestSecretsBrokerAuroraMonitoringRolePath(t *testing.T) {
	for _, tc := range []struct {
		name, path, wantARN string
	}{
		{"omitted", "", "arn:aws:iam::000000000000:role/agent-secrets-aurora-monitoring"},
		{"explicit", "/sandbox/workloads/", "arn:aws:iam::000000000000:role/sandbox/workloads/agent-secrets-aurora-monitoring"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := minimalBrokerArgs()
			args.IamPath = "/sandbox/workloads/"
			args.AuroraMonitoringRolePath = tc.path
			children, err := runDefaultBroker(t, args)
			require.NoError(t, err)

			role := inputsOf(t, children, "agent-secrets-aurora-monitoring-role")
			require.Equal(t, "agent-secrets-aurora-monitoring", role["name"])
			if tc.path == "" {
				require.NotContains(t, role, "path")
			} else {
				require.Equal(t, "/sandbox/workloads/", role["path"])
			}
			attachment := inputsOf(t, children, "agent-secrets-aurora-monitoring-attach")
			require.Equal(t, "agent-secrets-aurora-monitoring", attachment["role"])
			require.Equal(t, "arn:aws:iam::aws:policy/service-role/AmazonRDSEnhancedMonitoringRole", attachment["policyArn"])
			writer := inputsOf(t, children, "agent-secrets-aurora-writer")
			require.Equal(t, tc.wantARN, writer["monitoringRoleArn"])
			require.Equal(t, 60.0, writer["monitoringInterval"])
			requireWaitsFor(t, children, "agent-secrets-aurora-writer", "agent-secrets-aurora-monitoring-attach")
		})
	}
}

func TestSecretsBrokerOnACertificateHasNoTailnetVolume(t *testing.T) {
	certificate, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	require.NotContains(t, certificate, "agent-secrets-tsnet-efs")
	require.Equal(t, []any{map[string]any{"name": "broker-process"}}, inputsOf(t, certificate, "agent-secrets-broker-task")["volumes"])
}

// If this test fails because it is brittle, delete it.
func TestSecretsBrokerOnAnExistingDatabase(t *testing.T) {
	args := certificateBrokerArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), subnetList("subnet-a", "subnet-b")
	args.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
		Endpoint: pulumi.String("db.internal.example"), MasterSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:rds!cluster-x"),
		MasterUsername: "admin_user", SecurityGroupId: pulumi.String("sg-db"), ClusterResourceId: pulumi.String("cluster-ABC"),
	}
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	require.NotContains(t, children, "agent-secrets-aurora")
	require.NotContains(t, children, "agent-secrets-aurora-monitoring-role")
	require.NotContains(t, children, "agent-secrets-aurora-monitoring-attach")
	require.Contains(t, children["agent-secrets-db-bootstrap-task"].Inputs["containerDefinitions"].StringValue(), "user=admin_user")
	require.Contains(t, children["agent-secrets-broker-task-database-connect"].Inputs["policy"].StringValue(), "dbuser:cluster-ABC/agent_secrets_broker")
	require.Equal(t, "sg-db", children["agent-secrets-database-ingress-task"].Inputs["securityGroupId"].StringValue())
}

func TestSecretsBrokerStorageUnderTheAwsManagedKey(t *testing.T) {
	args := minimalBrokerArgs()
	args.DatabaseStorageAwsManagedKey = true
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	db := children["agent-secrets-aurora"].Inputs
	require.True(t, db["storageEncrypted"].BoolValue())
	require.NotContains(t, db, resource.PropertyKey("kmsKeyId"))
	require.Equal(t, "arn:aws:test::agent-secrets-kms-key", db["masterUserSecretKmsKeyId"].StringValue())
	require.NotContains(t, keyDeny(t, children, "agent-secrets-kms-key"), "StringNotEqualsIfExists")
}

type denyStatement struct {
	Sid, Effect string
	Principal   map[string]any
	Action      any
	Resource    string
	Condition   map[string]map[string]any
}

func keyDenyStatement(t *testing.T, children map[string]pulumitest.Registration, key string) denyStatement {
	t.Helper()
	var policy struct{ Statement []denyStatement }
	require.NoError(t, json.Unmarshal([]byte(children[key].Inputs["policy"].StringValue()), &policy))
	for _, s := range policy.Statement {
		if s.Sid == "DenyEveryoneElse" {
			return s
		}
	}
	t.Fatalf("%s has no DenyEveryoneElse statement", key)
	return denyStatement{}
}

func keyDeny(t *testing.T, children map[string]pulumitest.Registration, key string) map[string]map[string]any {
	t.Helper()
	return keyDenyStatement(t, children, key).Condition
}

func TestSecretsBrokerStorageKeyAdmitsRdsThroughItsGrants(t *testing.T) {
	children, err := runDefaultBroker(t, minimalBrokerArgs())
	require.NoError(t, err)
	account := "arn:aws:iam::" + oracleAccount + ":role/"
	session := "arn:aws:sts::" + oracleAccount + ":assumed-role/"
	require.Equal(t, denyStatement{
		Sid: "DenyEveryoneElse", Effect: "Deny", Principal: map[string]any{"AWS": "*"}, Resource: "*",
		Action: []any{
			"kms:Decrypt", "kms:Encrypt", "kms:ReEncrypt*", "kms:GenerateDataKey*", "kms:CreateGrant", "kms:RetireGrant",
			"kms:RevokeGrant", "kms:PutKeyPolicy", "kms:ScheduleKeyDeletion", "kms:DisableKey", "kms:EnableKey",
			"kms:DisableKeyRotation", "kms:UpdateKeyDescription", "kms:TagResource", "kms:UntagResource", "kms:UpdateAlias", "kms:DeleteAlias",
		},
		Condition: map[string]map[string]any{
			"ArnNotLike": {"aws:PrincipalArn": []any{
				account + "example-applier", account + "*/example-applier", session + "example-applier/*",
				account + "agent-secrets/agent-secrets-broker-task", session + "agent-secrets-broker-task/*",
				account + "agent-secrets/agent-secrets-db-bootstrap-exec", session + "agent-secrets-db-bootstrap-exec/*",
				account + "aws-service-role/rds.amazonaws.com/AWSServiceRoleForRDS", session + "AWSServiceRoleForRDS/*",
			}},
			"Null":                    {"aws:PrincipalArn": "false"},
			"StringNotEqualsIfExists": {"aws:PrincipalServiceName": []any{"rds.amazonaws.com", "storage.rds.amazonaws.com", "ebs.amazonaws.com"}},
		},
	}, keyDenyStatement(t, children, "agent-secrets-kms-key"))
	require.NotContains(t, keyDeny(t, children, "agent-secrets-backup-kms-key"), "StringNotEqualsIfExists")
}

func TestSecretsBrokerExistingDatabaseKeyExemptsNoService(t *testing.T) {
	args := certificateBrokerArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), pulumi.ToStringArray([]string{"subnet-a", "subnet-b"})
	args.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
		Endpoint: pulumi.String("db.internal.example"), MasterSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:rds!cluster-x"),
		MasterUsername: "admin_user", SecurityGroupId: pulumi.String("sg-db"), ClusterResourceId: pulumi.String("cluster-ABC"),
	}
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	require.NotContains(t, keyDeny(t, children, "agent-secrets-kms-key"), "StringNotEqualsIfExists")
}

func TestSecretsBrokerCertificateOnANamedVpcReadsItsCidr(t *testing.T) {
	args := certificateBrokerArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), subnetList("subnet-a", "subnet-b")
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	rule := children["agent-secrets-alb-ingress-https"].Inputs
	require.Equal(t, []resource.PropertyValue{resource.NewProperty(namedVpcCidr)}, rule["cidrBlocks"].ArrayValue())
	require.Contains(t, children, "agent-secrets-broker-listener-rule")
	require.NotContains(t, children, "agent-secrets-vpc")
}

func TestSecretsBrokerRefusals(t *testing.T) {
	capacity := 4.0
	for _, row := range []struct {
		name, input string
		mutate      func(*envoyaws.SecretsBrokerArgs)
	}{
		{"certificate and tailnet", "tailnet", func(a *envoyaws.SecretsBrokerArgs) {
			a.CertificateArn, a.Hostname = pulumi.String("arn:c"), "secrets.internal.example"
		}},
		{"neither way in", "certificateArn", func(a *envoyaws.SecretsBrokerArgs) { a.Tailnet = nil }},
		{"certificate without a hostname", "hostname", func(a *envoyaws.SecretsBrokerArgs) {
			a.Tailnet, a.CertificateArn = nil, pulumi.String("arn:c")
		}},
		{"privateDns on a tailnet", "privateDns", func(a *envoyaws.SecretsBrokerArgs) {
			a.PrivateDns = &envoyaws.SecretsBrokerPrivateDnsArgs{NamespaceId: pulumi.String("ns")}
		}},
		{"an image by tag", "image", func(a *envoyaws.SecretsBrokerArgs) { a.Image = "example.registry/envoy:latest" }},
		{"subnets without a vpc", "vpcId", func(a *envoyaws.SecretsBrokerArgs) { a.SubnetIds = subnetList("s") }},
		{"a vpc with an empty subnet list", "subnetIds", func(a *envoyaws.SecretsBrokerArgs) {
			a.VpcId, a.SubnetIds = pulumi.String("vpc-named"), pulumi.StringArray{}
		}},
		{"an empty subnet list without a vpc", "subnetIds", func(a *envoyaws.SecretsBrokerArgs) { a.SubnetIds = pulumi.StringArray{} }},
		{"an existing database beside a capacity", "databaseMaxCapacity", func(a *envoyaws.SecretsBrokerArgs) {
			a.DatabaseMaxCapacity = &capacity
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"a sign-in client without its secret", "signInClientSecretArn", func(a *envoyaws.SecretsBrokerArgs) {
			a.SignInClientId, a.SignInDomain = "client", "example.com"
		}},
		{"api accounts without an issuer", "apiAccounts", func(a *envoyaws.SecretsBrokerArgs) {
			a.ApiAccounts = map[string]string{"dispatch": "system:serviceaccount:example:dispatch"}
		}},
		{"a service that is not a subject", "services", func(a *envoyaws.SecretsBrokerArgs) {
			a.EksOidcIssuerUrl, a.Services = pulumi.String("oidc.example"), map[string]string{"svc": "worker"}
		}},
		{"a bootstrap that is not one transaction", "bootstrapSql", func(a *envoyaws.SecretsBrokerArgs) { a.BootstrapSql = "SELECT 1;" }},
		{"an existing database without its endpoint", "existingDatabase.endpoint", func(a *envoyaws.SecretsBrokerArgs) {
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"an existing database without its resource id", "existingDatabase.clusterResourceId", func(a *envoyaws.SecretsBrokerArgs) {
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"),
			}
		}},
		{"an existing database beside the AWS-managed key", "databaseStorageAwsManagedKey", func(a *envoyaws.SecretsBrokerArgs) {
			a.DatabaseStorageAwsManagedKey = true
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"an existing database beside a monitoring role path", "auroraMonitoringRolePath", func(a *envoyaws.SecretsBrokerArgs) {
			a.AuroraMonitoringRolePath = "/sandbox/workloads/"
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"an invalid monitoring role path", "auroraMonitoringRolePath", func(a *envoyaws.SecretsBrokerArgs) {
			a.AuroraMonitoringRolePath = "/sandbox workloads/"
		}},
		{"a tag without roles", "keyUserAccessTag", func(a *envoyaws.SecretsBrokerArgs) {
			a.KeyUserAccessTag = &envoyaws.SecretsBrokerAccessTagArgs{Key: "k", Value: "v"}
		}},
		{"a database group description beside an existing database", "databaseSecurityGroupDescription", func(a *envoyaws.SecretsBrokerArgs) {
			a.DatabaseSecurityGroupDescription = "the store"
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"a boundary description with no boundary", "backupScheduleBoundaryDescription", func(a *envoyaws.SecretsBrokerArgs) {
			off := false
			a.ScheduleRoleBoundary, a.BackupScheduleBoundaryDescription = &off, "the boundary"
		}},
		{"a metadata statement id with no readers", "kmsMetadataReadsSid", func(a *envoyaws.SecretsBrokerArgs) { a.KmsMetadataReadsSid = "Reads" }},
		{"an existing database on the component's own network", "existingDatabase", func(a *envoyaws.SecretsBrokerArgs) {
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"a peer on the component's own network", "peers", func(a *envoyaws.SecretsBrokerArgs) {
			a.Peers = []envoyaws.DispatchPeerArgs{{Key: "nats", SecurityGroupId: pulumi.String("sg-nats"), Port: 4222}}
		}},
		{"a peer keyed https", "peers[0].key", func(a *envoyaws.SecretsBrokerArgs) {
			a.Peers = []envoyaws.DispatchPeerArgs{{Key: "https", SecurityGroupId: pulumi.String("sg-x"), Port: 8443}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalBrokerArgs()
			row.mutate(args)
			_, err := runDefaultBroker(t, args)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.input, refused.Input)
		})
	}
}

func TestSecretsBrokerRefusesANameTooLongForItsBackupBucket(t *testing.T) {
	for name, refused := range map[string]bool{strings.Repeat("b", 24): false, strings.Repeat("b", 25): true} {
		m := newBrokerMocks(t)
		err := m.Run(func(ctx *pulumi.Context) error {
			_, err := envoyaws.NewSecretsBroker(ctx, name, minimalBrokerArgs())
			return err
		})
		var input *core.InputError
		if !refused {
			require.False(t, errors.As(err, &input) && input.Input == "namePrefix", "%d characters fit: %v", len(name), err)
			continue
		}
		require.ErrorAs(t, err, &input)
		require.Equal(t, "namePrefix", input.Input)
		require.ErrorContains(t, err, name+"-pg-backups")
	}
}
