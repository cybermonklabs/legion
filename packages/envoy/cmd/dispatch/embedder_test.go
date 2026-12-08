package main

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact"
)

// testAzureKey is the API key azureEmbedEnvironment sets, which no log line or refusal may carry.
const testAzureKey = "azure-key-value"

// azureEmbedEnvironment is a boot environment (signInEnvironment's) whose meaning search embeds
// through Azure with the key form of credential, with overrides applied; an override of "" leaves
// the variable empty, which is unset.
func azureEmbedEnvironment(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DISPATCH_EMBEDDER":                      "azure",
		"DISPATCH_AZURE_EMBED_ENDPOINT":          "https://embed.example/models",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "300000",
		"DISPATCH_AZURE_EMBED_KEY":               testAzureKey,
	}
	for name, value := range overrides {
		values[name] = value
	}
	return signInEnvironment(values)
}

// azureFederated is the Azure sign-in the embedder and the answerer share, which whichever of
// them is azure reads.
var azureFederated = map[string]string{
	"DISPATCH_AZURE_TENANT_ID":            "tenant-id",
	"DISPATCH_AZURE_CLIENT_ID":            "client-id",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/var/run/secrets/azure-federation/token",
}

// azureKeyless is the keyless form of Azure credential, in place of azureEmbedEnvironment's key.
var azureKeyless = withOverrides(azureFederated, map[string]string{"DISPATCH_AZURE_EMBED_KEY": ""})

// nextAzureEmbedder is a next Azure embedder's rows that are required with it: no query
// deployment, and the size, text version and floor unset. It signs in with the current
// embedder's Azure sign-in rows, the key azureEmbedEnvironment sets unless a test sets another.
var nextAzureEmbedder = map[string]string{
	"DISPATCH_NEXT_EMBEDDER":                "azure",
	"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT":    "https://next-embed.example/models",
	"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT":  "embed-v-5-pro",
	"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "600000",
}

// nextAzureEmbedEnvironment is azureEmbedEnvironment with a next Azure embedder beside the current
// one (nextAzureEmbedder), with overrides applied over both.
func nextAzureEmbedEnvironment(overrides map[string]string) map[string]string {
	return azureEmbedEnvironment(withOverrides(nextAzureEmbedder, overrides))
}

// withMainsSet is cfg holding main's vector set, each value written out rather than read from
// its constant: 1,536 dimensions, text version 1 and the floor 0.25.
func withMainsSet(cfg embedderConfig) embedderConfig {
	cfg.Size, cfg.TextVersion, cfg.Floor = 1536, itemblocks.TextOne, 0.25
	return cfg
}

// withOverrides is base with overrides applied over it, base itself unchanged.
func withOverrides(base, overrides map[string]string) map[string]string {
	values := map[string]string{}
	for name, value := range base {
		values[name] = value
	}
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

// capturedLog sends the default logger to the returned buffer for the rest of the test.
func capturedLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	return &logged
}

// azureEmbedderFor is the embedder newEmbedder builds for azureEmbedEnvironment(overrides).
func azureEmbedderFor(t *testing.T, overrides map[string]string) embed.Embedder {
	t.Helper()
	embedder, err := newEmbedder(context.Background(), resolveWith(t, azureEmbedEnvironment(overrides)).Embedder)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	return embedder
}

// nextEmbedderFor is the next embedder newNextEmbedder builds for
// nextAzureEmbedEnvironment(overrides).
func nextEmbedderFor(t *testing.T, overrides map[string]string) embed.Embedder {
	t.Helper()
	next := resolveWith(t, nextAzureEmbedEnvironment(overrides)).NextEmbedder
	if next == nil {
		t.Fatal("resolveBootConfig resolved no next embedder")
	}
	embedder, err := newNextEmbedder(*next)
	if err != nil {
		t.Fatalf("newNextEmbedder: %v", err)
	}
	return embedder
}

