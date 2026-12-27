package render_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

const exampleImage = "example.registry/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000"

func renderedContainers(t *testing.T, args ...string) map[string]map[string]any {
	t.Helper()
	stdout, stderr, code := run(args...)
	require.Equal(t, 0, code, stderr)
	require.True(t, strings.HasSuffix(stdout, "]\n"), "the definitions, then a newline: %q", stdout)
	var list []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &list))
	containers := map[string]map[string]any{}
	for _, c := range list {
		containers[c["name"].(string)] = c
	}
	return containers
}

func envOf(container map[string]any) map[string]string {
	env := map[string]string{}
	for _, e := range container["environment"].([]any) {
		entry := e.(map[string]any)
		env[entry["name"].(string)] = entry["value"].(string)
	}
	return env
}

func commandOf(container map[string]any) string {
	var words []string
	for _, w := range container["command"].([]any) {
		words = append(words, w.(string))
	}
	return strings.Join(words, " ")
}

func dispatchFlags(rest ...string) []string {
	return append([]string{"dispatch-containers",
		"--name", "dispatch", "--image", exampleImage, "--public-url", "https://dispatch.example-tailnet.ts.net",
		"--nats-url", "nats://example-nats.internal.example:4222", "--envoy-url", "http://example-listener.internal.example:9020",
		"--files-bucket", "example-dispatch-files", "--region", "example-region-1", "--log-group", "/ecs/dispatch",
		"--credentials-secret-arn", placeholderArn + "dispatch/database", "--signing-key-secret-arn", placeholderArn + "dispatch/signing-key",
		"--agent-token-secret-arn", placeholderArn + "dispatch/agent-token", "--envoy-api-token-secret-arn", placeholderArn + "envoy/api-token",
	}, rest...)
}

