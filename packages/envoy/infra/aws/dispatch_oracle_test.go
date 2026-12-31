package aws_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/secretsmanager"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	dispatchType  = "envoy-infra:aws:Dispatch"
	oracleAccount = "000000000000"
	oracleRegion  = "us-west-2"
)

func readOracleRegistrationNames(t *testing.T, path string, omit ...string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", path))
	require.NoError(t, err)
	var children map[string]struct{}
	require.NoError(t, json.Unmarshal(data, &children))
	for _, name := range omit {
		delete(children, name)
	}
	names := make([]string, 0, len(children))
	for name := range children {
		names = append(names, name)
	}
	return names
}

type oracleValues struct {
	values map[string]any
}

func readOracleValues(t *testing.T, path string) *oracleValues {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", path))
	require.NoError(t, err)
	v := &oracleValues{}
	require.NoError(t, json.Unmarshal(data, &v.values))
	return v
}

func (v *oracleValues) get(t *testing.T, key string) any {
	t.Helper()
	value, ok := v.values[key]
	require.True(t, ok, "the oracle's values have no %s", key)
	return value
}

func (v *oracleValues) str(t *testing.T, key string) string {
	t.Helper()
	s, ok := v.get(t, key).(string)
	require.True(t, ok, "%s is not a string", key)
	return s
}

func (v *oracleValues) strs(t *testing.T, key string) []string {
	t.Helper()
	var out []string
	for _, e := range v.get(t, key).([]any) {
		out = append(out, e.(string))
	}
	return out
}

var keptSecretPolicies = []string{
	"dispatch-agent-token-policy", "dispatch-app-pem-policy", "dispatch-signing-key-policy", "dispatch-signin-client-secret-policy",
}

