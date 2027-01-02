package render_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	awsprovider "github.com/sjawhar/envoy/infra/aws-provider"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	envoynats "github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/infra/render"
)

const (
	taskDefinitionType = "aws:ecs/taskDefinition:TaskDefinition"
	metricFilterType   = "aws:cloudwatch/logMetricFilter:LogMetricFilter"
	placeholderArn     = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/"
)

func run(args ...string) (stdout, stderr string, code int) {
	var out, errs bytes.Buffer
	code = render.Command(args, &out, &errs)
	return out.String(), errs.String(), code
}

func registered(t *testing.T, construct func(*pulumi.Context, pulumi.ResourceOption) error) *pulumitest.Mocks {
	t.Helper()
	m := &pulumitest.Mocks{ProviderVersions: map[string]string{"aws": awsprovider.Read().Version}}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
		if err != nil {
			return err
		}
		return construct(ctx, pulumi.Providers(prov))
	}))
	return m
}

func container(t *testing.T, m *pulumitest.Mocks, name string) map[string]any {
	t.Helper()
	var containers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(m.One(t, taskDefinitionType).Inputs["containerDefinitions"].StringValue()), &containers))
	for _, c := range containers {
		if c["name"] == name {
			return c
		}
	}
	require.Failf(t, "no container", "the task definition has no container %q", name)
	return nil
}

func writeFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "authorization.json")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

const (
	authServiceJSON = `{"name": "example-auth", "nkey": "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4", ` +
		`"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}, "hasSeed": true}`
	calloutJSON = `"callout": {"issuer": "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", ` +
		`"xkey": "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", "serviceUser": "example-auth"}`
)

const authorizationJSON = `{
  "users": [
    {
      "name": "example-listener",
      "nkey": "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO",
      "publish": {"allow": ["envoy.example.>"], "deny": ["envoy.example.private"]},
      "subscribe": {"allow": ["_INBOX.>", "notifications.café.>"]},
      "hasSeed": true
    },
    {
      "name": "example-daemon",
      "nkey": "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG",
      "publish": {"allow": ["$JS.API.>"]},
      "subscribe": {"allow": ["_INBOX.>", "legion.work workers"]},
      "hasSeed": true
    },
    {
      "name": "example-fallback",
      "nkey": "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD",
      "publish": {"allow": ["envoy.public.request"]},
      "subscribe": {"allow": ["envoy.public.reply"]}
    },
    {"name": "example-pending", "hasSeed": true},
    ` + authServiceJSON + `
  ],
  "noAuthUser": "example-fallback",
  ` + calloutJSON + `
}`

