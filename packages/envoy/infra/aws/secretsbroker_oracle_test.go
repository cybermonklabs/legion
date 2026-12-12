package aws_test

import (
	"sort"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	secretsBrokerType = "envoy-infra:aws:SecretsBroker"
	brokerValues      = "oracle/secrets-broker.values.json"
)

// brokerArgsFromValues maps each value the oracle was rendered from to the input that takes it.
func brokerArgsFromValues(t *testing.T) (*envoyaws.SecretsBrokerArgs, *oracleValues) {
	t.Helper()
	v := readOracleValues(t, brokerValues)
	env := v.str(t, "config.env")
	account := v.str(t, "calls.getCallerIdentity.accountId")
	require.Equal(t, account, v.str(t, "imports.components.constants.WORKLOADS_ACCOUNT_ID"))
	require.Equal(t, "arn:aws:iam::"+account+":root", v.str(t, "principals.root"))
	boundary := v.str(t, "hooks.permissionsBoundaryArn")
	require.Equal(t, boundary, v.str(t, "principals.policy/example-deployment-workstation-stack-boundary"))
	// Constants the component holds itself, checked equal to the deployment's.
	require.Equal(t, "agent_secrets_broker", v.str(t, "imports.components.constants.BROKER_DATABASE_USER"))
	require.Equal(t, "agent_secrets_backup", v.str(t, "imports.components.constants.BACKUP_DATABASE_USER"))
	require.Equal(t, "/tmp/rds-ca-bundle.pem", v.str(t, "imports.components.exampledb.rds_ca.RDS_CA_BUNDLE_FILE"))
	require.Equal(t, "agent-secrets", v.str(t, "imports.components.identity.model_access.LEGION_AGENT_SECRETS_AUDIENCE"))
	deployer := v.str(t, "imports.components.constants.IAC_DEPLOY_ROLE_NAME")
	require.Equal(t, "arn:aws:iam::"+account+":role/"+deployer, v.str(t, "principals.role/example-deployment-example-deployer"))
	workstation := v.str(t, "imports.components.constants.WORKSTATION_ADMIN_INSTANCE_ROLE_NAME")
	require.Equal(t, "arn:aws:iam::"+account+":role/"+workstation, v.str(t, "principals.role/example-deployment-workstation-admin-instance-role"))
	// The RDS service-linked role the component names itself.
	require.Equal(t, "arn:aws:iam::"+account+":role/aws-service-role/rds.amazonaws.com/AWSServiceRoleForRDS",
		v.str(t, "principals.role/aws-service-role/rds.amazonaws.com/AWSServiceRoleForRDS"))
	require.Equal(t, "arn:aws:sts::"+account+":assumed-role/AWSServiceRoleForRDS/*", v.str(t, "principals.assumed-role/AWSServiceRoleForRDS/*"))
	require.Equal(t, v.str(t, "config.sharedVpcCidr"), v.str(t, "refs.get_literal.vpc_cidr"))

	tag := v.get(t, "literals.broker.accessTag").(map[string]any)
	require.Equal(t, v.str(t, "imports.components.constants.AGENT_SECRETS_ACCESS_TAG_KEY"), tag["key"])
	logins := map[string]string{}
	for k, s := range v.get(t, "literals.broker.serviceLogins").(map[string]any) {
		logins[k] = s.(string)
	}
	require.Contains(t, logins, v.str(t, "imports.components.identity.model_access.LEGION_STAGE4A_LOGIN_SUBJECT"))
	namespaces := v.strs(t, "literals.broker.metricNamespaces")
	protect := v.str(t, "config.protectBrokerRoles") == "true"
	require.True(t, protect)
	var keyUsers []string
	if v.str(t, "config.manageAgentSecretsUserAccess") == "true" {
		keyUsers = []string{
			v.str(t, "principals.role/aws-reserved/sso.amazonaws.com/*AWSReservedSSO_User_????????????????"),
			v.str(t, "principals.assumed-role/AWSReservedSSO_User_????????????????/*"),
		}
	}
	priority := 0
	for _, c := range v.str(t, "config.agentSecretsListenerRulePriority") {
		priority = priority*10 + int(c-'0')
	}
	deletionProtection := true
	args := &envoyaws.SecretsBrokerArgs{
		Image:                  v.str(t, "imports.components.envoy.image.LEGION_BROKER_IMAGE"),
		NamePrefix:             env + "-",
		IamPath:                "/agent-secrets/",
		SecretsPrefix:          env + "/agent-secrets/",
		BaseTags:               map[string]string{"project": v.str(t, "literals.tags.project"), "managed-by": "pulumi", "env": env},
		Environment:            env,
		MetricNamespace:        namespaces[0],
		BackupMetricNamespace:  namespaces[1],
		DeletionProtection:     &deletionProtection,
		Disposable:             v.str(t, "config.ephemeral") == "true",
		PermissionsBoundaryArn: pulumi.String(boundary),
		ScheduleRoleBoundary:   &protect,
		RetainRolesOnDelete:    protect,
		Administrators: []string{
			v.str(t, "principals.role/example-deployment-example-deployer"),
			v.str(t, "principals.assumed-role/example-deployment-example-deployer/*"),
			v.str(t, "principals.role/aws-reserved/sso.amazonaws.com/*AWSReservedSSO_AdministratorAccess_*"),
			v.str(t, "principals.assumed-role/AWSReservedSSO_AdministratorAccess_*/*"),
		},
		MetadataReaders: []string{
			v.str(t, "principals.role/example-deployment-workstation-admin-instance-role"),
			v.str(t, "principals.assumed-role/example-deployment-workstation-admin-instance-role/*"),
		},
		KmsMetadataReadsSid: v.str(t, "literals.broker.kmsMetadataReadsSid"),
		KeyUserRoleArns:     keyUsers,
		KeyUserAccessTag:    &envoyaws.SecretsBrokerAccessTagArgs{Key: tag["key"].(string), Value: tag["value"].(string)},
		VpcId:               pulumi.String(v.str(t, "refs.get.vpc_id")),
		SubnetIds:           pulumi.ToStringArray(v.strs(t, "refs.get_list.private_subnet_ids")),
		VpcCidr:             pulumi.String(v.str(t, "refs.get_literal.vpc_cidr")),
		Peers: []envoyaws.DispatchPeerArgs{{
			Key: "envoy-listener", SecurityGroupId: pulumi.String(v.str(t, "refs.get.envoy_listener_sg_id")), Port: 9020,
			IngressLogicalName: "envoy-listener-ingress-agent-secrets",
		}},
		ClusterArn:                        pulumi.String(v.str(t, "refs.get.ecs_cluster_arn")),
		BootstrapSql:                      v.str(t, "literals.broker.bootstrapSql"),
		DatabaseClientImage:               "postgres:17.11-alpine",
		CertificateArn:                    pulumi.String(v.get(t, "kept.agent-secrets-broker-certificate").(map[string]any)["arn"].(string)),
		Hostname:                          v.str(t, "config.agentSecretsHostname"),
		RulePriority:                      priority,
		AlbSecurityGroupDescription:       v.str(t, "literals.broker.albSecurityGroupDescription"),
		TaskSecurityGroupDescription:      v.str(t, "literals.broker.taskSecurityGroupDescription"),
		DatabaseSecurityGroupDescription:  v.str(t, "literals.broker.databaseSecurityGroupDescription"),
		BackupScheduleBoundaryDescription: v.str(t, "literals.broker.backupScheduleBoundaryDescription"),
		// The deployment's store is under the AWS-managed aws/rds key, and a key change replaces it.
		DatabaseStorageAwsManagedKey: true,
		AccessLogs: &envoyaws.SecretsBrokerAccessLogsArgs{
			Bucket: pulumi.String(v.str(t, "refs.get_stack_output.lakehouse_lake_bucket")),
			Prefix: v.str(t, "imports.components.storage.shared.ALB_ACCESS_LOGS_PREFIX"),
		},
		PrivateDns: &envoyaws.SecretsBrokerPrivateDnsArgs{NamespaceId: pulumi.String(v.str(t, "refs.get.internal_dns_namespace_id"))},
		ApiAccounts: map[string]string{"dispatch": "system:serviceaccount:" +
			v.str(t, "imports.components.identity.model_access.LEGION_SYSTEM_NAMESPACE") + ":" +
			v.str(t, "imports.components.identity.model_access.DISPATCH_BROKER_CALLER_SERVICE_ACCOUNT")},
		Services:              map[string]string{"legion-daemon": v.str(t, "imports.components.identity.model_access.LEGION_WORKER_SUBJECT")},
		ServiceLogins:         logins,
		EksOidcIssuerUrl:      pulumi.String(v.str(t, "refs.get.platform_eks_oidc_provider_url")),
		MachineLoginUrl:       "https://" + v.str(t, "config.hostname") + "/credentials/machine",
		SignInClientId:        v.str(t, "config.agentSecretsSignInClientId"),
		SignInClientSecretArn: pulumi.String(v.str(t, "externalSecrets.example/dispatch/agent-secrets-signin-client-secret")),
		SignInDomain:          v.str(t, "literals.broker.signinDomain"),
		AlarmTopicArn:         pulumi.String(v.str(t, "refs.get_stack_output.eng_alerts_topic_arn")),
	}
	return args, v
}

