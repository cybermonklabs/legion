package aws_test

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/webhook"
)

type listenerTaskContainer struct {
	Name, Image string
	Essential   bool
	EntryPoint  []string
	Command     []string
	Environment []struct{ Name, Value string }
	Secrets     []struct{ Name, ValueFrom string }
	MountPoints []struct {
		SourceVolume, ContainerPath string
		ReadOnly                    bool
	}
}

func listenerTaskContainers(t *testing.T, m *pulumitest.Mocks) map[string]listenerTaskContainer {
	t.Helper()
	task := m.Named(t, taskDefinitionType, "example-listener-task")
	var decoded []listenerTaskContainer
	require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &decoded))
	containers := make(map[string]listenerTaskContainer, len(decoded))
	for _, c := range decoded {
		require.NotContains(t, containers, c.Name)
		containers[c.Name] = c
	}
	require.Contains(t, containers, "envoy-listener")
	return containers
}

func (c listenerTaskContainer) env(t *testing.T) map[string]string {
	t.Helper()
	env := make(map[string]string, len(c.Environment))
	for _, entry := range c.Environment {
		require.NotContains(t, env, entry.Name, "ECS must receive at most one value for each setting")
		env[entry.Name] = entry.Value
	}
	return env
}

// Not parallel: reads webhook settings from the process environment.
func TestWebhookListenerConstructAppliesTheWebhookSettings(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	in["webhooks"] = property.New([]property.Value{property.New("github")})
	delete(in, "slackSigningSecretArn")
	delete(in, "reviewerAppId")
	delete(in, "mentionTrigger")
	in["verdictAppId"] = property.New("1234")
	in["mergeWindowAppId"] = property.New("2345")
	in["mergeBotAppId"] = property.New("3456")
	in["githubRepositoryRenames"] = property.New("owner/old=owner/new")
	in["ciLane"] = property.New(true)
	in["githubCICopies"] = property.New(true)
	in["githubBodies"] = property.New(true)
	in["githubRepositoryCache"] = property.New(true)
	in["githubMergeStateForm"] = property.New(true)
	in["webhookBodyBudget"] = property.New(float64(8388608))

	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.NoError(t, err)
	container := listenerTaskContainers(t, m)["envoy-listener"]
	for name, value := range container.env(t) {
		t.Setenv(name, value)
	}
	require.True(t, slices.ContainsFunc(container.Secrets, func(secret struct{ Name, ValueFrom string }) bool {
		return secret.Name == "ENVOY_GITHUB_WEBHOOK_SECRET" && secret.ValueFrom == listenerSecretArn+"github-webhook"
	}), "ECS injects the configured GitHub secret")
	t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "fixture-supplied-by-ecs")
	cfg, err := webhook.LoadWebhookConfig()
	require.NoError(t, err)
	require.Nil(t, cfg.Slack)
	require.NotNil(t, cfg.GitHub)
	require.EqualValues(t, 8388608, cfg.BodyBudget)
	require.Equal(t, "@legion", cfg.GitHub.MentionTrigger)
	require.Equal(t, "1234", cfg.GitHub.VerdictAppID)
	require.Equal(t, "2345", cfg.GitHub.MergeWindowAppID)
	require.Equal(t, "3456", cfg.GitHub.MergeBotAppID)
	require.Equal(t, "notifications.github.owner.old.push", cfg.GitHub.RepositoryRenames.FormerTopic("notifications.github.owner.new.push"))
	require.True(t, cfg.GitHub.CILane)
	require.True(t, cfg.GitHub.CICopies)
	require.True(t, cfg.GitHub.Bodies)
	require.True(t, cfg.GitHub.RepositoryCache)
	require.True(t, cfg.GitHub.MergeStateForm)
}

func TestWebhookListenerConstructSharesListenerStreamSettings(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	in["notificationsRetention"] = property.New("interest")
	in["streamMaxBytes"] = property.New(float64(67108864))
	in["consumerNames"] = property.New("fresh")
	in["natsReplicas"] = property.New(float64(3))
	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.NoError(t, err)
	env := listenerTaskContainers(t, m)["envoy-listener"].env(t)
	settings, err := config.LoadFrom(9020, func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	})
	require.NoError(t, err)
	require.True(t, settings.InterestRetention)
	require.EqualValues(t, 67108864, settings.StreamMaxBytes)
	require.Equal(t, "fresh", string(settings.ConsumerNames))
	require.Equal(t, 3, settings.NATSReplicas)

	delete(in, "streamMaxBytes")
	delete(in, "notificationsRetention")
	in["streamsOperatorMade"] = property.New(true)
	m, _, err = construct(t, webhookListenerType, "example-listener", in, false)
	require.NoError(t, err)
	require.Equal(t, "1", listenerTaskContainers(t, m)["envoy-listener"].env(t)["ENVOY_STREAMS_OPERATOR_MADE"])
}

