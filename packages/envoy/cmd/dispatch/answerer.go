package main

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	// placeAnswererAzure is DISPATCH_ANSWERER=azure: a chat deployment of an Azure AI Foundry
	// resource, signed in to with the shared federated credential.
	placeAnswererAzure = "azure"
	// placeAnswererEndpoint is DISPATCH_ANSWERER=endpoint: any OpenAI-shaped chat completions
	// service, which presents the bearer token a file holds.
	placeAnswererEndpoint = "endpoint"
	// azureChatSettingPrefix begins the name of every setting only DISPATCH_ANSWERER=azure reads.
	azureChatSettingPrefix = "DISPATCH_AZURE_CHAT_"
	// chatSettingPrefix begins the name of every setting only DISPATCH_ANSWERER=endpoint reads.
	chatSettingPrefix = "DISPATCH_CHAT_"
)

// answererConfig is where Dispatch's server generates text, as resolveAnswerer checked it. Place
// is "" (no model configured), placeAnswererAzure or placeAnswererEndpoint; Endpoint, Model and
// TokensPerMinute belong to both places, and the rest belongs to one place and is empty under the
// other.
type answererConfig struct {
	Place           string
	Endpoint        string
	Model           string
	APIVersion      string
	Scope           string
	TokensPerMinute int
	TokenFile       string
	TenantID        string
	ClientID        string
	FederatedToken  string
}

// resolveAnswerer reads DISPATCH_ANSWERER and the settings of the place it names, and refuses,
// naming the setting, every shape the answerer could not be built from or would silently ignore:
// a place other than azure or endpoint; a setting of the group the chosen place does not read;
// the shared Azure sign-in with no reader of it; and, under each place, a setting that is missing
// or malformed. The shared sign-in has three kinds of reader: the embedder when embedderPlace is
// azure, the answerer when it is azure, and each model group whose kind is azure
// (modelGroupsReadSignIn). A deployment may embed on Bedrock and answer on Azure, or run only a
// model group on Azure, and the three are then read by whichever reads them. It calls nothing and
// reads no file, so a model service that is down, or a token file that is not written yet, never
// refuses boot.
func resolveAnswerer(env settingValues, embedderPlace string) (answererConfig, error) {
	place := strings.TrimSpace(env.get("DISPATCH_ANSWERER"))
	switch place {
	case "", placeAnswererAzure, placeAnswererEndpoint:
	default:
		return answererConfig{}, fmt.Errorf("DISPATCH_ANSWERER=%q (expected azure or endpoint)", place)
	}
	chosen := "DISPATCH_ANSWERER is unset"
	if place != "" {
		chosen = "DISPATCH_ANSWERER is " + place
	}
	if place != placeAnswererAzure {
		if set := settingsSet(env, azureChatSettingPrefix); len(set) > 0 {
			return answererConfig{}, fmt.Errorf("%s set, but %s: the DISPATCH_AZURE_CHAT_* settings are read only with DISPATCH_ANSWERER=azure", strings.Join(set, ", "), chosen)
		}
		if embedderPlace != embed.PlaceAzure && !modelGroupsReadSignIn(env) {
			if set := readAzureSignIn(env).set; len(set) > 0 {
				return answererConfig{}, fmt.Errorf("%s set, but neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure and no model group's kind is azure: the shared Azure sign-in is read by the embedder or the answerer that is azure, and by each azure model group", strings.Join(set, ", "))
			}
		}
	}
	if place != placeAnswererEndpoint {
		if set := settingsSet(env, chatSettingPrefix); len(set) > 0 {
			return answererConfig{}, fmt.Errorf("%s set, but %s: the DISPATCH_CHAT_* settings are read only with DISPATCH_ANSWERER=endpoint", strings.Join(set, ", "), chosen)
		}
	}
	switch place {
	case placeAnswererAzure:
		return resolveAzureAnswerer(env)
	case placeAnswererEndpoint:
		return resolveEndpointAnswerer(env)
	}
	return answererConfig{}, nil
}

// chatEndpoint is the base URL /chat/completions is appended to, as the row name names it: it is
// required, and refuse is the shape its caller takes: httpsBaseURL, an absolute https URL with a
// host and no query or fragment, since the client builds the route and the query itself, for the
// Azure form; clusterHTTPBaseURL, which also takes an http URL on a cluster-local host, as a model
// gateway that answers plain HTTP inside the cluster alone needs, for the endpoint form's
// DISPATCH_CHAT_ENDPOINT.
func chatEndpoint(env settingValues, name, place string, refuse func(name, endpoint, route string) error) (string, error) {
	endpoint := strings.TrimSpace(env.get(name))
	if endpoint == "" {
		return "", fmt.Errorf("%s is required when DISPATCH_ANSWERER is %s", name, place)
	}
	if err := refuse(name, endpoint, "chat completions route"); err != nil {
		return "", err
	}
	return endpoint, nil
}

