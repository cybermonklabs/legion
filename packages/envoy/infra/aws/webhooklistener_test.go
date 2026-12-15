package aws_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	webhookListenerType = "envoy-infra:aws:WebhookListener"
	rolePolicyType      = "aws:iam/rolePolicy:RolePolicy"
	metricAlarmType     = "aws:cloudwatch/metricAlarm:MetricAlarm"

	// listenerURN is the URN of the listener every mock test constructs, named example-listener.
	listenerURN = "urn:pulumi:s::p::" + webhookListenerType + "::example-listener"
	// constructedListenerURN is its URN under Construct, in the integration server's stack and project.
	constructedListenerURN = "urn:pulumi:stack::project::" + webhookListenerType + "::example-listener"

	listenerSecretArn = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/"
	alarmTopicArn     = "arn:aws:sns:example-region-1:000000000000:example-alarms"
)

// exampleListenerArgs are placeholder inputs. The container definitions' inputs are the goldens':
// the reference's own render from the same values, with a seed.
func exampleListenerArgs() *envoyaws.WebhookListenerArgs {
	return &envoyaws.WebhookListenerArgs{
		EcsExec:   true,
		MachineID: "example-machine",
		NatsUrls:  pulumi.StringArray{pulumi.String("nats://example-bus.example-namespace.internal.example:4222")},
		Image:     "example.registry/envoy@sha256:" + strings.Repeat("0", 64),
		Region:    "example-region-1",

		ApiTokenSecretArn:       pulumi.String(listenerSecretArn + "api-token"),
		ApiTokenSecretVersionId: pulumi.String("example-token-version"),
		SeedSecretArn:           pulumi.String(listenerSecretArn + "nats-seed"),
		Webhooks:                []string{"github", "slack"},
		GitHubWebhookSecretArn:  pulumi.String(listenerSecretArn + "github-webhook"),
		SlackSigningSecretArn:   pulumi.String(listenerSecretArn + "slack-signing"),
		ReviewerAppId:           pulumi.StringRef("1234567"),

		ClusterArn:        pulumi.String("example-cluster-arn"),
		ExecutionRoleArn:  pulumi.String("example-execution-role-arn"),
		ExecutionRoleName: pulumi.String("example-execution-role"),
		TaskRoleArn:       pulumi.String("example-task-role-arn"),
		SubnetIds:         []pulumi.StringInput{pulumi.String("example-subnet-a"), pulumi.String("example-subnet-b")},
		SecurityGroupId:   pulumi.String("example-listener-sg"),
		TargetGroupArn:    pulumi.String("example-target-group-arn"),

		CloudMapNamespaceId:        pulumi.String("example-namespace-id"),
		CloudMapNamespaceName:      pulumi.String("example-namespace.internal.example"),
		CloudMapServiceName:        "example-hooks",
		CloudMapServiceLogicalName: "example-listener-cloudmap",

		Family:           "example-listener-family",
		LogGroupName:     "/ecs/envoy-listener",
		LogRetentionDays: pulumi.IntRef(7),
		Cpu:              "256",
		Memory:           "512",

		ListenHost:     "0.0.0.0",
		NatsReplicas:   pulumi.IntRef(1),
		MentionTrigger: pulumi.StringRef("@legion"),

		AlarmTopicArn:   pulumi.String(alarmTopicArn),
		BaseTags:        map[string]string{"project": "example-project", "env": "example-env"},
		MetricNamespace: "example/EnvoyListener",
		NatsServiceArn:  pulumi.String("example-nats-service-arn"),
	}
}

// noWebhooks makes args a listener that serves no webhook: webhooks an empty list and none of a
// webhook's inputs given. With the seed kept, its container definitions are
// listener-no-webhooks-seed.golden, the reference's own render of the empty list.
func noWebhooks(a *envoyaws.WebhookListenerArgs) {
	a.Webhooks = []string{}
	a.GitHubWebhookSecretArn, a.SlackSigningSecretArn, a.ReviewerAppId, a.MentionTrigger = nil, nil, nil, nil
}

// exampleListenerOutputs are the outputs exampleListenerArgs give, under their schema names: in a
// run under mocks, and in a Construct preview whose inputs are known.
var exampleListenerOutputs = map[string]string{
	"serviceArn":        "arn:example:example-listener-service",
	"serviceName":       "example-listener-service-autonamed",
	"logGroupName":      "/ecs/envoy-listener",
	"taskDefinitionArn": "arn:example:example-listener-task",
	"internalUrl":       "http://example-hooks.example-namespace.internal.example:9020",
}

// runListener constructs a listener named example-listener with args, passing it an aws provider
// when withProvider is set, and returns what the mocks saw, its outputs and the run's error.
func runListener(t *testing.T, args *envoyaws.WebhookListenerArgs, withProvider bool) (*pulumitest.Mocks, map[string]string, error) {
	t.Helper()
	m := newMocks()
	var out map[string]string
	err := m.Run(func(ctx *pulumi.Context) error {
		var opts []pulumi.ResourceOption
		if withProvider {
			prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
			if err != nil {
				return err
			}
			opts = append(opts, pulumi.Providers(prov))
		}
		l, err := envoyaws.NewWebhookListener(ctx, "example-listener", args, opts...)
		if err != nil {
			return err
		}
		out, err = awaitOutputs(ctx, map[string]pulumi.StringOutput{
			"serviceArn": l.ServiceArn, "serviceName": l.ServiceName, "logGroupName": l.LogGroupName,
			"taskDefinitionArn": l.TaskDefinitionArn, "internalUrl": l.InternalUrl,
		})
		return err
	})
	return m, out, err
}

// listenerSignals are the listener's alarms and the filters counting into each alarm's metric,
// by the part of their logical names after the component's name.
var listenerSignals = []struct {
	alarm, metric string
	filters       []string
}{
	{
		alarm: "publish-failure", metric: "PublishFailures",
		filters: []string{"publish-failure-filter", "webhook-publish-failure-filter"},
	},
	{
		alarm: "webhook-refused", metric: "WebhookRefusals",
		filters: []string{"webhook-publish-refused-filter", "ci-record-refused-filter"},
	},
	{
		alarm: "reconnect-hooks-stalled", metric: "ReconnectHooksStalled",
		filters: []string{"reconnect-hooks-stalled-filter"},
	},
	{
		alarm: "stream-subject-dropped", metric: "StreamSubjectsDropped",
		filters: []string{"stream-subject-dropped-filter"},
	},
	{
		alarm: "durable-refused", metric: "DurableRefusals",
		filters: []string{"durable-refused-filter"},
	},
	{
		alarm: "subscribe-exhausted", metric: "SubscribesExhausted",
		filters: []string{"subscribe-exhausted-filter"},
	},
	{
		alarm: "bucket-missing", metric: "BucketsMissing",
		filters: []string{"bucket-missing-filter"},
	},
}

