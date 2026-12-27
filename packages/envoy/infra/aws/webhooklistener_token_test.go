package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

const exampleWebhookEntry = "webhook-listener/example-machine"

func throughTheAuthService(args *envoyaws.WebhookListenerArgs, entries ...string) *envoyaws.WebhookListenerArgs {
	args.SeedSecretArn, args.NatsAudience, args.NatsServiceNames = nil, "envoy-nats", pulumi.ToStringArray(entries)
	return args
}

func TestWebhookListenerConnectsWithItsOwnWritersToken(t *testing.T) {
	args := throughTheAuthService(exampleListenerArgs(), exampleWebhookEntry)
	children, _ := runListenerOK(t, args)
	requireTokenFromItsOwnWriter(t, renderedTaskOf(t, children, "example-listener-task"), "envoy-listener", "envoy-nats")
	role, statement := identityPolicyOf(t, children, "example-listener-task-sts-identity-token")
	require.Equal(t, "example-task-role-arn", role, "the writer's grant is on the task role the listener runs as")
	requireTheCalloutsAudienceAlone(t, statement, "envoy-nats")
	requireRegistered(t, children, "aws:cloudwatch/metricAlarm:MetricAlarm", "example-listener-nats-token-stale")
	require.Equal(t, `"envoy-identity sts: token written"`, inputsOf(t, children, "example-listener-nats-token-written-filter")["pattern"])
}

func TestWebhookListenerMadeTaskRoleTrustsItsAccountsTasksAlone(t *testing.T) {
	args := throughTheAuthService(minimalListenerArgs(), "listener/example-machine")
	children := runListenerWithRandom(t, args)
	var trust struct{ Statement []map[string]any }
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "example-listener-task-role")["assumeRolePolicy"].(string)), &trust))
	require.Equal(t, map[string]any{"StringEquals": map[string]any{"aws:SourceAccount": mockAccount}}, trust.Statement[0]["Condition"])
}

func TestWebhookListenerRefusesASeedBesideItsToken(t *testing.T) {
	seed := exampleListenerArgs().SeedSecretArn
	args := throughTheAuthService(exampleListenerArgs(), exampleWebhookEntry)
	args.SeedSecretArn = seed
	_, _, err := runListener(t, args, true)
	requireInputError(t, err, "seedSecretArn")
	args.SeedSecretArn, args.NatsAudience = nil, "envoy nats"
	_, _, err = runListener(t, args, true)
	requireInputError(t, err, "natsAudience")
}

func TestWebhookListenerSignsInAsTheKindItsWebhooksTake(t *testing.T) {
	for _, row := range []struct {
		name     string
		webhooks bool
		entries  []string
		missing  string
	}{
		{"webhooks as a webhook-listener", true, []string{"listener/another-machine", exampleWebhookEntry}, ""},
		{"no webhook as a listener", false, []string{"listener/example-machine"}, ""},
		{"webhooks as a listener", true, []string{"listener/example-machine"}, exampleWebhookEntry},
		{"no webhook as a webhook-listener", false, []string{exampleWebhookEntry}, "listener/example-machine"},
		{"a machine the auth service does not admit", true, []string{"webhook-listener/another-machine"}, exampleWebhookEntry},
		{"no listener at all", true, nil, exampleWebhookEntry},
	} {
		for _, preview := range []bool{true, false} {
			t.Run(row.name+map[bool]string{true: "/preview", false: "/update"}[preview], func(t *testing.T) {
				args := throughTheAuthService(exampleListenerArgs(), row.entries...)
				if !row.webhooks {
					noWebhooks(args)
				}
				in := listenerInputsOf(t, args, fromUpstream)
				in["natsServiceNames"] = stringList(row.entries...)
				_, _, err := construct(t, webhookListenerType, "example-listener", in, preview)
				if row.missing == "" {
					require.NoError(t, err)
					return
				}
				require.ErrorContains(t, err, "natsServiceNames ")
				require.ErrorContains(t, err, " holds no "+row.missing+": ")
			})
		}
	}

	args := throughTheAuthService(exampleListenerArgs())
	args.NatsServiceNames = nil
	_, _, err := runListener(t, args, true)
	requireInputError(t, err, "natsServiceNames")
	args = exampleListenerArgs()
	args.NatsServiceNames = pulumi.ToStringArray([]string{exampleWebhookEntry})
	_, _, err = runListener(t, args, true)
	requireInputError(t, err, "natsServiceNames")
}

func stringList(entries ...string) property.Value {
	values := make([]property.Value, len(entries))
	for i, entry := range entries {
		values[i] = property.New(entry)
	}
	return property.New(values)
}

func TestWebhookListenerTakesListenersNotKnownUntilTheUpdate(t *testing.T) {
	in := listenerInputsOf(t, throughTheAuthService(exampleListenerArgs(), exampleWebhookEntry), fromUpstream)
	in["natsServiceNames"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	_, _, err := construct(t, webhookListenerType, "example-listener", in, true)
	require.NoError(t, err)
}
