package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	listenerRoleArn  = "arn:aws:iam::000000000000:role/envoy/example-listener-task"
	provisionRoleArn = "arn:aws:iam::000000000000:role/envoy/example-provision-task"
	stsIssuer        = "https://example-account.tokens.sts.global.api.aws"
	natsSeedArn      = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/auth-user"
	natsIssuerArn    = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/issuer"
	natsXkeyArn      = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/xkey"
)

func natsBrokerArgs() *envoyaws.SecretsBrokerArgs {
	args := minimalBrokerArgs()
	args.NatsUrls = pulumi.StringArray{pulumi.String("nats://example-nats.internal.example:4222")}
	args.NatsSeedSecretArn, args.NatsIssuerSeedSecretArn, args.NatsXkeySeedSecretArn =
		pulumi.String(natsSeedArn), pulumi.String(natsIssuerArn), pulumi.String(natsXkeyArn)
	args.StsIssuer, args.NatsAudience = stsIssuer, "envoy-nats"
	args.NatsServices = []envoyaws.SecretsBrokerNatsServiceArgs{
		{Kind: "listener", MachineId: "example-machine", RoleArn: pulumi.String(listenerRoleArn)},
		{Kind: "dispatch", MachineId: "example-machine", RoleArn: pulumi.String(dispatchRoleArn)},
		{Kind: "topology", RoleArn: pulumi.String(provisionRoleArn)},
	}
	return args
}

func TestSecretsBrokerRendersTheNatsAuthService(t *testing.T) {
	children, err := runDefaultBroker(t, natsBrokerArgs())
	require.NoError(t, err)
	r := renderedTaskOf(t, children, "agent-secrets-broker-task")
	env := r.env("agent-secrets-broker")
	require.Equal(t, "nats://example-nats.internal.example:4222", env["BROKER_NATS_URLS"])
	require.Equal(t, stsIssuer, env["BROKER_AWS_STS_ISSUER"])
	require.Equal(t, "envoy-nats", env["BROKER_NATS_AWS_AUDIENCE"], "the audience every service's writer asks STS for")
	require.Equal(t, "listener/example-machine/*="+listenerRoleArn+" dispatch/example-machine/*="+dispatchRoleArn+" topology/-/*="+provisionRoleArn,
		env["BROKER_NATS_SERVICES"], "each service is admitted as its own task role, which its STS token names")
	secrets := map[string]string{}
	for _, s := range r.containers["agent-secrets-broker"]["secrets"].([]any) {
		secret := s.(map[string]any)
		secrets[secret["name"].(string)] = secret["valueFrom"].(string)
	}
	command := toStrings(r.containers["agent-secrets-broker"]["command"])[0]
	for setting, arn := range map[string]string{
		"BROKER_NATS_SEED_FILE": natsSeedArn, "BROKER_NATS_ISSUER_SEED_FILE": natsIssuerArn, "BROKER_NATS_XKEY_SEED_FILE": natsXkeyArn,
	} {
		file := env[setting]
		require.NotEmpty(t, file, "%s names a file", setting)
		var variable string
		for name, valueFrom := range secrets {
			if valueFrom == arn {
				variable = name
			}
		}
		require.NotEmpty(t, variable, "ECS injects the secret %s", arn)
		require.Contains(t, command, `printf '%s' "$`+variable+`" > `+file+"; unset "+variable+";",
			"the start writes %s's seed to the file %s names", variable, setting)
	}
	require.True(t, strings.HasSuffix(command, "exec /usr/local/bin/envoy-broker"))
	read := inputsOf(t, children, "agent-secrets-broker-execution-secrets-read")["policy"].(string)
	for _, arn := range []string{natsSeedArn, natsIssuerArn, natsXkeyArn} {
		require.Contains(t, read, arn, "the execution role reads each seed ECS injects")
	}
	bootstrap := containerDefinitions(t, children, "agent-secrets-authority-bootstrap-task")[0]
	script := toStrings(bootstrap["command"])[0]
	for _, want := range []string{"CREATE DATABASE role_generation", "role_generation_provision", "role_generation_service", "role_generation_writer", "GRANT rds_iam"} {
		require.Contains(t, script, want)
	}
	requireRegistered(t, children, "command:local:Command", "agent-secrets-authority-bootstrap")
}