// Meaning search's place is checked whole at boot: each shape newEmbedder could not build, or a
// setting it would silently ignore, refuses, naming the setting and never the key.
func TestResolveBootConfigRefusesEveryEmbedderShapeItCannotUse(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	blank := writeFile(t, "blank-key", " \n")
	endpoint := func(value string) map[string]string {
		return azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": value})
	}
	quota := func(value string) map[string]string {
		return azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": value})
	}
	const endpointShape = "(expected an absolute https URL with a host and no query or fragment, the base URL the embeddings route is appended to)"
	// withheld is how a refusal quotes an endpoint redact.URL does not print: one with no scheme or
	// no host, since such a value could hold a credential no check can find.
	const withheld = `="` + redact.NotPrinted + `" ` + endpointShape
	// queried is the refusal of a query or a fragment, which credentialURLRefusal names by the
	// setting alone, as it does a user name, a password and an "@" past the host.
	const queried = "DISPATCH_AZURE_EMBED_ENDPOINT cannot be read: it holds a query or a fragment, which an endpoint's URL has none of"
	const quotaShape = "(expected a positive integer, the deployment's tokens-per-minute quota)"
	type refusal struct {
		name   string
		env    map[string]string
		naming []string
	}
	cases := []refusal{
		{"an unknown place", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "openai"}),
			[]string{`DISPATCH_EMBEDDER="openai" (expected bedrock or azure)`}},
		{"a place in capitals", azureEmbedEnvironment(map[string]string{"DISPATCH_EMBEDDER": "Azure"}),
			[]string{`DISPATCH_EMBEDDER="Azure" (expected bedrock or azure)`}},
		{"azure without an endpoint", endpoint(""),
			[]string{"DISPATCH_AZURE_EMBED_ENDPOINT is required when DISPATCH_EMBEDDER is azure"}},
		{"a plain-http endpoint", endpoint("http://embed.example/models"),
			[]string{`DISPATCH_AZURE_EMBED_ENDPOINT="http://embed.example/models" ` + endpointShape}},
		{"a relative endpoint", endpoint("embed.example/models"),
			[]string{"DISPATCH_AZURE_EMBED_ENDPOINT" + withheld}},
		{"an endpoint with no host", endpoint("https:///models"),
			[]string{"DISPATCH_AZURE_EMBED_ENDPOINT" + withheld}},
		{"an endpoint with a query", endpoint("https://embed.example/models?api-version=2024-05-01-preview"),
			[]string{queried}},
		{"an endpoint with an empty query", endpoint("https://embed.example/models?"),
			[]string{queried}},
		{"an endpoint with a fragment", endpoint("https://embed.example/models#embeddings"),
			[]string{queried}},
		{"azure without a quota", quota(""),
			[]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE is required when DISPATCH_EMBEDDER is azure"}},
		{"a zero quota", quota("0"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="0" ` + quotaShape}},
		{"a negative quota", quota("-300000"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="-300000" ` + quotaShape}},
		{"a fractional quota", quota("1.5"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="1.5" ` + quotaShape}},
		{"a quota that is not a number", quota("300k"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="300k" ` + quotaShape}},
		{"both credential forms", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey})),
			[]string{"DISPATCH_EMBEDDER=azure takes one credential, and both are set", "DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE set"}},
		{"the key and part of the keyless sign-in", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_CLIENT_ID": "client-id"}),
			[]string{"DISPATCH_EMBEDDER=azure takes one credential, and both are set", "DISPATCH_AZURE_CLIENT_ID set"}},
		{"neither credential form", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": ""}),
			[]string{"DISPATCH_EMBEDDER=azure needs a credential: the key (DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY), or the keyless sign-in (DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE)"}},
		{"a tenant alone", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": "", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})),
			[]string{"the keyless Azure sign-in needs DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE: DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"}},
		{"the keyless sign-in without its token file", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})),
			[]string{"DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID set, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"}},
		{"an unreadable key file", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": "", "DISPATCH_AZURE_EMBED_KEY_FILE": missing}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place"}},
		{"a blank key file beside a bare key", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": blank}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE names a file that is empty, and DISPATCH_AZURE_EMBED_KEY is not read in its place"}},
	}
	// Every DISPATCH_AZURE_EMBED_ variable, a _FILE form included, is refused under Bedrock,
	// whether DISPATCH_EMBEDDER says so or is unset.
	for _, variable := range []string{
		"DISPATCH_AZURE_EMBED_ENDPOINT", "DISPATCH_AZURE_EMBED_DEPLOYMENT", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE",
		"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE", "DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT",
	} {
		cases = append(cases,
			refusal{variable + " under the default", signInEnvironment(map[string]string{variable: "x"}),
				[]string{variable + " set, but DISPATCH_EMBEDDER is unset, which is bedrock: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure"}},
			refusal{variable + " under bedrock", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock", variable: "x"}),
				[]string{variable + " set, but DISPATCH_EMBEDDER is bedrock"}},
		)
	}
	// The shared sign-in is refused only where neither model service is on Azure: a Bedrock
	// embedder beside an Azure answerer reads all three. The three are the reader's own rows,
	// in table order, which an empty environment leaves wholly missing, so no list here can
	// drift from the one the resolvers walk.
	for _, variable := range readAzureSignIn(envGetter(nil)).missing {
		cases = append(cases,
			refusal{variable + " with neither place azure", signInEnvironment(map[string]string{variable: "x"}),
				[]string{variable + " set, but none of DISPATCH_EMBEDDER, DISPATCH_NEXT_EMBEDDER and DISPATCH_ANSWERER is azure and no model group's kind is azure: the shared Azure sign-in is read by each embedder and the answerer that is azure, and by each azure model group"}},
			refusal{variable + " under bedrock", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock", variable: "x"}),
				[]string{variable + " set, but none of DISPATCH_EMBEDDER, DISPATCH_NEXT_EMBEDDER and DISPATCH_ANSWERER is azure"}},
		)
	}
	cases = append(cases, refusal{"the whole Azure configuration under bedrock", azureEmbedEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock"}),
		[]string{"DISPATCH_AZURE_EMBED_ENDPOINT, DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE, DISPATCH_AZURE_EMBED_KEY set, but DISPATCH_EMBEDDER is bedrock"}})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveBootConfig(envGetter(tc.env))
			if err == nil {
				t.Fatalf("resolveBootConfig: no error, want a refusal naming %q", tc.naming)
			}
			for _, want := range tc.naming {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to name %q", err, want)
				}
			}
			if strings.Contains(err.Error(), testAzureKey) {
				t.Errorf("err = %v carries the key", err)
			}
		})
	}
}

