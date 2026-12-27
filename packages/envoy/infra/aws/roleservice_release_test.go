package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

func TestRoleServiceSameReleaseMismatchFromActualBroker(t *testing.T) {
	m := defaultBrokerMocks(t)
	m.ProviderVersions = newMocks().ProviderVersions
	err := m.Run(func(ctx *pulumi.Context) error {
		awsp, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		opts := pulumi.Providers(awsp, cmd)
		brokerArgs := natsBrokerArgs()
		brokerArgs.Image = "example.registry/envoy@sha256:" + strings.Repeat("1", 64)
		broker, err := envoyaws.NewSecretsBroker(ctx, "agent-secrets", brokerArgs, opts)
		if err != nil {
			return err
		}
		args := exampleRoleServiceArgs()
		args.BrokerReleaseImage, args.BrokerServiceRevision = broker.ReleaseImage, broker.ServiceRevision
		_, err = envoyaws.NewRoleService(ctx, "example-roles", args, opts)
		return err
	})
	requireInputError(t, err, "brokerReleaseImage")
	for _, child := range m.Registrations() {
		if child.Name == "example-roles-provision-task" || child.Name == "example-roles-provision" {
			require.False(t, child.Inputs.HasValue("containerDefinitions") || child.Inputs.HasValue("create"), "mismatched release must not produce a runnable provision resource")
		}
	}
}

func TestRoleServiceRefusesAHubThatDoesNotWaitForSteadyState(t *testing.T) {
	m := defaultBrokerMocks(t)
	m.ProviderVersions = newMocks().ProviderVersions
	err := m.Run(func(ctx *pulumi.Context) error {
		awsp, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		opts := pulumi.Providers(awsp, cmd)
		hubArgs := privateNatsService()
		hubArgs.WaitForSteadyState = new(false)
		hub, err := envoyaws.NewNatsService(ctx, "example-nats", hubArgs, opts)
		if err != nil {
			return err
		}
		args := exampleRoleServiceArgs()
		args.HubServiceRevision, args.HubAuthConfig = hub.ServiceRevision, hub.AuthConfig
		_, err = envoyaws.NewRoleService(ctx, "example-roles", args, opts)
		return err
	})
	requireInputError(t, err, "hubServiceRevision")
}
