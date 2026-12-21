package main

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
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
// is "" (no model configured), placeAnswererAzure or placeAnswererEndpoint; the rest belongs to
// one place and is empty under the other.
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
// (modelGroupsReadSignIn, which reads the test models of DISPATCH_TEST_MODELS as the boot reads
// them or, in config check and migrate, as whatever the list is fixed to would read them, with or
// without the test hooks, testHooksEnabled). A deployment may embed on Bedrock and answer on
// Azure, or run only a model group on Azure, and the three are then read by whichever reads them.
// Where a refused embedder setting leaves open whether a fix makes the embedder azure,
// embedderPlace "", a set row of the sign-in is refused where every fix leaves an Azure embedding
// key (azureEmbedKey) and nothing else reads the sign-in, since every fix refuses it then. It
// calls nothing, and reads a file only there, the key file, so a model service that is down, or a
// token file that is not written yet, never refuses boot. Beside a DISPATCH_ANSWERER it refuses,
// it names what every fix of it refuses among the settings of the two places (refuseChatValues).
func resolveAnswerer(env settingValues, embedderPlace string, testHooksEnabled bool, problems *settingProblems) answererConfig {
	place := strings.TrimSpace(env.get("DISPATCH_ANSWERER"))
	switch place {
	case "", placeAnswererAzure, placeAnswererEndpoint:
	default:
		problems.invalid("DISPATCH_ANSWERER", fmt.Errorf("DISPATCH_ANSWERER=%q (expected azure or endpoint)", place))
		refuseChatValues(env, problems)
		return answererConfig{}
	}
	chosen := "DISPATCH_ANSWERER is unset"
	if place != "" {
		chosen = "DISPATCH_ANSWERER is " + place
	}
	if place != placeAnswererAzure {
		if set := settingsSet(env, azureChatSettingPrefix); len(set) > 0 {
			problems.group("conflict", fmt.Errorf("%s set, but %s: the DISPATCH_AZURE_CHAT_* settings are read only with DISPATCH_ANSWERER=azure", strings.Join(set, ", "), chosen), set...)
		}
		var unread error
		switch {
		case embedderPlace != "" && embedderPlace != embed.PlaceAzure:
			unread = errors.New("neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure and no model group's kind is azure: the shared Azure sign-in is read by the embedder or the answerer that is azure, and by each azure model group")
		case embedderPlace == "":
			// Every fix refuses the sign-in beside a key every fix leaves: the azure place takes
			// one credential, and every other place reads no sign-in.
			if _, keySet := azureEmbedKey(env); keySet {
				unread = fmt.Errorf("a refused embedder setting leaves the embedder's place open, DISPATCH_ANSWERER is not azure and no model group's kind is azure: DISPATCH_EMBEDDER=azure takes the sign-in or %s alone, and no other place reads it", azureKeyNames)
			}
		}
		if unread != nil && !modelGroupsReadSignIn(env, testHooksEnabled, problems.firstOnly) {
			if set := readAzureSignIn(env).set; len(set) > 0 {
				problems.group("conflict", fmt.Errorf("%s set, but %w", strings.Join(set, ", "), unread), set...)
			}
		}
	}
	if place != placeAnswererEndpoint {
		if set := settingsSet(env, chatSettingPrefix); len(set) > 0 {
			problems.group("conflict", fmt.Errorf("%s set, but %s: the DISPATCH_CHAT_* settings are read only with DISPATCH_ANSWERER=endpoint", strings.Join(set, ", "), chosen), set...)
		}
	}
	switch place {
	case placeAnswererAzure:
		return resolveAzureAnswerer(env, problems)
	case placeAnswererEndpoint:
		return resolveEndpointAnswerer(env, problems)
	}
	return answererConfig{}
}