// A deployment that sets nothing new boots Bedrock exactly as before: with no AWS region, meaning
// search is off with the warning it always logged, never a refusal; with one, the Bedrock client.
func TestNewEmbedderBuildsBedrockWhenNothingNewIsSet(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault); and it sets
	// environment variables for the whole process.
	boot := resolveWith(t, nil)
	if boot.Embedder != withMainsSet(embedderConfig{Place: embed.PlaceBedrock}) || boot.NextEmbedder != nil {
		t.Fatalf("Embedder = %+v, next %+v; want Bedrock at main's set and nothing else", boot.Embedder, boot.NextEmbedder)
	}
	if explicit := resolveWith(t, map[string]string{"DISPATCH_EMBEDDER": " bedrock "}); explicit.Embedder != boot.Embedder {
		t.Errorf("DISPATCH_EMBEDDER=bedrock: Embedder = %+v, want the default's %+v", explicit.Embedder, boot.Embedder)
	}
	noFile := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", noFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", noFile)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_REGION", "")

	logged := capturedLog(t)
	embedder, err := newEmbedder(context.Background(), boot.Embedder)
	if err != nil || embedder != nil {
		t.Fatalf("no AWS region: newEmbedder = %v, %v, want no embedder and no error", embedder, err)
	}
	if !strings.Contains(logged.String(), `level=WARN msg="dispatch: meaning search unavailable" error="embed: needs an AWS region`) {
		t.Errorf("no AWS region: logged %q, want the meaning-search-unavailable warning", logged.String())
	}

	t.Setenv("AWS_REGION", "us-east-1")
	logged.Reset()
	embedder, err = newEmbedder(context.Background(), boot.Embedder)
	if err != nil || embedder == nil || embedder.Identity() != embed.BedrockModel {
		t.Fatalf("AWS_REGION set: newEmbedder = %v, %v, want the Bedrock client of %s", embedder, err, embed.BedrockModel)
	}
	if logged.Len() != 0 {
		t.Errorf("AWS_REGION set: logged %q, want nothing", logged.String())
	}
}

// Either Azure credential builds the Azure client, named by the endpoint's host and the
// deployment, and logs one line naming the place and the identity, never the key.
func TestNewEmbedderBuildsAzureFromEitherCredential(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	for credential, env := range map[string]map[string]string{
		"key":     azureEmbedEnvironment(nil),
		"keyless": azureEmbedEnvironment(azureKeyless),
	} {
		t.Run(credential, func(t *testing.T) {
			logged := capturedLog(t)
			embedder, err := newEmbedder(context.Background(), resolveWith(t, env).Embedder)
			if err != nil {
				t.Fatalf("newEmbedder: %v", err)
			}
			if _, ok := embedder.(*embed.AzureClient); !ok {
				t.Fatalf("newEmbedder built %T, want *embed.AzureClient", embedder)
			}
			const identity = "azure:embed.example/embed-v-4-0"
			if got := embedder.Identity(); got != identity {
				t.Errorf("Identity() = %q, want %q", got, identity)
			}
			if got := embedder.Limits().BackgroundTokensPerMinute; got != 200_000 {
				t.Errorf("BackgroundTokensPerMinute = %d, want two thirds of the 300,000 quota", got)
			}
			want := `level=INFO msg="dispatch: meaning search embeds through Azure AI Foundry" place=azure identity=` + identity + " credential=" + credential + "\n"
			if line := logged.String(); !strings.HasSuffix(line, want) || strings.Count(line, "\n") != 1 || strings.Contains(line, testAzureKey) {
				t.Errorf("logged %q, want the one line %q", line, want)
			}
		})
	}
}