func dispatchArgsFromValues(t *testing.T, path string) *envoyaws.DispatchArgs {
	t.Helper()
	v := readOracleValues(t, path)
	env := v.str(t, "config.env")
	image := v.str(t, "imports.components.envoy.image.LEGION_ENVOY_IMAGE")
	require.True(t, strings.HasPrefix(image, v.str(t, "imports.components.constants.LEGION_ENVOY_IMAGE_REPOSITORY")+"@"))
	hostname := v.str(t, "config.hostname")
	require.True(t, strings.HasSuffix(hostname, "."+v.str(t, "imports.components.private_dns.EXAMPLE_PRIVATE_ZONE")))
	account := v.str(t, "calls.getCallerIdentity.accountId")
	require.Equal(t, account, v.str(t, "imports.components.constants.WORKLOADS_ACCOUNT_ID"))
	require.Equal(t, "arn:aws:iam::"+account+":root", v.str(t, "principals.root"))
	boundary := v.str(t, "hooks.permissionsBoundaryArn")
	require.Equal(t, boundary, v.str(t, "principals.policy/example-deployment-workstation-stack-boundary"))
	connect := []string{
		v.str(t, "refs.get_optional_stack_output.exampledb_admin_iam_role"),
		v.str(t, "refs.get_optional_stack_output.exampledb_readonly_role"),
	}
	require.Equal(t, connect, []string{
		v.str(t, "imports.components.constants.EXAMPLEDB_ADMIN_IAM_DB_USER"),
		v.str(t, "imports.components.constants.EXAMPLEDB_READONLY_DB_USER"),
	})
	namespaces := v.strs(t, "literals.dispatch.metricNamespaces")
	protectRoles := v.str(t, "config.protectDispatchRoles") == "true"
	secret := func(name string) pulumi.StringInput {
		return pulumi.String(v.str(t, "externalSecrets.example/dispatch/"+name))
	}
	deletionProtection := true
	args := &envoyaws.DispatchArgs{
		Image:                   image,
		EcsExec:                 true,
		DatabaseTls:             "require",
		DatabaseClientImage:     "postgres:17.12-alpine",
		WebDist:                 v.str(t, "config.dispatchWebDist"),
		NatsUrl:                 pulumi.String(v.str(t, "refs.get.envoy_nats_internal_url")),
		EnvoyUrl:                pulumi.String(v.str(t, "refs.get.envoy_listener_internal_url")),
		EnvoyApiTokenSecretArn:  pulumi.String(v.str(t, "refs.get.envoy_api_token_secret_arn")),
		NamePrefix:              env + "-",
		SecretNamePrefix:        env + "/dispatch/",
		IamPath:                 "/dispatch/",
		BaseTags:                map[string]string{"project": v.str(t, "literals.tags.project"), "managed-by": "pulumi", "env": env},
		BackupLogicalNamePrefix: "envoy-dispatch-backup",
		BackupBucketName:        v.str(t, "config.backupBucketName"),
		MetricNamespace:         namespaces[0],
		BackupMetricNamespace:   namespaces[1],
		Environment:             env,
		DeletionProtection:      &deletionProtection,
		Disposable:              v.str(t, "config.ephemeral") == "true",
		PermissionsBoundaryArn:  pulumi.String(boundary),
		ScheduleRoleBoundary:    &protectRoles,
		SecretDeployers: []string{
			v.str(t, "principals.role/example-deployment-example-deployer"),
			v.str(t, "principals.assumed-role/example-deployment-example-deployer/*"),
		},
		SecretAdministrators: []string{
			v.str(t, "principals.role/example-deployment-example-deployer"),
			v.str(t, "principals.assumed-role/example-deployment-example-deployer/*"),
			v.str(t, "principals.role/aws-reserved/sso.amazonaws.com/*AWSReservedSSO_AdministratorAccess_*"),
			v.str(t, "principals.assumed-role/AWSReservedSSO_AdministratorAccess_*/*"),
		},
		VpcId: pulumi.String(v.str(t, "refs.get.vpc_id")),
		Peers: []envoyaws.DispatchPeerArgs{
			{Key: "nats", SecurityGroupId: pulumi.String(v.str(t, "refs.get.envoy_nats_sg_id")), Port: 4222},
			{Key: "envoy-listener", SecurityGroupId: pulumi.String(v.str(t, "refs.get.envoy_listener_sg_id")), Port: 9020,
				IngressLogicalName: "envoy-listener-ingress-dispatch"},
			{Key: "eks-cluster", SecurityGroupId: pulumi.String(v.str(t, "refs.get.platform_eks_cluster_sg_id")), Port: 443,
				IngressLogicalName: "platform-eks-cluster-ingress-dispatch"},
		},
		ClusterArn: pulumi.String(v.str(t, "refs.get.ecs_cluster_arn")),
		ExistingDatabaseServer: &envoyaws.DispatchDatabaseServerArgs{
			Endpoint:        pulumi.String(v.str(t, "refs.get.exampledb_aurora_endpoint")),
			MasterSecretArn: pulumi.String(v.str(t, "refs.get.exampledb_db_password_secret_arn")),
			MasterUsername:  v.str(t, "literals.dispatch.masterUsername"),
			SecurityGroupId: pulumi.String(v.str(t, "refs.get.exampledb_aurora_sg_id")),
			ConnectRoles:    pulumi.ToStringArray(connect),
		},
		Listener: &envoyaws.DispatchListenerArgs{
			ListenerArn:                 pulumi.String(v.str(t, "refs.get.exampledb_admin_alb_listener_arn")),
			LoadBalancerArnSuffix:       pulumi.String(v.str(t, "refs.get.exampledb_admin_alb_arn_suffix")),
			LoadBalancerDnsName:         pulumi.String(v.str(t, "refs.get.exampledb_admin_alb_dns_name")),
			LoadBalancerSecurityGroupId: pulumi.String(v.str(t, "refs.get.exampledb_admin_alb_security_group_id")),
			Hostname:                    hostname,
		},
		PrivateDns:            &envoyaws.DispatchPrivateDnsArgs{NamespaceId: pulumi.String(v.str(t, "refs.get.internal_dns_namespace_id"))},
		AgentTokenSecretArn:   secret("agent-token"),
		SigningKeySecretArn:   secret("signing-key"),
		GithubAppPemSecretArn: secret("app-pem"),
		GithubAppClientId:     v.str(t, "config.githubAppClientId"),
		SignInClientSecretArn: secret("signin-client-secret"),
		SignIn: &envoyaws.DispatchSignInArgs{
			UserPoolId:           pulumi.String(v.str(t, "refs.get.platform_identity_plane_pool_id")),
			IdentityProviderName: pulumi.String(v.str(t, "refs.get.platform_identity_plane_idp_name")),
			Issuer:               pulumi.String(v.str(t, "refs.get.platform_identity_plane_issuer")),
			Group:                v.str(t, "imports.components.identity.model_access.DISPATCH_USERS_COGNITO_GROUP"),
			ClientName:           v.str(t, "literals.dispatch.cognitoClientName"),
			ManagedLoginBranding: true,
		},
		Broker: &envoyaws.DispatchBrokerArgs{
			Url:                "https://" + v.str(t, "config.agentSecretsHostname"),
			Namespace:          v.str(t, "imports.components.identity.model_access.LEGION_SYSTEM_NAMESPACE"),
			ServiceAccount:     v.str(t, "imports.components.identity.model_access.DISPATCH_BROKER_CALLER_SERVICE_ACCOUNT"),
			Audience:           v.str(t, "imports.components.agent_secrets._shared.POD_TOKEN_AUDIENCE"),
			EksClusterName:     pulumi.String(v.str(t, "refs.get.platform_eks_cluster_name")),
			EksClusterEndpoint: pulumi.String(v.str(t, "refs.get.platform_eks_cluster_endpoint")),
			EksClusterCaData:   pulumi.String(v.str(t, "refs.get.platform_eks_cluster_ca_data")),
		},
		AlarmTopicArn:                     pulumi.String(v.str(t, "refs.get_stack_output.eng_alerts_topic_arn")),
		BackupScheduleBoundaryDescription: v.str(t, "literals.dispatch.backupScheduleBoundaryDescription"),
		TaskSecurityGroupDescription:      v.str(t, "literals.dispatch.taskSecurityGroupDescription"),
	}
	priority := 0
	_, err := fmt.Sscan(v.str(t, "config.albRulePriority"), &priority)
	require.NoError(t, err)
	args.Listener.RulePriority = priority
	args.SubnetIds = subnetList(v.strs(t, "refs.get_list.private_subnet_ids")...)
	return args
}