// readPolicy is the execution-role policy that reads one secret, as the reference's json.dumps
// writes it.
func readPolicy(arn string) string {
	return `{"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": ["secretsmanager:GetSecretValue"], "Resource": "` + arn + `"}]}`
}

// exampleListenerChildren are the children exampleListenerArgs register, with the seed when seed is
// set: the reference's resources with their inputs, less the metric filters' patterns and the
// alarms' descriptions, which listenerRegistrationChildren also drops, each named from the
// component's name as the reference names it from envoy-listener.
func exampleListenerChildren(t *testing.T, seed bool) map[string]child {
	if seed {
		return listenerChildren(t, "listener-github-slack-seed.golden", true)
	}
	return listenerChildren(t, "listener-github-slack-no-seed.golden", false)
}

// listenerChildren are exampleListenerChildren with the task definition's container definitions
// the golden named golden: the webhooks list changes nothing else a listener registers.
func listenerChildren(t *testing.T, golden string, seed bool) map[string]child {
	children := map[string]child{
		"example-listener-log-group": {logGroupType, map[string]any{
			"name": "/ecs/envoy-listener", "retentionInDays": float64(7), "tags": tags("example-listener"),
		}},
		"example-listener-cloudmap": {cloudMapServiceType, map[string]any{
			"name":        "example-hooks",
			"namespaceId": "example-namespace-id",
			"dnsConfig": map[string]any{
				"namespaceId":   "example-namespace-id",
				"routingPolicy": "MULTIVALUE",
				"dnsRecords":    []any{map[string]any{"type": "A", "ttl": float64(10)}},
			},
			"tags": tags("example-listener"),
		}},
		"example-listener-execution-api-token-read": {rolePolicyType, map[string]any{
			"role": "example-execution-role", "policy": readPolicy(listenerSecretArn + "api-token"),
		}},
		"example-listener-task": {taskDefinitionType, map[string]any{
			"family":                  "example-listener-family",
			"cpu":                     "256",
			"memory":                  "512",
			"networkMode":             "awsvpc",
			"requiresCompatibilities": []any{"FARGATE"},
			"executionRoleArn":        "example-execution-role-arn",
			"taskRoleArn":             "example-task-role-arn",
			"containerDefinitions":    readGolden(t, golden),
			"tags":                    tags("example-listener"),
		}},
		"example-listener-service": {ecsServiceType, map[string]any{
			"cluster":                         "example-cluster-arn",
			"taskDefinition":                  "arn:example:example-listener-task",
			"desiredCount":                    float64(1),
			"launchType":                      "FARGATE",
			"availabilityZoneRebalancing":     "DISABLED",
			"deploymentMaximumPercent":        float64(200),
			"deploymentMinimumHealthyPercent": float64(100),
			"deploymentCircuitBreaker":        map[string]any{"enable": true, "rollback": true},
			"waitForSteadyState":              true,
			"healthCheckGracePeriodSeconds":   float64(120),
			"enableExecuteCommand":            true,
			"networkConfiguration": map[string]any{
				"subnets":        []any{"example-subnet-a", "example-subnet-b"},
				"securityGroups": []any{"example-listener-sg"},
				"assignPublicIp": false,
			},
			"loadBalancers": []any{map[string]any{
				"targetGroupArn": "example-target-group-arn", "containerName": "envoy-listener", "containerPort": float64(9020),
			}},
			"serviceRegistries": map[string]any{"registryArn": "arn:example:example-listener-cloudmap"},
			"tags":              tags("example-listener"),
		}},
	}
	if seed {
		children["example-listener-execution-nats-nkey-seed-read"] = child{rolePolicyType, map[string]any{
			"role": "example-execution-role", "policy": readPolicy(listenerSecretArn + "nats-seed"),
		}}
	}
	for _, s := range listenerSignals {
		for _, f := range s.filters {
			children["example-listener-"+f] = child{metricFilterType, map[string]any{
				"logGroupName": "/ecs/envoy-listener",
				"metricTransformation": map[string]any{
					"name": s.metric, "namespace": "example/EnvoyListener", "value": "1", "defaultValue": "0",
				},
			}}
		}
		children["example-listener-"+s.alarm] = child{metricAlarmType, map[string]any{
			"namespace":          "example/EnvoyListener",
			"metricName":         s.metric,
			"statistic":          "Sum",
			"period":             float64(300),
			"evaluationPeriods":  float64(1),
			"threshold":          float64(1),
			"comparisonOperator": "GreaterThanOrEqualToThreshold",
			"treatMissingData":   "notBreaching",
			"alarmActions":       []any{alarmTopicArn},
			"okActions":          []any{alarmTopicArn},
			"tags":               tags("example-listener"),
		}}
	}
	return children
}

// listenerRegistrationChildren omits pattern spelling and alarm prose from the reference
// comparison. TestMetricFiltersAreTheFiltersEachComponentRegisters (packages/envoy/infra/render)
// checks that each registered pattern is the rendered one,
// TestWebhookListenerCIRefusalFilterMatchesEmittedLines checks the CI filter's matches,
// TestLegacyInputsReproduceMain compares every pattern and description with its fixture, and
// TestWebhookListenerAlarmsNameItsLogGroup checks the descriptions' log-group substitution.
func listenerRegistrationChildren(t *testing.T, m *pulumitest.Mocks) map[string]pulumitest.Registration {
	t.Helper()
	children := childrenOf(t, m)
	for name, c := range children {
		var text resource.PropertyKey
		switch c.Type {
		case metricFilterType:
			text = "pattern"
		case metricAlarmType:
			text = "alarmDescription"
		default:
			continue
		}
		c.Inputs = maps.Clone(c.Inputs)
		delete(c.Inputs, text)
		children[name] = c
	}
	return children
}