// The dev embedder embeds by hashing words, so a deployment that set it would answer meaning
// search with vectors that mean nothing and never know: it is read only by a local harness,
// which is what DISPATCH_DEV_SIGNIN=1 marks, and it reads no setting of a model service.
func TestTheDevEmbedderNeedsDevSignIn(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"},
		"DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1")
	refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "yes"},
		`DISPATCH_DEV_EMBEDDER="yes" (expected 1 or unset)`)
	for _, beside := range []map[string]string{
		{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models"},
		{"DISPATCH_EMBEDDER": "bedrock"},
		{"DISPATCH_AZURE_EMBED_KEY": testAzureKey},
		nextAzureEmbedder,
		{"DISPATCH_NEXT_EMBED_SIZE": "1024"},
	} {
		overrides := withOverrides(beside, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"})
		if _, err := resolveBootConfig(devSignInEnvironment(overrides)); err == nil ||
			!strings.Contains(err.Error(), "set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one") {
			t.Errorf("resolveBootConfig(%v) = %v, want a refusal naming the settings beside it", overrides, err)
		}
	}

	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
	if err != nil || boot.Embedder != withMainsSet(embedderConfig{Place: embed.PlaceDev}) {
		t.Fatalf("under dev sign-in: Embedder = %+v, %v; want the dev place at main's set and nothing else", boot.Embedder, err)
	}
	logged := capturedLog(t)
	embedder, err := newEmbedder(context.Background(), boot.Embedder)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	if _, ok := embedder.(*embed.DevClient); !ok {
		t.Fatalf("newEmbedder built %T, want *embed.DevClient", embedder)
	}
	if place, _ := embed.IdentityPlace(embedder.Identity()); place != embed.PlaceDev {
		t.Errorf("Identity() = %q, which names the place %q, not %q", embedder.Identity(), place, embed.PlaceDev)
	}
	if line := logged.String(); !strings.Contains(line, "place=dev identity="+embedder.Identity()) || !strings.Contains(line, "level=WARN") {
		t.Errorf("logged %q, want one warning naming the place and the identity", line)
	}
}

// everyEmbedderRow sets every row of the spec's table of settings that is always there (RC5 of
// dispatch://INFRA-5538, specEmbedderSettings in settings_embedder_test.go), each to a value none
// of their defaults is: a current Azure embedder signing in with the keyless form, and a next
// Azure embedder beside it, which signs in with the same rows.
var everyEmbedderRow = withOverrides(azureKeyless, map[string]string{
	"DISPATCH_EMBEDDER":                          "azure",
	"DISPATCH_AZURE_EMBED_ENDPOINT":              "https://embed.example/models",
	"DISPATCH_AZURE_EMBED_DEPLOYMENT":            "embed-v-5-pro",
	"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT":      "embed-v-5-fast",
	"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE":     "300000",
	"DISPATCH_EMBED_SIZE":                        "1024",
	"DISPATCH_EMBED_TEXT_VERSION":                "2",
	"DISPATCH_EMBED_FLOOR":                       "0.31",
	"DISPATCH_NEXT_EMBEDDER":                     "azure",
	"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT":         "https://next-embed.example/models",
	"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT":       "embed-v-5-large",
	"DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT": "embed-v-5-large-fast",
	"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE":      "600000",
	"DISPATCH_NEXT_EMBED_SIZE":                   "768",
	"DISPATCH_NEXT_EMBED_TEXT_VERSION":           "2",
	"DISPATCH_NEXT_EMBED_FLOOR":                  "0.29",
})

// Every row of the spec's table of settings is read by its name into the embedder it configures:
// the current embedder's rows into Embedder, the next embedder's into NextEmbedder, which signs in
// with the current embedder's Azure sign-in rows, and each client and vector set key the boot
// builds from them carries what they say. Each row holds a value no default is, so a row read
// under another name, or not read, leaves a field at its default and fails the comparison.
func TestResolveEmbedderReadsEveryRowOfTheSpecTable(t *testing.T) {
	// Not parallel: newEmbedder and newNextEmbedder log through the process's default logger,
	// which other tests of this file replace (logtest.SetDefault).
	for _, row := range specEmbedderSettings {
		if _, set := everyEmbedderRow[row]; !set && !slices.Contains(azureKeyVariables, row) {
			t.Errorf("%s, a row of the spec's table of settings, is not set here", row)
		}
	}
	boot := resolveWith(t, everyEmbedderRow)
	signIn := embedderConfig{AzureTenantID: "tenant-id", AzureClientID: "client-id", AzureTokenFile: "/var/run/secrets/azure-federation/token"}
	current := signIn
	current.Place, current.AzureEndpoint, current.AzureDeployment, current.AzureQueryDeployment = embed.PlaceAzure, "https://embed.example/models", "embed-v-5-pro", "embed-v-5-fast"
	current.AzureTokensPerMinute, current.Size, current.TextVersion, current.Floor = 300_000, 1024, itemblocks.TextTwo, 0.31
	if boot.Embedder != current {
		t.Errorf("Embedder = %+v, want %+v", boot.Embedder, current)
	}
	next := signIn
	next.Place, next.AzureEndpoint, next.AzureDeployment, next.AzureQueryDeployment = embed.PlaceAzure, "https://next-embed.example/models", "embed-v-5-large", "embed-v-5-large-fast"
	next.AzureTokensPerMinute, next.Size, next.TextVersion, next.Floor = 600_000, 768, itemblocks.TextTwo, 0.29
	if boot.NextEmbedder == nil || *boot.NextEmbedder != next {
		t.Fatalf("NextEmbedder = %+v, want %+v", boot.NextEmbedder, next)
	}

	currentClient, err := newEmbedder(context.Background(), boot.Embedder)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	nextClient, err := newNextEmbedder(*boot.NextEmbedder)
	if err != nil {
		t.Fatalf("newNextEmbedder: %v", err)
	}
	for _, key := range []struct {
		name string
		got  *vectorsets.Key
		want vectorsets.Key
	}{
		{"current", vectorSetKey(boot.Embedder, currentClient), vectorsets.Key{
			Identity: "azure:embed.example/embed-v-5-pro", QueryDeployment: "embed-v-5-fast", TokensPerMinute: 300_000,
			TextVersion: itemblocks.TextTwo, Dimension: 1024, Embedder: currentClient, Floor: 0.31}},
		{"next", vectorSetKey(*boot.NextEmbedder, nextClient), vectorsets.Key{
			Identity: "azure:next-embed.example/embed-v-5-large", QueryDeployment: "embed-v-5-large-fast", TokensPerMinute: 600_000,
			TextVersion: itemblocks.TextTwo, Dimension: 768, Embedder: nextClient, Floor: 0.29}},
	} {
		if *key.got != key.want {
			t.Errorf("the %s embedder's vector set key = %+v, want %+v", key.name, *key.got, key.want)
		}
		if key.got.Embedder.Identity() != key.want.Identity {
			t.Errorf("the %s embedder's client embeds under %s, want %s", key.name, key.got.Embedder.Identity(), key.want.Identity)
		}
	}
	if got := nextClient.Limits().BackgroundTokensPerMinute; got != 400_000 {
		t.Errorf("the next embedder's BackgroundTokensPerMinute = %d, want two thirds of 600,000", got)
	}
}

// With none of its new rows set, the current embedder is main's: no query deployment, 1,536
// dimensions, text version 1 (main's text) and the floor 0.25, whatever its place, and no next
// embedder. Its vector set key is then main's (identity, text version 1, 1,536 dimensions), which
// vectorsets.Register gives the embeddings store's set, so a merge changes no live answer.
func TestTheCurrentEmbedderTakesMainsValuesWithItsNewRowsUnset(t *testing.T) {
	// Not parallel: newEmbedder logs through the process's default logger, which other tests of
	// this file replace (logtest.SetDefault).
	for _, row := range []struct {
		name string
		boot bootConfig
		want embedderConfig
	}{
		{"bedrock, the default", resolveWith(t, nil), embedderConfig{Place: embed.PlaceBedrock}},
		{"azure with its key", resolveWith(t, azureEmbedEnvironment(nil)), embedderConfig{
			Place: embed.PlaceAzure, AzureEndpoint: "https://embed.example/models", AzureDeployment: "embed-v-4-0",
			AzureTokensPerMinute: 300_000, AzureKey: testAzureKey,
		}},
		{"azure with the keyless sign-in", resolveWith(t, azureEmbedEnvironment(azureKeyless)), embedderConfig{
			Place: embed.PlaceAzure, AzureEndpoint: "https://embed.example/models", AzureDeployment: "embed-v-4-0",
			AzureTokensPerMinute: 300_000, AzureTenantID: "tenant-id", AzureClientID: "client-id", AzureTokenFile: "/var/run/secrets/azure-federation/token",
		}},
		{"the dev embedder", func() bootConfig {
			boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
			if err != nil {
				t.Fatalf("resolveBootConfig under dev sign-in: %v", err)
			}
			return boot
		}(), embedderConfig{Place: embed.PlaceDev}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if want := withMainsSet(row.want); row.boot.Embedder != want || row.boot.NextEmbedder != nil {
				t.Fatalf("Embedder = %+v, next %+v; want %+v and no next embedder", row.boot.Embedder, row.boot.NextEmbedder, want)
			}
			if row.boot.Embedder.Place == embed.PlaceBedrock {
				return // its client needs an AWS region: TestBackgroundWorkGetsTwoThirdsOfEachTokensRow builds it
			}
			client, err := newEmbedder(context.Background(), row.boot.Embedder)
			if err != nil {
				t.Fatalf("newEmbedder: %v", err)
			}
			// The tokens a minute is the row's own, which main's Azure deployment sets too: the
			// key carries it, and no new row of this issue is set here.
			want := vectorsets.Key{Identity: client.Identity(), TextVersion: itemblocks.TextOne, Dimension: 1536,
				TokensPerMinute: row.want.AzureTokensPerMinute, Embedder: client, Floor: 0.25}
			if got := *vectorSetKey(row.boot.Embedder, client); got != want {
				t.Errorf("vector set key = %+v, want main's %+v", got, want)
			}
			if row.boot.Embedder.Place == embed.PlaceAzure && client.Identity() != "azure:embed.example/embed-v-4-0" {
				t.Errorf("Identity() = %q, want main's azure:embed.example/embed-v-4-0", client.Identity())
			}
		})
	}
}