func newDispatchMocks(t *testing.T, path string) *pulumitest.Mocks {
	t.Helper()
	v := readOracleValues(t, path)
	account := v.str(t, "calls.getCallerIdentity.accountId")
	return &pulumitest.Mocks{
		Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
			id := args.Name + "_id"
			out := resource.PropertyMap{}
			in := args.Inputs
			str := func(k string) string {
				if p, ok := in[resource.PropertyKey(k)]; ok && p.IsString() {
					return p.StringValue()
				}
				return ""
			}
			switch args.TypeToken {
			case "aws:iam/role:Role":
				out["arn"] = resource.NewProperty("arn:aws:iam::" + account + ":role" + cmp.Or(str("path"), "/") + str("name"))
			case "aws:ecs/taskDefinition:TaskDefinition":
				family := "arn:aws:ecs:" + oracleRegion + ":" + account + ":task-definition/" + args.Name
				out["arn"] = resource.NewProperty(family + ":7")
				out["arnWithoutRevision"] = resource.NewProperty(family)
			case "aws:lb/targetGroup:TargetGroup":
				out["arnSuffix"] = resource.NewProperty("targetgroup/" + args.Name + "/test")
			case "aws:kms/key:Key":
				out["keyId"] = resource.NewProperty(id)
			case "aws:ecs/service:Service":
				out["name"] = resource.NewProperty(args.Name)
			case "random:index/randomPassword:RandomPassword":
				out["result"] = resource.NewProperty("Ab9%zd-ef_gh%25ij")
			}
			if _, ok := out["arn"]; !ok && str("arn") == "" {
				out["arn"] = resource.NewProperty("arn:aws:test::" + args.Name)
			}
			return id, out
		},
		CallResult: func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
			switch args.Token {
			case "aws:index/getRegion:getRegion":
				return resource.PropertyMap{"region": resource.NewProperty(oracleRegion), "name": resource.NewProperty(oracleRegion)}, nil
			case "aws:index/getCallerIdentity:getCallerIdentity":
				return resource.PropertyMap{"accountId": resource.NewProperty(account), "arn": resource.NewProperty("arn:aws:iam::" + account + ":user/example-deployer")}, nil
			}
			return args.Args, nil
		},
	}
}

func runDispatch(t *testing.T, m *pulumitest.Mocks, args *envoyaws.DispatchArgs, kept bool) error {
	t.Helper()
	return runDispatchNamed(t, "dispatch", m, args, kept)
}

