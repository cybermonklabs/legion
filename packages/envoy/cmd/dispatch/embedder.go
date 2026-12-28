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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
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
}

func resolveEmbedder(env settingValues, problems *settingProblems) embedderConfig {
	devRefused := false
	switch flag := strings.TrimSpace(env.get("DISPATCH_DEV_EMBEDDER")); flag {
	case "":
	case "1":
		set := settingsSet(env, azureEmbedSettingPrefix)
		if place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER")); place != "" {
			set = append([]string{"DISPATCH_EMBEDDER"}, set...)
		}
		if len(set) > 0 {
			problems.group("conflict", fmt.Errorf("%s set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one", strings.Join(set, ", ")), set...)
		}
		return embedderConfig{Place: embed.PlaceDev}
	default:
		problems.invalid("DISPATCH_DEV_EMBEDDER", fmt.Errorf("DISPATCH_DEV_EMBEDDER=%q (expected 1 or unset)", flag))
		devRefused = true
	}
	place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER"))
	switch place {
	case "", embed.PlaceBedrock:
	case embed.PlaceAzure:
		if !devRefused {
			return collectAzureEmbedder(env, problems)
		}
		refuseAzureEmbedValues(env, problems)
		return embedderConfig{}
	default:
		problems.invalid("DISPATCH_EMBEDDER", fmt.Errorf("DISPATCH_EMBEDDER=%q (expected bedrock or azure)", place))
		refuseAzureEmbedValues(env, problems)
		return embedderConfig{}
	}
	if set := settingsSet(env, azureEmbedSettingPrefix); len(set) > 0 {
		chosen := "DISPATCH_EMBEDDER is bedrock"
		if place == "" {
			chosen = "DISPATCH_EMBEDDER is unset, which is bedrock"
		}
		problems.group("conflict", fmt.Errorf("%s set, but %s: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure", strings.Join(set, ", "), chosen), set...)
	}
	return embedderConfig{Place: embed.PlaceBedrock}
}

func refuseAzureEmbedValues(env settingValues, problems *settingProblems) {
	_, err := azureEmbedEndpoint(env)
	problems.invalid(azureEmbedEndpointSetting, err)
	_, err = tokensPerMinute(env, azureEmbedQuotaSetting)
	problems.invalid(azureEmbedQuotaSetting, err)
	if key, set := azureEmbedKey(env); set {
		if signIn := readAzureSignIn(env); len(signIn.set) > 0 {
			problems.add(key, "conflict", fmt.Errorf("%s set beside the keyless Azure sign-in (%s set): DISPATCH_EMBEDDER=azure takes one credential, and every other place reads no key", key, strings.Join(signIn.set, ", ")))
		}
	}
}

func azureEmbedKey(env settingValues) (string, bool) {
	const name = "DISPATCH_AZURE_EMBED_KEY"
	key, err := fileSetting(env, name)
	if strings.TrimSpace(env.get(name+"_FILE")) != "" {
		return name + "_FILE", err == nil || strings.TrimSpace(env.get(name)) != ""
	}
	return name, key != ""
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

func (s azureSignIn) refusePartial() error {
	return fmt.Errorf("the keyless Azure sign-in needs %s: %s set, %s missing", azureKeylessNames, strings.Join(s.set, ", "), strings.Join(s.missing, ", "))
}

func collectAzureEmbedder(env settingValues, problems *settingProblems) embedderConfig {
	const keySetting = "DISPATCH_AZURE_EMBED_KEY"
	cfg := embedderConfig{Place: embed.PlaceAzure}
	endpoint, err := azureEmbedEndpoint(env)
	switch {
	case err != nil:
		problems.invalid(azureEmbedEndpointSetting, err)
	case endpoint == "":
		problems.add(azureEmbedEndpointSetting, "required", errors.New("DISPATCH_AZURE_EMBED_ENDPOINT is required when DISPATCH_EMBEDDER is azure"))
	}
	cfg.AzureEndpoint = endpoint
	cfg.AzureDeployment = cmp.Or(strings.TrimSpace(env.get("DISPATCH_AZURE_EMBED_DEPLOYMENT")), defaultAzureDeployment)
	quota, err := tokensPerMinute(env, azureEmbedQuotaSetting)
	switch {
	case err != nil:
		problems.invalid(azureEmbedQuotaSetting, err)
	case quota == 0:
		problems.add(azureEmbedQuotaSetting, "required", errors.New("DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE is required when DISPATCH_EMBEDDER is azure: the deployment's tokens-per-minute quota"))
	}
	cfg.AzureTokensPerMinute = quota

	if problems.stop() {
		return cfg
	}
	key, keyErr := fileSetting(env, keySetting)
	if keyErr != nil {
		problems.file(keyErr)
		if _, keySet := azureEmbedKey(env); keySet {
			if signIn := readAzureSignIn(env); len(signIn.set) > 0 {
				problems.group("conflict", fmt.Errorf("DISPATCH_EMBEDDER=azure takes one credential, and both are set: the key (%s) and the keyless sign-in (%s set)", azureKeyNames, strings.Join(signIn.set, ", ")), signIn.set...)
			}
		}
		return cfg
	}
	cfg.AzureKey = key
	signIn := readAzureSignIn(env)
	cfg.AzureTenantID, cfg.AzureClientID, cfg.AzureTokenFile = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	switch {
	case cfg.AzureKey != "" && len(signIn.set) > 0:
		name := keySetting
		if strings.TrimSpace(env.get(keySetting+"_FILE")) != "" {
			name += "_FILE"
		}
		err := fmt.Errorf("DISPATCH_EMBEDDER=azure takes one credential, and both are set: the key (%s) and the keyless sign-in (%s set)", azureKeyNames, strings.Join(signIn.set, ", "))
		problems.add(name, "conflict", err)
		problems.group("conflict", err, signIn.set...)
	case cfg.AzureKey == "" && len(signIn.set) == 0:
		problems.add(keySetting, "required", fmt.Errorf("DISPATCH_EMBEDDER=azure needs a credential: the key (%s), or the keyless sign-in (%s)", azureKeyNames, azureKeylessNames))
	case len(signIn.set) > 0 && len(signIn.missing) > 0:
		problems.group("required", signIn.refusePartial(), signIn.missing...)
	}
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
