package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/roleresolution"
)

// All Dispatch boot settings that name projects use the same whole-key pattern.
var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

func collectBootFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot = collectBootPushFeatures(env, boot, problems)
	boot = collectBootChecksFeatures(env, boot, problems)
	boot = collectBootRedeliverFeatures(env, boot, problems)
	boot = collectBootDeliveryFeatures(env, boot, problems)
	switch strings.TrimSpace(env.get("DISPATCH_SESSION_COPY_FORM")) {
	case "":
	case "on":
		boot.SessionCopyForm = true
	default:
		problems.invalid("DISPATCH_SESSION_COPY_FORM", errors.New("DISPATCH_SESSION_COPY_FORM is neither on nor unset"))
	}
	if step, set := env.lookup("DISPATCH_MIGRATE_STEP"); set {
		switch step {
		case "off":
		case "on":
			boot.MigrateStep = true
		default:
			problems.invalid("DISPATCH_MIGRATE_STEP", fmt.Errorf("DISPATCH_MIGRATE_STEP=%q (expected on or off)", step))
		}
	}
	var err error
	boot.RecipientsByLookup, err = recipientsByLookup(env)
	problems.invalid(recipientsAtCommitSetting, err)
	boot = collectBootIssuesParentStatusRule(env, boot, problems)
	boot.ControllerDeliveryGate, err = settingOn(env, bus.ControllerDeliveryGateEnvVar)
	problems.invalid(bus.ControllerDeliveryGateEnvVar, err)
	boot.WorkerOutboxHold, err = settingOn(env, workerOutboxHoldSetting)
	problems.invalid(workerOutboxHoldSetting, err)
	if boot.WorkerOutboxHold && (!boot.ControllerDeliveryGate || !boot.Roles.Has(dispatchroles.Worker)) && !problems.has(bus.ControllerDeliveryGateEnvVar) {
		problems.add(workerOutboxHoldSetting, "conflict", fmt.Errorf("%s=on requires the worker role and %s=on", workerOutboxHoldSetting, bus.ControllerDeliveryGateEnvVar))
	}
	identityMode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	boot, devSignIn := collectBootIdentityMode(env, boot, identityMode, problems)
	envoyURL := strings.TrimSpace(env.get("ENVOY_URL"))
	if envoyURL == "" {
		envoyURL = defaultEnvoyURL
	}
	if value, err := httpURLSetting("ENVOY_URL", "the Envoy listener's URL", envoyURL); err != nil {
		problems.invalid("ENVOY_URL", err)
	} else {
		boot.EnvoyURL = value
	}

	boot, issuersJudged := collectBootIdentityServiceTokens(env, boot, problems)
	boot = collectBootProjectsFeatures(env, boot, issuersJudged, problems)

	boot = collectBootIdentityAgentSecrets(env, boot, problems)
	collectDeliveries(env, &boot, problems)
	collectResultsGitHub(env, &boot, problems)
	boot.ConversationTreeOff, err = fillOff(env, "DISPATCH_CONVERSATION_TREE")
	problems.invalid("DISPATCH_CONVERSATION_TREE", err)
	boot = collectBootInvocationsFeatures(env, boot, problems)
	boot = collectBootIssuesCreateScope(env, boot, problems)
	boot = collectBootDeploysFeatures(env, boot, problems)
	boot = collectBootIdentityProofOrigins(env, boot, problems)
	// Their hosts beside the canonical origin's are checked once it is read (checkServedOrigins).
	boot.ServedOrigins, err = parseOriginList("DISPATCH_SERVED_ORIGINS", env.get("DISPATCH_SERVED_ORIGINS"))
	problems.invalid("DISPATCH_SERVED_ORIGINS", err)
	boot.FormerOrigins, err = parseOriginList("DISPATCH_FORMER_ORIGINS", env.get("DISPATCH_FORMER_ORIGINS"))
	problems.invalid("DISPATCH_FORMER_ORIGINS", err)
	// Their hosts beside Dispatch's own addresses are checked with those (checkConversationFrameOrigins).
	boot.ConversationFrameOrigins, err = parseConversationFrameOrigins(env.get(conversationFrameSetting))
	problems.invalid(conversationFrameSetting, err)
	boot.TrustedProxyRanges, err = parseTrustedProxyRanges(env.get("DISPATCH_TRUSTED_PROXY_RANGES"))
	problems.invalid("DISPATCH_TRUSTED_PROXY_RANGES", err)
	if problems.stop() {
		return boot
	}
	boot = collectBootEmbedqueueFeatures(env, boot, problems)
	if problems.stop() {
		return boot
	}
	boot = collectBootGoingFeatures(env, boot, problems)
	if problems.stop() {
		return boot
	}
	boot = collectBootAPIFeatures(env, boot, problems)
	boot = collectBootSearchReranker(env, boot, problems)
	signInHasNoReader(env, boot.Embedder.Place, problems)
	collectBootEmbedqueueDevEmbedder(boot, devSignIn, problems)
	boot = collectBootIdentityDevSignIn(env, boot, devSignIn, problems)
	// The test intake override is the one RUM setting refused: without a local fixture it conflicts
	// with the listener and identity, and with one it must be a loopback origin.
	localRUMFixture := boot.DevSignIn || (boot.IdentityHeader != "" && routes.LoopbackHostPort(boot.ListenAddr))
	// Beside a refused DISPATCH_DEV_SIGNIN, whose fix 1 is a local fixture, or a refused
	// DISPATCH_IDENTITY or listen setting under which a fix may leave header identity on a loopback
	// listener, the override is judged as a local fixture judges it: what that refuses, every fix
	// refuses.
	headerIdentity := boot.IdentityHeader != "" || identityModeRefusal(identityMode) != nil
	judgedLocal := localRUMFixture || problems.has("DISPATCH_DEV_SIGNIN") ||
		(headerIdentity && listenMayBeLoopback(env, boot.ListenAddr))
	if boot.RUM, err = resolveRUMConfig(env, judgedLocal); err != nil {
		class := "invalid"
		if !judgedLocal {
			class = "conflict"
		}
		problems.add("DISPATCH_TEST_RUM_INTAKE_ORIGIN", class, err)
	}
	boot = collectBootTelemetryFeatures(env, boot, problems)
	return collectBootAgentsFeatures(env, boot, problems)
}