func authServiceUser() envoyaws.UserArgs {
	return envoyaws.UserArgs{
		Name:      "example-auth",
		NKey:      "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4",
		Publish:   &envoynats.RulesArgs{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: &envoynats.RulesArgs{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		HasSeed:   true,
	}
}

func authCallout() *envoynats.AuthCalloutArgs {
	return &envoynats.AuthCalloutArgs{
		Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
		XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
		ServiceUser: "example-auth",
	}
}

func exampleAuthorization() *envoyaws.AuthorizationArgs {
	return &envoyaws.AuthorizationArgs{
		Users: []envoyaws.UserArgs{
			{
				Name:      "example-listener",
				NKey:      "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO",
				Publish:   &envoynats.RulesArgs{Allow: []string{"envoy.example.>"}, Deny: []string{"envoy.example.private"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX.>", "notifications.café.>"}},
				HasSeed:   true,
			},
			{
				Name:      "example-daemon",
				NKey:      "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG",
				Publish:   &envoynats.RulesArgs{Allow: []string{"$JS.API.>"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX.>", "legion.work workers"}},
				HasSeed:   true,
			},
			{
				Name:      "example-fallback",
				NKey:      "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD",
				Publish:   &envoynats.RulesArgs{Allow: []string{"envoy.public.request"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"envoy.public.reply"}},
			},
			{Name: "example-pending", HasSeed: true},
			authServiceUser(),
		},
		NoAuthUser: "example-fallback",
		Callout:    authCallout(),
	}
}

func natsArgs() *envoyaws.NatsServiceArgs {
	return &envoyaws.NatsServiceArgs{
		Authorization: exampleAuthorization(),
		ConfigHeader:  []string{"Rendered by envoy-infra from placeholder inputs.", "Public keys only."},
		ServerArgs:    []string{"--jetstream", "--store_dir", "/data", "--port", "4222", "--http_port", "8222"},
		ConfigPath:    pulumi.StringRef("/tmp/nats-server.conf"),

		NatsImage:              "example.registry/nats@sha256:" + strings.Repeat("0", 64),
		TailscaleImage:         "example.registry/tailscale@sha256:" + strings.Repeat("0", 64),
		TailnetHostname:        "example-bus",
		TailnetTags:            []string{"tag:example-a"},
		TailnetClientSecretArn: pulumi.String(placeholderArn + "tailnet-oauth"),

		NatsReplicas: pulumi.IntRef(1),

		Region:           "example-region-1",
		VpcId:            pulumi.String("example-vpc"),
		SubnetIds:        []pulumi.StringInput{pulumi.String("example-subnet-a")},
		SecurityGroupId:  pulumi.String("example-nats-sg"),
		ClusterArn:       pulumi.String("example-cluster-arn"),
		ExecutionRoleArn: pulumi.String("example-execution-role-arn"),
		TaskRoleArn:      pulumi.String("example-task-role-arn"),

		CloudMapNamespaceId:        pulumi.String("example-namespace-id"),
		CloudMapNamespaceName:      pulumi.String("example-namespace.internal.example"),
		CloudMapServiceName:        "example-bus",
		CloudMapServiceLogicalName: "example-nats-cloudmap",

		Family:           "example-nats-family",
		LogGroupName:     "/ecs/example-nats",
		LogRetentionDays: pulumi.IntRef(7),
		Cpu:              "256",
		Memory:           "1024",
		PlatformVersion:  "LATEST",

		BaseTags:                      map[string]string{"project": "example-project"},
		MetricNamespace:               "example/NATS",
		MetricFilterLogicalNamePrefix: "example-bus",
	}
}

func listenerArgs() *envoyaws.WebhookListenerArgs {
	return &envoyaws.WebhookListenerArgs{
		MachineID: "example-machine",
		NatsUrls:  pulumi.ToStringArray([]string{"nats://example-bus.example-namespace.internal.example:4222"}),
		Image:     "example.registry/envoy@sha256:" + strings.Repeat("0", 64),
		Region:    "example-region-1",

		ApiTokenSecretArn:       pulumi.String(placeholderArn + "api-token"),
		ApiTokenSecretVersionId: pulumi.String("example-token-version"),
		SeedSecretArn:           pulumi.String(placeholderArn + "nats-seed"),
		Webhooks:                []string{"github", "slack"},
		GitHubWebhookSecretArn:  pulumi.String(placeholderArn + "github-webhook"),
		SlackSigningSecretArn:   pulumi.String(placeholderArn + "slack-signing"),
		ReviewerAppId:           pulumi.StringRef("1234567"),

		ClusterArn:        pulumi.String("example-cluster-arn"),
		ExecutionRoleArn:  pulumi.String("example-execution-role-arn"),
		ExecutionRoleName: pulumi.String("example-execution-role"),
		TaskRoleArn:       pulumi.String("example-task-role-arn"),
		SubnetIds:         []pulumi.StringInput{pulumi.String("example-subnet-a")},
		SecurityGroupId:   pulumi.String("example-listener-sg"),
		TargetGroupArn:    pulumi.String("example-target-group-arn"),

		CloudMapNamespaceId:        pulumi.String("example-namespace-id"),
		CloudMapNamespaceName:      pulumi.String("example-namespace.internal.example"),
		CloudMapServiceName:        "example-hooks",
		CloudMapServiceLogicalName: "example-listener-cloudmap",

		Family:           "example-listener-family",
		LogGroupName:     "/ecs/example-listener",
		LogRetentionDays: pulumi.IntRef(7),
		Cpu:              "256",
		Memory:           "512",

		ListenHost:     "0.0.0.0",
		NatsReplicas:   pulumi.IntRef(1),
		MentionTrigger: pulumi.StringRef("@legion"),

		AlarmTopicArn:   pulumi.String("arn:aws:sns:example-region-1:000000000000:example-alarms"),
		BaseTags:        map[string]string{"project": "example-project"},
		MetricNamespace: "example/EnvoyListener",
		NatsServiceArn:  pulumi.String("example-nats-service-arn"),
	}
}

func flags(name string, values ...string) []string {
	var args []string
	for _, v := range values {
		args = append(args, "--"+name, v)
	}
	return args
}

// If this test fails because it is brittle, delete it.
func TestNatsStartScriptIsTheScriptNatsServiceLaunches(t *testing.T) {
	for _, c := range []struct {
		name          string
		file          string
		authorization *envoyaws.AuthorizationArgs
		header        []string
		serverArgs    []string
		configPath    string
		memberConfig  string
		maxFileStore  *int
	}{
		{
			name:          "header lines, server arguments and a fallback user",
			file:          authorizationJSON,
			authorization: exampleAuthorization(),
			header:        []string{"Rendered by envoy-infra from placeholder inputs.", "Public keys only."},
			serverArgs:    []string{"--jetstream", "--store_dir", "/data", "--port", "4222", "--http_port", "8222"},
			configPath:    "/tmp/nats-server.conf",
			memberConfig:  `{"name":"example-bus","primary":true,"maxFileStoreGb":9}`,
			maxFileStore:  pulumi.IntRef(9),
		},
		{
			name:   "no header line, one server argument, no fallback user",
			header: []string{},
			file: `{"users": [{"name": "example-host-a", "nkey": "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", ` +
				`"publish": {"allow": ["envoy.host-a.>"]}, "subscribe": {"allow": [">"]}, "hasSeed": true}, ` + authServiceJSON + `], ` + calloutJSON + `}`,
			authorization: &envoyaws.AuthorizationArgs{Callout: authCallout(), Users: []envoyaws.UserArgs{{
				Name:      "example-host-a",
				NKey:      "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO",
				Publish:   &envoynats.RulesArgs{Allow: []string{"envoy.host-a.>"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{">"}},
				HasSeed:   true,
			}, authServiceUser()}},
			serverArgs:   []string{"--jetstream"},
			configPath:   "/etc/nats/example server.conf",
			memberConfig: `{"name":"example-bus","primary":true}`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"nats-start-script", "--authorization-file", writeFile(t, c.file)}, flags("config-header", c.header...)...)
			member := writeFile(t, c.memberConfig)
			args = append(append(args, flags("server-arg", c.serverArgs...)...), "--config-path", c.configPath, "--member-config", member)
			stdout, stderr, code := run(args...)
			require.Equal(t, 0, code, stderr)
			require.Empty(t, stderr)

			in := natsArgs()
			in.Authorization, in.ConfigHeader, in.ServerArgs, in.ConfigPath = c.authorization, c.header, c.serverArgs, pulumi.StringRef(c.configPath)
			in.MaxFileStoreGb = c.maxFileStore
			m := registered(t, func(ctx *pulumi.Context, opts pulumi.ResourceOption) error {
				_, err := envoyaws.NewNatsService(ctx, "example-nats", in, opts)
				return err
			})
			nats := container(t, m, "nats")
			require.Equal(t, []any{"/bin/sh", "-c"}, nats["entryPoint"])
			require.Equal(t, []any{stdout}, nats["command"])
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestWebhookListenerEnvIsTheEnvironmentWebhookListenerRegisters(t *testing.T) {
	for _, c := range []struct {
		name           string
		natsUrls       []string
		listenHost     string
		replicas       int
		webhooks       []string
		trigger, appID string
		verdictApp     string
		want           string
	}{
		{
			name:       "a remote NATS server",
			natsUrls:   []string{"nats://example-bus.example-namespace.internal.example:4222"},
			listenHost: "0.0.0.0", replicas: 1,
			webhooks: []string{"github", "slack"}, trigger: "@legion", appID: "1234567",
			want: "PORT=9020\n" +
				"ENVOY_LISTEN_HOST=0.0.0.0\n" +
				"ENVOY_MACHINE_ID=example-machine\n" +
				"NATS_URLS=nats://example-bus.example-namespace.internal.example:4222\n" +
				"ENVOY_ALLOW_REMOTE_NATS=1\n" +
				"ENVOY_NATS_REPLICAS=1\n" +
				"ENVOY_WEBHOOKS=github,slack\n" +
				"ENVOY_GITHUB_MENTION_TRIGGER=@legion\n" +
				"ENVOY_REVIEWER_APP_ID=1234567\n",
		},
		{
			name:       "two loopback NATS servers",
			natsUrls:   []string{"nats://127.0.0.1:4222", "nats://localhost:4223"},
			listenHost: "::", replicas: 3,
			webhooks: []string{"github", "slack"}, trigger: "@example-bot", appID: "7654321",
			want: "PORT=9020\n" +
				"ENVOY_LISTEN_HOST=::\n" +
				"ENVOY_MACHINE_ID=example-machine\n" +
				"NATS_URLS=nats://127.0.0.1:4222,nats://localhost:4223\n" +
				"ENVOY_NATS_REPLICAS=3\n" +
				"ENVOY_WEBHOOKS=github,slack\n" +
				"ENVOY_GITHUB_MENTION_TRIGGER=@example-bot\n" +
				"ENVOY_REVIEWER_APP_ID=7654321\n",
		},
		{
			name:       "a verdict App",
			natsUrls:   []string{"nats://example-bus.example-namespace.internal.example:4222"},
			listenHost: "0.0.0.0", replicas: 1,
			webhooks: []string{"github", "slack"}, trigger: "@legion", appID: "1234567", verdictApp: "5341240",
			want: "PORT=9020\n" +
				"ENVOY_LISTEN_HOST=0.0.0.0\n" +
				"ENVOY_MACHINE_ID=example-machine\n" +
				"NATS_URLS=nats://example-bus.example-namespace.internal.example:4222\n" +
				"ENVOY_ALLOW_REMOTE_NATS=1\n" +
				"ENVOY_NATS_REPLICAS=1\n" +
				"ENVOY_WEBHOOKS=github,slack\n" +
				"ENVOY_GITHUB_MENTION_TRIGGER=@legion\n" +
				"ENVOY_REVIEWER_APP_ID=1234567\n" +
				"ENVOY_VERDICT_APP_ID=5341240\n",
		},
		{
			name:       "no webhook",
			natsUrls:   []string{"nats://example-bus.example-namespace.internal.example:4222"},
			listenHost: "0.0.0.0", replicas: 1,
			webhooks: []string{},
			want: "PORT=9020\n" +
				"ENVOY_LISTEN_HOST=0.0.0.0\n" +
				"ENVOY_MACHINE_ID=example-machine\n" +
				"NATS_URLS=nats://example-bus.example-namespace.internal.example:4222\n" +
				"ENVOY_ALLOW_REMOTE_NATS=1\n" +
				"ENVOY_NATS_REPLICAS=1\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			github := slices.Contains(c.webhooks, "github")
			args := append([]string{"webhook-listener-env", "--machine-id", "example-machine"}, flags("nats-url", c.natsUrls...)...)
			args = append(args, flags("webhook", c.webhooks...)...)
			if github {
				args = append(args, "--reviewer-app-id", c.appID, "--mention-trigger", c.trigger)
			}
			if c.verdictApp != "" {
				args = append(args, "--verdict-app-id", c.verdictApp)
			}
			args = append(args, "--listen-host", c.listenHost,
				"--nats-replicas", strconv.Itoa(c.replicas))
			stdout, stderr, code := run(args...)
			require.Equal(t, 0, code, stderr)
			require.Empty(t, stderr)
			require.Equal(t, c.want, stdout)

			in := listenerArgs()
			in.NatsUrls = pulumi.ToStringArray(c.natsUrls)
			in.ListenHost, in.NatsReplicas = c.listenHost, pulumi.IntRef(c.replicas)
			in.Webhooks = c.webhooks
			in.MentionTrigger, in.ReviewerAppId = pulumi.StringRef(c.trigger), pulumi.StringRef(c.appID)
			if !github {
				in.GitHubWebhookSecretArn, in.MentionTrigger, in.ReviewerAppId = nil, nil, nil
			}
			if c.verdictApp != "" {
				in.VerdictAppId = pulumi.StringRef(c.verdictApp)
			}
			if !slices.Contains(c.webhooks, "slack") {
				in.SlackSigningSecretArn = nil
			}
			m := registered(t, func(ctx *pulumi.Context, opts pulumi.ResourceOption) error {
				_, err := envoyaws.NewWebhookListener(ctx, "example-listener", in, opts)
				return err
			})
			var env strings.Builder
			for _, v := range container(t, m, "envoy-listener")["environment"].([]any) {
				variable := v.(map[string]any)
				env.WriteString(variable["name"].(string) + "=" + variable["value"].(string) + "\n")
			}
			require.Equal(t, env.String(), stdout)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestWebhookListenerEnvSenderMessageFlags(t *testing.T) {
	for _, c := range []struct {
		name        string
		rate, burst *int
		want        []string
	}{
		{"no sender flag", nil, nil, nil},
		{"a rate alone", pulumi.IntRef(4), nil, []string{"ENVOY_SENDER_MESSAGES_PER_MINUTE=4"}},
		{"a rate and a burst", pulumi.IntRef(4), pulumi.IntRef(8), []string{"ENVOY_SENDER_MESSAGES_PER_MINUTE=4", "ENVOY_SENDER_MESSAGE_BURST=8"}},
	} {
		t.Run("webhook-listener-env prints "+c.name, func(t *testing.T) {
			var set []string
			if c.rate != nil {
				set = append(set, "--sender-messages-per-minute", strconv.Itoa(*c.rate))
			}
			if c.burst != nil {
				set = append(set, "--sender-message-burst", strconv.Itoa(*c.burst))
			}
			stdout, stderr, code := run(listenerFlags(nil, set...)...)
			require.Equal(t, 0, code, stderr)
			require.Empty(t, stderr)
			want := []string{
				"PORT=9020",
				"ENVOY_LISTEN_HOST=0.0.0.0",
				"ENVOY_MACHINE_ID=example-machine",
				"NATS_URLS=nats://example-bus.example-namespace.internal.example:4222",
				"ENVOY_ALLOW_REMOTE_NATS=1",
			}
			want = append(want, c.want...)
			want = append(want,
				"ENVOY_NATS_REPLICAS=1",
				"ENVOY_WEBHOOKS=github,slack",
				"ENVOY_GITHUB_MENTION_TRIGGER=@legion",
				"ENVOY_REVIEWER_APP_ID=1234567",
			)
			require.Equal(t, strings.Join(want, "\n")+"\n", stdout)

			in := listenerArgs()
			in.SenderMessagesPerMinute, in.SenderMessageBurst = c.rate, c.burst
			m := registered(t, func(ctx *pulumi.Context, opts pulumi.ResourceOption) error {
				_, err := envoyaws.NewWebhookListener(ctx, "example-listener", in, opts)
				return err
			})
			var env strings.Builder
			for _, v := range container(t, m, "envoy-listener")["environment"].([]any) {
				variable := v.(map[string]any)
				env.WriteString(variable["name"].(string) + "=" + variable["value"].(string) + "\n")
			}
			require.Equal(t, env.String(), stdout)
		})
	}
	requireRefused(t, []refusal{
		{
			name: "webhook-listener-env refuses --sender-messages-per-minute 0",
			args: listenerFlags(nil, "--sender-messages-per-minute", "0"),
			want: "refused: --sender-messages-per-minute: senderMessagesPerMinute 0 is outside 1-60000",
		},
		{
			name: "webhook-listener-env refuses --sender-messages-per-minute 60001",
			args: listenerFlags(nil, "--sender-messages-per-minute", "60001"),
			want: "refused: --sender-messages-per-minute: senderMessagesPerMinute 60001 is outside 1-60000",
		},
		{
			name: "webhook-listener-env refuses --sender-message-burst 0",
			args: listenerFlags(nil, "--sender-messages-per-minute", "4", "--sender-message-burst", "0"),
			want: "refused: --sender-message-burst: senderMessageBurst 0 is below 1",
		},
		{
			name: "webhook-listener-env refuses --sender-message-burst with no rate",
			args: listenerFlags(nil, "--sender-message-burst", "8"),
			want: "refused: --sender-message-burst: senderMessageBurst is given without senderMessagesPerMinute",
		},
	})
}

type filter struct {
	LogicalName     string `json:"logicalName"`
	Pattern         string `json:"pattern"`
	MetricName      string `json:"metricName"`
	MetricNamespace string `json:"metricNamespace"`
}

// If this test fails because it is brittle, delete it.
func TestMetricFiltersAreTheFiltersEachComponentRegisters(t *testing.T) {
	for _, c := range []struct {
		component, prefix, namespace string
		count                        int
		construct                    func(*pulumi.Context, pulumi.ResourceOption) error
	}{
		{
			component: "nats-service", prefix: "example-bus", namespace: "example/NATS", count: 4,
			construct: func(ctx *pulumi.Context, opts pulumi.ResourceOption) error {
				in := natsArgs()
				in.MetricFilterLogicalNamePrefix, in.MetricNamespace = "example-bus", "example/NATS"
				_, err := envoyaws.NewNatsService(ctx, "example-nats", in, opts)
				return err
			},
		},
		{
			component: "webhook-listener", prefix: "example-hooks", namespace: "example/EnvoyListener", count: 6,
			construct: func(ctx *pulumi.Context, opts pulumi.ResourceOption) error {
				in := listenerArgs()
				in.MetricNamespace = "example/EnvoyListener"
				_, err := envoyaws.NewWebhookListener(ctx, "example-hooks", in, opts)
				return err
			},
		},
	} {
		t.Run(c.component, func(t *testing.T) {
			stdout, stderr, code := run("metric-filters", "--component", c.component,
				"--metric-namespace", c.namespace, "--logical-name-prefix", c.prefix, "--json")
			require.Equal(t, 0, code, stderr)
			require.Empty(t, stderr)
			decoder := json.NewDecoder(strings.NewReader(stdout))
			decoder.DisallowUnknownFields()
			var rendered []filter
			require.NoError(t, decoder.Decode(&rendered))
			require.False(t, decoder.More(), "one JSON value")

			var want []filter
			for _, r := range registered(t, c.construct).Registrations() {
				if r.Type != metricFilterType {
					continue
				}
				transformation := r.Inputs["metricTransformation"].ObjectValue()
				want = append(want, filter{
					LogicalName:     r.Name,
					Pattern:         r.Inputs["pattern"].StringValue(),
					MetricName:      transformation["name"].StringValue(),
					MetricNamespace: transformation["namespace"].StringValue(),
				})
			}
			require.Len(t, want, c.count)
			require.ElementsMatch(t, want, rendered)
			for _, f := range rendered {
				require.True(t, strings.HasPrefix(f.LogicalName, c.prefix+"-"), f.LogicalName)
			}
		})
	}
}

type refusal struct {
	name  string
	args  []string
	want  string
	usage bool
}

func requireRefused(t *testing.T, rows []refusal) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, code := run(row.args...)
			require.Equal(t, 2, code, stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, row.want)
			require.Equal(t, row.usage, strings.Contains(stderr, "usage: envoy-infra render"), "the usage is printed exactly on a usage error: %q", stderr)
		})
	}
}

func TestNatsStartScriptRefusals(t *testing.T) {
	valid := writeFile(t, authorizationJSON)
	with := func(file string, rest ...string) []string {
		return append([]string{"nats-start-script", "--authorization-file", file, "--config-path", "/tmp/nats-server.conf"}, rest...)
	}
	requireRefused(t, []refusal{
		{
			name: "no --authorization-file", usage: true,
			args: []string{"nats-start-script", "--config-path", "/tmp/nats-server.conf"},
			want: "envoy-infra render nats-start-script: --authorization-file is required",
		},
		{
			name: "no --config-path", usage: true,
			args: []string{"nats-start-script", "--authorization-file", valid},
			want: "envoy-infra render nats-start-script: --config-path is required",
		},
		{
			name: "an argument after the flags", usage: true,
			args: with(valid, "extra"),
			want: "envoy-infra render nats-start-script: unexpected arguments after the flags",
		},
		{
			name: "an --authorization-file that does not exist",
			args: with(filepath.Join(t.TempDir(), "absent.json")),
			want: "refused: --authorization-file: open ",
		},
		{
			name: "an --authorization-file that is not JSON",
			args: with(writeFile(t, "users: []")),
			want: "refused: --authorization-file: ",
		},
		{
			name: "an --authorization-file with a field the input does not have",
			args: with(writeFile(t, `{"users": [{"name": "example-host-a", "seed": "x"}]}`)),
			want: `refused: --authorization-file: json: unknown field "seed"`,
		},
		{
			name: "an --authorization-file with a top-level key in another case",
			args: with(writeFile(t, strings.Replace(authorizationJSON, `"users"`, `"USERS"`, 1))),
			want: `refused: --authorization-file: key "USERS" is spelled "users" in the schema`,
		},
		{
			name: "an --authorization-file with a user's key in another case",
			args: with(writeFile(t, strings.Replace(authorizationJSON, `"nkey"`, `"NKey"`, 1))),
			want: `refused: --authorization-file: users[0]: key "NKey" is spelled "nkey" in the schema`,
		},
		{
			name: "a case-folded alias overwrites an authorization object",
			args: with(writeFile(t, strings.TrimSuffix(authorizationJSON, "}")+`,"protectedConsumers":{},"protectedconsumers":null}`)),
			want: `refused: --authorization-file: key "protectedconsumers" is spelled "protectedConsumers" in the schema`,
		},
		{
			name: "a case-folded alias replaces an authorization array",
			args: with(writeFile(t, strings.TrimSuffix(authorizationJSON, "}")+`,"staticPublishDeny":["example.a"],"staticpublishdeny":[]}`)),
			want: `refused: --authorization-file: key "staticpublishdeny" is spelled "staticPublishDeny" in the schema`,
		},
		{
			name: "an --authorization-file with a rule's key in another case",
			args: with(writeFile(t, strings.Replace(authorizationJSON, `"allow"`, `"Allow"`, 1))),
			want: `refused: --authorization-file: users[0].publish: key "Allow" is spelled "allow" in the schema`,
		},
		{
			name: "an --authorization-file holding two values",
			args: with(writeFile(t, authorizationJSON+"\n{}")),
			want: "refused: --authorization-file: holds something after its JSON value",
		},
		{
			name: "an --authorization-file with a stray bracket after its value",
			args: with(writeFile(t, authorizationJSON+"]")),
			want: "refused: --authorization-file: holds something after its JSON value",
		},
		{
			name: "an authorization the component refuses",
			args: with(writeFile(t, `{"users": [], `+calloutJSON+`}`)),
			want: "refused: --authorization-file: authorization: users: at least one user is required",
		},
		{
			name: "a legacy startup file grants a protected subject",
			args: with(writeFile(t, strings.Replace(authorizationJSON, `"envoy.example.>"`, `"notifications.>"`, 1))),
			want: "its publish rules admit notifications.envoy.hold.barrier",
		},
		{
			name: "a cluster member config with no file-store limit",
			args: with(valid, "--member-config", writeFile(t, `{"name":"example-bus","primary":true,"cluster":"example-hub"}`)),
			want: "refused: --member-config: maxFileStoreGb",
		},
		{
			name: "a member config uses a format placeholder in the cluster name",
			args: with(valid, "--member-config", writeFile(t, `{"name":"example-bus","primary":true,"maxFileStoreGb":9,"cluster":"example-%s"}`)),
			want: "refused: --member-config: cluster must contain only letters, digits, hyphens and underscores",
		},
		{
			name: "a null authorization",
			args: with(writeFile(t, `null`)),
			want: "refused: --authorization-file: authorization: callout is required",
		},
		{
			name: "an empty --config-path",
			args: []string{"nats-start-script", "--authorization-file", valid, "--config-path", ""},
			want: "refused: --config-path: configPath is required with authorization",
		},
		{
			name: "a --config-header line holding a line break",
			args: with(valid, "--config-header", "one\ntwo"),
			want: "refused: --config-header: configHeader: header[0] holds a line break",
		},
		{
			name: "a --server-arg that sets a password beside the rendered users",
			args: with(valid, "--server-arg", "--jetstream", "--server-arg", "--pass=example"),
			want: "refused: --server-arg: serverArgs[1] sets nats-server's -pass, which sets a password beside the rendered nkey users",
		},
	})
}

func TestNatsStartScriptChecksAnonymousSubjectScope(t *testing.T) {
	t.Parallel()
	const protectedDenies = `"deny":["notifications.envoy.hold.barrier","notifications.envoy.mailbox.hold.barrier","notifications.envoy.mailbox.role.*.hold.barrier","$JS.FC.KV_envoy_context_records.>","$JS.FC._.*.KV_envoy_context_records.>"]`
	for _, row := range []struct {
		name      string
		publish   string
		subscribe string
		refuse    string
	}{
		{"unrestricted anonymous user", `{"allow":[">"],` + protectedDenies + `}`, `{"allow":["envoy.public.reply"]}`, "publish.allow[0]"},
		{"wildcards covering all subject lengths", `{"allow":["*","*.>"],` + protectedDenies + `}`, `{"allow":["envoy.public.reply"]}`, "publish.allow[0]"},
		{"unscoped queue subscription with a wildcard deny", `{"allow":["envoy.public.request"]}`, `{"allow":["*.> workers"],"deny":["private.>"]}`, "subscribe.allow[0]"},
		{"scoped anonymous subjects with a wildcard deny", `{"allow":["public.>"],"deny":["*.private.>"]}`, `{"allow":["public.* workers"]}`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := writeFile(t, fmt.Sprintf(`{
  "users": [
    {"name":"example-authenticated","nkey":"UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO","publish":{"allow":["envoy.authenticated.>"]},"subscribe":{"allow":[">"]},"hasSeed":true},
    {"name":"example-fallback","nkey":"UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD","publish":%s,"subscribe":%s},
    `+authServiceJSON+`
  ],
  "noAuthUser":"example-fallback",
  `+calloutJSON+`
}`, row.publish, row.subscribe))
			stdout, stderr, code := run("nats-start-script", "--authorization-file", file, "--config-path", "/tmp/nats-server.conf")
			if row.refuse != "" {
				require.Equal(t, 2, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
				require.Empty(t, stdout)
				require.Contains(t, stderr, "refused: --authorization-file: authorization.noAuthUser")
				require.Contains(t, stderr, row.refuse)
				return
			}
			require.Zero(t, code, stderr)
			require.Empty(t, stderr)
			require.Contains(t, stdout, `no_auth_user: "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD"`)
			require.Contains(t, stdout, `"publish": {"allow": ["public.>"], "deny": ["*.private.>"]}`)
			require.Contains(t, stdout, `"subscribe": {"allow": ["public.* workers"]}`)
			require.Contains(t, stdout, `"publish": {"allow": ["envoy.authenticated.>"]}, "subscribe": {"allow": [">"]}`)
		})
	}
}

func listenerFlags(drop []string, set ...string) []string {
	given := map[string][]string{
		"machine-id":      {"example-machine"},
		"nats-url":        {"nats://example-bus.example-namespace.internal.example:4222"},
		"webhook":         {"github", "slack"},
		"reviewer-app-id": {"1234567"},
		"mention-trigger": {"@legion"},
		"listen-host":     {"0.0.0.0"},
		"nats-replicas":   {"1"},
	}
	args := []string{"webhook-listener-env"}
	for _, name := range []string{"machine-id", "nats-url", "webhook", "reviewer-app-id", "mention-trigger", "listen-host", "nats-replicas"} {
		if !slices.Contains(drop, name) {
			args = append(args, flags(name, given[name]...)...)
		}
	}
	return append(args, set...)
}

func TestWebhookListenerEnvRendersWebhookControls(t *testing.T) {
	t.Parallel()
	args := listenerFlags([]string{"webhook", "reviewer-app-id", "mention-trigger"},
		"--webhook", "github",
		"--verdict-app-id", "1234",
		"--merge-window-app-id", "2345",
		"--merge-bot-app-id", "3456",
		"--webhook-body-budget", "8388608",
		"--ci-lane", "--github-ci-copies", "--github-bodies", "--github-repository-cache",
		"--github-merge-state-form", "--github-repository-renames", "owner/old=owner/new")
	stdout, stderr, code := run(args...)
	require.Zero(t, code, stderr)
	require.Empty(t, stderr)
	lines := strings.Split(stdout, "\n")
	require.Contains(t, lines, "ENVOY_WEBHOOKS=github")
	require.Contains(t, lines, "ENVOY_VERDICT_APP_ID=1234")
	require.Contains(t, lines, "ENVOY_MERGE_WINDOW_APP_ID=2345")
	require.Contains(t, lines, "ENVOY_MERGE_BOT_APP_ID=3456")
	require.Contains(t, lines, "ENVOY_WEBHOOK_BODY_BUDGET=8388608")
	require.Contains(t, lines, "ENVOY_CI_LANE=on")
	require.Contains(t, lines, "ENVOY_GITHUB_CI_COPIES=on")
	require.Contains(t, lines, "ENVOY_GITHUB_BODIES=on")
	require.Contains(t, lines, "ENVOY_GITHUB_REPOSITORY_CACHE=on")
	require.Contains(t, lines, "ENVOY_GITHUB_MERGE_STATE_FORM=on")
	require.Contains(t, lines, "ENVOY_GITHUB_REPOSITORY_RENAMES=owner/old=owner/new")
}

func TestWebhookListenerEnvRefusals(t *testing.T) {
	requireRefused(t, []refusal{
		{
			name: "duplicate --webhook github",
			args: listenerFlags([]string{"webhook"}, "--webhook", "github", "--webhook", "github"),
			want: `refused: --webhook: webhooks lists "github" more than once`,
		},
		{
			name: "--webhook github without either App ID",
			args: listenerFlags([]string{"reviewer-app-id"}),
			want: `refused: --verdict-app-id: verdictAppId or the legacy reviewerAppId is required with webhook "github"`,
		},
		{
			name: "--webhook github with an invalid body budget",
			args: listenerFlags(nil, "--webhook-body-budget", "-1"),
			want: `refused: --webhook-body-budget: webhookBodyBudget must be a positive number of bytes`,
		},
		{
			name: "a '%' in --machine-id",
			args: listenerFlags([]string{"machine-id"}, "--machine-id", "example%2Emachine"),
			want: "refused: --machine-id: machineId holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names",
		},
		{
			name: "a blank second --nats-url",
			args: listenerFlags(nil, "--nats-url", " "),
			want: "refused: --nats-url: natsUrls[1] is empty",
		},
		{
			name: "a blank --listen-host",
			args: listenerFlags([]string{"listen-host"}, "--listen-host", " "),
			want: "refused: --listen-host: listenHost is required",
		},
		{
			name: "--nats-replicas 0",
			args: listenerFlags([]string{"nats-replicas"}, "--nats-replicas", "0"),
			want: "refused: --nats-replicas: natsReplicas 0 is below 1",
		},
		{
			name: "--nats-replicas 6",
			args: listenerFlags([]string{"nats-replicas"}, "--nats-replicas", "6"),
			want: "refused: --nats-replicas: natsReplicas 6 is above 5, the most copies NATS keeps",
		},
		{
			name: "a line break in --listen-host, refused by core.ListenerConfig.Check",
			args: listenerFlags([]string{"listen-host"}, "--listen-host", "0.0.0.0\n"),
			want: `refused: --listen-host: listenHost contains a control character: "0.0.0.0\n"`,
		},
		{
			name: "a line break in --mention-trigger",
			args: listenerFlags([]string{"mention-trigger"}, "--mention-trigger", "@leg\nion"),
			want: "refused: --mention-trigger: mentionTrigger contains a control character",
		},
		{
			name: "a line break in --reviewer-app-id",
			args: listenerFlags([]string{"reviewer-app-id"}, "--reviewer-app-id", "123\n4567"),
			want: "refused: --reviewer-app-id: reviewerAppId contains a control character",
		},
		{
			name: "a --verdict-app-id that is not a GitHub App id",
			args: listenerFlags(nil, "--verdict-app-id", "not-a-number"),
			want: `refused: --verdict-app-id: verdictAppId "not-a-number" is not a GitHub App id: a whole number above 0, with no leading zero`,
		},
		{
			name: "no --machine-id", usage: true,
			args: listenerFlags([]string{"machine-id"}),
			want: "envoy-infra render webhook-listener-env: --machine-id is required",
		},
		{
			name: "no --listen-host", usage: true,
			args: listenerFlags([]string{"listen-host"}),
			want: "envoy-infra render webhook-listener-env: --listen-host is required",
		},
		{
			name: "no --nats-replicas", usage: true,
			args: listenerFlags([]string{"nats-replicas"}),
			want: "envoy-infra render webhook-listener-env: --nats-replicas is required",
		},
		{
			name: "a --nats-replicas that is not a number", usage: true,
			args: listenerFlags([]string{"nats-replicas"}, "--nats-replicas", "two"),
			want: "envoy-infra render webhook-listener-env: --nats-replicas: a malformed value (not echoed: a seed may have been pasted there)",
		},
		{
			name: "an argument after the flags", usage: true,
			args: listenerFlags(nil, "extra"),
			want: "envoy-infra render webhook-listener-env: unexpected arguments after the flags",
		},
	})
}

func TestMetricFiltersRefusals(t *testing.T) {
	with := func(drop string, rest ...string) []string {
		args := []string{"metric-filters"}
		for _, f := range [][]string{
			{"--component", "nats-service"}, {"--metric-namespace", "example/NATS"}, {"--logical-name-prefix", "example-bus"}, {"--json"},
		} {
			if f[0] != drop {
				args = append(args, f...)
			}
		}
		return append(args, rest...)
	}
	requireRefused(t, []refusal{
		{name: "no --component", usage: true, args: with("--component"), want: "envoy-infra render metric-filters: --component is required"},
		{
			name: "a component that has no filters", usage: true,
			args: with("--component", "--component", "host-listener"),
			want: "envoy-infra render metric-filters: --component is nats-service, webhook-listener or dispatch",
		},
		{name: "no --metric-namespace", usage: true, args: with("--metric-namespace"), want: "envoy-infra render metric-filters: --metric-namespace is required"},
		{name: "no --logical-name-prefix", usage: true, args: with("--logical-name-prefix"), want: "envoy-infra render metric-filters: --logical-name-prefix is required"},
		{name: "no --json", usage: true, args: with("--json"), want: "envoy-infra render metric-filters: --json is required"},
		{name: "an argument after the flags", usage: true, args: with("", "extra"), want: "envoy-infra render metric-filters: unexpected arguments after the flags"},
		{name: "--broker for a component with no broker", usage: true, args: with("", "--broker"), want: "envoy-infra render metric-filters: --broker is a dispatch flag: a nats-service has no broker input"},
	})
}

type brokenStdout struct{}

func (brokenStdout) Write([]byte) (int, error) {
	return 0, errors.New("write /dev/stdout: no space left on device")
}

func TestRenderReportsARenderingItCannotPrint(t *testing.T) {
	for _, args := range [][]string{
		{"nats-start-script", "--authorization-file", writeFile(t, authorizationJSON), "--config-path", "/tmp/nats-server.conf"},
		listenerFlags(nil),
		{"metric-filters", "--component", "nats-service", "--metric-namespace", "example/NATS", "--logical-name-prefix", "example-bus", "--json"},
	} {
		t.Run(args[0], func(t *testing.T) {
			var stderr bytes.Buffer
			require.Equal(t, 1, render.Command(args, brokenStdout{}, &stderr), stderr.String())
			require.Contains(t, stderr.String(), "no space left on device")
		})
	}
}

const (
	testSeed = "SUAKYRHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD43IZY"
	nearSeed = "SUAKYAHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD43IZY"
)

func percentEncoded(text string) string {
	var b strings.Builder
	for i := range len(text) {
		fmt.Fprintf(&b, "%%%02X", text[i])
	}
	return b.String()
}

func requireNoSeed(t *testing.T, stream, text string) {
	t.Helper()
	joined := strings.Map(func(r rune) rune {
		if strings.ContainsRune(".-_ \t\r\n", r) {
			return -1
		}
		return unicode.ToUpper(r)
	}, text)
	for i := range len(testSeed) - 11 {
		require.NotContains(t, joined, testSeed[i:i+12], "%s holds part of the seed", stream)
	}
	require.NotContains(t, strings.ToUpper(text), percentEncoded(testSeed[:12]), "%s holds part of the seed, percent-encoded", stream)
}

func TestRenderNeverEchoesASeed(t *testing.T) {
	require.Equal(t, testSeed[:5]+"A"+testSeed[6:], nearSeed)
	lower := strings.ToLower(testSeed)
	split := func(v, sep string) string { return v[:len(v)/2] + sep + v[len(v)/2:] }
	const seedFlag = ": an nkey seed, which is never an argument (not echoed)"
	const seedInFile = ": an nkey seed, which the file never holds (not echoed)"
	const malformed = "a flag this command does not take, or a malformed one (not echoed: a seed may have been pasted there)"
	const malformedValue = ": a malformed value (not echoed: a seed may have been pasted there)"
	nats := func(file string, rest ...string) []string {
		return append([]string{"nats-start-script", "--authorization-file", file, "--config-path", "/tmp/nats-server.conf"}, rest...)
	}
	filters := func(rest ...string) []string {
		return append([]string{"metric-filters", "--component", "nats-service"}, rest...)
	}
	valid := writeFile(t, authorizationJSON)
	seededPath := filepath.Join(t.TempDir(), testSeed+".json")
	require.NoError(t, os.WriteFile(seededPath, []byte(authorizationJSON), 0o600))
	inFile := func(old, new string) string {
		require.Equal(t, 1, strings.Count(authorizationJSON, old), "%q occurs once", old)
		return writeFile(t, strings.Replace(authorizationJSON, old, new, 1))
	}

	for _, row := range []refusal{
		{name: "--machine-id", args: listenerFlags([]string{"machine-id"}, "--machine-id", testSeed), want: "refused: --machine-id" + seedFlag},
		{
			name: "--nats-url, in its userinfo",
			args: listenerFlags([]string{"nats-url"}, "--nats-url", "nats://"+testSeed+"@hub.internal.example:4222"),
			want: "refused: --nats-url" + seedFlag,
		},
		{
			name: "--nats-url, percent-encoded in its path",
			args: listenerFlags([]string{"nats-url"}, "--nats-url", "nats://hub.internal.example:4222/"+percentEncoded(testSeed)),
			want: "refused: --nats-url" + seedFlag,
		},
		{name: "--reviewer-app-id", args: listenerFlags([]string{"reviewer-app-id"}, "--reviewer-app-id", testSeed), want: "refused: --reviewer-app-id" + seedFlag},
		{name: "--verdict-app-id", args: listenerFlags(nil, "--verdict-app-id", testSeed), want: "refused: --verdict-app-id" + seedFlag},
		{name: "--mention-trigger", args: listenerFlags([]string{"mention-trigger"}, "--mention-trigger", "@"+testSeed), want: "refused: --mention-trigger" + seedFlag},
		{name: "--listen-host", args: listenerFlags([]string{"listen-host"}, "--listen-host", testSeed), want: "refused: --listen-host" + seedFlag},
		{name: "--machine-id, lowercase", args: listenerFlags([]string{"machine-id"}, "--machine-id", lower), want: "refused: --machine-id" + seedFlag},
		{
			name: "--nats-url's host, split across DNS labels",
			args: listenerFlags([]string{"nats-url"}, "--nats-url", "nats://"+split(testSeed, ".")+".example:4222"),
			want: "refused: --nats-url" + seedFlag,
		},
		{
			name: "--machine-id and --mention-trigger, both named",
			args: listenerFlags([]string{"machine-id", "mention-trigger"}, "--machine-id", testSeed, "--mention-trigger", testSeed),
			want: "refused: --machine-id, --mention-trigger" + seedFlag,
		},
		{name: "--config-header", args: nats(valid, "--config-header", "Rendered for "+testSeed), want: "refused: --config-header" + seedFlag},
		{name: "--config-header, split by a space", args: nats(valid, "--config-header", "Rendered for "+split(testSeed, " ")), want: "refused: --config-header" + seedFlag},
		{name: "--server-arg", args: nats(valid, "--server-arg", "--server_name="+testSeed), want: "refused: --server-arg" + seedFlag},
		{name: "--config-path", args: nats(valid, "--config-path", "/tmp/"+testSeed+".conf"), want: "refused: --config-path" + seedFlag},
		{name: "--authorization-file's path", args: nats(seededPath), want: "refused: --authorization-file" + seedFlag},
		{
			name: "--logical-name-prefix",
			args: filters("--metric-namespace", "example/NATS", "--logical-name-prefix", testSeed, "--json"),
			want: "refused: --logical-name-prefix" + seedFlag,
		},
		{
			name: "--metric-namespace",
			args: filters("--metric-namespace", "example/"+testSeed, "--logical-name-prefix", "example-bus", "--json"),
			want: "refused: --metric-namespace" + seedFlag,
		},
		{
			name: "--logical-name-prefix, lowercase and split by a dash",
			args: filters("--metric-namespace", "example/NATS", "--logical-name-prefix", split(lower, "-"), "--json"),
			want: "refused: --logical-name-prefix" + seedFlag,
		},
		{
			name: "an undefined flag word", usage: true,
			args: listenerFlags(nil, "--"+testSeed),
			want: "envoy-infra render webhook-listener-env: " + malformed,
		},
		{
			name: "an undefined flag word, lowercase", usage: true,
			args: listenerFlags(nil, "--"+lower),
			want: "envoy-infra render webhook-listener-env: " + malformed,
		},
		{
			name: "an undefined flag word with a value", usage: true,
			args: nats(valid, "-"+testSeed+"=1"),
			want: "envoy-infra render nats-start-script: " + malformed,
		},
		{
			name: "--nats-replicas, which is no number", usage: true,
			args: listenerFlags([]string{"nats-replicas"}, "--nats-replicas", testSeed),
			want: "envoy-infra render webhook-listener-env: --nats-replicas" + malformedValue,
		},
		{
			name: "--nats-replicas, which is no number, lowercase", usage: true,
			args: listenerFlags([]string{"nats-replicas"}, "--nats-replicas", lower),
			want: "envoy-infra render webhook-listener-env: --nats-replicas" + malformedValue,
		},
		{
			name: "--json, which is no boolean", usage: true,
			args: filters("--metric-namespace", "example/NATS", "--logical-name-prefix", "example-bus", "--json="+testSeed),
			want: "envoy-infra render metric-filters: --json" + malformedValue,
		},
		{name: "--webhook, which webhooks quotes", args: listenerFlags([]string{"webhook"}, "--webhook", testSeed), want: "refused: --webhook" + seedFlag},
		{
			name: "--listen-host, which its control-character refusal quotes",
			args: listenerFlags([]string{"listen-host"}, "--listen-host", testSeed+"\n"),
			want: "refused: --listen-host" + seedFlag,
		},
		{
			name: "a user's name in --authorization-file",
			args: nats(inFile(`"name": "example-listener"`, `"name": "`+testSeed+`"`)),
			want: "refused: --authorization-file: users[0].name" + seedInFile,
		},
		{
			name: "a user's name in --authorization-file, lowercase",
			args: nats(inFile(`"name": "example-listener"`, `"name": "`+lower+`"`)),
			want: "refused: --authorization-file: users[0].name" + seedInFile,
		},
		{
			name: "a user's nkey in --authorization-file",
			args: nats(inFile("UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", testSeed)),
			want: "refused: --authorization-file: users[0].nkey" + seedInFile,
		},
		{
			name: "a publish subject in --authorization-file",
			args: nats(inFile(`"envoy.example.>"`, `"envoy.`+testSeed+`.>"`)),
			want: "refused: --authorization-file: users[0].publish.allow[0]" + seedInFile,
		},
		{
			name: "a publish subject in --authorization-file, split across subject tokens",
			args: nats(inFile(`"envoy.example.>"`, `"envoy.`+split(testSeed, ".")+`.>"`)),
			want: "refused: --authorization-file: users[0].publish.allow[0]" + seedInFile,
		},
		{
			name: "a publish deny in --authorization-file",
			args: nats(inFile(`"envoy.example.private"`, `"envoy.`+testSeed+`"`)),
			want: "refused: --authorization-file: users[0].publish.deny[0]" + seedInFile,
		},
		{
			name: "a subscribe queue group in --authorization-file",
			args: nats(inFile(`"legion.work workers"`, `"legion.work `+testSeed+`"`)),
			want: "refused: --authorization-file: users[1].subscribe.allow[1]" + seedInFile,
		},
		{
			name: "noAuthUser in --authorization-file",
			args: nats(inFile(`"noAuthUser": "example-fallback"`, `"noAuthUser": "`+testSeed+`"`)),
			want: "refused: --authorization-file: noAuthUser" + seedInFile,
		},
		{
			name: "a key in --authorization-file",
			args: nats(inFile(`"hasSeed": true
    },
    {
      "name": "example-daemon"`, `"`+testSeed+`": true
    },
    {
      "name": "example-daemon"`)),
			want: "refused: --authorization-file: users[0]: a key holding an nkey seed (not echoed)",
		},
		{
			name: "--authorization-file that is not JSON",
			args: nats(writeFile(t, `{"users": `+testSeed+`}`)),
			want: "refused: --authorization-file" + seedInFile,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, code := run(row.args...)
			require.Equal(t, 2, code, stderr)
			require.Empty(t, stdout)
			require.Contains(t, stderr, row.want)
			require.Equal(t, row.usage, strings.Contains(stderr, "usage: envoy-infra render"), "the usage is printed exactly on a usage error: %q", stderr)
			requireNoSeed(t, "stderr", stderr)
			requireNoSeed(t, "stdout", stdout)
		})
	}

	nearFile := writeFile(t, strings.Replace(authorizationJSON, `"envoy.example.>"`, `"envoy.`+nearSeed+`.>"`, 1))
	nearPath := filepath.Join(t.TempDir(), nearSeed+".json")
	require.NoError(t, os.WriteFile(nearPath, []byte(authorizationJSON), 0o600))
	nearSplit := split(strings.ToLower(nearSeed), "-")
	for _, control := range []struct {
		name, shows string
		args        []string
	}{
		{"webhook-listener-env", nearSeed, listenerFlags([]string{"machine-id", "mention-trigger"}, "--machine-id", nearSeed, "--mention-trigger", "@"+nearSeed)},
		{"webhook-listener-env, lowercase and split", nearSplit, listenerFlags([]string{"machine-id"}, "--machine-id", nearSplit)},
		{"nats-start-script", nearSeed, nats(nearFile, "--config-header", "Rendered for "+nearSeed, "--server-arg", "--server_name="+nearSeed)},
		{"nats-start-script, by a path", nearSeed, nats(nearPath, "--config-path", "/tmp/"+nearSeed+".conf")},
		{"metric-filters", nearSeed, filters("--metric-namespace", "example/NATS", "--logical-name-prefix", nearSeed, "--json")},
	} {
		t.Run("control: "+control.name, func(t *testing.T) {
			stdout, stderr, code := run(control.args...)
			require.Equal(t, 0, code, stderr)
			require.Empty(t, stderr)
			require.Contains(t, stdout, control.shows)
		})
	}
}

func TestRenderUsage(t *testing.T) {
	requireRefused(t, []refusal{
		{name: "no subcommand", usage: true, args: nil, want: "envoy-infra render: a subcommand is required"},
		{
			name: "a subcommand render does not have", usage: true, args: []string{"seed"},
			want: "envoy-infra render: the subcommand is nats-start-script, webhook-listener-env or metric-filters",
		},
	})
	for _, args := range [][]string{
		{"--help"}, {"nats-start-script", "--help"}, {"webhook-listener-env", "-h"}, {"metric-filters", "--help"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, code := run(args...)
			require.Equal(t, 0, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, "usage: envoy-infra render")
		})
	}
}