func TestWebhookListenerRegistersTheReferenceChildren(t *testing.T) {
	for _, row := range []struct {
		name, golden string
		seed         bool
		mutate       func(*envoyaws.WebhookListenerArgs)
	}{
		{"seed true", "listener-github-slack-seed.golden", true, func(*envoyaws.WebhookListenerArgs) {}},
		{"seed false", "listener-github-slack-no-seed.golden", false, func(a *envoyaws.WebhookListenerArgs) { a.SeedSecretArn = nil }},
		{"no webhooks", "listener-no-webhooks-seed.golden", true, noWebhooks},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleListenerArgs()
			row.mutate(args)
			m, out, err := runListener(t, args, true)
			require.NoError(t, err)

			require.Equal(t, "example-listener", m.One(t, webhookListenerType).Name)
			children := listenerRegistrationChildren(t, m)
			requireChildren(t, listenerChildren(t, row.golden, row.seed), children)
			for name, c := range children {
				require.Equal(t, listenerURN, c.RPC.GetParent(), "%s's parent is the component", name)
				require.Contains(t, c.RPC.GetProvider(), providerURN+"::", "%s uses the aws provider the component was given", name)
				require.Empty(t, c.RPC.GetAliases(), "%s is adopted from nothing", name)
			}
			require.Equal(t, exampleListenerOutputs, out)
		})
	}
}

// The service tag is derived from the component's name, as the reference derives it from
// envoy-listener; the role policies and the metric filters carry no tags.
func TestWebhookListenerTagsEachChildWithItsService(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), true)
	require.NoError(t, err)

	tagged := 0
	for name, c := range childrenOf(t, m) {
		switch c.Type {
		case rolePolicyType, metricFilterType:
			require.NotContains(t, c.Inputs, resource.PropertyKey("tags"), "%s carries no tags", name)
		default:
			require.Equal(t, tags("example-listener"), c.Inputs["tags"].Mappable(), "%s's tags", name)
			tagged++
		}
	}
	require.Equal(t, 11, tagged, "the log group, Cloud Map service, task definition, service and seven alarms")
}

// The task definition comes after the policies its execution role reads the secrets with, and the
// service's create and update wait up to fifteen minutes for its rollout.
func TestWebhookListenerOrdersTheTaskDefinitionAfterItsPolicies(t *testing.T) {
	for _, seed := range []bool{true, false} {
		t.Run(fmt.Sprintf("seed %v", seed), func(t *testing.T) {
			args := exampleListenerArgs()
			policies := []string{"example-listener-execution-api-token-read"}
			if seed {
				policies = append(policies, "example-listener-execution-nats-nkey-seed-read")
			} else {
				args.SeedSecretArn = nil
			}
			m, _, err := runListener(t, args, true)
			require.NoError(t, err)

			var urns []string
			for _, name := range policies {
				urns = append(urns, "urn:pulumi:s::p::"+webhookListenerType+"$"+rolePolicyType+"::"+name)
			}
			require.Subset(t, m.One(t, taskDefinitionType).RPC.GetDependencies(), urns)
		})
	}
}

func TestWebhookListenerServiceWaitsFifteenMinutes(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), true)
	require.NoError(t, err)
	timeouts := m.One(t, ecsServiceType).RPC.GetCustomTimeouts()
	require.Equal(t, "15m", timeouts.GetCreate())
	require.Equal(t, "15m", timeouts.GetUpdate())
	require.Empty(t, timeouts.GetDelete())
}

// With adopt, each child takes over the root-level resource of its own name.
func TestWebhookListenerAdoptAliasesEachChildToItsRootLevelName(t *testing.T) {
	args := exampleListenerArgs()
	args.Adopt = true
	m, _, err := runListener(t, args, true)
	require.NoError(t, err)
	requireAdopted(t, exampleListenerChildren(t, true), childrenOf(t, m))
}

// A listener that serves no webhook carries none of a webhook's settings or secrets: no
// ENVOY_WEBHOOKS, which the listener reads as no route to mount, no ENVOY_GITHUB_MENTION_TRIGGER
// or ENVOY_REVIEWER_APP_ID, and neither signing secret. Its API token and seed stay.
func TestWebhookListenerWithNoWebhooksWritesNoWebhookSetting(t *testing.T) {
	args := exampleListenerArgs()
	noWebhooks(args)
	m, _, err := runListener(t, args, true)
	require.NoError(t, err)

	type entry struct {
		Name string `json:"name"`
	}
	var containers []struct {
		Environment []entry `json:"environment"`
		Secrets     []entry `json:"secrets"`
	}
	require.NoError(t, json.Unmarshal([]byte(m.One(t, taskDefinitionType).Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 1)
	names := func(entries []entry) []string {
		var out []string
		for _, e := range entries {
			out = append(out, e.Name)
		}
		return out
	}
	require.Equal(t, []string{
		"PORT", "ENVOY_LISTEN_HOST", "ENVOY_MACHINE_ID", "NATS_URLS", "ENVOY_ALLOW_REMOTE_NATS", "ENVOY_NATS_REPLICAS",
	}, names(containers[0].Environment))
	require.Equal(t, []string{"ENVOY_API_TOKEN", "NATS_NKEY_SEED"}, names(containers[0].Secrets))
}

// The alarms' descriptions send the reader to the log group the filters read, whatever its name.
func TestWebhookListenerAlarmsNameItsLogGroup(t *testing.T) {
	args := exampleListenerArgs()
	args.LogGroupName = "/ecs/example-hooks"
	m, _, err := runListener(t, args, true)
	require.NoError(t, err)

	alarms := 0
	for name, c := range childrenOf(t, m) {
		switch c.Type {
		case metricAlarmType:
			description := c.Inputs["alarmDescription"].StringValue()
			require.Contains(t, description, "/ecs/example-hooks", "%s's description", name)
			require.NotContains(t, description, "/ecs/envoy-listener", "%s's description", name)
			alarms++
		case metricFilterType:
			require.Equal(t, "/ecs/example-hooks", c.Inputs["logGroupName"].StringValue(), "%s's log group", name)
		}
	}
	require.Equal(t, 7, alarms)
}

// regexTerm is a regular expression term of a CloudWatch Logs filter pattern: text between two `%`.
var regexTerm = regexp.MustCompile(`%[^%]+%`)

// CloudWatch Logs takes at most five metric filters whose patterns hold a regular expression on
// one log group, and refuses the sixth with LimitExceededException, so a listener whose log group
// would carry six never applies. Each log group the listener declares carries at most five.
func TestEachWebhookListenerLogGroupHasAtMostFiveRegexFilters(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), true)
	require.NoError(t, err)

	regexFilters := map[string][]string{} // each declared log group's name: its filters that hold a regex
	var filters []pulumitest.Registration
	for _, c := range childrenOf(t, m) {
		switch c.Type {
		case logGroupType:
			regexFilters[c.Inputs["name"].StringValue()] = nil
		case metricFilterType:
			filters = append(filters, c)
		}
	}
	require.NotEmpty(t, regexFilters, "the listener declares a log group")
	require.NotEmpty(t, filters, "the listener declares metric filters")
	for _, f := range filters {
		group := f.Inputs["logGroupName"].StringValue()
		held, declared := regexFilters[group]
		require.True(t, declared, "%s is on %s, a log group the listener declares", f.Name, group)
		if regexTerm.MatchString(f.Inputs["pattern"].StringValue()) {
			regexFilters[group] = append(held, f.Name)
		}
	}
	for group, names := range regexFilters {
		slices.Sort(names)
		require.LessOrEqual(t, len(names), 5, "the metric filters on %s whose patterns hold a regex: %s", group, strings.Join(names, ", "))
	}
}

