package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	defaultAzureDeployment    = "embed-v-4-0"
	azureEmbedSettingPrefix   = "DISPATCH_AZURE_EMBED_"
	azureEmbedEndpointSetting = "DISPATCH_AZURE_EMBED_ENDPOINT"
	azureEmbedQuotaSetting    = "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"
	azureKeyNames             = "DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY"
	azureKeylessNames         = "DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE"
)

type embedderConfig struct {
	Place                string
	AzureEndpoint        string
	AzureDeployment      string
	AzureTokensPerMinute int
	AzureKey             string
	AzureTenantID        string
	AzureClientID        string
	AzureTokenFile       string
	key   *azureKeyRead
	group *togetherGroup
}

type azureKeyRead struct {
	value string
	err   *settingFileError
}

func readAzureEmbedKey(env settingValues) *azureKeyRead {
	value, err := fileSetting(env, "DISPATCH_AZURE_EMBED_KEY")
	return &azureKeyRead{value: value, err: err}
}

func resolveEmbedder(env settingValues, problems *settingProblems) embedderConfig {
	flag := strings.TrimSpace(env.get("DISPATCH_DEV_EMBEDDER"))
	devRefused := flag != "" && flag != "1"
	if devRefused {
		problems.invalid("DISPATCH_DEV_EMBEDDER", fmt.Errorf("DISPATCH_DEV_EMBEDDER=%q (expected 1 or unset)", flag))
	}
	place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER"))
	placeRefused := place != "" && place != embed.PlaceBedrock && place != embed.PlaceAzure
	if placeRefused {
		problems.invalid("DISPATCH_EMBEDDER", fmt.Errorf("DISPATCH_EMBEDDER=%q (expected bedrock or azure)", place))
	}
	if flag == "1" {
		set := settingsSet(env, azureEmbedSettingPrefix)
		if place != "" {
			set = append([]string{"DISPATCH_EMBEDDER"}, set...)
		}
		err := fmt.Errorf("%s set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one", strings.Join(set, ", "))
		for _, name := range set {
			problems.beside(name, "conflict", err, "DISPATCH_DEV_EMBEDDER")
		}
		cfg := refuseAzureEmbedValues(env, problems)
		cfg.Place = embed.PlaceDev
		return cfg
	}
	for _, name := range settingsSet(env, azureEmbedSettingPrefix) {
		problems.beside(name, "conflict", nil, "DISPATCH_EMBEDDER", "DISPATCH_DEV_EMBEDDER")
	}
	if placeRefused || place == embed.PlaceAzure && devRefused {
		return refuseAzureEmbedValues(env, problems)
	}
	if place == embed.PlaceAzure {
		return collectAzureEmbedder(env, problems)
	}
	if set := settingsSet(env, azureEmbedSettingPrefix); len(set) > 0 {
		chosen := "DISPATCH_EMBEDDER is bedrock"
		if place == "" {
			chosen = "DISPATCH_EMBEDDER is unset, which is bedrock"
		}
		err := fmt.Errorf("%s set, but %s: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure", strings.Join(set, ", "), chosen)
		for _, name := range set {
			problems.beside(name, "conflict", err, "DISPATCH_EMBEDDER")
		}
	}
	cfg := refuseAzureEmbedValues(env, problems)
	cfg.Place = embed.PlaceBedrock
	return cfg
}

func refuseAzureEmbedValues(env settingValues, problems *settingProblems) embedderConfig {
	_, err := azureEmbedEndpoint(env)
	problems.invalid(azureEmbedEndpointSetting, err)
	_, err = tokensPerMinute(env, azureEmbedQuotaSetting)
	problems.invalid(azureEmbedQuotaSetting, err)
	key := readAzureEmbedKey(env)
	if key.err != nil {
		problems.file(key.err)
	}
	if name, set := azureEmbedKey(env, key); set {
		if signIn := readAzureSignIn(env); len(signIn.set) > 0 {
			problems.add(name, "conflict", azureCredentialConflict(name, signIn))
		}
	}
	return embedderConfig{key: key}
}

