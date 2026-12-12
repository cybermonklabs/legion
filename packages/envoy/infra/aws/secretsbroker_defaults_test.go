package aws_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// minimalBrokerArgs are the inputs aws:SecretsBroker requires and nothing else: the image and the
// tailnet as its way in.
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

// certificateBrokerArgs are the image and a certificate as its way in, behind the component's own
// load balancer on its own network.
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

// The broker's data: the children deletionProtection guards.
var brokerDataChildren = []string{
	"agent-secrets-aurora", "agent-secrets-backup-bucket", "agent-secrets-backup-kms-key",
	"agent-secrets-backup-kms-key-alias", "agent-secrets-kms-key", "agent-secrets-kms-key-alias",
}

// With only the image and a tailnet, the component makes its network, cluster, own Aurora, both
// keys, its roles and alarm topic, and no load balancer; its data is protected, and the keys admit
// the identity applying the stack as their administrator.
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
	// The key's administrator is the identity the mocks apply as.
	var policy map[string]any
	require.NoError(t, json.Unmarshal([]byte(children["agent-secrets-kms-key"].Inputs["policy"].StringValue()), &policy))
	admins := policy["Statement"].([]any)[0].(map[string]any)["Condition"].(map[string]any)["ArnLike"].(map[string]any)["aws:PrincipalArn"]
	require.Contains(t, admins, "arn:aws:sts::"+oracleAccount+":assumed-role/example-applier/*")
	// The task runs the broker with sign-in off beside the Tailscale sidecar.
	var containers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(children["agent-secrets-broker-task"].Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 2)
	require.Contains(t, children["agent-secrets-broker-task"].Inputs["containerDefinitions"].StringValue(), `"name": "BROKER_SIGNIN", "value": "off"`)
	require.Contains(t, children["agent-secrets-broker-task"].Inputs["containerDefinitions"].StringValue(), "https://secrets.example-tailnet.ts.net")
	// The bootstrap reruns whenever its SQL changes: the default's hash is a trigger.
	require.Len(t, children["agent-secrets-db-bootstrap"].Inputs["triggers"].ArrayValue(), 3)
	require.Contains(t, strings.Join(children["agent-secrets-broker-service"].RPC.GetDependencies(), " "), "agent-secrets-private-routes")
}

// deletionProtection false and disposable protect nothing, skip the final snapshot, let a destroy
// empty the bucket and keep no key.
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

// Every role but the schedule's carries permissionsBoundaryArn, and retainRolesOnDelete keeps each
// broker role but the Aurora monitoring one.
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

// On a tailnet the broker's node keeps its state on EFS, as Dispatch's does: the task mounts the
// tsnet-state volume, the node is not ephemeral, and the service runs one task at a time after its
// mount targets. Behind the load balancer none of it is made.
func TestSecretsBrokerTailnetNodeOutlivesItsTask(t *testing.T) {
	children, err := runDefaultBroker(t, minimalBrokerArgs())
	require.NoError(t, err)
	require.Equal(t, "aws:efs/fileSystem:FileSystem", children["agent-secrets-tsnet-efs"].Type)
	require.Contains(t, children, "agent-secrets-task-tsnet-efs-write")
	task := children["agent-secrets-broker-task"].Inputs
	definitions := task["containerDefinitions"].StringValue()
	require.Contains(t, definitions, "?ephemeral=false&preauthorized=true")
	require.Contains(t, definitions, `{"name": "TS_STATE_DIR", "value": "/var/lib/tailscale"}`)
	// The sidecar's serve sets X-Forwarded-For to each caller's tailnet address, so the broker keys
	// its rate limits on the caller rather than on the one proxy every request arrives from.
	require.Contains(t, definitions, `{"name": "BROKER_TRUSTED_PROXY_HEADER", "value": "X-Forwarded-For"}`)
	require.Contains(t, task["volumes"].ArrayValue()[0].ObjectValue(), resource.PropertyKey("efsVolumeConfiguration"))
	service := children["agent-secrets-broker-service"]
	require.Equal(t, 100.0, service.Inputs["deploymentMaximumPercent"].NumberValue())
	require.Equal(t, 0.0, service.Inputs["deploymentMinimumHealthyPercent"].NumberValue())
	require.Contains(t, strings.Join(service.RPC.GetDependencies(), " "), "agent-secrets-tsnet-efs-mt-0")

	certificate, err := runDefaultBroker(t, certificateBrokerArgs())
	require.NoError(t, err)
	require.NotContains(t, certificate, "agent-secrets-tsnet-efs")
	require.NotContains(t, certificate["agent-secrets-broker-task"].Inputs, resource.PropertyKey("volumes"))
}