func collectDeliveries(env settingValues, boot *bootConfig, problems *settingProblems) {
	var calls bool
	if boot.RoleDelivery, calls = deliveryValue(env, roleDeliverySetting, roleDeliveryService, *boot, problems); calls {
		boot.RoleCaller = callerAt(roleDeliverySetting+"="+roleDeliveryService, "the role service", *boot, problems)
	}
	if boot.SessionDelivery, calls = deliveryValue(env, sessionDeliverySetting, sessionDeliveryEnvoy, *boot, problems); calls {
		callerAt(sessionDeliverySetting+"="+sessionDeliveryEnvoy, "Envoy's endpoints for sessions", *boot, problems)
	}
}

func deliveryValue(env settingValues, setting, native string, boot bootConfig, problems *settingProblems) (value string, calls bool) {
	value, err := roleresolution.Delivery(env.lookup, setting, native)
	switch {
	case err != nil:
		problems.invalid(setting, err)
		return value, false
	case value == deliveryListener:
		return value, false
	case boot.NATSDisabled:
		problems.invalid(setting, fmt.Errorf("%s=%s requires NATS; unset DISPATCH_NATS_DISABLED", setting, native))
		return value, false
	}
	return value, true
}

func callerAt(choice, asked string, boot bootConfig, problems *settingProblems) dispatchenvoy.RoleCaller {
	if boot.MachineID == "" {
		problems.add(machineIDSetting, "required", fmt.Errorf("%s is required at %s: Dispatch asks %s under that id", machineIDSetting, choice, asked))
		return dispatchenvoy.RoleCaller{}
	}
	caller, err := dispatchenvoy.NewRoleCaller(boot.MachineID)
	if err != nil {
		problems.invalid(machineIDSetting, fmt.Errorf("%s is no id for %s, where it is one word with no dot: %w", machineIDSetting, choice, err))
	}
	return caller
}

