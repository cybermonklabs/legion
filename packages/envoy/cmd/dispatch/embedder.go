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
}

func usableDevEmbedder(env settingValues) string {
	if env.get("DISPATCH_DEV_SIGNIN") != "1" {
		return ""
	}
	return strings.TrimSpace(env.get("DISPATCH_DEV_EMBEDDER"))
}

func resolveEmbedder(env settingValues, problems *settingProblems) embedderConfig {
	var flag, place string
	problems.judge(env, "DISPATCH_DEV_EMBEDDER", "invalid", func(env settingValues) error {
		flag = strings.TrimSpace(env.get("DISPATCH_DEV_EMBEDDER"))
		if flag != "" && flag != "1" {
			return fmt.Errorf("DISPATCH_DEV_EMBEDDER=%q (expected 1 or unset)", flag)
		}
		return nil
	})
	problems.judge(env, "DISPATCH_EMBEDDER", "invalid", func(env settingValues) error {
		place = strings.TrimSpace(env.get("DISPATCH_EMBEDDER"))
		if place != "" && place != embed.PlaceBedrock && place != embed.PlaceAzure {
			return fmt.Errorf("DISPATCH_EMBEDDER=%q (expected bedrock or azure)", place)
		}
		return nil
	})
	cfg := collectAzureEmbedder(env, problems)
	for _, row := range settings() {
		if row.Name != "DISPATCH_EMBEDDER" && !strings.HasPrefix(row.Name, azureEmbedSettingPrefix) {
			continue
		}
		names := []string{row.Name}
		if row.File {
			names = append(names, row.fileVariable())
		}
		for _, name := range names {
			problems.judge(env, name, "conflict", func(env settingValues) error {
				if strings.TrimSpace(env.get(name)) == "" {
					return nil
				}
				if usableDevEmbedder(env) != "1" {
					return nil
				}
				return fmt.Errorf("%s set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one", name)
			})
			if name == "DISPATCH_EMBEDDER" {
				continue
			}
			problems.judge(env, name, "conflict", func(env settingValues) error {
				if strings.TrimSpace(env.get(name)) == "" {
					return nil
				}
				place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER"))
				if place == embed.PlaceAzure {
					return nil
				}
				chosen := "DISPATCH_EMBEDDER is bedrock"
				if place == "" {
					chosen = "DISPATCH_EMBEDDER is unset, which is bedrock"
				}
				return fmt.Errorf("%s set, but %s: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure", name, chosen)
			})
		}
	}
	switch {
	case flag == "1":
		cfg.Place = embed.PlaceDev
	case place == embed.PlaceAzure:
		cfg.Place = embed.PlaceAzure
	case place == "" || place == embed.PlaceBedrock:
		cfg.Place = embed.PlaceBedrock
	}
	return cfg
}

func azureCredentialConflict(key string, signIn []string) error {
	return fmt.Errorf("%s set beside the keyless Azure sign-in (%s set): DISPATCH_EMBEDDER=azure takes one credential, and every other place reads no key", key, strings.Join(signIn, ", "))
}

// A key conflicts with any keyless sign-in member that is set, whatever value it holds.
func azureSignInPresent(env settingValues) []string {
	var present []string
	for _, name := range []string{"DISPATCH_AZURE_TENANT_ID", "DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"} {
		if value, _ := env.fact(name, nil); strings.TrimSpace(value) != "" {
			present = append(present, name)
		}
	}
	return present
}

// The fact records the _FILE setting's read; its file comes from the run's shared cache, so whether it holds a key
// stays a fact of that value and no verdict on the setting.
func azureKeyFileReadable(env settingValues) func(string) error {
	unrecorded := env
	unrecorded.view = nil
	return func(path string) error {
		if strings.TrimSpace(path) == "" {
			return nil
		}
		if _, err := fileSetting(unrecorded, "DISPATCH_AZURE_EMBED_KEY"); err != nil {
			return err
		}
		return nil
	}
}

func azureEmbedCredential(env settingValues) (string, string, *settingFileError) {
	const name = "DISPATCH_AZURE_EMBED_KEY"
	value, err := fileSetting(env, name)
	if strings.TrimSpace(env.get(name+"_FILE")) != "" {
		return name + "_FILE", value, err
	}
	return name, value, err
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
	var cfg embedderConfig
	problems.judge(env, azureEmbedEndpointSetting, "invalid", func(env settingValues) error {
		var err error
		cfg.AzureEndpoint, err = azureEmbedEndpoint(env)
		return err
	})
	problems.judge(env, "DISPATCH_AZURE_EMBED_DEPLOYMENT", "invalid", func(env settingValues) error {
		cfg.AzureDeployment = cmp.Or(strings.TrimSpace(env.get("DISPATCH_AZURE_EMBED_DEPLOYMENT")), defaultAzureDeployment)
		return nil
	})
	problems.judge(env, azureEmbedQuotaSetting, "invalid", func(env settingValues) error {
		var err error
		cfg.AzureTokensPerMinute, err = tokensPerMinute(env, azureEmbedQuotaSetting)
		return err
	})
	problems.judge(env, keySetting, "invalid", func(env settingValues) error {
		value, err := fileSetting(env, keySetting)
		cfg.AzureKey = value
		if err != nil {
			return err
		}
		return nil
	})
	signIn := readAzureSignIn(env)
	cfg.AzureTenantID, cfg.AzureClientID, cfg.AzureTokenFile = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	for _, name := range []string{keySetting, keySetting + "_FILE"} {
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			present := azureSignInPresent(env)
			if len(present) == 0 {
				return nil
			}
			key, value, err := azureEmbedCredential(env)
			if err != nil || value == "" || name != key {
				return nil
			}
			return azureCredentialConflict(key, present)
		})
	}
	keyFileSet := strings.TrimSpace(env.get(keySetting+"_FILE")) != ""
	credential := oneOf(
		member(keySetting, !keyFileSet && strings.TrimSpace(env.get(keySetting)) != ""),
		member(keySetting+"_FILE", keyFileSet),
		member("DISPATCH_AZURE_TENANT_ID", signIn.TenantID != ""),
		member("DISPATCH_AZURE_CLIENT_ID", signIn.ClientID != ""),
		member("DISPATCH_AZURE_FEDERATED_TOKEN_FILE", signIn.TokenFile != ""),
	)
	place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER"))
	dev := usableDevEmbedder(env)
	keySet := keyFileSet || strings.TrimSpace(env.get(keySetting)) != ""
	if place == embed.PlaceAzure && dev != "1" {
		problems.setTogether([]togetherMember{
			member(azureEmbedEndpointSetting, strings.TrimSpace(env.get(azureEmbedEndpointSetting)) != ""),
			member(azureEmbedQuotaSetting, strings.TrimSpace(env.get(azureEmbedQuotaSetting)) != ""),
			credential,
		}, func(accepted func(string) bool) bool {
			return accepted("DISPATCH_EMBEDDER") && accepted("DISPATCH_DEV_SIGNIN") &&
				(env.get("DISPATCH_DEV_SIGNIN") != "1" || accepted("DISPATCH_DEV_EMBEDDER"))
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
		signIn.require(problems, func(accepted func(string) bool) bool {
			return !keySet && accepted("DISPATCH_EMBEDDER") && accepted("DISPATCH_DEV_SIGNIN") &&
				(env.get("DISPATCH_DEV_SIGNIN") != "1" || accepted("DISPATCH_DEV_EMBEDDER"))
		}, fmt.Errorf("DISPATCH_EMBEDDER=azure needs the keyless Azure sign-in (%s)", azureKeylessNames))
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