// refuseChatValues judges, beside a DISPATCH_ANSWERER that cannot be read, the settings of the two
// places that are set, and names what every fix of it would refuse: an endpoint of the wrong
// shape, a quota that is no positive integer, and a quota no answer fits in, one not more than
// the least the answerer's calls are charged. The azure place refuses that quota as the ceiling of
// the answerer's share (refuseQuotaNoCallFits), and the endpoint place and no place refuse it as
// set where it is not read. Whether a setting is read or needed waits for the fix, so none is
// named as missing or as set beside a place that does not read it. A quota no call of a model
// group on the azure place's deployment fits in is weighed with the groups
// (azureAnswererOfRefusedPlace).
func refuseChatValues(env settingValues, problems *settingProblems) {
	for _, name := range []string{"DISPATCH_AZURE_CHAT_ENDPOINT", "DISPATCH_CHAT_ENDPOINT"} {
		if endpoint := strings.TrimSpace(env.get(name)); endpoint != "" {
			problems.invalid(name, chatEndpointRefusal(name, endpoint))
		}
	}
	quota, err := tokensPerMinute(env, answererQuotaSetting)
	if err == nil && 0 < quota && quota <= answererLeastCharge {
		err = ceilingServesNoCall(answererQuotaSetting, quota, answererCharged)
	}
	problems.invalid(answererQuotaSetting, err)
}

// azureAnswererOfRefusedPlace is, beside a DISPATCH_ANSWERER config check and migrate refuse, the
// azure answerer its DISPATCH_AZURE_CHAT_* settings make, where its endpoint, its deployment and
// its quota are each read; otherwise it is the zero answerer, which paces no deployment. A fix to
// azure makes its quota the rate of its deployment where DISPATCH_MODEL_DEPLOYMENT_QUOTAS names
// none, and every other fix refuses the quota as set, so a quota no call of a model group on that
// deployment fits in is refused whatever DISPATCH_ANSWERER is fixed to (refuseQuotaNoCallFits).
func azureAnswererOfRefusedPlace(env settingValues) answererConfig {
	const endpointSetting = "DISPATCH_AZURE_CHAT_ENDPOINT"
	endpoint := strings.TrimSpace(env.get(endpointSetting))
	deployment := strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_DEPLOYMENT"))
	quota, err := tokensPerMinute(env, answererQuotaSetting)
	if endpoint == "" || chatEndpointRefusal(endpointSetting, endpoint) != nil || deployment == "" || err != nil || quota == 0 {
		return answererConfig{}
	}
	return answererConfig{Place: placeAnswererAzure, Endpoint: endpoint, Model: deployment, TokensPerMinute: quota}
}

// chatEndpoint is the base URL /chat/completions is appended to, as the row name names it: it is
// required, and an absolute https URL with a host and no query or fragment, since the client
// builds the route and the query itself.
func chatEndpoint(env settingValues, name, place string) (string, error) {
	endpoint := strings.TrimSpace(env.get(name))
	if endpoint == "" {
		return "", fmt.Errorf("%s is required when DISPATCH_ANSWERER is %s", name, place)
	}
	if err := chatEndpointRefusal(name, endpoint); err != nil {
		return "", err
	}
	return endpoint, nil
}

