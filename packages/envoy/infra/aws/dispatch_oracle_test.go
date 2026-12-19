package aws_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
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
	dispatchType = "envoy-infra:aws:Dispatch"
	// The account and region the oracle's mocks answer with.
	oracleAccount = "000000000000"
	oracleRegion  = "us-west-2"
	// secretSig marks a secret in the oracle's inputs, as Pulumi's wire format writes one.
	secretSig = "4dabf18193072939515e22adb298388d"
)

// oracleRegistration is one child the oracle records: its type, its inputs as the mock monitor
// received them, and the options the oracle records.
type oracleRegistration struct {
	Type                string             `json:"type"`
	Inputs              map[string]any     `json:"inputs"`
	Protect             *bool              `json:"protect"`
	RetainOnDelete      bool               `json:"retainOnDelete"`
	DeleteBeforeReplace bool               `json:"deleteBeforeReplace"`
	IgnoreChanges       []string           `json:"ignoreChanges"`
	ReplaceOnChanges    []string           `json:"replaceOnChanges"`
	CustomTimeouts      map[string]*string `json:"customTimeouts"`
	DependsOn           []string           `json:"dependsOn"`
	// secrets are the paths of the inputs the oracle wrote as secrets.
	secrets []string
}

// readOracle reads a registrations file under testdata.
func readOracle(t *testing.T, path string) map[string]oracleRegistration {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", path))
	require.NoError(t, err)
	var out map[string]oracleRegistration
	require.NoError(t, json.Unmarshal(data, &out))
	for name, r := range out {
		r.secrets = oracleSecretPaths("inputs", r.Inputs, nil)
		r.Inputs = unwrapOracleSecrets(r.Inputs).(map[string]any)
		out[name] = r
	}
	return out
}

// oracleSecretPaths appends the path of each value under path the oracle wrote as a secret.
func oracleSecretPaths(path string, v any, out []string) []string {
	switch v := v.(type) {
	case map[string]any:
		if _, ok := v[secretSig]; ok {
			return append(out, path)
		}
		for k, e := range v {
			out = oracleSecretPaths(path+"."+k, e, out)
		}
	case []any:
		for i, e := range v {
			out = oracleSecretPaths(fmt.Sprintf("%s[%d]", path, i), e, out)
		}
	}
	return out
}

// secretPaths appends the path of each value under path the component registered as a secret.
func secretPaths(path string, v resource.PropertyValue, out []string) []string {
	switch {
	case v.IsSecret():
		return append(out, path)
	case v.IsArray():
		for i, e := range v.ArrayValue() {
			out = secretPaths(fmt.Sprintf("%s[%d]", path, i), e, out)
		}
	case v.IsObject():
		for k, e := range v.ObjectValue() {
			out = secretPaths(path+"."+string(k), e, out)
		}
	}
	return out
}

// unwrapOracleSecrets replaces each secret the oracle wrote in Pulumi's wire format with its value.
func unwrapOracleSecrets(v any) any {
	switch v := v.(type) {
	case map[string]any:
		if _, ok := v[secretSig]; ok {
			return unwrapOracleSecrets(v["value"])
		}
		out := map[string]any{}
		for k, e := range v {
			out[k] = unwrapOracleSecrets(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = unwrapOracleSecrets(e)
		}
		return out
	}
	return v
}

// oracleValues are the values the oracle was rendered from, each read through get, so a test can
// require that every one reached an input.
type oracleValues struct {
	values map[string]any
	used   map[string]bool
}

func readOracleValues(t *testing.T, path string) *oracleValues {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", path))
	require.NoError(t, err)
	v := &oracleValues{used: map[string]bool{}}
	require.NoError(t, json.Unmarshal(data, &v.values))
	return v
}

func (v *oracleValues) get(t *testing.T, key string) any {
	t.Helper()
	value, ok := v.values[key]
	require.True(t, ok, "the oracle's values have no %s", key)
	v.used[key] = true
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

// requireAllUsed fails on a value no input took: a value with no input is a gap in the inputs.
func (v *oracleValues) requireAllUsed(t *testing.T) {
	t.Helper()
	var unused []string
	for k := range v.values {
		if !v.used[k] {
			unused = append(unused, k)
		}
	}
	sort.Strings(unused)
	require.Empty(t, unused, "values no input of the component takes")
}

// keptSecretPolicies are the resource policies the deployment keeps on the secrets it passes by
// ARN; the program builds them before the component and hands them in.
var keptSecretPolicies = []string{
	"dispatch-agent-token-policy", "dispatch-app-pem-policy", "dispatch-signing-key-policy", "dispatch-signin-client-secret-policy",
}

// dispatchOracleCase is the oracle's component, built: its inputs and the values they came from.
type dispatchOracleCase struct {
	args   *envoyaws.DispatchArgs
	values *oracleValues
}

// dispatchArgsFromValues maps each value the oracle was rendered from to the component's input that
// takes it. SecretPolicies is filled in by the program the case runs in.
func dispatchArgsFromValues(t *testing.T, path string) dispatchOracleCase {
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
		DatabaseClientImage:     "postgres:16.11-alpine",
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
	args.SubnetIds = pulumi.ToStringArray(v.strs(t, "refs.get_list.private_subnet_ids"))
	return dispatchOracleCase{args: args, values: v}
}

// newDispatchMocks answers each resource's outputs by the rule the deployment's own mocks use, so
// an input computed from an output agrees with the oracle's: a resource's id is <name>_id; its
// outputs are its inputs, plus an arn of arn:aws:test::<name> where it has none; a role's arn is
// built from its path and name, a task definition's carries revision 7, a target group's arn
// suffix is targetgroup/<name>/test, a key's id is the key's own, an auto-named resource's name is
// its logical name, and a random password is the oracle's.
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

// runDispatch builds the four policies the deployment keeps on the secrets it passes, and the
// component named dispatch after them, with an aws, a command and a random provider.
func runDispatch(t *testing.T, m *pulumitest.Mocks, args *envoyaws.DispatchArgs, kept bool) error {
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
		_, err = envoyaws.NewDispatch(ctx, "dispatch", args, pulumi.Providers(awsp, cmd, rnd))
		return err
	})
}

