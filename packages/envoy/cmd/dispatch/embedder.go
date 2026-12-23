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
	// key is DISPATCH_AZURE_EMBED_KEY as resolveEmbedder read it, once, where the place is azure
	// or left open; every judgment of the key reads it here, so a file that changes between reads
	// cannot give one run two answers. Nil where the place reads no key.
	key *azureKeyRead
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

// resolveEmbedder reads DISPATCH_DEV_EMBEDDER, DISPATCH_EMBEDDER and the DISPATCH_AZURE_EMBED_*
// settings, and refuses, naming the setting, every shape newEmbedder could not build or would
// silently ignore: a DISPATCH_DEV_EMBEDDER that is neither 1 nor unset, and any other embedder
// setting beside DISPATCH_DEV_EMBEDDER=1; a place other than bedrock or azure; any
// DISPATCH_AZURE_EMBED_* setting under Bedrock, DISPATCH_EMBEDDER's default; and under Azure, an
// endpoint that is missing or not an absolute https URL with a host and no query or fragment, a
// quota that is missing or not a positive integer, a key file that is unreadable or blank, both
// credential forms, neither, or part of the keyless one. Beside a DISPATCH_DEV_EMBEDDER it
// refuses, under bedrock it reads on as
// bedrock: the flag's other fix, the dev embedder, reads no DISPATCH_AZURE_EMBED_* setting either,
// so each set one is refused whatever the flag is fixed to. Beside a DISPATCH_EMBEDDER it refuses,
// or a refused DISPATCH_DEV_EMBEDDER beside azure, a fix may make the place azure or another, so
// it names what every fix refuses among the DISPATCH_AZURE_EMBED_* settings
// (refuseAzureEmbedValues). The shared Azure sign-in it reads but never refuses: the embedder and
// each azure model group read those three rows, so refusing them is signInHasNoReader's, which
// knows every reader. It calls nothing, so a model service or a sign-in that is down never
// refuses boot.
//
// The dev embedder is a local harness's, so resolveBootConfig refuses it without dev sign-in,
// where it reads every setting that is only ever a local harness's.
func resolveEmbedder(env settingValues, problems *settingProblems) embedderConfig {
	devRefused := false
	switch flag := strings.TrimSpace(env.get("DISPATCH_DEV_EMBEDDER")); flag {
	case "":
	case "1":
		// The embedder's own group alone: the shared Azure sign-in belongs to the embedder and to
		// each azure model group, so a dev embedder beside an azure group reads as it should and
		// signInHasNoReader refuses the three where nothing reads them.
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
		return refuseAzureEmbedValues(env, problems)
	default:
		problems.invalid("DISPATCH_EMBEDDER", fmt.Errorf("DISPATCH_EMBEDDER=%q (expected bedrock or azure)", place))
		return refuseAzureEmbedValues(env, problems)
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

// refuseAzureEmbedValues names, beside a refused setting under which a fix may make the place
// azure or another, what every fix refuses among the DISPATCH_AZURE_EMBED_* settings that are
// set: an endpoint or a quota of the wrong shape, a key file that cannot be read or is empty, and
// a key every fix leaves (azureEmbedKey) beside a set row of the shared Azure sign-in, which the
// azure place refuses since it takes one credential, and which every other place refuses as set.
// Whether any other setting is read or needed waits for the fix, so none is named as missing or
// as set beside a place that does not read it. It returns the place left open, with the key it
// read.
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
			problems.add(name, "conflict", fmt.Errorf("%s set beside the keyless Azure sign-in (%s set): DISPATCH_EMBEDDER=azure takes one credential, and every other place reads no key", name, strings.Join(signIn.set, ", ")))
		}
	}
	return embedderConfig{key: key}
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

// require files the keyless sign-in's three rows, which are set together (setTogether) and which
// the embedder and an azure model group both read, in problems. Set in part, each unset row is
// required, and an operator is told which rows it has and which it is missing; none set, each is
// required for unsetWhole where enabled, a setting that needs the sign-in, says so.
func (s azureSignIn) require(problems *settingProblems, enabled bool, unsetWhole error) {
	var members []togetherMember
	for _, name := range s.set {
		members = append(members, togetherMember{name, true, true})
	}
	for _, name := range s.missing {
		members = append(members, togetherMember{name: name})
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
	cfg.key = readAzureEmbedKey(env)
	if cfg.key.err != nil {
		problems.file(cfg.key.err)
		// Which credential is set waits for the file's fix, unless every fix leaves a key: its fix
		// to unset leaves DISPATCH_AZURE_EMBED_KEY's own value, so each set row of the keyless
		// sign-in is beside a key whatever the file is fixed to.
		if _, keySet := azureEmbedKey(env, cfg.key); keySet {
			if signIn := readAzureSignIn(env); len(signIn.set) > 0 {
				problems.group("conflict", fmt.Errorf("DISPATCH_EMBEDDER=azure takes one credential, and both are set: the key (%s) and the keyless sign-in (%s set)", azureKeyNames, strings.Join(signIn.set, ", ")), signIn.set...)
			}
		}
		return cfg
	}
	cfg.AzureKey = cfg.key.value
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
	default:
		signIn.require(problems, false, nil)
	}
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
