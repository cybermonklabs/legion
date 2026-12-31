package rendering

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	ListenerPort          = core.DefaultListenerPort
	ListenerContainerName = "envoy-listener"
)

type Webhook struct {
	Name, SecretInput, SecretEnv string
}

var Webhooks = []Webhook{
	{Name: "github", SecretInput: "githubWebhookSecretArn", SecretEnv: "ENVOY_GITHUB_WEBHOOK_SECRET"},
	{Name: "slack", SecretInput: "slackSigningSecretArn", SecretEnv: "ENVOY_SLACK_SIGNING_SECRET"},
}

var supportedWebhooks = [][]string{{}, {"github", "slack"}}

func WebhookOwner(webhooks []string, name string) Owner {
	return Owner{Name: fmt.Sprintf("webhook %q", name), Present: slices.Contains(webhooks, name), Absent: "which webhooks does not list"}
}

type ListenerEnv struct {
	MachineID               string
	NatsUrls                []string
	ListenHost              string
	NatsReplicas            int
	Webhooks                []string
	ReviewerAppId           *string
	VerdictAppId            *string
	MentionTrigger          *string
	SenderMessagesPerMinute *int
	SenderMessageBurst      *int
}

func (e ListenerEnv) Check() error {
	set := func(v *string) bool { return v != nil && strings.TrimSpace(*v) != "" }
	github := WebhookOwner(e.Webhooks, "github")
	if err := CheckOwnedInputs([]OwnedInput{
		{Owner: github, Field: "reviewerAppId", Given: e.ReviewerAppId != nil, Set: set(e.ReviewerAppId)},
		{Owner: github, Field: "mentionTrigger", Given: e.MentionTrigger != nil, Set: set(e.MentionTrigger)},
	}); err != nil {
		return err
	}
	if e.VerdictAppId != nil {
		if !github.Present {
			return core.InputErrorf("verdictAppId", "verdictAppId is given for %s, %s", github.Name, github.Absent)
		}
		if !set(e.VerdictAppId) {
			return core.InputErrorf("verdictAppId", "verdictAppId is blank: give the verdict App's id, or leave it out")
		}
		if !contracts.IsGithubAppID(*e.VerdictAppId) {
			return core.InputErrorf("verdictAppId", "verdictAppId %q is not a GitHub App id: a whole number above 0, with no leading zero", *e.VerdictAppId)
		}
	}
	if !slices.ContainsFunc(supportedWebhooks, func(w []string) bool { return slices.Equal(e.Webhooks, w) }) {
		supported := make([]string, len(supportedWebhooks))
		for i, w := range supportedWebhooks {
			supported[i] = fmt.Sprintf("%q", w)
		}
		return core.InputErrorf("webhooks", "webhooks %q is not supported: this version takes %s", e.Webhooks, strings.Join(supported, " or "))
	}
	config, err := e.config()
	if err != nil {
		return err
	}
	if err := config.Check(); err != nil {
		return err
	}
	if strings.TrimSpace(e.ListenHost) == "" {
		return core.InputErrorf("listenHost", "listenHost is required: the listener binds 127.0.0.1 without it")
	}
	if e.NatsReplicas < 1 {
		return core.InputErrorf("natsReplicas", "natsReplicas %d is below 1", e.NatsReplicas)
	}
	if e.NatsReplicas > bus.MaxReplicas {
		return core.InputErrorf("natsReplicas", "natsReplicas %d is above %d, the most copies NATS keeps", e.NatsReplicas, bus.MaxReplicas)
	}
	return nil
}