// rumIntakeHosts are Datadog's supported production sites and their Browser SDK intake hosts.
var rumIntakeHosts = map[string]string{
	"datadoghq.com":     "browser-intake-datadoghq.com",
	"us3.datadoghq.com": "browser-intake-us3-datadoghq.com",
	"us5.datadoghq.com": "browser-intake-us5-datadoghq.com",
	"datadoghq.eu":      "browser-intake-datadoghq.eu",
	"ddog-gov.com":      "browser-intake-ddog-gov.com",
	"us2.ddog-gov.com":  "browser-intake-us2-ddog-gov.com",
	"ap1.datadoghq.com": "browser-intake-ap1-datadoghq.com",
	"ap2.datadoghq.com": "browser-intake-ap2-datadoghq.com",
	"uk1.datadoghq.com": "browser-intake-uk1-datadoghq.com",
}

// resolveRUMConfig refuses unsafe test overrides even when the production settings disable RUM.
// Neither a refusal nor a warning includes setting values. The override, dispatchd-test's
// DISPATCH_TEST_RUM_INTAKE_ORIGIN, is read by aroundRUMConfig; the production build's twin reads
// none, since refuseTestSettings has refused the setting by then.
func resolveRUMConfig(env settingValues, localFixture bool) (*routes.RUMConfig, error) {
	return aroundRUMConfig(env, localFixture, readRUMConfig(env))
}

func readRUMConfig(env settingValues) *routes.RUMConfig {
	const siteSetting = "DISPATCH_RUM_SITE"
	var config routes.RUMConfig
	missing := make([]string, 0, 4)
	for _, setting := range []struct {
		name   string
		target *string
	}{
		{"DISPATCH_RUM_APPLICATION_ID", &config.ApplicationID},
		{"DISPATCH_RUM_CLIENT_TOKEN", &config.ClientToken},
		{siteSetting, &config.Site},
		{"DISPATCH_RUM_ENV", &config.Env},
	} {
		*setting.target = strings.TrimSpace(env.get(setting.name))
		if *setting.target == "" {
			missing = append(missing, setting.name)
		}
	}
	if config == (routes.RUMConfig{}) {
		return nil
	}
	host := rumIntakeHosts[config.Site]
	if len(missing) != 0 || host == "" {
		attrs := make([]slog.Attr, 0, 2)
		if len(missing) != 0 {
			attrs = append(attrs, slog.String("missing", strings.Join(missing, ", ")))
		}
		if config.Site != "" && host == "" {
			attrs = append(attrs, slog.String("unsupported", siteSetting))
		}
		slog.LogAttrs(context.Background(), slog.LevelWarn, "dispatch: browser RUM disabled", attrs...)
		return nil
	}
	config.IntakeOrigin = url.URL{Scheme: "https", Host: host}
	return &config
}

