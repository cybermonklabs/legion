package aws_test

import (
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

const (
	listenerRoleArn = "arn:aws:iam::000000000000:role/envoy/example-listener-task"
	stsIssuer       = "https://example-account.tokens.sts.global.api.aws"
	natsSeedArn     = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/auth-user"
	natsIssuerArn   = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/issuer"
	natsXkeyArn     = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/xkey"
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
		{Kind: "role-service", RoleArn: pulumi.String(roleServiceRoleArn)},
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
	require.Equal(t, "listener/example-machine/*="+listenerRoleArn+" dispatch/example-machine/*="+dispatchRoleArn+" role-service/-/*="+roleServiceRoleArn,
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
}

func TestSecretsBrokerNamesItsServicesInAPreview(t *testing.T) {
	for _, row := range []struct {
		name, kind string
		want       []string
	}{
		{"a webhook listener", "webhook-listener", []string{exampleWebhookEntry, "dispatch/example-machine", "role-service/-"}},
		{"a listener", "listener", []string{"listener/example-machine", "dispatch/example-machine", "role-service/-"}},
		{"no hub", "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := natsBrokerArgs()
			if args.NatsServices[0].Kind = row.kind; row.kind == "" {
				args = minimalBrokerArgs()
			}
			args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), subnetList("subnet-a", "subnet-b")
			m := newBrokerMocks(t)
			m.Preview = true
			resp, err := pulumitest.Construct(t, m, secretsBrokerType, "agent-secrets", inputs(t, *args, fromUpstream), true, map[tokens.Package]p.ProviderReference{
				"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
				"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
			})
			require.NoError(t, err)
			require.Equal(t, row.want, outputValue(resp.State.Get("natsServiceNames")))
		})
	}
}

func TestSecretsBrokerWithoutNatsRendersNoAuthService(t *testing.T) {
	children, err := runDefaultBroker(t, minimalBrokerArgs())
	require.NoError(t, err)
	for name := range renderedTaskOf(t, children, "agent-secrets-broker-task").env("agent-secrets-broker") {
		require.False(t, strings.HasPrefix(name, "BROKER_NATS_") || name == "BROKER_AWS_STS_ISSUER", "%s is set with no hub", name)
	}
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
		{"a Dispatch by a name no subject holds", "natsServices[1]", func(a *envoyaws.SecretsBrokerArgs) { a.NatsServices[1].MachineId = "example.machine" }},
		{"two listeners on one machine", "natsServices[1]", func(a *envoyaws.SecretsBrokerArgs) {
			a.NatsServices[1] = envoyaws.SecretsBrokerNatsServiceArgs{Kind: "listener", MachineId: "example-machine", RoleArn: pulumi.String(dispatchRoleArn)}
			a.NatsServices[0].Kind = "webhook-listener"
		}},
		{"the role service on a machine", "natsServices[2]", func(a *envoyaws.SecretsBrokerArgs) { a.NatsServices[2].MachineId = "example-machine" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := natsBrokerArgs()
			row.edit(args)
			_, err := runDefaultBroker(t, args)
			requireInputError(t, err, row.input)
		})
	}
}