func (e ListenerEnv) Variables() ([]string, error) {
	config, err := e.config()
	if err != nil {
		return nil, err
	}
	variables, err := config.Env(e.NatsUrls)
	if err != nil {
		return nil, err
	}
	variables = append(variables, "ENVOY_NATS_REPLICAS="+strconv.Itoa(e.NatsReplicas))
	if len(e.Webhooks) > 0 {
		variables = append(variables, "ENVOY_WEBHOOKS="+strings.Join(e.Webhooks, ","))
	}
	if slices.Contains(e.Webhooks, "github") {
		variables = append(variables,
			"ENVOY_GITHUB_MENTION_TRIGGER="+*e.MentionTrigger,
			"ENVOY_REVIEWER_APP_ID="+*e.ReviewerAppId,
		)
		if e.VerdictAppId != nil {
			variables = append(variables, "ENVOY_VERDICT_APP_ID="+*e.VerdictAppId)
		}
	}
	return variables, nil
}

func (e ListenerEnv) config() (core.ListenerConfig, error) {
	rate, burst, err := core.CheckSenderLimit("", e.SenderMessagesPerMinute, e.SenderMessageBurst)
	if err != nil {
		return core.ListenerConfig{}, err
	}
	return core.ListenerConfig{
		MachineID: e.MachineID, Port: ListenerPort, ListenHost: e.ListenHost,
		SenderMessagesPerMinute: rate, SenderMessageBurst: burst,
	}, nil
}

func SecretReadPolicy(arn string) string {
	return core.PyJSON(core.Object{
		{Key: "Version", Value: "2012-10-17"},
		{Key: "Statement", Value: []core.Object{{
			{Key: "Effect", Value: "Allow"},
			{Key: "Action", Value: []string{"secretsmanager:GetSecretValue"}},
			{Key: "Resource", Value: arn},
		}}},
	}, core.PyJSONOptions{EnsureASCII: true})
}

type ListenerContainer struct {
	Image string
	Env   ListenerEnv

	WebhookSecretArns map[string]string
	ApiTokenSecretArn string
	SeedSecretArn     *string

	LogGroup string
	Region   string
	EcsExec  bool
}

// ListenerStartPeriod allows the listener to connect and read its first copies.
const ListenerStartPeriod = 300

func ListenerContainerDefinitions(c ListenerContainer) (string, error) {
	env, err := c.Env.Variables()
	if err != nil {
		return "", err
	}
	variables := make([]core.Object, len(env))
	for i, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		variables[i] = environment(name, value)
	}

	var secrets []core.Object
	for _, w := range Webhooks {
		if !slices.Contains(c.Env.Webhooks, w.Name) {
			continue
		}
		arn, ok := c.WebhookSecretArns[w.Name]
		if !ok {
			return "", fmt.Errorf("webhook %q is listed with no secret ARN", w.Name)
		}
		secrets = append(secrets, secret(w.SecretEnv, arn))
	}
	secrets = append(secrets, secret("ENVOY_API_TOKEN", c.ApiTokenSecretArn))
	if c.SeedSecretArn != nil {
		secrets = append(secrets, secret(core.EnvNATSSeed, *c.SeedSecretArn))
	}

	listener := core.Object{
		{Key: "name", Value: ListenerContainerName},
		{Key: "image", Value: c.Image},
		{Key: "essential", Value: true},
		{Key: "command", Value: []string{"/usr/local/bin/envoy-listener"}},
		{Key: "portMappings", Value: []core.Object{portMapping(ListenerPort)}},
		{Key: "environment", Value: variables},
		{Key: "secrets", Value: secrets},
		{Key: "healthCheck", Value: healthCheck(
			fmt.Sprintf(`u="http://$(hostname -i | cut -d' ' -f1):%d"; if [ -e /tmp/has-served ]; then curl -sf "$u/livez"; else h=$(curl -sf "$u/healthz") && case "$h" in *'"status":"%s"'*) ;; *) touch /tmp/has-served;; esac; fi || exit 1`, ListenerPort, listenerwire.HealthStarting), ListenerStartPeriod)},
		{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, ListenerContainerName)},
	}
	listener = append(listener, EcsExecLabels(c.EcsExec)...)
	return core.PyJSON([]core.Object{listener}, core.PyJSONOptions{EnsureASCII: true}), nil
}
