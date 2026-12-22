package aws_test

import (
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// constructDispatch constructs aws:Dispatch named name from args through the plugin's Construct,
// with an aws, a command and a random provider.
func constructDispatch(t *testing.T, name string, args *envoyaws.DispatchArgs) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := defaultDispatchMocks(t)
	resp, err := pulumitest.Construct(t, m, dispatchType, name, inputs(t, *args, fromUpstream), false,
		map[tokens.Package]p.ProviderReference{
			"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
			"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
			"random":  {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
		})
	return m, resp, err
}

// seedDispatchArgs are listenerDispatchArgs with every optional object input set: a database
// server, a peer and a GitHub App, so each nested input reaches a child.
func seedDispatchArgs() *envoyaws.DispatchArgs {
	args := listenerDispatchArgs()
	args.ExistingDatabaseServer = &envoyaws.DispatchDatabaseServerArgs{
		Endpoint: pulumi.String("db.internal.example"), MasterSecretArn: pulumi.String(secretArn + "-master"),
		MasterUsername: "example_admin", SecurityGroupId: pulumi.String("sg-db"),
		ConnectRoles: pulumi.ToStringArray([]string{"example_reader"}),
	}
	args.Peers = []envoyaws.DispatchPeerArgs{{Key: "nats", SecurityGroupId: pulumi.String("sg-nats"), Port: 4222}}
	args.GithubAppPemSecretArn, args.GithubAppClientId = pulumi.String(secretArn+"-app-pem"), "Iv23liExample0000000"
	return args
}

// dispatchSeedRows is one row per string input of aws:Dispatch, nested inputs by their path.
func dispatchSeedRows() []seedRow[envoyaws.DispatchArgs] {
	type A = envoyaws.DispatchArgs
	str := func(input string, set func(a *A, v string), seed, clean string) seedRow[A] {
		return seedRow[A]{input: input, set: func(a *A, s bool) string { v := pick(s, seed, clean); set(a, v); return v }}
	}
	tailnet := func(a *A) *envoyaws.DispatchTailnetArgs { *a = *minimalDispatchArgs(); return a.Tailnet }
	digest := "@sha256:" + strings.Repeat("1", 64)
	return []seedRow[A]{
		str("image", func(a *A, v string) { a.Image = v }, "example.registry/"+lowerSeed+digest, "example.registry/other"+digest),
		str("webDist", func(a *A, v string) { a.WebDist = v }, "/srv/"+testSeed, "/srv/other-web"),
		str("natsUrl", func(a *A, v string) { a.NatsUrl = pulumi.String(v) }, "nats://"+splitSeed(".")+".internal.example:4222", "nats://other.internal.example:4222"),
		str("envoyUrl", func(a *A, v string) { a.EnvoyUrl = pulumi.String(v) }, "http://"+lowerSeed+".internal.example:9020", "http://other.internal.example:9020"),
		str("envoyApiTokenSecretArn", func(a *A, v string) { a.EnvoyApiTokenSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-token"),
		str("eventStore.url", func(a *A, v string) { eventStoreOf(a).Url = pulumi.String(v) }, "http://"+lowerSeed+".internal.example:8123", "http://other-store.internal.example:8123"),
		str("eventStore.schemaUser", func(a *A, v string) { eventStoreOf(a).SchemaUser = pulumi.String(v) }, lowerSeed, "other_schema"),
		str("eventStore.schemaPasswordSecretArn", func(a *A, v string) { eventStoreOf(a).SchemaPasswordSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-schema-password"),
		str("namePrefix", func(a *A, v string) { a.NamePrefix = v }, lowerSeed+"-", "other-"),
		str("secretNamePrefix", func(a *A, v string) { a.SecretNamePrefix = v }, testSeed+"/", "other/dispatch/"),
		str("iamPath", func(a *A, v string) { a.IamPath = v }, "/"+lowerSeed+"/", "/other/"),
		str("baseTags[team]", func(a *A, v string) { a.BaseTags = map[string]string{"team": v} }, testSeed, "other-team"),
		str("backupLogicalNamePrefix", func(a *A, v string) { a.BackupLogicalNamePrefix = v }, "backup-"+lowerSeed, "other-backup"),
		str("backupBucketName", func(a *A, v string) { a.BackupBucketName = v }, "backups-"+lowerSeed, "other-backups"),
		str("metricNamespace", func(a *A, v string) { a.MetricNamespace = v }, "Dispatch/"+testSeed, "Dispatch/other"),
		str("backupMetricNamespace", func(a *A, v string) { a.BackupMetricNamespace = v }, "Dispatch/"+testSeed, "Dispatch/other-backup"),
		str("environment", func(a *A, v string) { a.Environment = v }, lowerSeed, "other-environment"),
		str("permissionsBoundaryArn", func(a *A, v string) { a.PermissionsBoundaryArn = pulumi.String(v) }, exampleBoundary+"-"+testSeed, exampleBoundary+"-other"),
		str("secretDeployers[0]", func(a *A, v string) { a.SecretDeployers = []string{v} }, "arn:aws:iam::000000000000:role/"+testSeed, "arn:aws:iam::000000000000:role/other-deployer"),
		// With a deployer, which administrators need (TestDispatchRefusals).
		str("secretAdministrators[0]", func(a *A, v string) {
			a.SecretDeployers, a.SecretAdministrators = []string{"arn:aws:iam::000000000000:role/other-deployer"}, []string{v}
		}, "arn:aws:iam::000000000000:role/"+lowerSeed, "arn:aws:iam::000000000000:role/other-admin"),
		{input: "secretPolicies[0]", orders: true, set: func(a *A, s bool) string {
			v := pick(s, testSeed, "example-policy")
			a.SecretPolicies = pulumi.ToStringArray([]string{v})
			return v
		}},
		str("vpcId", func(a *A, v string) { a.VpcId = pulumi.String(v) }, "vpc-"+lowerSeed, "vpc-other"),
		str("subnetIds[1]", func(a *A, v string) { a.SubnetIds = pulumi.ToStringArray([]string{"subnet-a", v}) }, "subnet-"+lowerSeed, "subnet-other"),
		str("peers[0].key", func(a *A, v string) { a.Peers[0].Key = v }, lowerSeed, "other-peer"),
		str("peers[0].securityGroupId", func(a *A, v string) { a.Peers[0].SecurityGroupId = pulumi.String(v) }, "sg-"+lowerSeed, "sg-other"),
		str("peers[0].ingressLogicalName", func(a *A, v string) { a.Peers[0].IngressLogicalName = v }, "ingress-"+lowerSeed, "other-ingress"),
		str("clusterArn", func(a *A, v string) { a.ClusterArn = pulumi.String(v) }, "example-cluster-"+testSeed, "example-cluster-other"),
		str("existingDatabaseServer.endpoint", func(a *A, v string) { a.ExistingDatabaseServer.Endpoint = pulumi.String(v) }, splitSeed(".")+".internal.example", "other-db.internal.example"),
		str("existingDatabaseServer.masterSecretArn", func(a *A, v string) { a.ExistingDatabaseServer.MasterSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-master"),
		str("existingDatabaseServer.securityGroupId", func(a *A, v string) { a.ExistingDatabaseServer.SecurityGroupId = pulumi.String(v) }, "sg-"+lowerSeed, "sg-other-db"),
		str("existingDatabaseServer.connectRoles[0]", func(a *A, v string) {
			a.ExistingDatabaseServer.ConnectRoles = pulumi.ToStringArray([]string{v})
		}, lowerSeed, "other_reader"),
		str("databaseName", func(a *A, v string) { a.DatabaseName = v }, lowerSeed, "other_dispatch"),
		str("databaseUser", func(a *A, v string) { a.DatabaseUser = v }, lowerSeed, "other_user"),
		str("databaseTls", func(a *A, v string) { a.DatabaseTls = v }, testSeed, "require"),
		str("databaseMasterSecretProtection", func(a *A, v string) {
			a.ExistingDatabaseServer = nil
			a.DatabaseMasterSecretProtection = v
		}, testSeed, "policy"),
		str("databaseClientImage", func(a *A, v string) { a.DatabaseClientImage = v }, "example.registry/"+lowerSeed+":16", "example.registry/other:16"),
		str("listener.listenerArn", func(a *A, v string) { a.Listener.ListenerArn = pulumi.String(v) },
			"arn:aws:elasticloadbalancing:us-west-2:000000000000:listener/"+testSeed, "arn:aws:elasticloadbalancing:us-west-2:000000000000:listener/other"),
		str("listener.loadBalancerArnSuffix", func(a *A, v string) { a.Listener.LoadBalancerArnSuffix = pulumi.String(v) }, "app/"+lowerSeed+"/1", "app/other/1"),
		str("listener.loadBalancerDnsName", func(a *A, v string) { a.Listener.LoadBalancerDnsName = pulumi.String(v) }, lowerSeed+".elb.internal.example", "other.elb.internal.example"),
		str("listener.loadBalancerSecurityGroupId", func(a *A, v string) { a.Listener.LoadBalancerSecurityGroupId = pulumi.String(v) }, "sg-"+lowerSeed, "sg-other-alb"),
		str("listener.hostname", func(a *A, v string) { a.Listener.Hostname = v }, splitSeed(".")+".internal.example", "other.internal.example"),
		str("tailnet.image", func(a *A, v string) { tailnet(a).Image = v }, "example.registry/"+lowerSeed+digest, "example.registry/other-tailscale"+digest),
		str("tailnet.clientSecretArn", func(a *A, v string) { tailnet(a).ClientSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-tailnet"),
		str("tailnet.tags[0]", func(a *A, v string) { tailnet(a).Tags = []string{v} }, "tag:"+lowerSeed, "tag:other"),
		str("tailnet.hostname", func(a *A, v string) {
			tn := tailnet(a)
			tn.Hostname, tn.DnsName = v, v+".example-tailnet.ts.net"
		}, lowerSeed, "other-dispatch"),
		str("tailnet.dnsName", func(a *A, v string) { tailnet(a).DnsName = v }, "dispatch.example-tailnet.ts.net/"+lowerSeed, "dispatch.example-tailnet.ts.net"),
		str("privateDns.namespaceId", func(a *A, v string) { a.PrivateDns.NamespaceId = pulumi.String(v) }, "ns-"+lowerSeed, "ns-other"),
		str("privateDns.serviceLogicalName", func(a *A, v string) { a.PrivateDns.ServiceLogicalName = v }, "cloudmap-"+lowerSeed, "other-cloudmap"),
		str("agentTokenSecretArn", func(a *A, v string) { a.AgentTokenSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-agent-token"),
		str("signingKeySecretArn", func(a *A, v string) { a.SigningKeySecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-signing-key"),
		str("githubAppPemSecretArn", func(a *A, v string) { a.GithubAppPemSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-app-pem"),
		str("githubAppClientId", func(a *A, v string) { a.GithubAppClientId = v }, testSeed, "Iv23liOther000000000"),
		str("signInClientSecretArn", func(a *A, v string) { a.SignInClientSecretArn = pulumi.String(v) }, secretArn+testSeed, secretArn+"-other-signin"),
		str("signIn.userPoolId", func(a *A, v string) { a.SignIn.UserPoolId = pulumi.String(v) }, "us-west-2_"+testSeed, "us-west-2_other"),
		str("signIn.identityProviderName", func(a *A, v string) { a.SignIn.IdentityProviderName = pulumi.String(v) }, lowerSeed, "OtherProvider"),
		str("signIn.issuer", func(a *A, v string) { a.SignIn.Issuer = pulumi.String(v) }, "https://"+lowerSeed+".internal.example", "https://other-issuer.internal.example"),
		str("signIn.group", func(a *A, v string) { a.SignIn.Group = v }, testSeed, "other-group"),
		str("signIn.clientName", func(a *A, v string) { a.SignIn.ClientName = v }, "client-"+lowerSeed, "other-client"),
		str("broker.url", func(a *A, v string) { a.Broker.Url = v }, "https://"+splitSeed(".")+".internal.example", "https://other-broker.internal.example"),
		str("broker.namespace", func(a *A, v string) { a.Broker.Namespace = v }, lowerSeed, "other-namespace"),
		str("broker.serviceAccount", func(a *A, v string) { a.Broker.ServiceAccount = v }, lowerSeed, "other-account"),
		str("broker.audience", func(a *A, v string) { a.Broker.Audience = v }, testSeed, "other-audience"),
		str("broker.eksClusterName", func(a *A, v string) { a.Broker.EksClusterName = pulumi.String(v) }, lowerSeed, "other-eks"),
		str("broker.eksClusterEndpoint", func(a *A, v string) { a.Broker.EksClusterEndpoint = pulumi.String(v) }, "https://"+lowerSeed+".internal.example", "https://other-eks.internal.example"),
		str("broker.eksClusterCaData", func(a *A, v string) { a.Broker.EksClusterCaData = pulumi.String(v) }, testSeed, "other-ca-data"),
		str("alarmTopicArn", func(a *A, v string) { a.AlarmTopicArn = pulumi.String(v) }, alarmTopicArn+"-"+testSeed, alarmTopicArn+"-other"),
		{input: "alarmTopicEncryption", selects: true, set: func(a *A, s bool) string {
			a.AlarmTopicEncryption = pick(s, testSeed, "none")
			return a.AlarmTopicEncryption
		}},
		str("backupSchedule", func(a *A, v string) { a.BackupSchedule = v }, "cron("+testSeed+")", "cron(0 1 * * ? *)"),
		str("taskSecurityGroupDescription", func(a *A, v string) { a.TaskSecurityGroupDescription = v }, "tasks "+testSeed, "other task group text"),
		str("backupScheduleBoundaryDescription", func(a *A, v string) { a.BackupScheduleBoundaryDescription = v }, "boundary "+testSeed, "other boundary text"),
	}
}

// A seed in any of Dispatch's string inputs, nested inputs included, or in its name, is refused
// naming the input by its path, with nothing carrying it; each row's clean value constructs.
func TestDispatchRefusesASeedInAnyInput(t *testing.T) {
	const name = "dispatch"
	for _, row := range dispatchSeedRows() {
		t.Run(row.input, func(t *testing.T) {
			t.Parallel()
			args := seedDispatchArgs()
			row.set(args, true)
			m, resp, err := constructDispatch(t, name, args)
			require.ErrorContains(t, err, dispatchType+" "+name+": "+row.input+" holds an nkey seed (not echoed)")
			require.False(t, holdsTestSeed(err.Error()), "the refusal quotes the seed: %v", err)
			for _, s := range carried(m, resp.State) {
				require.False(t, holdsTestSeed(s), "the run carries the seed: %q", s)
			}

			args = seedDispatchArgs()
			clean := row.set(args, false)
			m, resp, err = constructDispatch(t, name, args)
			require.NoError(t, err)
			if !row.orders && !row.selects {
				require.True(t, slices.ContainsFunc(carried(m, resp.State), func(s string) bool { return strings.Contains(s, clean) }),
					"the clean value %q reaches the run", clean)
			}
		})
	}
	t.Run("the component's name", func(t *testing.T) {
		m, resp, err := constructDispatch(t, "d"+lowerSeed, seedDispatchArgs())
		require.ErrorContains(t, err, dispatchType+": the component's name holds an nkey seed (not echoed)")
		for _, s := range carried(m, resp.State) {
			require.False(t, holdsTestSeed(s), "the run carries the seed: %q", s)
		}
	})
}

// With startService false, Construct returns the component with the service's outputs empty.
func TestDispatchStartServiceFalseLeavesTheServiceOutputsUnset(t *testing.T) {
	args := seedDispatchArgs()
	off := false
	args.StartService = &off
	_, resp, err := constructDispatch(t, "dispatch", args)
	require.NoError(t, err)
	for _, output := range []string{"serviceName", "backupTaskDefinitionArn", "backupLogGroupName", "backupAlarmName"} {
		require.Equal(t, "", resp.State.Get(output).AsString(), "%s is empty", output)
	}
	require.Equal(t, "https://dispatch.internal.example", resp.State.Get("url").AsString())
}