// CloudWatch Logs takes a metric filter pattern of at most 1,024 characters (PutMetricFilter's
// filterPattern) and refuses a longer one at the apply, after the listener's other resources;
// Pulumi's mocks take any length. The CI refusal filter repeats its date and time anchor in each
// branch, so each refusal line it counts lengthens it. A pattern's bytes are no fewer than its
// characters.
func TestEachWebhookListenerFilterPatternFitsCloudWatch(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), true)
	require.NoError(t, err)

	filters := 0
	for _, c := range childrenOf(t, m) {
		if c.Type != metricFilterType {
			continue
		}
		pattern := c.Inputs["pattern"].StringValue()
		require.LessOrEqual(t, len(pattern), 1024, "%s's pattern: %s", c.Name, pattern)
		filters++
	}
	require.NotZero(t, filters, "the listener declares metric filters")
}

// The CI filter is a standalone RE2-compatible expression between CloudWatch's % delimiters.
// Check its matches on log messages, not its spelling; this is not a CloudWatch filter parser.
func TestWebhookListenerCIRefusalFilterMatchesEmittedLines(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), true)
	require.NoError(t, err)
	pattern := m.Named(t, metricFilterType, "example-listener-ci-record-refused-filter").Inputs["pattern"].StringValue()
	require.Regexp(t, `^%[^%]+%$`, pattern, "the CI filter is one standalone regex term")
	re, err := regexp.Compile(pattern[1 : len(pattern)-1])
	require.NoError(t, err)

	for _, row := range []struct {
		name, line string
		match      bool
	}{
		{"P1 ci record refused", "2026/12/09 18:00:00 github ci record refused: nats: maximum payload exceeded", true},
		{"P2 ci head record refused", "2026/12/09 18:00:00 github ci head record refused: nats: maximum payload exceeded", true},
		{"P3 ci suite record refused", "2026/12/09 18:00:00 github ci suite record refused: nats: maximum payload exceeded", true},
		{"P4 ci record refused, no reason", "2026/12/09 18:00:00 github ci record refused", true},
		{"P5 ci head record refused, no reason", "2026/12/09 18:00:00 github ci head record refused", true},
		{"P6 ci suite record refused, no reason", "2026/12/09 18:00:00 github ci suite record refused", true},
		{"P7 ci record refused*, longer word", "2026/12/09 18:00:00 github ci record refusedX: y", true},
		{"P8 ci suite record refused, no space after colon", "2026/12/09 18:00:00 github ci suite record refused:x", true},
		{"P9 ci status record refused", "2026/12/09 18:00:00 github ci status record refused: nats: maximum payload exceeded", true},
		{"P10 ci status record refused, no reason", "2026/12/09 18:00:00 github ci status record refused", true},
		{"P11 workflow suite event record refused", "2026/12/09 18:00:00 github workflow suite event record refused: nats: maximum payload exceeded", true},
		{"P12 workflow suite event record refused, no reason", "2026/12/09 18:00:00 github workflow suite event record refused", true},
		{"N1 INFO slog JSON quoting ci record refused", `{"time":"2026-12-09T18:00:00Z","level":"INFO","msg":"github ci record refused: quoted"}`, false},
		{"N2 INFO slog JSON quoting ci suite record refused", `{"time":"2026-12-09T18:00:00Z","level":"INFO","msg":"forwarded","text":"2026/12/09 18:00:00 github ci suite record refused: x"}`, false},
		{"N3 plain INFO quoting ci record refused", "2026/12/09 18:00:00 INFO github ci record refused: quoted", false},
		{"N4 plain INFO quoting ci head record refused", `2026/12/09 18:00:00 INFO quoted "github ci head record refused: x"`, false},
		{"N5 wrong word: ci other record refused", "2026/12/09 18:00:00 github ci other record refused: x", false},
		{"N6 wrong word: ci records refused", "2026/12/09 18:00:00 github ci records refused: x", false},
		{"N7 wrong word: ci suite records refused", "2026/12/09 18:00:00 github ci suite records refused: x", false},
		{"N8 crossed shape: ci head refused", "2026/12/09 18:00:00 github ci head refused: x", false},
		{"N9 crossed shape: ci record record refused", "2026/12/09 18:00:00 github ci record record refused: x", false},
		{"N10 crossed shape: ci head suite record refused", "2026/12/09 18:00:00 github ci head suite record refused: x", false},
		{"N11 crossed shape: ci suite refused", "2026/12/09 18:00:00 github ci suite refused: x", false},
		{"N12 failed, not refused: ci record failed", "2026/12/09 18:00:00 github ci record failed: x", false},
		{"N13 failed, not refused: ci suite record failed", "2026/12/09 18:00:00 github ci suite record failed: x", false},
		{"N14 in process: ci record in process", "2026/12/09 18:00:00 github ci record in process: x", false},
		{"N15 other source: slack ci record refused", "2026/12/09 18:00:00 slack ci record refused: x", false},
		{"N16 redelivery prefix", "2026/12/09 18:00:00 redelivery 1234: github ci record refused: x", false},
		{"N17 other filter's line: github publish refused", "2026/12/09 18:00:00 github publish refused: x", false},
		{"N18 bad date", "2026/12/9 18:00:00 github ci record refused: x", false},
		{"N19 bad time", "2026/12/09 18:00 github ci record refused: x", false},
		{"N20 five-digit year", "12026/12/09 18:00:00 github ci record refused: x", false},
		{"N21 word before the date", "x 2026/12/09 18:00:00 github ci record refused: x", false},
		{"N22 truncated: ci record", "2026/12/09 18:00:00 github ci record", false},
		{"N23 joined: recordrefused", "2026/12/09 18:00:00 github ci recordrefused: x", false},
		{"N24 longer source: githubx", "2026/12/09 18:00:00 githubx ci record refused: x", false},
		{"N25 shorter result: refuse", "2026/12/09 18:00:00 github ci record refuse: x", false},
		{"N26 case: GitHub", "2026/12/09 18:00:00 GitHub ci record refused: x", false},
		{"N27 case: Refused", "2026/12/09 18:00:00 github ci suite record Refused: x", false},
		{"N28 redelivery prefix, status shape", "2026/12/09 18:00:00 redelivery 1234: github ci status record refused: x", false},
		{"N29 redelivery prefix, workflow shape", "2026/12/09 18:00:00 redelivery 1234: github workflow suite event record refused: x", false},
		{"N30 INFO slog JSON quoting ci status record refused", `{"time":"2026-12-09T18:00:00Z","level":"INFO","msg":"github ci status record refused: quoted"}`, false},
		{"N31 plain INFO quoting ci status record refused", "2026/12/09 18:00:00 INFO github ci status record refused: quoted", false},
		{"N32 plain INFO quoting workflow suite event record refused", `2026/12/09 18:00:00 INFO quoted "github workflow suite event record refused: x"`, false},
		{"N33 the CI store's WARN of a status past its bound", `{"time":"2026-12-09T18:00:00Z","level":"WARN","msg":"ci record refused a commit status past its bound","context":"ci/build"}`, false},
		{"N34 failed, not refused: ci status record failed", "2026/12/09 18:00:00 github ci status record failed: x", false},
		{"N35 in process: ci status record in process", "2026/12/09 18:00:00 github ci status record in process: x", false},
		{"N36 failed, not refused: workflow suite event record failed", "2026/12/09 18:00:00 github workflow suite event record failed: x", false},
		{"N37 crossed shape: ci status refused", "2026/12/09 18:00:00 github ci status refused: x", false},
		{"N38 wrong word: ci statuses record refused", "2026/12/09 18:00:00 github ci statuses record refused: x", false},
		{"N39 crossed shape: ci status suite record refused", "2026/12/09 18:00:00 github ci status suite record refused: x", false},
		{"N40 crossed shape: workflow suite record refused", "2026/12/09 18:00:00 github workflow suite record refused: x", false},
		{"N41 crossed shape: ci workflow suite event record refused", "2026/12/09 18:00:00 github ci workflow suite event record refused: x", false},
		{"N42 other source: slack ci status record refused", "2026/12/09 18:00:00 slack ci status record refused: x", false},
		{"E1 leading space", " 2026/12/09 18:00:00 github ci record refused: x", true},
		{"E2 double space after the date", "2026/12/09  18:00:00 github ci record refused: x", true},
		{"E3 tabs between the fields", "2026/12/09\t18:00:00\tgithub\tci\trecord\trefused: x", true},
		// E4-E6 matched the old space-delimited filters, but the listener never emits quoted or
		// bracketed fields. They intentionally do not match the merged regex.
		{"E4 quoted result field", `2026/12/09 18:00:00 github ci record "refused x"`, false},
		{"E5 quoted record field", `2026/12/09 18:00:00 github ci "record" refused: x`, false},
		{"E6 bracketed record field", "2026/12/09 18:00:00 github ci [record] refused: x", false},
		{"E7 double space before refused", "2026/12/09 18:00:00 github ci suite record  refused: x", true},
		{"E8 trailing space only", "2026/12/09 18:00:00 github ci record refused ", true},
		{"E9 leading tab", "\t2026/12/09 18:00:00 github ci record refused: x", true},
		{"E10 newline between time and source", "2026/12/09 18:00:00\ngithub ci record refused: x", true},
		{"E11 newline after refused", "2026/12/09 18:00:00 github ci suite record refused\nmore", true},
		{"E12 leading newline", "\n2026/12/09 18:00:00 github ci head record refused: x", true},
		{"E13 carriage return between ci and record", "2026/12/09 18:00:00 github ci\rrecord refused: x", true},
		{"E14 tab before refused, suite shape", "2026/12/09 18:00:00 github ci suite record\trefused: x", true},
		{"E15 tab between status and record", "2026/12/09 18:00:00 github ci status\trecord refused: x", true},
		{"E16 double space in the workflow shape", "2026/12/09 18:00:00 github workflow  suite event record refused: x", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.match, re.MatchString(row.line), "%q", row.line)
		})
	}
}