// Each group of the spec's table of settings set in part is refused, naming the rows it sets or
// the row it lacks: the next embedder's rows without DISPATCH_NEXT_EMBEDDER, a next Azure
// embedder without its endpoint, its deployment, its tokens a minute or a credential, or with part
// of the keyless sign-in; the current embedder's Azure rows under Bedrock, its query deployment
// among them; and a next embedder beside the dev embedder.
func TestAGroupSetInPartIsRefusedWithItsName(t *testing.T) {
	t.Parallel()
	type refusal struct {
		name   string
		env    settingValues
		naming string
	}
	var cases []refusal
	for _, variable := range []string{
		"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT", "DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT", "DISPATCH_NEXT_AZURE_EMBED_QUERY_DEPLOYMENT",
		"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE", "DISPATCH_NEXT_EMBED_SIZE", "DISPATCH_NEXT_EMBED_TEXT_VERSION", "DISPATCH_NEXT_EMBED_FLOOR",
	} {
		cases = append(cases, refusal{variable + " with no next embedder", envGetter(azureEmbedEnvironment(map[string]string{variable: "1"})),
			variable + " set, but DISPATCH_NEXT_EMBEDDER is unset: the DISPATCH_NEXT_* settings configure a next embedder, which DISPATCH_NEXT_EMBEDDER=azure turns on"})
	}
	cases = append(cases,
		refusal{"every next row but the next embedder", envGetter(azureEmbedEnvironment(withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_NEXT_EMBEDDER": ""}))),
			"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT, DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT, DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE set, but DISPATCH_NEXT_EMBEDDER is unset"},
		refusal{"a next embedder of another place", envGetter(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBEDDER": "bedrock"})),
			`DISPATCH_NEXT_EMBEDDER="bedrock" (expected azure)`},
		refusal{"a next Azure embedder without its endpoint", envGetter(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": ""})),
			"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT is required when DISPATCH_NEXT_EMBEDDER is azure"},
		refusal{"a next Azure embedder at a plain-http endpoint", envGetter(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_ENDPOINT": "http://next-embed.example/models"})),
			`DISPATCH_NEXT_AZURE_EMBED_ENDPOINT="http://next-embed.example/models" (expected an absolute https URL`},
		refusal{"a next Azure embedder without its deployment", envGetter(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT": ""})),
			"DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT is required when DISPATCH_NEXT_EMBEDDER is azure"},
		refusal{"a next Azure embedder without its tokens a minute", envGetter(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": ""})),
			"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE is required when DISPATCH_NEXT_EMBEDDER is azure"},
		refusal{"a next Azure embedder with no credential", envGetter(signInEnvironment(nextAzureEmbedder)),
			"DISPATCH_NEXT_EMBEDDER=azure needs a credential: the key (DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY), or the keyless sign-in"},
		refusal{"a next Azure embedder with both credentials", envGetter(signInEnvironment(withOverrides(nextAzureEmbedder, withOverrides(azureFederated, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey})))),
			"DISPATCH_NEXT_EMBEDDER=azure takes one credential, and both are set"},
		refusal{"a next Azure embedder with part of the keyless sign-in", envGetter(signInEnvironment(withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant-id"}))),
			"the keyless Azure sign-in needs DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE: DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"},
		refusal{"the current embedder's query deployment under bedrock", envGetter(signInEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT": "embed-v-5-fast"})),
			"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset, which is bedrock: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure"},
		refusal{"a current Azure embedder without its endpoint", envGetter(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": ""})),
			"DISPATCH_AZURE_EMBED_ENDPOINT is required when DISPATCH_EMBEDDER is azure"},
		refusal{"a next embedder beside the dev embedder", devSignInEnvironment(withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"})),
			"DISPATCH_NEXT_EMBEDDER, DISPATCH_NEXT_AZURE_EMBED_ENDPOINT, DISPATCH_NEXT_AZURE_EMBED_DEPLOYMENT, DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE set, but DISPATCH_DEV_EMBEDDER=1"},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveBootConfig(tc.env)
			if err == nil || !strings.Contains(err.Error(), tc.naming) {
				t.Fatalf("resolveBootConfig: %v, want a refusal naming %q", err, tc.naming)
			}
			if strings.Contains(err.Error(), testAzureKey) {
				t.Errorf("err = %v carries the key", err)
			}
		})
	}
	// The control: the whole group resolves.
	if boot := resolveWith(t, nextAzureEmbedEnvironment(nil)); boot.NextEmbedder == nil {
		t.Error("a whole next Azure embedder resolved no next embedder")
	}
}

// Background work gets two thirds of each tokens-a-minute row of the spec's table: the current
// Azure embedder's DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE and the next embedder's
// DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE, each its own embedder's and neither the other's; Bedrock
// and the dev embedder keep their constants, whatever a next embedder's row says.
func TestBackgroundWorkGetsTwoThirdsOfEachTokensRow(t *testing.T) {
	// Not parallel: it sets AWS_REGION for the whole process, so the Bedrock client builds, and
	// newEmbedder logs through the process's default logger.
	noFile := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", noFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", noFile)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "us-east-1")
	current := func(t *testing.T, env settingValues) embed.Embedder {
		t.Helper()
		boot, err := resolveBootConfig(env)
		if err != nil {
			t.Fatalf("resolveBootConfig: %v", err)
		}
		client, err := newEmbedder(context.Background(), boot.Embedder)
		if err != nil || client == nil {
			t.Fatalf("newEmbedder = %v, %v", client, err)
		}
		return client
	}
	for _, row := range []struct {
		name     string
		embedder func(t *testing.T) embed.Embedder
		want     int
	}{
		{"the current Azure embedder's DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", func(t *testing.T) embed.Embedder {
			return current(t, bootEnvironment(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "90000"})))
		}, 60_000},
		{"the next embedder's DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE", func(t *testing.T) embed.Embedder {
			return nextEmbedderFor(t, map[string]string{"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "1200000"})
		}, 800_000},
		{"the next embedder's beside a Bedrock embedder", func(t *testing.T) embed.Embedder {
			next := resolveWith(t, withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey, "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "30000"})).NextEmbedder
			client, err := newNextEmbedder(*next)
			if err != nil {
				t.Fatalf("newNextEmbedder: %v", err)
			}
			return client
		}, 20_000},
		{"bedrock, at its constant beside a next embedder's row", func(t *testing.T) embed.Embedder {
			return current(t, bootEnvironment(withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey, "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "30000"})))
		}, embed.BedrockBackgroundTokensPerMinute},
		{"the dev embedder, at its constant", func(t *testing.T) embed.Embedder {
			return current(t, devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
		}, embed.DevBackgroundTokensPerMinute},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.embedder(t).Limits().BackgroundTokensPerMinute; got != row.want {
				t.Errorf("BackgroundTokensPerMinute = %d, want %d", got, row.want)
			}
		})
	}
	if embed.BedrockBackgroundTokensPerMinute != 200_000 || embed.DevBackgroundTokensPerMinute != 100_000_000 {
		t.Errorf("the constants moved: Bedrock's is %d and the dev embedder's %d, want 200,000 and 100,000,000",
			embed.BedrockBackgroundTokensPerMinute, embed.DevBackgroundTokensPerMinute)
	}
}

// A next Azure embedder signs in through the current embedder's Azure sign-in rows, beside a
// current embedder that is not on Azure (Bedrock, the default): the key, bare or as a file, which
// Bedrock alone would refuse, and the keyless sign-in, which the answerer's refusal counts the
// next embedder for. The controls: the same rows with no next embedder are refused as before, and
// the current embedder's other Azure rows stay Azure's alone beside a next embedder.
func TestANextAzureEmbedderSignsInBesideACurrentEmbedderThatIsNotAzure(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	keyFile := writeFile(t, "azure-key", "file-key\n")
	for _, row := range []struct {
		name, credential string
		signIn           map[string]string
		want             embedderConfig
	}{
		{"the key", "key", map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey}, embedderConfig{AzureKey: testAzureKey}},
		{"the key's file", "key", map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": keyFile}, embedderConfig{AzureKey: "file-key"}},
		{"the keyless sign-in", "keyless", azureFederated, embedderConfig{AzureTenantID: "tenant-id", AzureClientID: "client-id", AzureTokenFile: "/var/run/secrets/azure-federation/token"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot := resolveWith(t, withOverrides(nextAzureEmbedder, row.signIn))
			if boot.Embedder != withMainsSet(embedderConfig{Place: embed.PlaceBedrock}) {
				t.Errorf("Embedder = %+v, want Bedrock at main's set, holding none of the sign-in", boot.Embedder)
			}
			want := withMainsSet(row.want)
			want.Place, want.AzureEndpoint, want.AzureDeployment, want.AzureTokensPerMinute = embed.PlaceAzure, "https://next-embed.example/models", "embed-v-5-pro", 600_000
			if boot.NextEmbedder == nil || *boot.NextEmbedder != want {
				t.Fatalf("NextEmbedder = %+v, want %+v", boot.NextEmbedder, want)
			}
			logged := capturedLog(t)
			client, err := newNextEmbedder(*boot.NextEmbedder)
			if err != nil {
				t.Fatalf("newNextEmbedder: %v", err)
			}
			const identity = "azure:next-embed.example/embed-v-5-pro"
			line := `level=INFO msg="dispatch: the next embedder embeds through Azure AI Foundry" place=azure identity=` + identity + " credential=" + row.credential + "\n"
			if client.Identity() != identity || !strings.HasSuffix(logged.String(), line) || strings.Contains(logged.String(), testAzureKey) {
				t.Errorf("Identity() = %q, logged %q; want %s and the one line %q", client.Identity(), logged.String(), identity, line)
			}
			// The control: the sign-in alone, with no next embedder to read it.
			if _, err := resolveBootConfig(bootEnvironment(row.signIn)); err == nil || !strings.Contains(err.Error(), " set, but ") {
				t.Errorf("the sign-in with no next embedder: err = %v, want the refusal of a row nothing reads", err)
			}
		})
	}
	refusedWith(t, withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey, "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models"}),
		"DISPATCH_AZURE_EMBED_ENDPOINT set, but DISPATCH_EMBEDDER is unset, which is bedrock: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure")
	refusedWith(t, withOverrides(nextAzureEmbedder, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey, "DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT": "embed-v-5-fast"}),
		"DISPATCH_AZURE_EMBED_QUERY_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset, which is bedrock")
}

// A text version is 1, main's text, or 2, which names each passage's owner: any other value of
// DISPATCH_EMBED_TEXT_VERSION or DISPATCH_NEXT_EMBED_TEXT_VERSION is refused naming the row, under
// each place of the current embedder, rather than read as one of the two.
func TestATextVersionOtherThanOneOrTwoIsRefused(t *testing.T) {
	t.Parallel()
	rows := map[string]func(version string) settingValues{
		"DISPATCH_EMBED_TEXT_VERSION under bedrock": func(version string) settingValues {
			return bootEnvironment(map[string]string{"DISPATCH_EMBED_TEXT_VERSION": version})
		},
		"DISPATCH_EMBED_TEXT_VERSION under azure": func(version string) settingValues {
			return bootEnvironment(azureEmbedEnvironment(map[string]string{"DISPATCH_EMBED_TEXT_VERSION": version}))
		},
		"DISPATCH_EMBED_TEXT_VERSION under the dev embedder": func(version string) settingValues {
			return devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_EMBED_TEXT_VERSION": version})
		},
		"DISPATCH_NEXT_EMBED_TEXT_VERSION": func(version string) settingValues {
			return bootEnvironment(nextAzureEmbedEnvironment(map[string]string{"DISPATCH_NEXT_EMBED_TEXT_VERSION": version}))
		},
	}
	for name, env := range rows {
		setting, _, _ := strings.Cut(name, " ")
		textVersion := func(boot bootConfig) itemblocks.TextVersion {
			if setting == "DISPATCH_NEXT_EMBED_TEXT_VERSION" {
				return boot.NextEmbedder.TextVersion
			}
			return boot.Embedder.TextVersion
		}
		t.Run(name, func(t *testing.T) {
			for _, version := range []string{"0", "3", "-1", "1.5", "two", "12"} {
				_, err := resolveBootConfig(env(version))
				if want := setting + `="` + version + `" (expected 1, the text of earlier releases, or 2, which names each passage's owner)`; err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s=%q: err = %v, want %q", setting, version, err, want)
				}
			}
			for version, want := range map[string]itemblocks.TextVersion{"1": itemblocks.TextOne, " 2 ": itemblocks.TextTwo} {
				boot, err := resolveBootConfig(env(version))
				if err != nil || textVersion(boot) != want {
					t.Errorf("%s=%q: resolveBootConfig = %v, want text version %d", setting, version, err, want.Number())
				}
			}
		})
	}
}