// newBrokerMocks answer by the rules the oracle was rendered with: the Dispatch mocks' rules, plus
// a load balancer's arnSuffix app/<name>/test, dnsName <name>.elb.test and zoneId ZALB, an
// auto-named resource's name its logical name, and the Aurora cluster's endpoint, resource id and
// managed master secret.
func newBrokerMocks(t *testing.T) *pulumitest.Mocks {
	m := newDispatchMocks(t, brokerValues)
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		if _, ok := args.Inputs["name"]; !ok {
			out["name"] = resource.NewProperty(args.Name)
		}
		switch args.TypeToken {
		case "aws:lb/loadBalancer:LoadBalancer":
			out["arnSuffix"] = resource.NewProperty("app/" + args.Name + "/test")
			out["dnsName"] = resource.NewProperty(args.Name + ".elb.test")
			out["zoneId"] = resource.NewProperty("ZALB")
		case "aws:rds/cluster:Cluster":
			out["endpoint"] = resource.NewProperty(args.Name + ".cluster-test." + oracleRegion + ".rds.amazonaws.com")
			out["clusterResourceId"] = resource.NewProperty("cluster-" + args.Name)
			out["masterUserSecrets"] = resource.NewProperty([]resource.PropertyValue{resource.NewObjectProperty(resource.PropertyMap{
				"secretArn": resource.NewProperty("arn:aws:secretsmanager:" + oracleRegion + ":" + oracleAccount + ":secret:rds!cluster-" + args.Name + "-AbCdEf"),
			})})
		}
		return id, out
	}
	call := m.CallResult
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		out, err := call(args)
		if args.Token == "aws:index/getCallerIdentity:getCallerIdentity" {
			out["arn"] = resource.NewProperty("arn:aws:sts::" + oracleAccount + ":assumed-role/example-applier/session")
		}
		return out, err
	}
	return m
}