// natsUrls may be known only in the apply, so core.ListenerConfig.Env refuses a bad one there and
// the refusal reaches the consumer as the run's error.
func TestWebhookListenerRefusesWhatTheListenerEnvironmentRefuses(t *testing.T) {
	args := exampleListenerArgs()
	args.NatsUrls = pulumi.StringArray{pulumi.String("nats://a.internal.example:4222,nats://b.internal.example:4222")}
	_, _, err := runListener(t, args, true)
	require.ErrorContains(t, err, "natsUrls[0] contains a comma")
}

// An optional ARN the consumer gives but that resolves to nothing is refused, naming its field,
// rather than leaving the container without it or naming an empty secret.
func TestWebhookListenerRefusesAGivenArnThatResolvesToNoValue(t *testing.T) {
	for _, row := range []struct {
		name  string
		value func(*string) *string
	}{
		{"nil", func(*string) *string { return nil }},
		{"empty", func(*string) *string { return pulumi.StringRef("") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleListenerArgs()
			args.SeedSecretArn = pulumi.String(listenerSecretArn + "nats-seed").ToStringPtrOutput().
				ApplyT(row.value).(pulumi.StringPtrOutput)
			_, _, err := runListener(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:aws:WebhookListener example-listener: seedSecretArn resolved to no value")
		})
	}
}

func TestWebhookListenerRefusesWithoutAnAWSProviderBeforeRegistering(t *testing.T) {
	m, _, err := runListener(t, exampleListenerArgs(), false)
	require.ErrorContains(t, err, `envoy-infra:aws:WebhookListener needs a "aws" provider in its providers option`)
	require.Empty(t, m.Types())
}

// validate refuses each input NewWebhookListener cannot build from. The table runs against validate
// directly and holds the component's own refusals: logGroupName's length, the webhooks list itself,
// each webhook's secret ARN, and the service's. rendering.ListenerEnv.Check's refusals are tested
// in rendering; one row shows that validate runs it. The last check takes a logGroupName of
// exactly the bound. TestWebhookListenerRefusesAnInvalidInputBeforeRegistering shows that the
// constructor runs validate first and prefixes the component's name.
func TestWebhookListenerValidate(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(*envoyaws.WebhookListenerArgs)
		err    string
	}{
		// logGroupName, which each alarm's description names, past the bound those descriptions
		// fit CloudWatch's limit with.
		{
			name: "logGroupName past its bound",
			mutate: func(a *envoyaws.WebhookListenerArgs) {
				a.LogGroupName = "/ecs/" + strings.Repeat("a", rendering.MaxListenerLogGroupName+1-len("/ecs/"))
			},
			err: "logGroupName is 101 characters, over the 100-character bound",
		},
		// webhooks itself is required: a listener with no webhook gives [], and an omitted list is
		// never read as one.
		{
			name: "webhooks omitted",
			mutate: func(a *envoyaws.WebhookListenerArgs) {
				noWebhooks(a)
				a.Webhooks = nil
			},
			err: `webhooks is required: give [] for a listener with no webhook`,
		},
		// A listed webhook's secret.
		{
			name:   "github without its secret",
			mutate: func(a *envoyaws.WebhookListenerArgs) { a.GitHubWebhookSecretArn = nil },
			err:    `githubWebhookSecretArn is required with webhook "github"`,
		},
		{
			name:   "slack without its secret",
			mutate: func(a *envoyaws.WebhookListenerArgs) { a.SlackSigningSecretArn = nil },
			err:    `slackSigningSecretArn is required with webhook "slack"`,
		},
		// A secret for a webhook that is not listed, which would otherwise be dropped silently.
		{
			name: "a github secret with github unlisted",
			mutate: func(a *envoyaws.WebhookListenerArgs) {
				a.Webhooks, a.ReviewerAppId, a.MentionTrigger = []string{"slack"}, nil, nil
			},
			err: `githubWebhookSecretArn is given for webhook "github", which webhooks does not list`,
		},
		{
			name:   "a slack secret with slack unlisted",
			mutate: func(a *envoyaws.WebhookListenerArgs) { a.Webhooks = []string{"github"} },
			err:    `slackSigningSecretArn is given for webhook "slack", which webhooks does not list`,
		},
		{
			name: "a github secret with no webhook",
			mutate: func(a *envoyaws.WebhookListenerArgs) {
				noWebhooks(a)
				a.GitHubWebhookSecretArn = pulumi.String(listenerSecretArn + "github-webhook")
			},
			err: `githubWebhookSecretArn is given for webhook "github", which webhooks does not list`,
		},
		{
			name: "a slack secret with no webhook",
			mutate: func(a *envoyaws.WebhookListenerArgs) {
				noWebhooks(a)
				a.SlackSigningSecretArn = pulumi.String(listenerSecretArn + "slack-signing")
			},
			err: `slackSigningSecretArn is given for webhook "slack", which webhooks does not list`,
		},
		// The environment, through rendering.ListenerEnv.Check.
		{
			name: "a webhooks list this version does not take",
			mutate: func(a *envoyaws.WebhookListenerArgs) {
				a.Webhooks, a.SlackSigningSecretArn = []string{"github"}, nil
			},
			err: `webhooks ["github"] is not supported: this version takes [] or ["github" "slack"]`,
		},
		// The service.
		{
			name:   "no subnet",
			mutate: func(a *envoyaws.WebhookListenerArgs) { a.SubnetIds = nil },
			err:    "subnetIds names no subnet",
		},
		{
			name:   "base tags holding service",
			mutate: func(a *envoyaws.WebhookListenerArgs) { a.BaseTags["service"] = "example" },
			err:    `baseTags holds "service"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleListenerArgs()
			row.mutate(args)
			require.ErrorContains(t, args.Validate(), row.err)
		})
	}
	args := exampleListenerArgs()
	args.LogGroupName = "/ecs/" + strings.Repeat("a", rendering.MaxListenerLogGroupName-len("/ecs/"))
	require.NoError(t, args.Validate(), "a logGroupName of the bound")
}

func TestWebhookListenerRefusesAnInvalidInputBeforeRegistering(t *testing.T) {
	args := exampleListenerArgs()
	args.SubnetIds = nil
	m, _, err := runListener(t, args, true)
	require.ErrorContains(t, err, "envoy-infra:aws:WebhookListener example-listener: subnetIds names no subnet")
	require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
}

// The sender limit reaches the listener container's environment in the task definition exactly as
// it is given, each variable there when its input is set and absent when it is not. A limit
// core.CheckSenderLimit refuses stops the constructor with the InputError naming the input, which
// validate returns through rendering.ListenerEnv.Check, before anything but the provider
// registers.
func TestWebhookListenerSenderMessageLimit(t *testing.T) {
	for _, row := range []struct {
		name        string
		rate, burst *int
		want        []string
	}{
		{"no limit", nil, nil, nil},
		{"a rate alone", pulumi.IntRef(4), nil, []string{"ENVOY_SENDER_MESSAGES_PER_MINUTE=4"}},
		{"a rate and a burst", pulumi.IntRef(4), pulumi.IntRef(8), []string{"ENVOY_SENDER_MESSAGES_PER_MINUTE=4", "ENVOY_SENDER_MESSAGE_BURST=8"}},
	} {
		t.Run("aws:WebhookListener renders "+row.name, func(t *testing.T) {
			args := exampleListenerArgs()
			args.SenderMessagesPerMinute, args.SenderMessageBurst = row.rate, row.burst
			m, _, err := runListener(t, args, true)
			require.NoError(t, err)
			var containers []struct {
				Environment []struct{ Name, Value string } `json:"environment"`
			}
			require.NoError(t, json.Unmarshal([]byte(m.One(t, taskDefinitionType).Inputs["containerDefinitions"].StringValue()), &containers))
			require.Len(t, containers, 1)
			var got []string
			for _, e := range containers[0].Environment {
				if strings.HasPrefix(e.Name, "ENVOY_SENDER_") {
					got = append(got, e.Name+"="+e.Value)
				}
			}
			require.Equal(t, row.want, got)
		})
	}
	for _, row := range []struct {
		name        string
		rate, burst *int
		input       string
	}{
		{"a rate of 0", pulumi.IntRef(0), nil, "senderMessagesPerMinute"},
		{"a rate of 60001", pulumi.IntRef(60001), nil, "senderMessagesPerMinute"},
		{"a burst of 0", pulumi.IntRef(4), pulumi.IntRef(0), "senderMessageBurst"},
		{"a burst with no rate", nil, pulumi.IntRef(8), "senderMessageBurst"},
	} {
		t.Run("aws:WebhookListener refuses "+row.name, func(t *testing.T) {
			args := exampleListenerArgs()
			args.SenderMessagesPerMinute, args.SenderMessageBurst = row.rate, row.burst
			var refused *core.InputError
			require.ErrorAs(t, args.Validate(), &refused)
			require.Equal(t, row.input, refused.Input)

			m, _, err := runListener(t, args, true)
			require.ErrorContains(t, err, "envoy-infra:aws:WebhookListener example-listener: "+row.input+" ")
			require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
		})
	}
}

// without returns text with each part removed, requiring each to occur in it exactly once.
func without(t *testing.T, text string, parts ...string) string {
	t.Helper()
	for _, part := range parts {
		require.Equal(t, 1, strings.Count(text, part), "%q occurs once", part)
		text = strings.Replace(text, part, "", 1)
	}
	return text
}

// ENVOY_WEBHOOKS is written only when a webhook is listed, the GitHub variables only with github,
// and each webhook's secret only with its webhook. The component takes no webhook or github and
// slack, which the goldens pin through it; github or slack alone reaches only the container
// definitions, so this test calls them directly, on listener-github-slack-no-seed.golden's inputs.
// Every row gives both webhooks' ARNs, so what writes a secret is its webhook being listed.
func TestListenerContainerDefinitionsWriteEachWebhookOnlyWhenListed(t *testing.T) {
	golden := readGolden(t, "listener-github-slack-no-seed.golden")
	const (
		webhooks      = `{"name": "ENVOY_WEBHOOKS", "value": "github,slack"}`
		gitHubEnv     = `, {"name": "ENVOY_GITHUB_MENTION_TRIGGER", "value": "@legion"}, {"name": "ENVOY_REVIEWER_APP_ID", "value": "1234567"}`
		gitHubSecret  = `{"name": "ENVOY_GITHUB_WEBHOOK_SECRET", "valueFrom": "` + listenerSecretArn + `github-webhook"}, `
		slackSecret   = `{"name": "ENVOY_SLACK_SIGNING_SECRET", "valueFrom": "` + listenerSecretArn + `slack-signing"}, `
		gitHubOnlyVar = `{"name": "ENVOY_WEBHOOKS", "value": "github"}`
		slackOnlyVar  = `{"name": "ENVOY_WEBHOOKS", "value": "slack"}`
	)
	container := func(webhooks []string, arns map[string]string) rendering.ListenerContainer {
		appID, trigger := "1234567", "@legion"
		return rendering.ListenerContainer{
			Image: "example.registry/envoy@sha256:" + strings.Repeat("0", 64),
			Env: rendering.ListenerEnv{
				MachineID:      "example-machine",
				NatsUrls:       []string{"nats://example-bus.example-namespace.internal.example:4222"},
				ListenHost:     "0.0.0.0",
				NatsReplicas:   1,
				Webhooks:       webhooks,
				ReviewerAppId:  &appID,
				MentionTrigger: &trigger,
			},
			WebhookSecretArns: arns,
			ApiTokenSecretArn: listenerSecretArn + "api-token",
			LogGroup:          "/ecs/envoy-listener",
			Region:            "example-region-1",
			EcsExec:           true, // the golden carries no Exec label
		}
	}
	both := map[string]string{"github": listenerSecretArn + "github-webhook", "slack": listenerSecretArn + "slack-signing"}
	for _, row := range []struct {
		name     string
		webhooks []string
		want     string
	}{
		{"github", []string{"github"}, strings.Replace(without(t, golden, slackSecret), webhooks, gitHubOnlyVar, 1)},
		{"slack", []string{"slack"}, strings.Replace(without(t, golden, gitHubEnv, gitHubSecret), webhooks, slackOnlyVar, 1)},
		{"none", []string{}, without(t, golden, ", "+webhooks, gitHubEnv, gitHubSecret, slackSecret)},
	} {
		t.Run(row.name, func(t *testing.T) {
			definitions, err := rendering.ListenerContainerDefinitions(container(row.webhooks, both))
			require.NoError(t, err)
			require.Equal(t, row.want, definitions)
		})
	}
	t.Run("a listed webhook with no secret ARN", func(t *testing.T) {
		_, err := rendering.ListenerContainerDefinitions(container([]string{"github", "slack"}, map[string]string{"github": both["github"]}))
		require.EqualError(t, err, `webhook "slack" is listed with no secret ARN`)
	})
}

// The ordering inputs come from resources of their own, so a test can tell their dependencies
// from the other Input fields'.
const (
	tokenVersion = resource.URN("urn:pulumi:s::p::aws:secretsmanager/secretVersion:SecretVersion::token-version")
	natsService  = resource.URN("urn:pulumi:s::p::envoy-infra:aws:NatsService$aws:ecs/service:Service::nats-service")
)

// listenerInputs are exampleListenerArgs as a consumer sends them to Construct (listenerInputsOf).
func listenerInputs(t *testing.T, input func(string) property.Value) map[string]property.Value {
	t.Helper()
	return listenerInputsOf(t, exampleListenerArgs(), input)
}

// listenerInputsOf are args as a consumer sends them to Construct, each Input field made a value by
// input, the two ordering inputs carrying their own resources' dependencies.
func listenerInputsOf(t *testing.T, args *envoyaws.WebhookListenerArgs, input func(string) property.Value) map[string]property.Value {
	t.Helper()
	in := inputs(t, args, input)
	in["apiTokenSecretVersionId"] = property.New(literal(t, args.ApiTokenSecretVersionId)).WithDependencies([]resource.URN{tokenVersion})
	in["natsServiceArn"] = property.New(literal(t, args.NatsServiceArn)).WithDependencies([]resource.URN{natsService})
	return in
}

func TestWebhookListenerConstructTakesEveryInputFieldFromAnotherResource(t *testing.T) {
	m, _, err := construct(t, webhookListenerType, "example-listener", listenerInputs(t, fromUpstream), false)
	require.NoError(t, err)

	children := listenerRegistrationChildren(t, m)
	requireChildren(t, exampleListenerChildren(t, true), children)
	for name, c := range children {
		require.Equal(t, constructedListenerURN, c.RPC.GetParent(), "%s's parent is the component", name)
		require.Contains(t, c.RPC.GetProvider(), providerURN+"::", "%s uses the aws provider the component was given", name)
	}
	for _, dep := range []struct{ child, input string }{
		{"example-listener-cloudmap", "namespaceId"},
		{"example-listener-execution-api-token-read", "role"},
		{"example-listener-execution-api-token-read", "policy"},
		{"example-listener-execution-nats-nkey-seed-read", "policy"},
		{"example-listener-task", "executionRoleArn"},
		{"example-listener-task", "taskRoleArn"},
		{"example-listener-task", "containerDefinitions"},
		{"example-listener-service", "cluster"},
		{"example-listener-service", "networkConfiguration"},
		{"example-listener-service", "loadBalancers"},
		{"example-listener-publish-failure", "alarmActions"},
	} {
		require.Contains(t, children[dep.child].RPC.GetPropertyDependencies()[dep.input].GetUrns(), string(upstream),
			"%s's %s depends on the resource its input comes from", dep.child, dep.input)
	}

	// The ordering inputs order a child after their resources and reach no input.
	policies := []string{
		"urn:pulumi:stack::project::" + webhookListenerType + "$" + rolePolicyType + "::example-listener-execution-api-token-read",
		"urn:pulumi:stack::project::" + webhookListenerType + "$" + rolePolicyType + "::example-listener-execution-nats-nkey-seed-read",
	}
	require.Subset(t, children["example-listener-task"].RPC.GetDependencies(), append(policies, string(tokenVersion)))
	require.Contains(t, children["example-listener-service"].RPC.GetDependencies(), string(natsService))
	for name, c := range children {
		for input, deps := range c.RPC.GetPropertyDependencies() {
			require.NotContains(t, deps.GetUrns(), string(tokenVersion), "%s's %s", name, input)
			require.NotContains(t, deps.GetUrns(), string(natsService), "%s's %s", name, input)
		}
	}
}

func TestWebhookListenerConstructTakesUnknownInputFieldsUnderPreview(t *testing.T) {
	m, _, err := construct(t, webhookListenerType, "example-listener", inputs(t, exampleListenerArgs(), unknownFromUpstream), true)
	require.NoError(t, err)

	children := listenerRegistrationChildren(t, m)
	want := exampleListenerChildren(t, true)
	require.ElementsMatch(t, slices.Collect(maps.Keys(want)), slices.Collect(maps.Keys(children)), "children's names")
	for name, c := range children {
		require.Equal(t, want[name].typ, c.Type, "%s's type", name)
		require.Equal(t, constructedListenerURN, c.RPC.GetParent(), "%s's parent is the component", name)
	}
	for _, unknown := range []struct{ child, input string }{
		{"example-listener-cloudmap", "namespaceId"},
		{"example-listener-execution-api-token-read", "policy"},
		{"example-listener-execution-nats-nkey-seed-read", "policy"},
		{"example-listener-task", "containerDefinitions"},
		{"example-listener-service", "cluster"},
		{"example-listener-publish-failure", "alarmActions"},
	} {
		v := children[unknown.child].Inputs[resource.PropertyKey(unknown.input)]
		require.True(t, v.ContainsUnknowns(), "%s's %s from an unknown input is unknown, not %s",
			unknown.child, unknown.input, v.TypeString())
	}
	// What depends on no Input field is as in a run with known inputs.
	for _, name := range []string{"example-listener-log-group", "example-listener-publish-failure-filter"} {
		require.Equal(t, want[name].inputs, children[name].Inputs.Mappable(), "%s's inputs", name)
	}
}

// A consumer may pass an ARN with no dependency, such as one an invoke returned: Construct then
// copies the plain string into the optional Input field.
func TestWebhookListenerConstructTakesSecretArnsWithNoDependency(t *testing.T) {
	args := exampleListenerArgs()
	in := listenerInputs(t, fromUpstream)
	for name, arn := range map[string]pulumi.StringPtrInput{
		"seedSecretArn":          args.SeedSecretArn,
		"githubWebhookSecretArn": args.GitHubWebhookSecretArn,
		"slackSigningSecretArn":  args.SlackSigningSecretArn,
	} {
		in[name] = property.New(literal(t, arn.(pulumi.StringInput)))
	}
	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.NoError(t, err)
	requireChildren(t, exampleListenerChildren(t, true), listenerRegistrationChildren(t, m))
}

// A consumer's `webhooks: []` reaches the component through Construct as an empty list, not as a
// missing input, and with none of a webhook's inputs the listener registers the empty list's
// container, every other child as with both webhooks. A consumer that leaves webhooks out is
// refused before anything registers: an omitted list is not read as [].
func TestWebhookListenerConstructTakesAnEmptyWebhooksListButNotAnOmittedOne(t *testing.T) {
	withoutWebhookInputs := func() map[string]property.Value {
		in := listenerInputs(t, fromUpstream)
		for _, name := range []string{"githubWebhookSecretArn", "slackSigningSecretArn", "reviewerAppId", "mentionTrigger"} {
			delete(in, name)
		}
		return in
	}
	t.Run("webhooks []", func(t *testing.T) {
		in := withoutWebhookInputs()
		in["webhooks"] = property.New(property.NewArray(nil))
		require.True(t, in["webhooks"].IsArray())
		m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
		require.NoError(t, err)
		requireChildren(t, listenerChildren(t, "listener-no-webhooks-seed.golden", true), listenerRegistrationChildren(t, m))
	})
	t.Run("webhooks omitted", func(t *testing.T) {
		in := withoutWebhookInputs()
		delete(in, "webhooks")
		m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
		require.ErrorContains(t, err, "envoy-infra:aws:WebhookListener example-listener: webhooks is required: give [] for a listener with no webhook")
		require.Empty(t, m.Types())
	})
}

// A stack output a consumer builds from a component output would preview as changed if the output
// were unknown, so in a preview whose inputs are known every output is known.
func TestWebhookListenerConstructOutputsAreKnownInAPreviewWithKnownInputs(t *testing.T) {
	_, resp, err := construct(t, webhookListenerType, "example-listener", listenerInputs(t, fromUpstream), true)
	require.NoError(t, err)

	got := map[string]any{}
	for k, v := range resp.State.All {
		require.False(t, v.HasComputed(), "output %s is unknown in a preview with known inputs", k)
		got[k] = outputValue(v)
	}
	want := map[string]any{
		"vpcId": subnetsVpc, "subnetIds": []string{"example-subnet-a", "example-subnet-b"},
		"securityGroupId": "example-listener-sg", "clusterArn": "example-cluster-arn",
		"cloudMapNamespaceId": "example-namespace-id", "cloudMapNamespaceName": "example-namespace.internal.example",
		"executionRoleArn": "example-execution-role-arn", "taskRoleArn": "example-task-role-arn",
		"apiTokenSecretArn": listenerSecretArn + "api-token", "alarmTopicArn": alarmTopicArn,
	}
	for k, v := range exampleListenerOutputs {
		want[k] = v
	}
	require.Equal(t, want, got)
}

// An optional field a consumer leaves out is nil at construct, so a listed webhook's missing
// secret is refused there, before the component registers anything.
func TestWebhookListenerConstructRefusesAListedWebhookWithoutItsSecret(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	delete(in, "slackSigningSecretArn")
	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.ErrorContains(t, err, `slackSigningSecretArn is required with webhook "slack"`)
	require.Empty(t, m.Types())
}

// A plain field is for a literal: Construct refuses one whose input carries a dependency, before
// the component registers anything.
func TestWebhookListenerConstructRefusesAPlainFieldFromAnotherResource(t *testing.T) {
	in := listenerInputs(t, fromUpstream)
	in["image"] = fromUpstream(exampleListenerArgs().Image)
	m, _, err := construct(t, webhookListenerType, "example-listener", in, false)
	require.ErrorContains(t, err, "image")
	require.Empty(t, m.Types())
}