func azureCredentialConflict(key string, signIn azureSignIn) error {
	return fmt.Errorf("%s set beside the keyless Azure sign-in (%s set): DISPATCH_EMBEDDER=azure takes one credential, and every other place reads no key", key, strings.Join(signIn.set, ", "))
}

func azureEmbedKey(env settingValues, key *azureKeyRead) (string, bool) {
	const name = "DISPATCH_AZURE_EMBED_KEY"
	if strings.TrimSpace(env.get(name+"_FILE")) != "" {
		return name + "_FILE", key.err == nil || strings.TrimSpace(env.get(name)) != ""
	}
	return name, key.value != ""
}

func azureEmbedEndpoint(env settingValues) (string, error) {
	endpoint := strings.TrimSpace(env.get(azureEmbedEndpointSetting))
	if endpoint == "" {
		return "", nil
	}
	if err := credentialURLRefusal(azureEmbedEndpointSetting, "an endpoint's URL", endpoint); err != nil {
		return "", err
	}
	if parsed, err := url.Parse(endpoint); err != nil || parsed.Scheme != "https" || parsed.Host == "" || strings.ContainsAny(endpoint, "?#") {
		return "", fmt.Errorf("DISPATCH_AZURE_EMBED_ENDPOINT=%q (expected an absolute https URL with a host and no query or fragment, the base URL the embeddings route is appended to)", redact.URL(endpoint))
	}
	return endpoint, nil
}

func tokensPerMinute(env settingValues, name string) (int, error) {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s=%q (expected a positive integer, the deployment's tokens-per-minute quota)", name, raw)
	}
	return n, nil
}

func settingsSet(env settingValues, prefix string) []string {
	var set []string
	for _, row := range settings() {
		if !strings.HasPrefix(row.Name, prefix) {
			continue
		}
		variables := []string{row.Name}
		if row.File {
			variables = append(variables, row.fileVariable())
		}
		for _, variable := range variables {
			if strings.TrimSpace(env.get(variable)) != "" {
				set = append(set, variable)
			}
		}
	}
	return set
}

type azureSignIn struct {
	TenantID  string
	ClientID  string
	TokenFile string
	set       []string
	missing   []string
}