func TestWebhookListenerConstructUsesSeparateRotatingTokens(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	delete(in, "seedSecretArn")
	delete(in, "taskRoleArn")
	in["natsAudience"] = property.New("fixture-nats-login")
	in["agentSecretsAwsAudience"] = property.New("fixture-broker-api")
	in["agentSecretsUrl"] = property.New("https://broker.example.com")
	in["publicUrl"] = property.New("https://listener.example.com")
	in["proofOrigins"] = property.New([]property.Value{property.New("https://listener-internal.example.com")})
	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.NoError(t, err)
	task := m.Named(t, taskDefinitionType, "example-listener-task")
	require.True(t, task.Inputs["volumes"].IsArray())
	volumeNames := map[string]bool{}
	for _, volume := range task.Inputs["volumes"].ArrayValue() {
		volumeNames[volume.ObjectValue()["name"].StringValue()] = true
	}
	containers := listenerTaskContainers(t, m)
	listener := containers["envoy-listener"]
	env := listener.env(t)
	for key := range env {
		require.False(t, strings.Contains(key, "NKEY_SEED"), "listener environment contains %s", key)
	}
	for _, secret := range listener.Secrets {
		require.False(t, strings.Contains(secret.Name, "NKEY_SEED"), "listener task injects %s", secret.Name)
	}
	require.Equal(t, "https://broker.example.com", env["ENVOY_AGENT_SECRETS_URL"])
	require.Equal(t, "https://listener.example.com", env["ENVOY_PUBLIC_URL"])
	require.Equal(t, "https://listener-internal.example.com", env["ENVOY_PROOF_ORIGINS"])
	natsFile := env["NATS_SERVICE_TOKEN_FILE"]
	brokerFile := env["ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]
	require.NotEqual(t, natsFile, brokerFile, "a token minted for NATS must not be sent to the broker API")
	for tokenFile, audience := range map[string]string{natsFile: "fixture-nats-login", brokerFile: "fixture-broker-api"} {
		require.True(t, path.IsAbs(tokenFile), "consumer has an absolute token file path")
		var volume string
		for _, mount := range listener.MountPoints {
			if path.Dir(tokenFile) == mount.ContainerPath {
				require.True(t, mount.ReadOnly)
				volume = mount.SourceVolume
			}
		}
		require.NotEmpty(t, volume, "reader mounts %s", tokenFile)
		require.True(t, volumeNames[volume], "Fargate declares the volume it mounts")
		var writer *listenerTaskContainer
		for name, candidate := range containers {
			if name == listener.Name {
				continue
			}
			for _, mount := range candidate.MountPoints {
				if !mount.ReadOnly && mount.SourceVolume == volume && mount.ContainerPath == path.Dir(tokenFile) {
					require.Nil(t, writer, "only one writer for %s", tokenFile)
					writer = &candidate
				}
			}
		}
		require.NotNil(t, writer, "a sidecar keeps %s up to date", tokenFile)
		require.Equal(t, []string{"envoy-infra", "aws-role-token"}, writer.EntryPoint)
		require.GreaterOrEqual(t, len(writer.Command), 4)
		require.Equal(t, []string{"--audience", audience, "--file", tokenFile}, writer.Command[:4])
		require.Equal(t, listener.Image, writer.Image)
		require.True(t, writer.Essential, "the listener reads %s for each login, so ECS must replace the task when its writer stops", tokenFile)
	}
	require.NotContains(t, childrenOf(t, m), "example-listener-execution-nats-nkey-seed-read")
	mint := m.Named(t, rolePolicyType, "example-listener-task-mint-role-tokens")
	require.Contains(t, mint.RPC.GetPropertyDependencies()["role"].GetUrns(),
		"urn:pulumi:stack::project::"+webhookListenerType+"$aws:iam/role:Role::example-listener-task-role")
	var policy struct {
		Statement []struct {
			Action    string
			Condition map[string]map[string]json.RawMessage
		}
	}
	require.NoError(t, json.Unmarshal([]byte(mint.Inputs["policy"].StringValue()), &policy))
	require.Len(t, policy.Statement, 1)
	require.Equal(t, "sts:GetWebIdentityToken", policy.Statement[0].Action)
	var audiences []string
	require.NoError(t, json.Unmarshal(policy.Statement[0].Condition["ForAllValues:StringEquals"]["sts:IdentityTokenAudience"], &audiences))
	require.ElementsMatch(t, []string{"fixture-nats-login", "fixture-broker-api"}, audiences)
	conditions := map[string]string{}
	for operator, keys := range policy.Statement[0].Condition {
		for key, value := range keys {
			conditions[operator+" "+key] = string(value)
		}
	}
	require.Equal(t, map[string]string{
		"ForAllValues:StringEquals sts:IdentityTokenAudience": string(policy.Statement[0].Condition["ForAllValues:StringEquals"]["sts:IdentityTokenAudience"]),
		"Null sts:IdentityTokenAudience":                      `"false"`,
		"NumericLessThanEquals sts:DurationSeconds":           "3600",
		"StringEquals sts:SigningAlgorithm":                   `"RS256"`,
		"StringEquals sts:SubjectMode":                        `"AWSIdentity"`,
		"StringEqualsIfExists sts:TokenType":                  `"AWSIdentity"`,
	}, conditions, "the policy admits RS256 tokens lasting up to one hour for the task's own identity and the configured audiences")
}

func TestAListenerBesideDispatchAnswersIt(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	for _, owned := range []string{"seedSecretArn", "githubWebhookSecretArn", "slackSigningSecretArn", "reviewerAppId", "verdictAppId", "mentionTrigger", "targetGroupArn"} {
		delete(in, owned)
	}
	in["webhooks"] = property.New([]property.Value{})
	in["natsAudience"] = property.New("fixture-nats-login")
	endpoints := func() string {
		m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
		require.NoError(t, err)
		return listenerTaskContainers(t, m)["envoy-listener"].env(t)["ENVOY_DISPATCH_ENDPOINTS"]
	}
	require.Empty(t, endpoints())
	in["dispatchEndpoints"] = property.New(true)
	require.Equal(t, "on", endpoints())
}

func TestWebhookListenerConstructRefusesImpossibleSettingsBeforeResources(t *testing.T) {
	for _, row := range []struct {
		name, field string
		change      func(map[string]property.Value)
	}{
		{"mutable image", "image", func(in map[string]property.Value) { in["image"] = property.New("example.registry/envoy:latest") }},
		{"both NATS identities", "seedSecretArn", func(in map[string]property.Value) { in["natsAudience"] = property.New("fixture-nats-login") }},
		{"partial broker settings", "publicUrl", func(in map[string]property.Value) {
			in["agentSecretsUrl"] = property.New("https://broker.example.com")
			in["agentSecretsAwsAudience"] = property.New("fixture-broker-api")
		}},
		{"same NATS and broker audience", "agentSecretsAwsAudience", func(in map[string]property.Value) {
			delete(in, "seedSecretArn")
			in["natsAudience"] = property.New("fixture-login")
			in["agentSecretsAwsAudience"] = property.New("fixture-login")
			in["agentSecretsUrl"] = property.New("https://broker.example.com")
			in["publicUrl"] = property.New("https://listener.example.com")
		}},
		{"proof origin with a path", "proofOrigins", func(in map[string]property.Value) {
			in["agentSecretsAwsAudience"] = property.New("fixture-broker-api")
			in["agentSecretsUrl"] = property.New("https://broker.example.com")
			in["publicUrl"] = property.New("https://listener.example.com")
			in["proofOrigins"] = property.New([]property.Value{property.New("https://listener-internal.example.com/path")})
		}},
		{"allowed hosts with a credentialed listener", "allowedHosts", func(in map[string]property.Value) {
			in["allowedHosts"] = property.New([]property.Value{property.New("listener.example.com")})
		}},
		{"endpoints for Dispatch as a static user", "dispatchEndpoints", func(in map[string]property.Value) { in["dispatchEndpoints"] = property.New(true) }},
		{"invalid body budget", "webhookBodyBudget", func(in map[string]property.Value) { in["webhookBodyBudget"] = property.New(float64(-4)) }},
		{"malformed App ID", "mergeWindowAppId", func(in map[string]property.Value) { in["mergeWindowAppId"] = property.New("02") }},
		{"CI copies without GitHub", "githubCICopies", func(in map[string]property.Value) {
			in["webhooks"] = property.New([]property.Value{property.New("slack")})
			delete(in, "githubWebhookSecretArn")
			delete(in, "reviewerAppId")
			delete(in, "mentionTrigger")
			in["githubCICopies"] = property.New(true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := listenerInputs(t, fromUpstream)
			row.change(in)
			m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
			require.ErrorContains(t, err, row.field)
			require.NotContains(t, m.Types(), webhookListenerType)
			require.NotContains(t, m.Types(), taskDefinitionType)
		})
	}
}