func runBroker(t *testing.T, m *pulumitest.Mocks, args *envoyaws.SecretsBrokerArgs) error {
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
		_, err = envoyaws.NewSecretsBroker(ctx, "agent-secrets", args, pulumi.Providers(awsp, cmd))
		return err
	})
}

func brokerChildren(t *testing.T, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	urn := "urn:pulumi:s::p::" + secretsBrokerType + "::agent-secrets"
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

// The component given the inputs the deployment's broker stack sets registers exactly what that
// stack registers today: every child, its inputs and its options.
func TestSecretsBrokerReproducesTheOracle(t *testing.T) {
	want := readOracle(t, "oracle/secrets-broker.registrations.json")
	m := newBrokerMocks(t)
	args, values := brokerArgsFromValues(t)
	args.Adopt = true
	require.NoError(t, runBroker(t, m, args))
	children := brokerChildren(t, m)
	requireRegistrationsEqual(t, want, children)
	protected := []string{}
	for name, r := range children {
		if r.RPC.GetProtect() {
			protected = append(protected, name)
		}
	}
	sort.Strings(protected)
	require.Equal(t, values.strs(t, "hooks.protectedNames"), protected, "the protected children")
	values.requireAllUsed(t)
}

// Through the plugin's Construct, with every Input from another resource and, under preview,
// unknown, the component registers the oracle's children.
func TestSecretsBrokerConstructTakesEveryInputFromAnotherResource(t *testing.T) {
	want := readOracle(t, "oracle/secrets-broker.registrations.json")
	for _, row := range []struct {
		name   string
		dryRun bool
		value  func(string) property.Value
	}{{"known", false, fromUpstream}, {"unknown under preview", true, unknownFromUpstream}} {
		t.Run(row.name, func(t *testing.T) {
			args, _ := brokerArgsFromValues(t)
			m := newBrokerMocks(t)
			m.Preview = row.dryRun
			_, err := pulumitest.Construct(t, m, secretsBrokerType, "agent-secrets", inputs(t, *args, row.value), row.dryRun,
				map[tokens.Package]p.ProviderReference{
					"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
					"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
				})
			require.NoError(t, err)
			got := []string{}
			for _, r := range m.Registrations() {
				if r.RPC != nil && strings.HasSuffix(r.RPC.GetParent(), "::agent-secrets") {
					got = append(got, r.Name)
				}
			}
			names := []string{}
			for n := range want {
				names = append(names, n)
			}
			require.ElementsMatch(t, names, got)
		})
	}
}