func readAzureSignIn(env settingValues) azureSignIn {
	var signIn azureSignIn
	for _, row := range []struct {
		name  string
		value *string
	}{
		{"DISPATCH_AZURE_TENANT_ID", &signIn.TenantID},
		{"DISPATCH_AZURE_CLIENT_ID", &signIn.ClientID},
		{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE", &signIn.TokenFile},
	} {
		*row.value = strings.TrimSpace(env.get(row.name))
		if *row.value != "" {
			signIn.set = append(signIn.set, row.name)
		} else {
			signIn.missing = append(signIn.missing, row.name)
		}
	}
	return signIn
}

func (s azureSignIn) require(problems *settingProblems, enabled func(func(string) bool) bool, unsetWhole error) {
	members := []togetherMember{
		member("DISPATCH_AZURE_TENANT_ID", s.TenantID != ""),
		member("DISPATCH_AZURE_CLIENT_ID", s.ClientID != ""),
		member("DISPATCH_AZURE_FEDERATED_TOKEN_FILE", s.TokenFile != ""),
	}
	problems.setTogether(members, enabled, func([]string) error {
		if len(s.set) == 0 {
			return unsetWhole
		}
		return fmt.Errorf("the keyless Azure sign-in needs %s: %s set, %s missing", azureKeylessNames, strings.Join(s.set, ", "), strings.Join(s.missing, ", "))
	})
}

func collectAzureEmbedder(env settingValues, problems *settingProblems) embedderConfig {
	const keySetting = "DISPATCH_AZURE_EMBED_KEY"
	cfg := embedderConfig{Place: embed.PlaceAzure}
	var err error
	cfg.AzureEndpoint, err = azureEmbedEndpoint(env)
	problems.invalid(azureEmbedEndpointSetting, err)
	cfg.AzureDeployment = cmp.Or(strings.TrimSpace(env.get("DISPATCH_AZURE_EMBED_DEPLOYMENT")), defaultAzureDeployment)
	cfg.AzureTokensPerMinute, err = tokensPerMinute(env, azureEmbedQuotaSetting)
	problems.invalid(azureEmbedQuotaSetting, err)
	cfg.key = readAzureEmbedKey(env)
	if cfg.key.err != nil {
		problems.file(cfg.key.err)
	}
	cfg.AzureKey = cfg.key.value
	signIn := readAzureSignIn(env)
	cfg.AzureTenantID, cfg.AzureClientID, cfg.AzureTokenFile = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	if name, set := azureEmbedKey(env, cfg.key); set && len(signIn.set) > 0 {
		err := azureCredentialConflict(name, signIn)
		problems.add(name, "conflict", err)
		problems.group("conflict", err, signIn.set...)
	}
	keyFileSet := strings.TrimSpace(env.get(keySetting+"_FILE")) != ""
	credential := oneOf(
		member(keySetting, !keyFileSet && strings.TrimSpace(env.get(keySetting)) != ""),
		member(keySetting+"_FILE", keyFileSet),
		member("DISPATCH_AZURE_TENANT_ID", signIn.TenantID != ""),
		member("DISPATCH_AZURE_CLIENT_ID", signIn.ClientID != ""),
		member("DISPATCH_AZURE_FEDERATED_TOKEN_FILE", signIn.TokenFile != ""),
	)
	cfg.group = problems.setTogether([]togetherMember{
		member(azureEmbedEndpointSetting, strings.TrimSpace(env.get(azureEmbedEndpointSetting)) != ""),
		member(azureEmbedQuotaSetting, strings.TrimSpace(env.get(azureEmbedQuotaSetting)) != ""),
		credential,
	}, func(accepted func(string) bool) bool {
		return accepted("DISPATCH_EMBEDDER") && accepted("DISPATCH_DEV_EMBEDDER")
	}, func(missing []string) error {
		switch {
		case len(missing) == 1 && missing[0] == azureEmbedEndpointSetting:
			return errors.New("DISPATCH_AZURE_EMBED_ENDPOINT is required when DISPATCH_EMBEDDER is azure")
		case len(missing) == 1 && missing[0] == azureEmbedQuotaSetting:
			return errors.New("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE is required when DISPATCH_EMBEDDER is azure: the deployment's tokens-per-minute quota")
		case len(missing) == 1:
			return fmt.Errorf("DISPATCH_EMBEDDER=azure needs a credential: the key (%s), or the keyless sign-in (%s)", azureKeyNames, azureKeylessNames)
		default:
			return fmt.Errorf("DISPATCH_EMBEDDER=azure needs %s", strings.Join(missing, ", "))
		}
	})
	return cfg
}

func newEmbedder(ctx context.Context, cfg embedderConfig) (embed.Embedder, error) {
	if cfg.Place == embed.PlaceDev {
		client := embed.NewDev()
		slog.Warn("dispatch: meaning search embeds with the dev embedder, which hashes words and calls no model service; its vectors rank nothing a model embedded",
			"place", embed.PlaceDev, "identity", client.Identity())
		return client, nil
	}
	if cfg.Place != embed.PlaceAzure {
		client, err := embed.NewBedrock(ctx)
		if err != nil {
			slog.Warn("dispatch: meaning search unavailable", "error", err)
			return nil, nil
		}
		return client, nil
	}
	azure := embed.AzureConfig{
		Endpoint:        cfg.AzureEndpoint,
		Deployment:      cfg.AzureDeployment,
		TokensPerMinute: cfg.AzureTokensPerMinute,
		APIKey:          cfg.AzureKey,
	}
	credential := "key"
	if cfg.AzureKey == "" {
		tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{
			TenantID:  cfg.AzureTenantID,
			ClientID:  cfg.AzureClientID,
			TokenFile: cfg.AzureTokenFile,
			Scope:     embed.DefaultEntraScope,
		})
		if err != nil {
			return nil, err
		}
		azure.Tokens = tokens
		credential = "keyless"
	}
	client, err := embed.NewAzure(azure)
	if err != nil {
		return nil, err
	}
	slog.Info("dispatch: meaning search embeds through Azure AI Foundry", "place", embed.PlaceAzure, "identity", client.Identity(), "credential", credential)
	return client, nil
}