// An existing database replaces the Aurora the component makes; the bootstrap signs in as its
// master and the grants name its resource id. The database is in the operator's VPC, so the broker
// runs there too, behind its load balancer.
func TestSecretsBrokerOnAnExistingDatabase(t *testing.T) {
	args := certificateBrokerArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), pulumi.ToStringArray([]string{"subnet-a", "subnet-b"})
	args.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
		Endpoint: pulumi.String("db.internal.example"), MasterSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:rds!cluster-x"),
		MasterUsername: "admin_user", SecurityGroupId: pulumi.String("sg-db"), ClusterResourceId: pulumi.String("cluster-ABC"),
	}
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	require.NotContains(t, children, "agent-secrets-aurora")
	require.Contains(t, children["agent-secrets-db-bootstrap-task"].Inputs["containerDefinitions"].StringValue(), "user=admin_user")
	require.Contains(t, children["agent-secrets-broker-task-database-connect"].Inputs["policy"].StringValue(), "dbuser:cluster-ABC/agent_secrets_broker")
	require.Equal(t, "sg-db", children["agent-secrets-database-ingress-task"].Inputs["securityGroupId"].StringValue())
}

// databaseStorageAwsManagedKey leaves the store's storage under the AWS-managed aws/rds key: no
// kmsKeyId, and the agent secrets' key's Deny exempts no service.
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

// denyStatement is a key policy's DenyEveryoneElse statement.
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

// keyDeny is the condition of the DenyEveryoneElse statement of a key's policy.
func keyDeny(t *testing.T, children map[string]pulumitest.Registration, key string) map[string]map[string]any {
	t.Helper()
	return keyDenyStatement(t, children, key).Condition
}

// With the store's storage under the agent secrets' key, RDS and EBS reach that key as their own
// service principals, through grants scoped to the cluster and its volumes. The key's Deny exempts
// exactly those three principals, and otherwise is the whole Deny every key carries: every use and
// change, to every principal ARN that is neither an administrator nor a grantee. A widening by any
// other condition (aws:PrincipalIsAWSService, say) or a dropped administrator fails here. The backup
// key, which no service uses through a grant, exempts none.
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

// On an existingDatabase the store's storage is under its own key, so the agent secrets' key's Deny
// exempts no service.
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

// A named VPC with a certificate and no vpcCidr: the load balancer admits the named VPC's CIDR,
// read through the component's provider.
func TestSecretsBrokerCertificateOnANamedVpcReadsItsCidr(t *testing.T) {
	args := certificateBrokerArgs()
	args.VpcId, args.SubnetIds = pulumi.String("vpc-named"), pulumi.ToStringArray([]string{"subnet-a", "subnet-b"})
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	rule := children["agent-secrets-alb-ingress-https"].Inputs
	require.Equal(t, []resource.PropertyValue{resource.NewProperty(namedVpcCidr)}, rule["cidrBlocks"].ArrayValue())
	require.Contains(t, children, "agent-secrets-broker-listener-rule")
	require.NotContains(t, children, "agent-secrets-vpc")
}

// What the resolver refuses, each naming its input.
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
		{"subnets without a vpc", "vpcId", func(a *envoyaws.SecretsBrokerArgs) { a.SubnetIds = pulumi.ToStringArray([]string{"s"}) }},
		{"a tailnet on a named VPC", "tailnet", func(a *envoyaws.SecretsBrokerArgs) {
			a.VpcId, a.SubnetIds = pulumi.String("vpc-named"), pulumi.ToStringArray([]string{"subnet-a"})
		}},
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
		{"a tag without roles", "keyUserAccessTag", func(a *envoyaws.SecretsBrokerArgs) {
			a.KeyUserAccessTag = &envoyaws.SecretsBrokerAccessTagArgs{Key: "k", Value: "v"}
		}},
		// Each describes a piece the component would not make, and would be dropped.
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
		// A group in the operator's VPC, which the component's own VPC cannot reach.
		{"an existing database on the component's own network", "existingDatabase", func(a *envoyaws.SecretsBrokerArgs) {
			a.ExistingDatabase = &envoyaws.SecretsBrokerDatabaseArgs{
				Endpoint: pulumi.String("db"), MasterSecretArn: pulumi.String("arn:s"), MasterUsername: "admin",
				SecurityGroupId: pulumi.String("sg"), ClusterResourceId: pulumi.String("cluster-x"),
			}
		}},
		{"a peer on the component's own network", "peers", func(a *envoyaws.SecretsBrokerArgs) {
			a.Peers = []envoyaws.DispatchPeerArgs{{Key: "nats", SecurityGroupId: pulumi.String("sg-nats"), Port: 4222}}
		}},
		// <name>-task-egress-https is the task's own HTTPS egress.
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

// With no namePrefix the dump bucket's name carries the account and the region, so a component
// name that makes it longer than the 63 characters S3 takes is refused before anything is made:
// 24 characters fit beside the longest region's suffix, and 25 do not.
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