// httpsBaseURL refuses an endpoint setting that can carry a credential (a user name, a password,
// an "@" past the host, a query or a fragment), named by the setting alone (credentialURLRefusal),
// and then one that is not an absolute https URL with a host, naming the setting and the route its
// client appends to it. That refusal quotes the endpoint through redact.URL, so it prints no
// credential the URL holds. The Azure chat endpoint, the decision model's endpoint and the Azure
// embedder's endpoint each refuse through it, and the endpoint form's chat endpoint through
// clusterHTTPBaseURL, so the four refuse a credential alike.
func httpsBaseURL(name, endpoint, route string) error {
	if err := credentialURLRefusal(name, "an endpoint's URL", endpoint); err != nil {
		return err
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("%s=%q (expected an absolute https URL with a host and no query or fragment, the base URL the %s is appended to)", name, redact.URL(endpoint), route)
	}
	return nil
}

// clusterHTTPBaseURL is httpsBaseURL that also takes an http URL whose host is cluster-local
// (embed.ClusterLocalHost: localhost, a loopback address, or a name ending .svc or
// .cluster.local), where a bearer sent over plain http stays inside the machine or the cluster.
// It refuses a credential in the URL first, as httpsBaseURL does, and then an http URL on any
// other host, naming the setting and quoting the endpoint through redact.URL. Every other shape
// is httpsBaseURL's to refuse.
func clusterHTTPBaseURL(name, endpoint, route string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" {
		return httpsBaseURL(name, endpoint, route)
	}
	if err := credentialURLRefusal(name, "an endpoint's URL", endpoint); err != nil {
		return err
	}
	if !embed.ClusterLocalHost(parsed.Hostname()) {
		return fmt.Errorf("%s=%q (an http URL is taken only on a cluster-local host: localhost, a loopback address, or a name ending .svc or .cluster.local)", name, redact.URL(endpoint))
	}
	return nil
}

// chatQuota is the Azure chat deployment's required positive quota.
// what is the quota as the refusals name it.
func chatQuota(env settingValues, name, place, what string) (int, error) {
	quota := strings.TrimSpace(env.get(name))
	if quota == "" {
		return 0, fmt.Errorf("%s is required when DISPATCH_ANSWERER is %s: %s", name, place, what)
	}
	tokens, err := strconv.Atoi(quota)
	if err != nil || tokens <= 0 {
		return 0, fmt.Errorf("%s=%q (expected a positive integer, %s)", name, quota, what)
	}
	return tokens, nil
}

