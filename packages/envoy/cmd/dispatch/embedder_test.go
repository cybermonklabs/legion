package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact"
)

const testAzureKey = "azure-key-value"

const azureCredentialChoice = "DISPATCH_AZURE_CLIENT_ID or DISPATCH_AZURE_EMBED_KEY or DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_FEDERATED_TOKEN_FILE or DISPATCH_AZURE_TENANT_ID"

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

var azureFederated = map[string]string{
	"DISPATCH_AZURE_TENANT_ID":            "tenant-id",
	"DISPATCH_AZURE_CLIENT_ID":            "client-id",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/var/run/secrets/azure-federation/token",
}

var azureKeyless = withOverrides(azureFederated, map[string]string{"DISPATCH_AZURE_EMBED_KEY": ""})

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

func capturedLog(t *testing.T) *markedLog {
	t.Helper()
	var logged markedLog
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	return &logged
}

func azureEmbedderFor(t *testing.T, overrides map[string]string) embed.Embedder {
	t.Helper()
	embedder, err := newEmbedder(context.Background(), resolveWith(t, azureEmbedEnvironment(overrides)).Embedder)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	return embedder
}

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
	const withheld = `="` + redact.NotPrinted + `" ` + endpointShape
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
		{"azure without a credential", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": ""}),
			[]string{"DISPATCH_EMBEDDER=azure needs a credential: the key (DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY), or the keyless sign-in (DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE)"}},
		{"both credential forms", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey})),
			[]string{"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_TENANT_ID", "DISPATCH_AZURE_CLIENT_ID", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"}},
		{"the key and part of the keyless sign-in", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_CLIENT_ID": "client-id"}),
			[]string{"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_CLIENT_ID"}},
		{"a tenant alone", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": "", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})),
			[]string{"the keyless Azure sign-in needs DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE: DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"}},
		{"the keyless sign-in without its token file", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})),
			[]string{"DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID set, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"}},
		{"an unreadable key file", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": "", "DISPATCH_AZURE_EMBED_KEY_FILE": missing}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place"}},
		{"a blank key file beside a bare key", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": blank}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE names a file that is empty, and DISPATCH_AZURE_EMBED_KEY is not read in its place"}},
	}
	for _, variable := range []string{
		"DISPATCH_AZURE_EMBED_ENDPOINT", "DISPATCH_AZURE_EMBED_DEPLOYMENT", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE",
		"DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE",
	} {
		cases = append(cases,
			refusal{variable + " under the default", signInEnvironment(map[string]string{variable: "x"}),
				[]string{variable}},
			refusal{variable + " under bedrock", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock", variable: "x"}),
				[]string{variable}},
		)
	}
	for _, variable := range readAzureSignIn(envGetter(nil)).missing {
		cases = append(cases,
			refusal{variable + " with nothing on azure", signInEnvironment(map[string]string{variable: "x"}),
				[]string{variable + " set, but DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group"}},
			refusal{variable + " under bedrock", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock", variable: "x"}),
				[]string{variable + " set, but DISPATCH_EMBEDDER is not azure"}},
		)
	}
	cases = append(cases, refusal{"the whole Azure configuration under bedrock", azureEmbedEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock"}),
		[]string{"set, but DISPATCH_EMBEDDER is bedrock"}})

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