// componentChildren are the registrations whose parent is the component named dispatch.
func componentChildren(t *testing.T, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	urn := "urn:pulumi:s::p::" + dispatchType + "::dispatch"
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

// plainValue is v as JSON decodes it, secrets unwrapped: the form the oracle's inputs are in.
func plainValue(t *testing.T, where string, v resource.PropertyValue) any {
	t.Helper()
	switch {
	case v.IsSecret():
		return plainValue(t, where, v.SecretValue().Element)
	case v.IsComputed() || v.IsOutput():
		t.Fatalf("%s is unknown", where)
	case v.IsNull():
		return nil
	case v.IsBool():
		return v.BoolValue()
	case v.IsNumber():
		return v.NumberValue()
	case v.IsString():
		return v.StringValue()
	case v.IsArray():
		out := []any{}
		for i, e := range v.ArrayValue() {
			out = append(out, plainValue(t, fmt.Sprintf("%s[%d]", where, i), e))
		}
		return out
	case v.IsObject():
		out := map[string]any{}
		for k, e := range v.ObjectValue() {
			out[string(k)] = plainValue(t, where+"."+string(k), e)
		}
		return out
	}
	t.Fatalf("%s has a value of kind %s", where, v.TypeString())
	return nil
}

// explicitDependencies are the logical names of the resources r depends on that no input carried.
func explicitDependencies(r pulumitest.Registration) []string {
	carried := map[string]bool{}
	for _, deps := range r.RPC.GetPropertyDependencies() {
		for _, urn := range deps.GetUrns() {
			carried[urn] = true
		}
	}
	names := []string{}
	for _, urn := range r.RPC.GetDependencies() {
		if !carried[urn] {
			names = append(names, urn[strings.LastIndex(urn, "::")+2:])
		}
	}
	sort.Strings(names)
	return slices.Compact(names)
}

// firstDifference names the first key path at which got and want differ, "" when they agree.
func firstDifference(path string, got, want any) string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return path
		}
		keys := map[string]bool{}
		for k := range w {
			keys[k] = true
		}
		for k := range g {
			keys[k] = true
		}
		sorted := []string{}
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			if d := firstDifference(path+"."+k, g[k], w[k]); d != "" {
				return d
			}
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return path
		}
		for i := range w {
			if d := firstDifference(fmt.Sprintf("%s[%d]", path, i), g[i], w[i]); d != "" {
				return d
			}
		}
		return ""
	case string:
		g, ok := got.(string)
		if !ok {
			return path
		}
		if g == w {
			return ""
		}
		var gj, wj any
		if json.Unmarshal([]byte(g), &gj) == nil && json.Unmarshal([]byte(w), &wj) == nil {
			if d := firstDifference(path+"<json>", gj, wj); d != "" {
				return d
			}
		}
		return path
	}
	// A scalar: the same JSON type (bool, number or null) and the same value.
	if reflect.TypeOf(got) != reflect.TypeOf(want) || got != want {
		return path
	}
	return ""
}