// chatEndpointRefusal is why endpoint, the set value of the setting name, is no base URL
// chatEndpoint takes, or nil.
func chatEndpointRefusal(name, endpoint string) error {
	if err := credentialURLRefusal(name, "an endpoint's URL", endpoint); err != nil {
		return err
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || strings.ContainsAny(endpoint, "?#") {
		return fmt.Errorf("%s=%q (expected an absolute https URL with a host and no query or fragment, the base URL the chat completions route is appended to)", name, redact.URL(endpoint))
	}
	return nil
}

// resolveAzureAnswerer is resolveAnswerer for DISPATCH_ANSWERER=azure. The Azure chat form takes
// one credential, the federated sign-in: there is no chat API key.
func resolveAzureAnswerer(env settingValues, problems *settingProblems) answererConfig {
	cfg := answererConfig{Place: placeAnswererAzure}
	cfg.Endpoint = resolveChatEndpoint(env, "DISPATCH_AZURE_CHAT_ENDPOINT", placeAnswererAzure, problems)
	cfg.Model = strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_DEPLOYMENT"))
	if cfg.Model == "" {
		problems.add("DISPATCH_AZURE_CHAT_DEPLOYMENT", "required", errors.New("DISPATCH_AZURE_CHAT_DEPLOYMENT is required when DISPATCH_ANSWERER is azure: the chat deployment's name, which each request sends as its model"))
	}
	cfg.APIVersion = strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_API_VERSION"))
	cfg.Scope = cmp.Or(strings.TrimSpace(env.get("DISPATCH_AZURE_CHAT_SCOPE")), embed.DefaultEntraScope)
	quota, err := tokensPerMinute(env, "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE")
	switch {
	case err != nil:
		problems.invalid("DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", err)
	case quota == 0:
		problems.add("DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", "required", errors.New("DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE is required when DISPATCH_ANSWERER is azure: the deployment's tokens-per-minute quota"))
	}
	cfg.TokensPerMinute = quota
	signIn := readAzureSignIn(env)
	cfg.TenantID, cfg.ClientID, cfg.FederatedToken = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	switch {
	case len(signIn.set) == 0:
		problems.group("required", fmt.Errorf("DISPATCH_ANSWERER=azure needs the keyless Azure sign-in (%s): the chat form takes no API key", azureKeylessNames), signIn.missing...)
	case len(signIn.missing) > 0:
		problems.group("required", signIn.refusePartial(), signIn.missing...)
	}
	return cfg
}

// resolveEndpointAnswerer is resolveAnswerer for DISPATCH_ANSWERER=endpoint. The token file's
// path is handed on unread, because the endpoint's bearer is read on every call.
func resolveEndpointAnswerer(env settingValues, problems *settingProblems) answererConfig {
	cfg := answererConfig{Place: placeAnswererEndpoint}
	cfg.Endpoint = resolveChatEndpoint(env, "DISPATCH_CHAT_ENDPOINT", placeAnswererEndpoint, problems)
	cfg.TokenFile = strings.TrimSpace(env.get("DISPATCH_CHAT_TOKEN_FILE"))
	if cfg.TokenFile == "" {
		problems.add("DISPATCH_CHAT_TOKEN_FILE", "required", errors.New("DISPATCH_CHAT_TOKEN_FILE is required when DISPATCH_ANSWERER is endpoint: the file holding the bearer token every call presents"))
	}
	cfg.Model = strings.TrimSpace(env.get("DISPATCH_CHAT_MODEL"))
	if cfg.Model == "" {
		problems.add("DISPATCH_CHAT_MODEL", "required", errors.New("DISPATCH_CHAT_MODEL is required when DISPATCH_ANSWERER is endpoint: the model each request names"))
	}
	return cfg
}

func resolveChatEndpoint(env settingValues, name, place string, problems *settingProblems) string {
	endpoint, err := chatEndpoint(env, name, place)
	class := "invalid"
	if strings.TrimSpace(env.get(name)) == "" {
		class = "required"
	}
	problems.add(name, class, err)
	return endpoint
}

// newAnswerer builds the answerer cfg names, or nil when the deployment configured no model
// (DISPATCH_ANSWERER unset), which is a server that boots and says it cannot answer rather than
// one that refuses to boot: the capability route then says no model is configured, and a
// question asked of it is recorded and its stream carries that. It is built from settings
// resolveAnswerer has already checked, so an error here is a shape that check missed; it calls
// nothing and reads no token file, so a model service or a sign-in being down fails an answer
// later, never the boot. The answerer's calls are charged to its share of its deployment on
// pacer, the process's one pacer (modelpace), with DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE its
// ceiling and the deployment's quota where DISPATCH_MODEL_DEPLOYMENT_QUOTAS names none. The one
// line it logs names the place and the model that answers, never a credential, as the embedder's
// does.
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

// chatModel is the chat model cfg names, as the server's answerer calls it. It reads no token
// file and calls nothing; its endpoint's Token does, at each call.
func chatModel(cfg answererConfig) (agentloop.Model, error) {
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

// share is what the answerer asks of its deployment on the pacer, which newAnswerer joins the
// pacer with: the deployment as the pacer keys it (pacedDeployment), and
// DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE as the ceiling on its share and as the quota it states
// for that deployment. The endpoint form names no quota, so its share states none. The boot
// weighs this same share against the least the answerer's own calls are charged, and against the
// least a call of a model group on the answerer's deployment is charged (refuseQuotaNoCallFits).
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

// endpointSetting is the setting whose host the pacer keys the answerer's deployment by
// (pacedDeployment).
func (cfg answererConfig) endpointSetting() string {
	if cfg.Place == placeAnswererEndpoint {
		return "DISPATCH_CHAT_ENDPOINT"
	}
	return "DISPATCH_AZURE_CHAT_ENDPOINT"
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
