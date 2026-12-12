package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	// defaultAzureDeployment is DISPATCH_AZURE_EMBED_DEPLOYMENT when it is unset.
	defaultAzureDeployment = "embed-v-4-0"
	// azureEmbedSettingPrefix begins the name of every setting only DISPATCH_EMBEDDER=azure
	// reads, but for the key, which a next Azure embedder signs in with too (azureKeyVariables);
	// the shared Azure sign-in is three rows of its own, which the answerer reads too.
	azureEmbedSettingPrefix = "DISPATCH_AZURE_EMBED_"
	// nextEmbedSettingPrefix begins the name of every setting only a next embedder reads, the
	// DISPATCH_NEXT_EMBEDDER that turns it on among them.
	nextEmbedSettingPrefix = "DISPATCH_NEXT_"
	// azureKeyNames is the key form of Azure credential, as a refusal names it.
	azureKeyNames = "DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY"
	// azureKeylessNames is the keyless form of Azure credential, as a refusal names it.
	azureKeylessNames = "DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE"
)

// bedrockEmbedSizes are the sizes Bedrock's Cohere Embed v4 answers, the sizes it documents for
// the request's output_dimension (embed.WithDimension): a Bedrock embedder asked for any other
// size fills no row of its vector set, so boot refuses it. Azure's deployments each have their
// own sizes, which only the deployment knows, so there the bound is vectorsets.MaxDimension
// alone.
var bedrockEmbedSizes = []int{256, 512, 1024, 1536}