// resolveAzureAnswerer is resolveAnswerer for DISPATCH_ANSWERER=azure. The Azure chat form takes
// one credential, the federated sign-in: there is no chat API key.
func resolveAzureAnswerer(env settingValues) (answererConfig, error) {
	cfg := answererConfig{Place: placeAnswererAzure}
	endpoint, err := chatEndpoint(env, "DISPATCH_AZURE_CHAT_ENDPOINT", placeAnswererAzure, httpsBaseURL)
	if err != nil {
		return answererConfig{}, err
	}
	cfg.Endpoint = endpoint
	cfg.Model = strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_DEPLOYMENT"))
	if cfg.Model == "" {
		return answererConfig{}, errors.New("DISPATCH_AZURE_CHAT_DEPLOYMENT is required when DISPATCH_ANSWERER is azure: the chat deployment's name, which each request sends as its model")
	}
	cfg.APIVersion = strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_API_VERSION"))
	cfg.Scope = cmp.Or(strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_SCOPE")), embed.DefaultEntraScope)
	cfg.TokensPerMinute, err = chatQuota(env, "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", placeAnswererAzure, "the deployment's tokens-per-minute quota")
	if err != nil {
		return answererConfig{}, err
	}
	signIn := readAzureSignIn(env)
	cfg.TenantID, cfg.ClientID, cfg.FederatedToken = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	switch {
	case len(signIn.set) == 0:
		return answererConfig{}, fmt.Errorf("DISPATCH_ANSWERER=azure needs the keyless Azure sign-in (%s): the chat form takes no API key", azureKeylessNames)
	case len(signIn.missing) > 0:
		return answererConfig{}, signIn.refusePartial()
	}
	return cfg, nil
}

// resolveEndpointAnswerer reads the endpoint answerer's settings without reading its token file.
// A missing or invalid quota leaves the short answer unpaced by this setting. The boot decides
// whether the agent can start after it also knows the writing callers.
func resolveEndpointAnswerer(env settingValues) (answererConfig, error) {
	cfg := answererConfig{Place: placeAnswererEndpoint}
	endpoint, err := chatEndpoint(env, "DISPATCH_CHAT_ENDPOINT", placeAnswererEndpoint, clusterHTTPBaseURL)
	if err != nil {
		return answererConfig{}, err
	}
	cfg.Endpoint = endpoint
	cfg.TokenFile = strings.TrimSpace(env.get("DISPATCH_CHAT_TOKEN_FILE"))
	if cfg.TokenFile == "" {
		return answererConfig{}, errors.New("DISPATCH_CHAT_TOKEN_FILE is required when DISPATCH_ANSWERER is endpoint: the file holding the bearer token every call presents")
	}
	cfg.Model = strings.TrimSpace(env.get("DISPATCH_CHAT_MODEL"))
	if cfg.Model == "" {
		return answererConfig{}, errors.New("DISPATCH_CHAT_MODEL is required when DISPATCH_ANSWERER is endpoint: the model each request names")
	}
	tokens, err := strconv.Atoi(strings.TrimSpace(env.get("DISPATCH_CHAT_TOKENS_PER_MINUTE")))
	if err == nil && tokens > 0 {
		cfg.TokensPerMinute = tokens
	}
	return cfg, nil
}

// newAnswerer builds the answerer cfg names, or nil when the deployment configured no model
// (DISPATCH_ANSWERER unset), which is a server that boots and says it cannot answer rather than
// one that refuses to boot: the capability route then says no model is configured, and a
// question asked of it is recorded and its stream carries that. It is built from settings
// resolveAnswerer has already checked, so an error here is a shape that check missed; it calls
// nothing and reads no token file, so a model service or a sign-in being down fails an answer
// later, never the boot. The answerer's calls join the process's one pacer (modelpace).
// A positive chat quota takes precedence on its exact key, and the boot's availability decision
// determines whether the limiter reserves the agent's share (modelPacingConfig).
// The line it logs names the place and the model that answers, never a credential.
func newAnswerer(cfg answererConfig, pacer *modelpace.Pacer) (*going.Answerer, error) {
	if cfg.Place == "" {
		slog.Warn("dispatch: no text model configured, so this server cannot answer questions", "setting", "DISPATCH_ANSWERER")
		return nil, nil
	}
	parsed, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("the chat endpoint: %w", err)
	}
	model, err := chatModel(cfg)
	if err != nil {
		return nil, err
	}
	share, err := cfg.share()
	if err != nil {
		return nil, err
	}
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: model, Pace: pacer.Join(share)})
	if err != nil {
		return nil, err
	}
	// The identity is "<place>:<endpoint host>/<model>", as embed.AzureClient's is: the place
	// belongs in it, so the line says which service of which resource answers questions here.
	// It carries no credential.
	identity := cfg.Place + ":" + strings.ToLower(parsed.Host) + "/" + cfg.Model
	slog.Info("dispatch: answers questions with a configured text model", "place", cfg.Place, "identity", identity)
	return answerer, nil
}

// chatModel is the chat model cfg names, as the server's answerer and its agent process each call
// it: the zero model where the deployment configured none. It reads no token file and calls
// nothing; its endpoint's Token does, at each call.
func chatModel(cfg answererConfig) (agentloop.Model, error) {
	if cfg.Place == "" {
		return agentloop.Model{}, nil
	}
	// Both places speak the Chat Completions shape: agentloop's openai-chat provider appends
	// /chat/completions to the endpoint, and its transport adds the endpoint's query to every
	// call and puts the token on every attempt.
	model := agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: cfg.Endpoint},
		ID:       cfg.Model,
	}
	if cfg.APIVersion != "" {
		model.Endpoint.Query = url.Values{"api-version": {cfg.APIVersion}}
	}
	switch cfg.Place {
	case placeAnswererAzure:
		// The chat form of Azure signs in keylessly, at the scope the settings name: an Azure
		// resource's inference families differ in it, so it is configuration here and not
		// embed.DefaultEntraScope.
		tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{
			TenantID:  cfg.TenantID,
			ClientID:  cfg.ClientID,
			TokenFile: cfg.FederatedToken,
			Scope:     cfg.Scope,
		})
		if err != nil {
			return agentloop.Model{}, err
		}
		model.Endpoint.Token = tokens.Token
	case placeAnswererEndpoint:
		// The endpoint form's bearer is whatever DISPATCH_CHAT_TOKEN_FILE holds at the moment
		// of the call: the source reads it then, so a token rewritten under this process is
		// the one the next call presents.
		model.Endpoint.Token = going.FileTokenSource{Path: cfg.TokenFile}.Token
	}
	return model, nil
}