func TestDispatchContainersRenderDispatchsTaskWithItsWriter(t *testing.T) {
	containers := renderedContainers(t, dispatchFlags("--nats-audience", "envoy-nats")...)
	require.Len(t, containers, 2)
	dispatch, writer := containers["dispatch"], containers["nats-token-writer"]
	require.Equal(t, "/run/envoy-nats-token/token", envOf(dispatch)["NATS_SERVICE_TOKEN_FILE"])
	require.Equal(t, []any{"/usr/local/bin/envoy-identity"}, writer["entryPoint"], "the Envoy image's own entry point is the listener")
	require.Equal(t, "sts --audience envoy-nats --token-file /run/envoy-nats-token/token", commandOf(writer))
	require.Equal(t, "example-region-1", envOf(writer)["AWS_REGION"], "the writer calls the regional STS endpoint of the task's region")
	require.Equal(t, []any{map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"}}, dispatch["dependsOn"])

	plain := renderedContainers(t, dispatchFlags()...)
	require.Len(t, plain, 1, "without --nats-audience Dispatch has no writer")
	require.NotContains(t, envOf(plain["dispatch"]), "NATS_SERVICE_TOKEN_FILE")
	withBroker := renderedContainers(t, dispatchFlags("--broker-url", "https://broker.internal.example", "--broker-namespace", "example",
		"--broker-service-account", "dispatch", "--broker-audience", "example", "--eks-cluster-name", "example",
		"--eks-cluster-endpoint", "https://eks.internal.example", "--eks-cluster-ca-data", "ca")...)
	require.Contains(t, withBroker, "broker-caller")
}

func TestDispatchContainersRefusals(t *testing.T) {
	requireRefused(t, []refusal{
		{name: "an audience STS cannot take", args: dispatchFlags("--nats-audience", "envoy nats"), want: "refused: --nats-audience: natsAudience"},
		{name: "half the broker", usage: true, args: dispatchFlags("--broker-url", "https://broker.internal.example"), want: "--broker-url given without"},
		{
			name: "the event store read user alone", usage: true,
			args: dispatchFlags("--event-store-url", "http://clickhouse.internal.example:8123", "--event-store-schema-user", "legion_schema",
				"--event-store-schema-password-secret-arn", placeholderArn+"clickhouse/schema", "--event-store-read-user", "legion_dispatch"),
			want: "--event-store-read-user given without --event-store-read-password-secret-arn",
		},
		{
			name: "the event store read password alone", usage: true,
			args: dispatchFlags("--event-store-url", "http://clickhouse.internal.example:8123", "--event-store-schema-user", "legion_schema",
				"--event-store-schema-password-secret-arn", placeholderArn+"clickhouse/schema", "--event-store-read-password-secret-arn", placeholderArn+"clickhouse/read"),
			want: "--event-store-read-password-secret-arn given without --event-store-read-user",
		},
		{
			name: "the read login without an event store", usage: true,
			args: dispatchFlags("--event-store-read-user", "legion_dispatch", "--event-store-read-password-secret-arn", placeholderArn+"clickhouse/read"),
			want: "--event-store-read-user and --event-store-read-password-secret-arn given without the event store's flags",
		},
		{name: "no image", usage: true, args: []string{"dispatch-containers", "--name", "dispatch"}, want: "dispatch-containers: --image is required"},
	})
}

func brokerFlags(rest ...string) []string {
	return append([]string{"secrets-broker-containers",
		"--name", "agent-secrets", "--image", exampleImage, "--public-url", "https://secrets.example-tailnet.ts.net",
		"--secrets-prefix", "agent-secrets/", "--kms-key-arn", "arn:aws:kms:example-region-1:000000000000:key/example",
		"--database-url", "postgres://agent_secrets_broker@postgres:5432/agent_secrets", "--region", "example-region-1", "--log-group", "/ecs/agent-secrets-broker",
	}, rest...)
}

func natsFlags(services ...string) []string {
	flags := []string{
		"--nats-url", "nats://example-nats.internal.example:4222", "--nats-seed-secret-arn", placeholderArn + "nats/auth-user",
		"--nats-issuer-seed-secret-arn", placeholderArn + "nats/issuer", "--nats-xkey-seed-secret-arn", placeholderArn + "nats/xkey",
		"--sts-issuer", "https://example-account.tokens.sts.global.api.aws", "--nats-audience", "envoy-nats",
	}
	for _, s := range services {
		flags = append(flags, "--nats-service", s)
	}
	return flags
}

const (
	listenerRole  = "arn:aws:iam::000000000000:role/envoy/example-listener-task"
	provisionRole = "arn:aws:iam::000000000000:role/envoy/example-provision-task"
)

func TestSecretsBrokerContainersRenderTheNatsAuthService(t *testing.T) {
	containers := renderedContainers(t, brokerFlags(natsFlags("listener/example-machine="+listenerRole, "topology/-="+provisionRole)...)...)
	env := envOf(containers["agent-secrets-broker"])
	require.Equal(t, "listener/example-machine/*="+listenerRole+" topology/-/*="+provisionRole, env["BROKER_NATS_SERVICES"])
	require.Equal(t, "https://example-account.tokens.sts.global.api.aws", env["BROKER_AWS_STS_ISSUER"])
	require.Equal(t, "envoy-nats", env["BROKER_NATS_AWS_AUDIENCE"])
	require.Equal(t, "postgres://agent_secrets_broker@postgres:5432/agent_secrets", env["BROKER_DATABASE_URL"])
	require.Contains(t, commandOf(containers["agent-secrets-broker"]), `printf '%s' "$AGENT_SECRETS_NATS_SEED" > `+env["BROKER_NATS_SEED_FILE"])

	plain := renderedContainers(t, brokerFlags()...)
	for name := range envOf(plain["agent-secrets-broker"]) {
		require.False(t, strings.HasPrefix(name, "BROKER_NATS_"), "%s with no hub", name)
	}
}

func TestSecretsBrokerContainersRefusals(t *testing.T) {
	requireRefused(t, []refusal{
		{
			name: "one role for two services",
			args: brokerFlags(natsFlags("listener/example-machine="+listenerRole, "dispatch/example-machine="+listenerRole)...),
			want: "refused: --nats-service: natsServices[1] names the role natsServices[0] names",
		},
		{name: "an issuer that is no https URL", args: brokerFlags(append(natsFlags(), "--sts-issuer", "http://example")...), want: "refused: --sts-issuer"},
		{name: "the hub alone", usage: true, args: brokerFlags("--nats-url", "nats://example-nats.internal.example:4222"), want: "--nats-url given without"},
		{name: "services with no hub", usage: true, args: brokerFlags("--nats-service", "topology/-="+provisionRole), want: "--nats-service given without"},
	})
}

func TestRoleServiceProvisionContainersRenderTheProvisioningJob(t *testing.T) {
	const address = "postgres://role_generation_provision@example.cluster-test.example-region-1.rds.amazonaws.com:5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem"
	const bucketsSeed = placeholderArn + "nats/buckets"
	containers := renderedContainers(t, "role-service-provision-containers", "--image", exampleImage,
		"--nats-url", "nats://example-nats.internal.example:4222", "--nats-audience", "envoy-nats", "--authority-address", address,
		"--buckets-seed-secret-arn", bucketsSeed, "--hub-auth-config", "authorization { users: [] }",
		"--region", "example-region-1", "--log-group", "/ecs/example-roles-provision")
	require.Len(t, containers, 2)
	require.Equal(t, false, containers["nats-token-writer"]["essential"])
	job := containers["provision"]
	require.Equal(t, []any{map[string]any{"name": "PROVISION_BUCKETS_NKEY_SEED", "valueFrom": bucketsSeed}}, job["secrets"])
	require.Equal(t, "aws", envOf(job)["ENVOY_TOPOLOGY_SETUP"])
	require.Equal(t, "own-release", envOf(job)["ENVOY_TOPOLOGY_DENIED_FAMILIES"])
	require.Equal(t, "/tmp/envoy-provision-auth.conf", envOf(job)["ENVOY_TOPOLOGY_AUTH_CONF_FILE"])
	stdout, stderr, code := run("role-service-provision-containers", "--image", exampleImage,
		"--nats-url", "nats://example-nats.internal.example:4222", "--nats-audience", "envoy-nats", "--authority-address", address,
		"--buckets-seed-secret-arn", bucketsSeed, "--hub-auth-config", "authorization { users: [] }",
		"--region", "example-region-1", "--log-group", "/ecs/example-roles-provision")
	require.Equal(t, 0, code, stderr)
	require.Equal(t, rendering.ProvisionContainerDefinitions(rendering.Provision{
		Image: exampleImage, Audience: "envoy-nats", NatsURLs: []string{"nats://example-nats.internal.example:4222"},
		AuthorityAddress: address, BucketsSeedArn: bucketsSeed, HubAuthConfig: "authorization { users: [] }",
		Region: "example-region-1", LogGroup: "/ecs/example-roles-provision",
	})+"\n", stdout)

	_, stderr, code = run("role-service-provision-containers", "--image", exampleImage,
		"--nats-url", "nats://example-nats.internal.example:4222", "--nats-audience", "envoy-nats", "--authority-address", address,
		"--region", "example-region-1", "--log-group", "/ecs/example-roles-provision")
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "--buckets-seed-secret-arn is required")
}