func runDispatchNamed(t *testing.T, name string, m *pulumitest.Mocks, args *envoyaws.DispatchArgs, kept bool) error {
	t.Helper()
	return m.Run(func(ctx *pulumi.Context) error {
		awsp, err := aws.NewProvider(ctx, "dispatch-aws", &aws.ProviderArgs{Region: pulumi.String(oracleRegion)})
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
		if kept {
			ids := pulumi.StringArray{}
			for _, name := range keptSecretPolicies {
				p, err := secretsmanager.NewSecretPolicy(ctx, name, &secretsmanager.SecretPolicyArgs{
					SecretArn: pulumi.String("arn:aws:test::" + strings.TrimSuffix(name, "-policy")), Policy: pulumi.String("{}"),
				}, pulumi.Provider(awsp))
				if err != nil {
					return err
				}
				ids = append(ids, p.ID())
			}
			args.SecretPolicies = ids
		}
		_, err = envoyaws.NewDispatch(ctx, name, args, pulumi.Providers(awsp, cmd, rnd))
		return err
	})
}

func componentChildren(t *testing.T, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	return componentChildrenNamed(t, "dispatch", m)
}

func componentChildrenNamed(t *testing.T, name string, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	urn := "urn:pulumi:s::p::" + dispatchType + "::" + name
	children := map[string]pulumitest.Registration{}
	for _, r := range m.Registrations() {
		if r.RPC == nil || r.RPC.GetParent() != urn {
			continue
		}
		_, dup := children[r.Name]
		require.False(t, dup, "%s is registered twice", r.Name)
		children[r.Name] = r
	}
	return children
}

// If this test fails because it is brittle, delete it.
func TestDispatchConstructTakesEveryInputFromAnotherResource(t *testing.T) {
	want := readOracleRegistrationNames(t, "oracle/dispatch.registrations.json",
		"dispatch-census", "dispatch-census-log-group", "dispatch-census-task",
		// The packaged web tree replaces the generated S3 asset cache and copy task.
		"dispatch-asset-copy-execution-policy", "dispatch-asset-copy-execution-role",
		"dispatch-asset-copy-first-run", "dispatch-asset-copy-log-group", "dispatch-asset-copy-task",
		"dispatch-asset-copy-task-role", "dispatch-asset-copy-task-write", "dispatch-task-asset-read",
		"dispatch-asset-store-bucket", "dispatch-asset-store-encryption", "dispatch-asset-store-lifecycle",
		"dispatch-asset-store-ownership-controls", "dispatch-asset-store-policy", "dispatch-asset-store-public-access-block",
		// The listener owns the stream. The primary text filter slot becomes the failed-index filter.
		"dispatch-stream-subject-dropped", "dispatch-stream-subject-dropped-filter", "dispatch-stream-subject-dropped-json-filter",
	)
	want = append(want,
		"dispatch-migrate", "dispatch-migrate-task", "dispatch-migrate-log-group",
		"dispatch-push-vapid-key", "dispatch-push-vapid-key-bytes",
		"dispatch-push-vapid-key-version", "dispatch-push-vapid-key-policy",
		"dispatch-index-build-failed", "dispatch-index-build-failed-filter", "dispatch-index-build-failed-json-filter",
		"dispatch-index-build-overdue", "dispatch-index-build-overdue-filter", "dispatch-index-build-overdue-json-filter",
		"dispatch-outbox-inbox-refused", "dispatch-outbox-inbox-refused-filter", "dispatch-outbox-inbox-refused-json-filter",
		"dispatch-search-coverage-silent", "dispatch-search-coverage-reported-filter", "dispatch-search-coverage-reported-json-filter",
	)
	for _, row := range []struct {
		name   string
		dryRun bool
		value  func(string) property.Value
	}{{"known", false, fromUpstream}, {"unknown under preview", true, unknownFromUpstream}} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
			m := newDispatchMocks(t, "oracle/dispatch.values.json")
			m.Preview = row.dryRun
			_, err := pulumitest.Construct(t, m, dispatchType, "dispatch", inputs(t, *args, row.value), row.dryRun,
				map[tokens.Package]p.ProviderReference{
					"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
					"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
					"random":  {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
				})
			require.NoError(t, err)
			got := []string{}
			for _, r := range m.Registrations() {
				if r.RPC != nil && strings.HasSuffix(r.RPC.GetParent(), "::dispatch") {
					got = append(got, r.Name)
				}
			}
			require.ElementsMatch(t, want, got)
		})
	}
}