func TestSecretsBrokerWithoutNatsRendersNoAuthService(t *testing.T) {
	children, err := runDefaultBroker(t, minimalBrokerArgs())
	require.NoError(t, err)
	for name := range renderedTaskOf(t, children, "agent-secrets-broker-task").env("agent-secrets-broker") {
		require.False(t, strings.HasPrefix(name, "BROKER_NATS_") || name == "BROKER_AWS_STS_ISSUER", "%s is set with no hub", name)
	}
	require.NotContains(t, children, "agent-secrets-authority-bootstrap")
}

func TestSecretsBrokerRefusesNatsSettingsItCannotServe(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(a *envoyaws.SecretsBrokerArgs)
	}{
		{"the hub without the account's issuer", "stsIssuer", func(a *envoyaws.SecretsBrokerArgs) { a.StsIssuer = "" }},
		{"an issuer that is no https URL", "stsIssuer", func(a *envoyaws.SecretsBrokerArgs) { a.StsIssuer = "http://example.tokens.sts.global.api.aws" }},
		{"services with no hub", "natsServices", func(a *envoyaws.SecretsBrokerArgs) {
			services := a.NatsServices
			*a = *minimalBrokerArgs()
			a.NatsServices = services
		}},
		{"a kind no AWS service is", "natsServices[0]", func(a *envoyaws.SecretsBrokerArgs) { a.NatsServices[0].Kind = "daemon" }},
		{"a listener on no machine", "natsServices[0]", func(a *envoyaws.SecretsBrokerArgs) { a.NatsServices[0].MachineId = "" }},
		{"the topology on a machine", "natsServices[2]", func(a *envoyaws.SecretsBrokerArgs) { a.NatsServices[2].MachineId = "example-machine" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := natsBrokerArgs()
			row.edit(args)
			_, err := runDefaultBroker(t, args)
			requireInputError(t, err, row.input)
		})
	}
}

func TestSecretsBrokerOutputsTheAuthoritysWayIn(t *testing.T) {
	outputsOf := func(t *testing.T, args *envoyaws.SecretsBrokerArgs) (map[string]string, map[string]pulumitest.Registration) {
		t.Helper()
		m := defaultBrokerMocks(t)
		var out map[string]string
		require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
			awsp, err := aws.NewProvider(ctx, "dispatch-aws", &aws.ProviderArgs{Region: pulumi.String(oracleRegion)})
			if err != nil {
				return err
			}
			cmd, err := command.NewProvider(ctx, "dispatch-command", nil)
			if err != nil {
				return err
			}
			b, err := envoyaws.NewSecretsBroker(ctx, "agent-secrets", args, pulumi.Providers(awsp, cmd))
			if err != nil {
				return err
			}
			out, err = awaitOutputs(ctx, map[string]pulumi.StringOutput{
				"authorityEndpoint": b.AuthorityEndpoint, "authorityResourceId": b.AuthorityResourceId,
				"authoritySecurityGroupId": b.AuthoritySecurityGroupId,
			})
			return err
		}))
		return out, brokerChildren(t, m)
	}
	out, children := outputsOf(t, natsBrokerArgs())
	database := inputsOf(t, children, "agent-secrets-database-ingress-task")["securityGroupId"]
	require.NotEmpty(t, database)
	require.Equal(t, database, out["authoritySecurityGroupId"], "the store's own group, which the provisioning job's rules open")
	require.Equal(t, "agent-secrets-aurora.cluster-test."+oracleRegion+".rds.amazonaws.com", out["authorityEndpoint"])
	require.Equal(t, "cluster-agent-secrets-aurora", out["authorityResourceId"])

	out, _ = outputsOf(t, minimalBrokerArgs())
	require.Equal(t, map[string]string{"authorityEndpoint": "", "authorityResourceId": "", "authoritySecurityGroupId": ""}, out,
		"with no hub there is no authority")
}
