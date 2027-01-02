package rendering

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/listenerwire"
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
	Settings                core.ListenerConfig
	WebhookSettings         core.ListenerWebhooks

	OidcIssuer        string
	OidcAudience      string
	OidcAccounts      []string
	AwsOidcIssuer     string
	AwsOidcAudience   string
	AwsOidcRoles      []string
	DispatchPrincipal string
}

func (e ListenerEnv) Check() error {
	if err := e.webhooks().Check(); err != nil {
		return err
	}
	config, err := e.config()
	if err != nil {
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
	if err := config.Check(); err != nil {
		return err
	}
	_, err = e.identityVariables()
	return err
}

func (e ListenerEnv) webhooks() core.ListenerWebhooks {
	settings := e.WebhookSettings
	settings.Providers = e.Webhooks
	settings.ReviewerAppID = e.ReviewerAppId
	settings.VerdictAppID = e.VerdictAppId
	settings.MentionTrigger = e.MentionTrigger
	return settings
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
	replicas := bus.ReplicasEnvVar + "=" + strconv.Itoa(config.NATSReplicas)
	if i := slices.Index(variables, replicas); i >= 0 {
		variables = append(slices.Delete(variables, i, i+1), replicas)
	}
	webhooks, err := e.webhooks().Env()
	if err != nil {
		return nil, err
	}
	identity, err := e.identityVariables()
	if err != nil {
		return nil, err
	}
	variables = append(variables, webhooks...)
	return append(variables, identity...), nil
}

func (e ListenerEnv) identityVariables() ([]string, error) {
	projectedIssuer := strings.TrimSpace(e.OidcIssuer)
	projectedAudience := strings.TrimSpace(e.OidcAudience)
	switch {
	case projectedIssuer == "" && (e.OidcIssuer != "" || e.OidcAudience != "" || len(e.OidcAccounts) != 0):
		return nil, core.InputErrorf("oidcIssuer", "oidcIssuer is required for projected token authentication")
	case projectedIssuer != "" && projectedAudience == "":
		return nil, core.InputErrorf("oidcAudience", "oidcAudience is required with oidcIssuer")
	}
	issuers, err := oidc.ParseNamedIssuers("oidcIssuer", projectedIssuer)
	if err != nil {
		return nil, core.InputErrorf("oidcIssuer", "%v", err)
	}
	named := len(issuers) != 0 && issuers[0].Name != ""
	awsIssuer := strings.TrimSpace(e.AwsOidcIssuer)
	for _, issuer := range issuers {
		u, err := url.Parse(issuer.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
			return nil, core.InputErrorf("oidcIssuer", "each oidcIssuer entry requires an absolute HTTP or HTTPS URL")
		}
		if issuer.URL == awsIssuer {
			return nil, core.InputErrorf("awsOidcIssuer", "awsOidcIssuer must name a different issuer from oidcIssuer")
		}
	}
	for i, account := range e.OidcAccounts {
		if !listenerProjectedAccount(account, issuers, named) {
			field := fmt.Sprintf("oidcAccounts[%d]", i)
			return nil, core.InputErrorf(field, "%s must be one Kubernetes service account subject for a bare issuer or one subject=issuer entry for a named issuer", field)
		}
	}

	awsAudience := strings.TrimSpace(e.AwsOidcAudience)
	switch {
	case awsIssuer == "" && (e.AwsOidcIssuer != "" || e.AwsOidcAudience != "" || len(e.AwsOidcRoles) != 0):
		return nil, core.InputErrorf("awsOidcIssuer", "awsOidcIssuer is required for AWS role authentication")
	case awsIssuer != "" && awsAudience == "":
		return nil, core.InputErrorf("awsOidcAudience", "awsOidcAudience is required with awsOidcIssuer")
	case awsIssuer != "" && len(e.AwsOidcRoles) == 0:
		return nil, core.InputErrorf("awsOidcRoles", "awsOidcRoles must list at least one IAM role with awsOidcIssuer")
	}
	if awsIssuer != "" {
		if err := awsoidc.IssuerRefusal("awsOidcIssuer", awsIssuer); err != nil {
			return nil, core.InputErrorf("awsOidcIssuer", "%v", err)
		}
	}
	for i, role := range e.AwsOidcRoles {
		if !awsoidc.ValidRoleARN(role) {
			field := fmt.Sprintf("awsOidcRoles[%d]", i)
			return nil, core.InputErrorf(field, "%s must be an exact IAM role ARN", field)
		}
	}

	var env []string
	if projectedIssuer != "" {
		env = append(env, "ENVOY_OIDC_ISSUER="+projectedIssuer, "ENVOY_OIDC_AUDIENCE="+projectedAudience)
		if len(e.OidcAccounts) != 0 {
			env = append(env, "ENVOY_OIDC_ACCOUNTS="+strings.Join(e.OidcAccounts, ","))
		}
	}
	if awsIssuer != "" {
		roles := strings.Join(e.AwsOidcRoles, ",")
		if slices.ContainsFunc(e.AwsOidcRoles, func(role string) bool { return strings.Contains(role, ",") }) {
			roles = core.PyJSON(e.AwsOidcRoles, core.PyJSONOptions{})
		}
		env = append(env, "ENVOY_OIDC_AWS_ISSUER="+awsIssuer, "ENVOY_OIDC_AWS_AUDIENCE="+awsAudience,
			"ENVOY_OIDC_AWS_ROLES="+roles)
	}
	if principal := strings.TrimSpace(e.DispatchPrincipal); principal != "" {
		switch {
		case slices.Contains(e.AwsOidcRoles, principal), slices.Contains(e.OidcAccounts, principal):
		case !named && len(issuers) != 0 && len(e.OidcAccounts) == 0 && listenerProjectedAccount(principal, issuers, false):
		default:
			return nil, core.InputErrorf("dispatchPrincipal", "dispatchPrincipal must name a role or projected subject the listener admits")
		}
		env = append(env, "ENVOY_DISPATCH_PRINCIPAL="+principal)
	}
	return env, nil
}

func listenerProjectedAccount(account string, issuers []oidc.NamedIssuer, named bool) bool {
	if account == "" || strings.Contains(account, ",") || strings.ContainsFunc(account, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return false
	}
	if named {
		subject, name, ok := strings.Cut(account, "=")
		return ok && subject != "" && !awsoidc.ValidRoleARN(subject) &&
			slices.ContainsFunc(issuers, func(issuer oidc.NamedIssuer) bool { return issuer.Name == name })
	}
	rest, prefixed := strings.CutPrefix(account, "system:serviceaccount:")
	namespace, name, found := strings.Cut(rest, ":")
	return prefixed && found && namespace != "" && name != "" && !strings.Contains(name, ":")
}

func (e ListenerEnv) config() (core.ListenerConfig, error) {
	rate, burst, err := core.CheckSenderLimit("", e.SenderMessagesPerMinute, e.SenderMessageBurst)
	if err != nil {
		return core.ListenerConfig{}, err
	}
	config := e.Settings
	config.MachineID, config.Port, config.ListenHost = e.MachineID, ListenerPort, e.ListenHost
	config.NATSReplicas = e.NatsReplicas
	config.SenderMessagesPerMinute, config.SenderMessageBurst = rate, burst
	return config, nil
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
	MountPoints       []core.Object
	Sidecars          []core.Object

	LogGroup string
	Region   string
	EcsExec  bool
}

// ListenerStartPeriod allows the listener to connect and read its first copies.
const ListenerStartPeriod = 300

const listenerWaitForRoleTokens = `attempts=60
for token_file do
    until [ -f "$token_file" ] && [ -r "$token_file" ] && [ -s "$token_file" ]; do
        if [ "$attempts" -eq 0 ]; then
            printf 'listener role-token file did not become readable: %s\n' "$token_file" >&2
            exit 1
        fi
        attempts=$((attempts - 1))
        sleep 2
    done
done
exec "$0"`

func ListenerContainerDefinitions(c ListenerContainer) (string, error) {
	if c.SeedSecretArn != nil && c.Env.Settings.NATSServiceTokenFile != "" {
		return "", core.InputErrorf("seedSecretArn", "seedSecretArn cannot be used with a NATS service token file")
	}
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

	command := []string{"/usr/local/bin/envoy-listener"}
	tokenFiles := slices.DeleteFunc([]string{c.Env.Settings.NATSServiceTokenFile, c.Env.Settings.AgentSecretsAccountTokenFile},
		func(file string) bool { return file == "" })
	if len(tokenFiles) != 0 {
		command = append([]string{listenerWaitForRoleTokens, command[0]}, tokenFiles...)
	}

	listener := core.Object{
		{Key: "name", Value: ListenerContainerName},
		{Key: "image", Value: c.Image},
		{Key: "essential", Value: true},
		{Key: "command", Value: command},
		{Key: "portMappings", Value: []core.Object{portMapping(ListenerPort)}},
		{Key: "environment", Value: variables},
		{Key: "secrets", Value: secrets},
		{Key: "healthCheck", Value: healthCheck(
			fmt.Sprintf(`u="http://$(hostname -i | cut -d' ' -f1):%d"; if [ -e /tmp/has-served ]; then curl -sf "$u/livez"; else h=$(curl -sf "$u/healthz") && case "$h" in *'"status":"%s"'*) ;; *) touch /tmp/has-served;; esac; fi || exit 1`, ListenerPort, listenerwire.HealthStarting), ListenerStartPeriod)},
		{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, ListenerContainerName)},
	}
	if len(tokenFiles) != 0 {
		listener = append(listener, core.Field{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}})
	}
	if len(c.MountPoints) != 0 {
		listener = append(listener, core.Field{Key: "mountPoints", Value: c.MountPoints})
	}
	listener = append(listener, EcsExecLabels(c.EcsExec)...)
	return core.PyJSON(append([]core.Object{listener}, c.Sidecars...), core.PyJSONOptions{EnsureASCII: true}), nil
}
