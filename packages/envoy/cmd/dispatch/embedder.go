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
	// defaultAzureDeployment is DISPATCH_AZURE_EMBED_DEPLOYMENT when it is unset.
	defaultAzureDeployment = "embed-v-4-0"
	// azureEmbedSettingPrefix begins the name of every setting only DISPATCH_EMBEDDER=azure
	// reads; the shared Azure sign-in is three rows of its own, which an azure model group reads too.
	azureEmbedSettingPrefix = "DISPATCH_AZURE_EMBED_"
	// azureEmbedEndpointSetting names the setting that holds the base URL of the Azure
	// deployment's embeddings route.
	azureEmbedEndpointSetting = "DISPATCH_AZURE_EMBED_ENDPOINT"
	// azureEmbedQuotaSetting names the setting that holds the Azure deployment's tokens-per-minute
	// quota.
	azureEmbedQuotaSetting = "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"
	// azureKeyNames is the key form of Azure credential, as a refusal names it.
	azureKeyNames = "DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY"
	// azureKeylessNames is the keyless form of Azure credential, as a refusal names it.
	azureKeylessNames = "DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE"
)

// embedderConfig is where meaning search embeds text, as resolveEmbedder checked it. Place is
// embed.PlaceBedrock (DISPATCH_EMBEDDER unset or bedrock), embed.PlaceAzure, or embed.PlaceDev
// (DISPATCH_DEV_EMBEDDER=1, a local harness); the rest is Azure's alone, empty under the other
// two. Under Azure exactly one credential is set: AzureKey, or the keyless trio AzureTenantID,
// AzureClientID and AzureTokenFile, all three. Place is "" where a refused setting leaves open
// whether a fix makes the place azure (refuseAzureEmbedValues).
type embedderConfig struct {
	Place                string
	AzureEndpoint        string
	AzureDeployment      string
	AzureTokensPerMinute int
	AzureKey             string
	AzureTenantID        string
	AzureClientID        string
	AzureTokenFile       string
	// Every judgment reuses this read, so a changing credential file cannot give one run two answers.
	key   *azureKeyRead
	group *togetherGroup
}

// azureKeyRead is DISPATCH_AZURE_EMBED_KEY as fileSetting read it: its value, or the refusal of
// the file DISPATCH_AZURE_EMBED_KEY_FILE names.
type azureKeyRead struct {
	value string
	err   *settingFileError
}

func readAzureEmbedKey(env settingValues) *azureKeyRead {
	value, err := fileSetting(env, "DISPATCH_AZURE_EMBED_KEY")
	return &azureKeyRead{value: value, err: err}
}

// A refused embedder choice leaves Azure-only settings open. Their own syntax and file
// judgments still apply, but no companion can be required until a choice is accepted.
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

// Neither another embedder place nor Azure accepts malformed Azure-only values. A key beside
// the shared sign-in is likewise refused by every place, even while the place is open.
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

// azureEmbedKey is the setting that holds DISPATCH_EMBEDDER=azure's key, its _FILE form where that
// is set, and whether every fix of the two leaves a key, judged from key, the one read of it. A
// key file fileSetting refuses is refused itself, and its fix to unset leaves
// DISPATCH_AZURE_EMBED_KEY's own value, so it counts only beside one.
func azureEmbedKey(env settingValues, key *azureKeyRead) (string, bool) {
	const name = "DISPATCH_AZURE_EMBED_KEY"
	if strings.TrimSpace(env.get(name+"_FILE")) != "" {
		return name + "_FILE", key.err == nil || strings.TrimSpace(env.get(name)) != ""
	}
	return name, key.value != ""
}

// azureEmbedEndpoint is DISPATCH_AZURE_EMBED_ENDPOINT trimmed, or why its value is refused: one
// credentialURLRefusal refuses, or one that is no absolute https URL with a host and no query or
// fragment, the base URL the embeddings route is appended to. Unset, it is "" and no refusal,
// since only the azure place needs it.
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

// tokensPerMinute is the deployment's tokens-per-minute quota the setting name holds, or why its
// value is refused: one that is no positive integer. Unset, it is 0 and no refusal, since only
// the place that reads it needs it.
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

// settingsSet names each variable of one group env sets, in table order: every row whose name
// begins with prefix, a row's _FILE form included. A refusal lists them, so an operator sees
// every setting the place it chose would have ignored.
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

// azureSignIn is the Azure sign-in both model services take, as readAzureSignIn found it: the
// three values, and the names of the rows the deployment set and of those it left unset, in
// table order, which is the order every refusal of the group names them in.
type azureSignIn struct {
	TenantID  string
	ClientID  string
	TokenFile string
	set       []string
	missing   []string
}

// readAzureSignIn reads the three rows of the shared Azure sign-in. They are named rows rather
// than a prefix because the embedder's own settings begin with DISPATCH_AZURE_ too, and an azure
// embedder and each azure model group read these three. One reader, because the embedder's
// resolution, a group's and the refusal of the sign-in with no reader must all read the same rows
// in the same order, and a second table could drift from the first.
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

// An accepted row can require the other keyless rows only when something reads this sign-in.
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

// newEmbedder builds the embedder cfg names, or nil when meaning search is off. The dev
// embedder is built first and calls nothing, since it is nothing but a hash of the text's
// words. Bedrock is built as it always was: with no AWS region reaching the process (a CI job,
// a devbox with no AWS_REGION) embed.NewBedrock fails, which is a warning and keyword-only
// search, never a refusal to boot. Azure is built from settings resolveEmbedder has already
// checked, so an error here is a shape that check missed; it calls nothing, so Azure or Entra
// being down fails an embedding later, never the boot. The Azure line it logs names the place
// and the identity, never the key.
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
