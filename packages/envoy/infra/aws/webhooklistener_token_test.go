package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWebhookListenerConnectsWithItsOwnWritersToken(t *testing.T) {
	args := exampleListenerArgs()
	args.SeedSecretArn, args.NatsAudience = nil, "envoy-nats"
	children, _ := runListenerOK(t, args)
	requireTokenFromItsOwnWriter(t, renderedTaskOf(t, children, "example-listener-task"), "envoy-listener", "envoy-nats")
	role, statement := identityPolicyOf(t, children, "example-listener-task-sts-identity-token")
	require.Equal(t, "example-task-role-arn", role, "the writer's grant is on the task role the listener runs as")
	requireTheCalloutsAudienceAlone(t, statement, "envoy-nats")
	requireRegistered(t, children, "aws:cloudwatch/metricAlarm:MetricAlarm", "example-listener-nats-token-stale")
	require.Equal(t, `"envoy-identity sts: token written"`, inputsOf(t, children, "example-listener-nats-token-written-filter")["pattern"])
}

func TestWebhookListenerMadeTaskRoleTrustsItsAccountsTasksAlone(t *testing.T) {
	args := minimalListenerArgs()
	args.NatsAudience = "envoy-nats"
	children := runListenerWithRandom(t, args)
	var trust struct{ Statement []map[string]any }
	require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "example-listener-task-role")["assumeRolePolicy"].(string)), &trust))
	require.Equal(t, map[string]any{"StringEquals": map[string]any{"aws:SourceAccount": mockAccount}}, trust.Statement[0]["Condition"])
}

func TestWebhookListenerRefusesASeedBesideItsToken(t *testing.T) {
	args := exampleListenerArgs()
	args.NatsAudience = "envoy-nats"
	_, _, err := runListener(t, args, true)
	requireInputError(t, err, "seedSecretArn")
	args.SeedSecretArn, args.NatsAudience = nil, "envoy nats"
	_, _, err = runListener(t, args, true)
	requireInputError(t, err, "natsAudience")
}