// share is the answerer's full deployment key and chat quota, zero where the endpoint form
// states none. The pacer's external reservation, not this ceiling, leaves an available agent
// its share. Boot checks the whole quota against each caller's least charge.
func (cfg answererConfig) share() (modelpace.Share, error) {
	deployment, err := pacedDeployment(cfg.Place, cfg.Endpoint, cfg.Model)
	if err != nil {
		return modelpace.Share{}, fmt.Errorf("the answerer's endpoint %q is not a URL", cfg.Endpoint)
	}
	return modelpace.Share{Deployment: deployment, TokensPerMinute: cfg.TokensPerMinute, StatesQuota: true}, nil
}

// deploymentSetting is the setting that names the answerer's deployment, which a quota of
// DISPATCH_MODEL_DEPLOYMENT_QUOTAS names it by: the azure form's deployment, the endpoint form's
// model.
func (cfg answererConfig) deploymentSetting() string {
	if cfg.Place == placeAnswererEndpoint {
		return "DISPATCH_CHAT_MODEL"
	}
	return "DISPATCH_AZURE_CHAT_DEPLOYMENT"
}

// pacedDeployment is a caller's deployment as the pacer keys it: the caller's kind, the host of
// its endpoint and the deployment's name or the model's id. The answerer and every model group
// build their key here (answererConfig.share, modelGroup.share), so two callers share one
// limiter, and the quota one of them states, exactly where their keys are equal.
func pacedDeployment(kind, endpoint, name string) (modelpace.Deployment, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return modelpace.Deployment{}, err
	}
	return modelpace.Deployment{Kind: kind, Host: parsed.Host, Name: name}, nil
}

// quotaSetting is the single setting that states this chat deployment's quota.
func (cfg answererConfig) quotaSetting() string {
	if cfg.Place == placeAnswererEndpoint {
		return chatSettingPrefix + "TOKENS_PER_MINUTE"
	}
	return azureChatSettingPrefix + "TOKENS_PER_MINUTE"
}

// agentConfigured reports whether the boot can give the agent its share of the chat model.
// AgentUnavailable is resolved once both the answerer and the writing callers are known.
func (boot bootConfig) agentConfigured() bool {
	return boot.Answerer.Place != "" && boot.AgentUnavailable == ""
}

// serverTokensPerMinute is the server's quarter-share when the agent is available, and the
// whole chat quota otherwise. Zero leaves the endpoint answerer without its own quota.
func (boot bootConfig) serverTokensPerMinute() int {
	if !boot.agentConfigured() {
		return boot.Answerer.TokensPerMinute
	}
	return going.ServerTokensPerMinute(boot.Answerer.TokensPerMinute)
}

// modelPacingConfig is the server's one shared limiter configuration, also used by the pacing
// behavioral tests. A reservation belongs to the exact key, never just the deployment's name.
// It excludes Q minus the server allowance, including the unused indivisible remainder.
func (boot bootConfig) modelPacingConfig() (modelpace.Config, error) {
	cfg := modelpace.Config{Quotas: boot.Writing.DeploymentQuotas}
	if boot.agentConfigured() {
		share, err := boot.Answerer.share()
		if err != nil {
			return modelpace.Config{}, err
		}
		cfg.ExternalReservations = map[modelpace.Deployment]int{
			share.Deployment: share.TokensPerMinute - boot.serverTokensPerMinute(),
		}
	}
	return cfg, nil
}

// quotaMismatchWarning names a conflicting by-name quota without changing the exact chat key's
// stated quota. Another deployment key with that name still uses the by-name quota.
func (cfg answererConfig) quotaMismatchWarning(quotas map[string]int) string {
	if cfg.Place == "" || cfg.TokensPerMinute <= 0 {
		return ""
	}
	if quota, named := quotas[cfg.Model]; named && quota != cfg.TokensPerMinute {
		return fmt.Sprintf("dispatch: %s names %s=%d, but %s=%d. %s governs the chat deployment. Remove its entry from %s or set it to %d",
			deploymentQuotasSetting, cfg.Model, quota, cfg.quotaSetting(), cfg.TokensPerMinute,
			cfg.quotaSetting(), deploymentQuotasSetting, cfg.TokensPerMinute)
	}
	return ""
}

// chatQuotaWarnings are the warnings the server writes once at startup. The availability
// reason also goes to the capability route, so both explain the same decision.
func (boot bootConfig) chatQuotaWarnings() []string {
	var warnings []string
	if warning := boot.Answerer.quotaMismatchWarning(boot.Writing.DeploymentQuotas); warning != "" {
		warnings = append(warnings, warning)
	}
	if boot.AgentUnavailable != "" {
		warnings = append(warnings, boot.AgentUnavailable)
	}
	return warnings
}