// devSignInFence is the dev sign-in fence over the environment; devSignInLoadedFence covers what
// main loads after it. With the flag any loopback client signs in as any person it names, so the
// process must listen, keep its data and reach the services that act on a human's word (NATS, the
// secrets broker, the Envoy listener that delivers mentions and messages, GitHub as the App) on
// this machine alone, and sign its cookies with a key no production server holds: one of its own,
// or one derived from DISPATCH_DEV_SIGNIN_SHARED_KEY under a dev-only label (sessionSigningKey),
// which the other processes of its harness derive too and a production server never signs with.
func devSignInFence(boot bootConfig, env settingValues, problems *settingProblems) {
	if (boot.IdentityHeader != "" || boot.IAPAudience != "") && !problems.has("DISPATCH_IDENTITY") {
		problems.add("DISPATCH_IDENTITY", "conflict", errors.New("DISPATCH_DEV_SIGNIN=1 mints session cookies, so DISPATCH_IDENTITY must be cookie"))
	}
	if boot.SignInIssuer != "" {
		err := errors.New("DISPATCH_DEV_SIGNIN=1 signs people in without the sign-in issuer, so DISPATCH_SIGNIN_* must be unset: a loopback server holds no sign-in client secret")
		for _, setting := range signInSettings(boot) {
			if setting.value != "" && !problems.has(setting.name) {
				problems.add(setting.name, "conflict", err)
			}
		}
	}
	if boot.ListenAddr != "" && !routes.LoopbackHostPort(boot.ListenAddr) {
		if boot.ListenSocket != nil {
			problems.invalid("DISPATCH_LISTEN_FD", fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: %s, must be on 127.0.0.1 or [::1]", boot.ListenSocket))
		} else {
			problems.invalid("DISPATCH_LISTEN_HOST", fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: DISPATCH_LISTEN_HOST=%q (listen address %q) must be 127.0.0.1 or [::1]", env.get("DISPATCH_LISTEN_HOST"), boot.ListenAddr))
		}
	}
	if !problems.stop() && !problems.has("DATABASE_URL") {
		problems.invalid("DATABASE_URL", loopbackDatabase(boot.DatabaseURL))
	}
	if !boot.SigningKey.Empty() {
		problems.add("DISPATCH_SIGNING_KEY", "conflict", errors.New("DISPATCH_DEV_SIGNIN=1 signs cookies with a key generated for this process, or derived from DISPATCH_DEV_SIGNIN_SHARED_KEY when the processes of one local harness share their cookies; unset DISPATCH_SIGNING_KEY"))
	}
	if !boot.NATSDisabled && env.get(bus.AllowRemoteEnvVar) == "1" {
		problems.add(bus.AllowRemoteEnvVar, "conflict", fmt.Errorf("DISPATCH_DEV_SIGNIN=1 publishes to this machine's NATS only: unset %s, or set DISPATCH_NATS_DISABLED=1", bus.AllowRemoteEnvVar))
	}
	if boot.AgentSecretsURL != "" && !routes.LoopbackURL(boot.AgentSecretsURL) {
		problems.invalid("DISPATCH_AGENT_SECRETS_URL", fmt.Errorf("DISPATCH_DEV_SIGNIN=1 decides credential requests on this machine's secrets broker only: DISPATCH_AGENT_SECRETS_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(boot.AgentSecretsURL)))
	}
	if boot.EnvoyURL != "" && !routes.LoopbackURL(boot.EnvoyURL) {
		problems.invalid("ENVOY_URL", fmt.Errorf("DISPATCH_DEV_SIGNIN=1 delivers through this machine's Envoy listener only: ENVOY_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(boot.EnvoyURL)))
	}
}

// devSignInLoadedFence is the dev sign-in fence over what main loads after the environment: the
// dashboard origin from envoy.json, and the GitHub App from the environment or the data dir's
// app.json. With the flag a loopback client acts as any person it names, and a person can make the
// App act: saving an architecture source has the App probe and import the repository the caller
// names. The private key is the credential that acts (githubapp.New builds no client without it,
// the App JWT names the client ID, and nothing sends the numeric App ID), so:
//   - a key from app.json, where a developer keeps the real App's key, is refused whatever the
//     base;
//   - a key from the environment may sign calls only to a loopback host. That checks the host, not
//     what listens there: every App call hands a signed App JWT to whatever owns the port, so the
//     key must be a throwaway, as the one packages/dispatch/e2e/run-server.sh generates.
//
// The merge-group cancel App's key (boot.CancelApp) acts too, and comes from the environment
// alone (DISPATCH_CANCEL_APP_PEM_B64), so it is held to the second rule.
func devSignInLoadedFence(boot bootConfig, serverURL string, app *auth.AppConfig, source appCredentialSource) error {
	if !boot.DevSignIn {
		return nil
	}
	if _, err := routes.DevSignInOrigin(serverURL); err != nil {
		return err
	}
	if err := devSignInAppFence(boot, app, source); err != nil {
		return err
	}
	return devSignInCancelAppFence(boot)
}

// loopbackDatabase refuses a DATABASE_URL with a host that is not this machine: the data a
// dev-sign-in server serves to any local process must be a scratch database here. pgx parses
// both the URL and the key=value forms, multi-host lists included, exactly as store.Open will. A
// DSN pgx cannot parse is named through pgdsn.ConnectError, never by pgx's text, which quotes it;
// resolveBootConfig has refused one whose host would hold part of a password (pgdsn.Refusal).
func loopbackDatabase(databaseURL string) error {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return pgdsn.ConnectError(store.DSNSetting, databaseURL, err)
	}
	hosts := []string{config.Host}
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		if !strings.HasPrefix(host, "/") && !routes.LoopbackName(host) {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 serves a loopback database only: DATABASE_URL names host %q", host)
		}
	}
	return nil
}

// parseTrustedProxyRanges reads DISPATCH_TRUSTED_PROXY_RANGES: each comma-separated entry,
// trimmed, a range cipheraddr.TrustedRange takes: a CIDR, IPv4 or IPv6 but no IPv4-mapped IPv6 prefix,
// which no peer's address is ever inside, written as the network it names (10.129.0.0/23, not
// 10.129.0.5/23, so the setting trusts what it says), with a prefix longer than /0, since
// 0.0.0.0/0 or ::/0 would trust every peer's X-Forwarded-For and let any caller pick the address
// it is logged and rate limited by. A value of nothing but whitespace is unset. It refuses an
// empty entry and any other, naming the entry by its position; nil for none.
func parseTrustedProxyRanges(value string) ([]netip.Prefix, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	ranges := make([]netip.Prefix, len(entries))
	for index, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d is empty", index+1, len(entries))
		}
		prefix, err := cipheraddr.TrustedRange(entry)
		switch {
		case errors.Is(err, cipheraddr.ErrRangeNotCIDR):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d must be a CIDR such as 192.0.2.0/24 or 2001:db8::/64", index+1, len(entries))
		case errors.Is(err, cipheraddr.ErrRangeMapped):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d is an IPv4-mapped IPv6 prefix, which no peer's address is ever inside, since the server reads each peer's address as the IPv4 address it holds: write it as an IPv4 prefix", index+1, len(entries))
		case errors.Is(err, cipheraddr.ErrRangeNotNetwork):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d must be written as the network it names, %s", index+1, len(entries), prefix.Masked())
		case errors.Is(err, cipheraddr.ErrRangeEveryPeer):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d trusts every peer's X-Forwarded-For, so any caller would pick the address it is logged and rate limited by: name the proxies' own ranges", index+1, len(entries))
		}
		ranges[index] = prefix
	}
	return ranges, nil
}

func devSignInAppFence(boot bootConfig, app *auth.AppConfig, source appCredentialSource) error {
	if app == nil || app.PEM == "" {
		return nil
	}
	if source.Path != "" {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 refuses the App private key in %s, whatever DISPATCH_GITHUB_API_BASE names: that file is where the real App's key is kept, and with the flag any loopback client can have the App sign calls. Pass a throwaway App in the environment instead (DISPATCH_APP_CLIENT_ID and a generated DISPATCH_APP_PEM_B64, which take precedence over app.json), with DISPATCH_GITHUB_API_BASE naming a GitHub fake on a loopback host, as packages/dispatch/e2e/run-server.sh does", source.Path)
	}
	if !routes.LoopbackURL(boot.GitHubAPIBase) {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the App private key (DISPATCH_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(boot.GitHubAPIBase))
	}
	return nil
}

// devSignInCancelAppFence holds the merge-group cancel App's key (boot.CancelApp), which comes from
// the environment alone (DISPATCH_CANCEL_APP_PEM_B64), to devSignInLoadedFence's second rule: with
// DISPATCH_DEV_SIGNIN=1 it signs calls only to a loopback host.
func devSignInCancelAppFence(boot bootConfig) error {
	if boot.CancelApp == nil || routes.LoopbackURL(boot.GitHubAPIBase) {
		return nil
	}
	return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the merge-group cancel App's private key (DISPATCH_CANCEL_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(boot.GitHubAPIBase))
}