// embedSizeList is sizes as a refusal names them, "256, 512, 1024 or 1536", built from the list
// itself so the two cannot drift.
func embedSizeList(sizes []int) string {
	names := make([]string, len(sizes))
	for i, size := range sizes {
		names[i] = strconv.Itoa(size)
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// azureKeyVariables are the key form of Azure credential, the bare row and its _FILE form: the
// current embedder's rows, which a next Azure embedder signs in with too.
var azureKeyVariables = []string{"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE"}

// embedderConfig is one embedder of meaning search, as resolveEmbedder checked it. Place is
// embed.PlaceBedrock (DISPATCH_EMBEDDER unset or bedrock), embed.PlaceAzure, or embed.PlaceDev
// (DISPATCH_DEV_EMBEDDER=1, a local harness); the Azure fields are Azure's alone, empty under the
// other two. Under Azure exactly one credential is set: AzureKey, or the keyless trio
// AzureTenantID, AzureClientID and AzureTokenFile, all three. Size, TextVersion and Floor are the
// vector set the embedder fills, under every place: the size its client asks for, the text it
// embeds and the floor search reads the set at.
type embedderConfig struct {
	Place                string
	AzureEndpoint        string
	AzureDeployment      string
	AzureQueryDeployment string
	AzureTokensPerMinute int
	AzureKey             string
	AzureTenantID        string
	AzureClientID        string
	AzureTokenFile       string
	Size                 int
	TextVersion          itemblocks.TextVersion
	Floor                float64
}

// embedderRows names the rows of one embedder of the spec's table of settings (RC5 of
// dispatch://INFRA-5538): the current embedder's, or the next one's. One reader takes either, so
// the two embedders are checked by the same rules in the same words, each naming its own rows.
type embedderRows struct {
	// place is the row that names the embedder's place, DISPATCH_EMBEDDER or
	// DISPATCH_NEXT_EMBEDDER.
	place string
	// The Azure rows. defaultDeployment is the deployment's value when it is unset, "" where the
	// deployment is required.
	endpoint, deployment, defaultDeployment, queryDeployment, tokensPerMinute string
	// The rows of the vector set the embedder fills.
	size, textVersion, floor string
}

var (
	// currentEmbedderRows are the current embedder's rows: the embedder search reads.
	currentEmbedderRows = embedderRows{
		place:    "DISPATCH_EMBEDDER",
		endpoint: "DISPATCH_AZURE_EMBED_ENDPOINT", deployment: "DISPATCH_AZURE_EMBED_DEPLOYMENT", defaultDeployment: defaultAzureDeployment,
		queryDeployment: "DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT", tokensPerMinute: "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE",
		size: "DISPATCH_EMBED_SIZE", textVersion: "DISPATCH_EMBED_TEXT_VERSION", floor: "DISPATCH_EMBED_FLOOR",
	}
	// nextEmbedderRows are the next embedder's rows: the embedder whose set fills beside the
	// current one's, which search moves to once it is whole.
	nextEmbedderRows = embedderRows{
		place:    "DISPATCH_NEXT_EMBEDDER",
		endpoint: "DISPATCH_NEXT_AZURE_EMBED_ENDPOINT", deployment: "DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT",
		queryDeployment: "DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT", tokensPerMinute: "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE",
		size: "DISPATCH_NEXT_EMBED_SIZE", textVersion: "DISPATCH_NEXT_EMBED_TEXT_VERSION", floor: "DISPATCH_NEXT_EMBED_FLOOR",
	}
)

// resolveEmbedder reads the current embedder (DISPATCH_DEV_EMBEDDER, DISPATCH_EMBEDDER, the
// DISPATCH_AZURE_EMBED_* settings and DISPATCH_EMBED_SIZE, DISPATCH_EMBED_TEXT_VERSION and
// DISPATCH_EMBED_FLOOR) and the next one (the DISPATCH_NEXT_* settings), nil where none is
// configured, and refuses, naming the setting, every shape newEmbedder and newNextEmbedder could
// not build or would silently ignore: a DISPATCH_DEV_EMBEDDER that is neither 1 nor unset, and
// any other embedder setting beside it but the set's size, text version and floor; a place other
// than bedrock or azure, or for the next embedder other than azure; any DISPATCH_AZURE_EMBED_*
// setting under Bedrock, DISPATCH_EMBEDDER's default, but the key a next Azure embedder signs in
// with; any DISPATCH_NEXT_* setting with DISPATCH_NEXT_EMBEDDER unset; under Azure, an endpoint
// that is missing or not an absolute https URL with a host and no query or fragment, a quota that
// is missing or not a positive integer, for the next embedder a deployment that is missing, a key
// file that is unreadable or blank, both credential forms, neither, or part of the keyless one;
// and a size that is not an integer from 1 to 2,000, or, on Bedrock, not one of the sizes Cohere
// Embed v4 answers (bedrockEmbedSizes), a text version other than 1 or 2 and a floor
// that is not a number from 0 to 1. The shared Azure sign-in it reads but never refuses: whichever
// of the embedders and the answerer is azure reads those three rows, so refusing them is
// resolveAnswerer's, which knows every place. It calls nothing, so a model service or a sign-in
// that is down never refuses boot.
//
// The dev embedder is a local harness's, so resolveBootConfig refuses it without dev sign-in,
// where it reads every setting that is only ever a local harness's.
func resolveEmbedder(env settingValues) (embedderConfig, *embedderConfig, error) {
	switch flag := strings.TrimSpace(env.get("DISPATCH_DEV_EMBEDDER")); flag {
	case "":
	case "1":
		// The embedder's own group alone: the shared Azure sign-in belongs to whichever of the
		// embedder and the answerer is azure, so a dev embedder beside an Azure answerer reads
		// as it should and resolveAnswerer refuses the three where neither place is. The set's
		// size, text version and floor are any current embedder's, the dev one's too.
		set := settingsSet(env, azureEmbedSettingPrefix)
		if place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER")); place != "" {
			set = append([]string{"DISPATCH_EMBEDDER"}, set...)
		}
		set = append(set, settingsSet(env, nextEmbedSettingPrefix)...)
		if len(set) > 0 {
			return embedderConfig{}, nil, fmt.Errorf("%s set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one", strings.Join(set, ", "))
		}
		cfg, err := readEmbedderSet(env, currentEmbedderRows, embedderConfig{Place: embed.PlaceDev})
		return cfg, nil, err
	default:
		return embedderConfig{}, nil, fmt.Errorf("DISPATCH_DEV_EMBEDDER=%q (expected 1 or unset)", flag)
	}
	nextPlace := strings.TrimSpace(env.get(nextEmbedderRows.place))
	current, err := resolveCurrentEmbedder(env, nextPlace == embed.PlaceAzure)
	if err != nil {
		return embedderConfig{}, nil, err
	}
	next, err := resolveNextEmbedder(env, nextPlace)
	if err != nil {
		return embedderConfig{}, nil, err
	}
	return current, next, nil
}

// resolveCurrentEmbedder is resolveEmbedder for the current embedder of a deployment that is no
// local harness. nextAzure is DISPATCH_NEXT_EMBEDDER=azure, whose embedder signs in with the
// current embedder's key, so a Bedrock embedder beside it takes that key.
func resolveCurrentEmbedder(env settingValues, nextAzure bool) (embedderConfig, error) {
	var cfg embedderConfig
	switch place := strings.TrimSpace(env.get(currentEmbedderRows.place)); place {
	case "", embed.PlaceBedrock:
		set := settingsSet(env, azureEmbedSettingPrefix)
		if nextAzure {
			set = slices.DeleteFunc(set, func(variable string) bool { return slices.Contains(azureKeyVariables, variable) })
		}
		if len(set) > 0 {
			chosen := "DISPATCH_EMBEDDER is bedrock"
			if place == "" {
				chosen = "DISPATCH_EMBEDDER is unset, which is bedrock"
			}
			return embedderConfig{}, fmt.Errorf("%s set, but %s: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure", strings.Join(set, ", "), chosen)
		}
		cfg = embedderConfig{Place: embed.PlaceBedrock}
	case embed.PlaceAzure:
		var err error
		if cfg, err = resolveAzureEmbedder(env, currentEmbedderRows); err != nil {
			return embedderConfig{}, err
		}
	default:
		return embedderConfig{}, fmt.Errorf("DISPATCH_EMBEDDER=%q (expected bedrock or azure)", place)
	}
	return readEmbedderSet(env, currentEmbedderRows, cfg)
}

// resolveNextEmbedder is resolveEmbedder for the next embedder, place being
// DISPATCH_NEXT_EMBEDDER: nil with none, where every other DISPATCH_NEXT_* setting is a group set
// in part, refused by name.
func resolveNextEmbedder(env settingValues, place string) (*embedderConfig, error) {
	switch place {
	case "":
		if set := settingsSet(env, nextEmbedSettingPrefix); len(set) > 0 {
			return nil, fmt.Errorf("%s set, but DISPATCH_NEXT_EMBEDDER is unset: the DISPATCH_NEXT_* settings configure a next embedder, which DISPATCH_NEXT_EMBEDDER=azure turns on", strings.Join(set, ", "))
		}
		return nil, nil
	case embed.PlaceAzure:
		cfg, err := resolveAzureEmbedder(env, nextEmbedderRows)
		if err != nil {
			return nil, err
		}
		if cfg, err = readEmbedderSet(env, nextEmbedderRows, cfg); err != nil {
			return nil, err
		}
		return &cfg, nil
	}
	return nil, fmt.Errorf("DISPATCH_NEXT_EMBEDDER=%q (expected azure)", place)
}

// readEmbedderSet reads the rows of the vector set the embedder of rows fills into cfg: its size,
// main's 1,536 when unset (embed.DefaultDimension); its text version, main's text when unset
// (itemblocks.TextOne); and its floor, main's when unset (vectorsets.DefaultFloor). A size past
// what a set holds is refused for either place, and one Bedrock's model does not answer is
// refused under Bedrock, naming the sizes it does (bedrockEmbedSizes).
func readEmbedderSet(env settingValues, rows embedderRows, cfg embedderConfig) (embedderConfig, error) {
	cfg.Size, cfg.TextVersion, cfg.Floor = embed.DefaultDimension, itemblocks.TextOne, vectorsets.DefaultFloor
	if size := strings.TrimSpace(env.get(rows.size)); size != "" {
		n, err := strconv.Atoi(size)
		if err != nil || n < 1 || n > vectorsets.MaxDimension {
			return embedderConfig{}, fmt.Errorf("%s=%q (expected an integer from 1 to %d, the size of the embedder's vectors)", rows.size, size, vectorsets.MaxDimension)
		}
		if cfg.Place == embed.PlaceBedrock && !slices.Contains(bedrockEmbedSizes, n) {
			return embedderConfig{}, fmt.Errorf("%s=%q, where Bedrock's Cohere Embed v4 answers %s: give it one of those sizes, or another place (%s)",
				rows.size, size, embedSizeList(bedrockEmbedSizes), rows.place)
		}
		cfg.Size = n
	}
	if version := strings.TrimSpace(env.get(rows.textVersion)); version != "" {
		n, err := strconv.Atoi(version)
		if err == nil {
			cfg.TextVersion, err = itemblocks.TextVersionOf(n)
		}
		if err != nil {
			return embedderConfig{}, fmt.Errorf("%s=%q (expected 1, the text of earlier releases, or 2, which names each passage's owner)", rows.textVersion, version)
		}
	}
	if floor := strings.TrimSpace(env.get(rows.floor)); floor != "" {
		f, err := strconv.ParseFloat(floor, 64)
		if err != nil || !(f >= 0 && f <= 1) {
			return embedderConfig{}, fmt.Errorf("%s=%q (expected a number from 0 to 1, the lowest cosine similarity a meaning row is ranked at)", rows.floor, floor)
		}
		cfg.Floor = f
	}
	return cfg, nil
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
// than a prefix because the embedder's own settings begin with DISPATCH_AZURE_ too, and
// whichever of the embedders and the answerer is azure reads these three. One reader, because
// the embedders' resolution, the answerer's and the refusal of the group with no place on Azure
// must all read the same rows in the same order, and a second table could drift from the first.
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

// refusePartial is the one refusal of a sign-in set in part, which the embedders and the
// answerer all write: the keyless form is all three rows or none, and an operator is told which of
// them it has and which it is missing.
func (s azureSignIn) refusePartial() error {
	return fmt.Errorf("the keyless Azure sign-in needs %s: %s set, %s missing", azureKeylessNames, strings.Join(s.set, ", "), strings.Join(s.missing, ", "))
}

// resolveAzureEmbedder is resolveEmbedder for an embedder whose place row (rows.place) is azure.
// Its credential is the current embedder's Azure sign-in rows for either embedder: the key
// (DISPATCH_AZURE_EMBED_KEY) or the shared keyless sign-in.
func resolveAzureEmbedder(env settingValues, rows embedderRows) (embedderConfig, error) {
	cfg := embedderConfig{Place: embed.PlaceAzure}
	endpoint := strings.TrimSpace(env.get(rows.endpoint))
	if endpoint == "" {
		return embedderConfig{}, fmt.Errorf("%s is required when %s is azure", rows.endpoint, rows.place)
	}
	if err := credentialURLRefusal(rows.endpoint, "an endpoint's URL", endpoint); err != nil {
		return embedderConfig{}, err
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || strings.ContainsAny(endpoint, "?#") {
		return embedderConfig{}, fmt.Errorf("%s=%q (expected an absolute https URL with a host and no query or fragment, the base URL the embeddings route is appended to)", rows.endpoint, redact.URL(endpoint))
	}
	cfg.AzureEndpoint = endpoint
	cfg.AzureDeployment = cmp.Or(strings.TrimSpace(env.get(rows.deployment)), rows.defaultDeployment)
	if cfg.AzureDeployment == "" {
		return embedderConfig{}, fmt.Errorf("%s is required when %s is azure: the deployment each passage is embedded through, which the vectors' identity names", rows.deployment, rows.place)
	}
	cfg.AzureQueryDeployment = strings.TrimSpace(env.get(rows.queryDeployment))
	quota := strings.TrimSpace(env.get(rows.tokensPerMinute))
	if quota == "" {
		return embedderConfig{}, fmt.Errorf("%s is required when %s is azure: the deployment's tokens-per-minute quota", rows.tokensPerMinute, rows.place)
	}
	cfg.AzureTokensPerMinute, err = strconv.Atoi(quota)
	if err != nil || cfg.AzureTokensPerMinute <= 0 {
		return embedderConfig{}, fmt.Errorf("%s=%q (expected a positive integer, the deployment's tokens-per-minute quota)", rows.tokensPerMinute, quota)
	}

	cfg.AzureKey, err = fileSetting(env, "DISPATCH_AZURE_EMBED_KEY")
	if err != nil {
		return embedderConfig{}, err
	}
	signIn := readAzureSignIn(env)
	cfg.AzureTenantID, cfg.AzureClientID, cfg.AzureTokenFile = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	switch {
	case cfg.AzureKey != "" && len(signIn.set) > 0:
		return embedderConfig{}, fmt.Errorf("%s=azure takes one credential, and both are set: the key (%s) and the keyless sign-in (%s set)", rows.place, azureKeyNames, strings.Join(signIn.set, ", "))
	case cfg.AzureKey == "" && len(signIn.set) == 0:
		return embedderConfig{}, fmt.Errorf("%s=azure needs a credential: the key (%s), or the keyless sign-in (%s)", rows.place, azureKeyNames, azureKeylessNames)
	case len(signIn.set) > 0 && len(signIn.missing) > 0:
		return embedderConfig{}, signIn.refusePartial()
	}
	return cfg, nil
}

// newEmbedder builds the current embedder cfg names, or nil when meaning search is off, each
// client asking for the size of the set it fills (cfg.Size). The dev embedder is built first and
// calls nothing, since it is nothing but a hash of the text's words. Bedrock is built as it always
// was: with no AWS region reaching the process (a CI job, a devbox with no AWS_REGION)
// embed.NewBedrock fails, which is a warning and keyword-only search, never a refusal to boot.
// Azure is built from settings resolveEmbedder has already checked, so an error here is a shape
// that check missed; it calls nothing, so Azure or Entra being down fails an embedding later,
// never the boot. The Azure line it logs names the place and the identity, never the key.
func newEmbedder(ctx context.Context, cfg embedderConfig) (embed.Embedder, error) {
	if cfg.Place == embed.PlaceDev {
		client := embed.NewDev(cfg.Size)
		slog.Warn("dispatch: meaning search embeds with the dev embedder, which hashes words and calls no model service; its vectors rank nothing a model embedded",
			"place", embed.PlaceDev, "identity", client.Identity())
		return client, nil
	}
	if cfg.Place != embed.PlaceAzure {
		client, err := embed.NewBedrock(ctx, embed.WithDimension(cfg.Size))
		if err != nil {
			slog.Warn("dispatch: meaning search unavailable", "error", err)
			return nil, nil
		}
		return client, nil
	}
	client, credential, err := newAzureEmbedder(cfg)
	if err != nil {
		return nil, err
	}
	slog.Info("dispatch: meaning search embeds through Azure AI Foundry", "place", embed.PlaceAzure, "identity", client.Identity(), "credential", credential)
	return client, nil
}

// newNextEmbedder builds the next embedder cfg names, from settings resolveEmbedder has already
// checked, so an error is a shape that check missed; like newEmbedder's Azure client it calls
// nothing, and its line names the place and the identity, never the key.
func newNextEmbedder(cfg embedderConfig) (embed.Embedder, error) {
	if cfg.Place != embed.PlaceAzure {
		return nil, fmt.Errorf("the next embedder's place %q has no client: DISPATCH_NEXT_EMBEDDER takes azure", cfg.Place)
	}
	client, credential, err := newAzureEmbedder(cfg)
	if err != nil {
		return nil, err
	}
	slog.Info("dispatch: the next embedder embeds through Azure AI Foundry", "place", embed.PlaceAzure, "identity", client.Identity(), "credential", credential)
	return client, nil
}

// newAzureEmbedder is the Azure client of cfg, and the form of credential it signs in with, "key"
// or "keyless", as its boot line names it.
func newAzureEmbedder(cfg embedderConfig) (*embed.AzureClient, string, error) {
	azure := embed.AzureConfig{
		Endpoint:        cfg.AzureEndpoint,
		Deployment:      cfg.AzureDeployment,
		QueryDeployment: cfg.AzureQueryDeployment,
		Dimensions:      cfg.Size,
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
			return nil, "", err
		}
		azure.Tokens = tokens
		credential = "keyless"
	}
	client, err := embed.NewAzure(azure)
	if err != nil {
		return nil, "", err
	}
	return client, credential, nil
}

// vectorSetKey is the key vectorsets.Register turns client, built from cfg, into: the client's
// identity, cfg's query deployment, text version, size, floor and tokens a minute, and the
// client itself, which embeds the query of a search that reads the key's set. The query
// deployment and the tokens a minute reach the API through the key, which holds every setting of
// the embedder that a search's pipeline version names (api's searchPipelineInputs); the tokens a
// minute is the configured quota itself, which the client holds only as the two thirds its
// background work is paced at (embed.Limits.BackgroundTokensPerMinute, rounded).
func vectorSetKey(cfg embedderConfig, client embed.Embedder) *vectorsets.Key {
	return &vectorsets.Key{
		Identity: client.Identity(), QueryDeployment: cfg.AzureQueryDeployment, TextVersion: cfg.TextVersion,
		Dimension: cfg.Size, TokensPerMinute: cfg.AzureTokensPerMinute, Embedder: client, Floor: cfg.Floor,
	}
}