// requireRegistrationsEqual compares the sets of logical names, then each child's type, inputs and
// the options the oracle records, naming the child and the first differing key.
func requireRegistrationsEqual(t *testing.T, want map[string]oracleRegistration, got map[string]pulumitest.Registration) {
	t.Helper()
	wantNames, gotNames := []string{}, []string{}
	for n := range want {
		wantNames = append(wantNames, n)
	}
	for n := range got {
		gotNames = append(gotNames, n)
	}
	sort.Strings(wantNames)
	sort.Strings(gotNames)
	require.Equal(t, wantNames, gotNames, "the children's logical names")
	for _, name := range wantNames {
		w, g := want[name], got[name]
		require.Equal(t, w.Type, g.Type, "%s's type", name)
		inputs := plainValue(t, name, resource.NewObjectProperty(g.Inputs)).(map[string]any)
		if d := firstDifference("inputs", inputs, w.Inputs); d != "" {
			gotJSON, _ := json.Marshal(inputs)
			wantJSON, _ := json.Marshal(w.Inputs)
			t.Errorf("%s differs at %s\n got: %s\nwant: %s", name, d, gotJSON, wantJSON)
			continue
		}
		require.ElementsMatch(t, w.secrets, secretPaths("inputs", resource.NewObjectProperty(g.Inputs), nil), "%s's secret inputs", name)
		rpc := g.RPC
		require.Equal(t, w.Protect != nil && *w.Protect, rpc.GetProtect(), "%s's protect", name)
		require.Equal(t, w.RetainOnDelete, rpc.GetRetainOnDelete(), "%s's retainOnDelete", name)
		require.Equal(t, w.DeleteBeforeReplace, rpc.GetDeleteBeforeReplace(), "%s's deleteBeforeReplace", name)
		require.ElementsMatch(t, w.IgnoreChanges, rpc.GetIgnoreChanges(), "%s's ignoreChanges", name)
		require.ElementsMatch(t, w.ReplaceOnChanges, rpc.GetReplaceOnChanges(), "%s's replaceOnChanges", name)
		timeouts := map[string]*string{}
		if ct := rpc.GetCustomTimeouts(); ct != nil {
			for k, v := range map[string]string{"create": ct.GetCreate(), "update": ct.GetUpdate(), "delete": ct.GetDelete()} {
				if v != "" {
					timeouts[k] = &v
				}
			}
		}
		wantTimeouts := map[string]*string{}
		for k, v := range w.CustomTimeouts {
			if v != nil {
				wantTimeouts[k] = v
			}
		}
		require.Equal(t, fmt.Sprint(derefAll(wantTimeouts)), fmt.Sprint(derefAll(timeouts)), "%s's customTimeouts", name)
		require.Equal(t, w.DependsOn, explicitDependencies(g), "%s's dependsOn", name)
	}
}

func derefAll(m map[string]*string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = *v
	}
	return out
}

// censusChildren are the deployment's pre-deploy census, which the oracle records and the component
// does not register: a move's preview deletes them (README, "Moving an existing deployment onto it").
var censusChildren = []string{"dispatch-census", "dispatch-census-log-group", "dispatch-census-task"}

// componentOracle is the oracle without the deployment's census: its three children, and the
// census in each child's dependsOn.
func componentOracle(t *testing.T) map[string]oracleRegistration {
	t.Helper()
	want := readOracle(t, "oracle/dispatch.registrations.json")
	for _, name := range censusChildren {
		require.Contains(t, want, name, "the oracle records the deployment's %s", name)
		delete(want, name)
	}
	for name, r := range want {
		r.DependsOn = slices.DeleteFunc(r.DependsOn, func(d string) bool { return slices.Contains(censusChildren, d) })
		want[name] = r
	}
	return want
}

// The component given the inputs the deployment's Dispatch stack sets registers what that stack
// registers today, every child with its inputs and its options, apart from what the component
// changes on purpose and the README's "Moving an existing deployment onto it" names: the bootstrap
// task's command, the bootstrap's triggers, <name>-roll-on-new-login, the two JSON log filters
// (<name>-stream-subject-dropped-json-filter, <name>-nested-pool-acquire-json-filter), and the
// census the component deletes (censusChildren).
func TestDispatchReproducesTheOracle(t *testing.T) {
	want := componentOracle(t)
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	c := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	c.args.Adopt = true
	require.NoError(t, runDispatch(t, m, c.args, true))
	children := componentChildren(t, m)
	requireRegistrationsEqual(t, want, children)
	protected := []string{}
	for name, r := range children {
		if r.RPC.GetProtect() {
			protected = append(protected, name)
		}
	}
	sort.Strings(protected)
	require.Equal(t, c.values.strs(t, "hooks.protectedNames"), protected, "the protected children")
	c.values.requireAllUsed(t)
}

// Through the plugin's Construct, as a consumer's program sends it, with every Input field from
// another resource and, under preview, unknown, the component registers the oracle's children.
func TestDispatchConstructTakesEveryInputFromAnotherResource(t *testing.T) {
	want := componentOracle(t)
	for _, row := range []struct {
		name   string
		dryRun bool
		value  func(string) property.Value
	}{{"known", false, fromUpstream}, {"unknown under preview", true, unknownFromUpstream}} {
		t.Run(row.name, func(t *testing.T) {
			c := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
			m := newDispatchMocks(t, "oracle/dispatch.values.json")
			m.Preview = row.dryRun
			_, err := pulumitest.Construct(t, m, dispatchType, "dispatch", inputs(t, *c.args, row.value), row.dryRun,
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
			names := []string{}
			for n := range want {
				names = append(names, n)
			}
			require.ElementsMatch(t, names, got)
		})
	}
}