func TestNewEmbedderBuildsBedrockWhenNothingNewIsSet(t *testing.T) {
	boot := resolveWith(t, nil)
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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestNewEmbedderBuildsAzureFromEitherCredential(t *testing.T) {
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

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheDevEmbedderNeedsDevSignIn(t *testing.T) {
	refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"},
		"DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1")
	refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "yes"},
		`DISPATCH_DEV_EMBEDDER="yes" (expected 1 or unset)`)
	for _, beside := range []map[string]string{
		{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models"},
		{"DISPATCH_EMBEDDER": "bedrock"},
		{"DISPATCH_AZURE_EMBED_KEY": testAzureKey},
	} {
		overrides := withOverrides(beside, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"})
		if _, err := resolveBootConfig(devSignInEnvironment(overrides)); err == nil ||
			!strings.Contains(err.Error(), "set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one") {
			t.Errorf("resolveBootConfig(%v) = %v, want a refusal naming the settings beside it", overrides, err)
		}
	}

	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
	if err != nil {
		t.Fatalf("under dev sign-in: %v", err)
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

func TestAzureSignInReaderJudgmentFollowsRawSelectors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, selectors := range []map[string]string{
		{rewriteDefineModel + "KIND": "not-a-kind"},
		{"DISPATCH_EMBEDDER": "not-a-place"},
		{"DISPATCH_TEST_HOOKS": "1", testModelsSetting: "a=azure,broken"},
		{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MODEL_URL": "not-a-url", rewriteDefineModel + "KIND": "azure"},
	} {
		_, _, problems := collectConfigJudged(bootEnvironment(withOverrides(selectors, azureFederated)), nil)
		for name := range azureFederated {
			if got := problems.judgments.state(name); got != judgmentOpen {
				t.Errorf("selectors %v: %s state = %v, want its reader judgment open", selectors, name, got)
			}
		}
	}
	refusedWithProblems(t, withOverrides(azureFederated, map[string]string{"DISPATCH_TEST_HOOKS": "yes", testModelsSetting: "a=azure"}), map[string]string{
		testModelsSetting:                     "invalid",
		"DISPATCH_AZURE_TENANT_ID":            "conflict",
		"DISPATCH_AZURE_CLIENT_ID":            "conflict",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "conflict",
	})
	refusedWithProblems(t, azureFederated, map[string]string{
		"DISPATCH_AZURE_TENANT_ID":            "conflict",
		"DISPATCH_AZURE_CLIENT_ID":            "conflict",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "conflict",
	})
	resolveWith(t, azureGroup(rewriteDefineModel, nil))
}

func TestAnUnreadableAzureKeyKeepsSignInJudgmentOpen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	missing := filepath.Join(t.TempDir(), "missing")
	refusedWithProblems(t, azureEmbedEnvironment(withOverrides(azureFederated, map[string]string{
		"DISPATCH_AZURE_EMBED_KEY":      "",
		"DISPATCH_AZURE_EMBED_KEY_FILE": missing,
	})), map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": "it does not exist"})
	resolveWith(t, azureEmbedEnvironment(azureKeyless))
}

func TestAnAzureEmbedderNeedsOneCredentialAndTheWholeSignInOnlyOnceBegun(t *testing.T) {
	t.Parallel()
	noCredential := map[string]string{"HOME": t.TempDir(), "DISPATCH_AZURE_EMBED_KEY": ""}
	refusedWithProblems(t, azureEmbedEnvironment(noCredential), map[string]string{azureCredentialChoice: "required"})
	refusedWithProblems(t, azureEmbedEnvironment(withOverrides(noCredential, map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant-id"})), map[string]string{
		"DISPATCH_AZURE_CLIENT_ID":            "required",
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "required",
	})
}

func TestAnAzureKeyBesideTheKeylessSignInConflictsWhateverReadsTheSignIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	brokenList := withOverrides(azureFederated, map[string]string{"DISPATCH_TEST_HOOKS": "1", testModelsSetting: "a=azure,broken"})
	refusedWithProblems(t, azureEmbedEnvironment(brokenList), map[string]string{
		testModelsSetting:          "invalid",
		"DISPATCH_AZURE_EMBED_KEY": "conflict",
	})
	keyFile := writeFile(t, "azure-key", testAzureKey+"\n")
	refusedWithProblems(t, azureEmbedEnvironment(withOverrides(brokenList, map[string]string{
		"DISPATCH_AZURE_EMBED_KEY":      "",
		"DISPATCH_AZURE_EMBED_KEY_FILE": keyFile,
	})), map[string]string{
		testModelsSetting:               "invalid",
		"DISPATCH_AZURE_EMBED_KEY_FILE": "conflict",
	})
}
