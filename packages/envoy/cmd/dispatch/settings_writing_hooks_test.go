//go:build testhooks

package main

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
)

// The reader cases of the rows of Rewrite and Define that dispatchd-test's table alone holds
// (settings_testhooks.go): the stand-in model and the test models. Each hands its row to
// resolveWritingSettings through the table, as writingSettingCases does for the rows of both builds.
var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_MODEL_URL": func(t *testing.T) {
		if got := resolveWith(t, map[string]string{"DISPATCH_TEST_MODEL_URL": " http://127.0.0.1:9040 "}).Writing.TestModelURL; got != "http://127.0.0.1:9040" {
			t.Errorf("TestModelURL = %q", got)
		}
		// A value that is no absolute http or https URL with a host is named through
		// redact.URL, which prints none of a value that is no plain http(s) URL.
		for _, bad := range []string{"127.0.0.1:9040", "ftp://127.0.0.1:9040", "http:///v1"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_MODEL_URL": bad}, "DISPATCH_TEST_MODEL_URL="+strconv.Quote(redact.URL(bad)))
		}
		// A value that can carry a credential is refused by the setting alone, and the
		// refusal holds no part of it (credentialURLRefusal). A made-up token stands in each.
		const token = "madeUpStandInToken0123"
		at := "@"
		for value, refusal := range map[string]string{
			"http://dispatch:" + token + at + "127.0.0.1:9040": "it holds a user name or a password",
			"http://" + token + at + "127.0.0.1:9040":          "it holds a user name or a password",
			"http://127.0.0.1:9040/?key=" + token:              "it holds a query or a fragment",
			"http://127.0.0.1:9040/#" + token:                  "it holds a query or a fragment",
		} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_TEST_MODEL_URL": value}))
			if err == nil || !strings.HasPrefix(err.Error(), "DISPATCH_TEST_MODEL_URL cannot be read: "+refusal) {
				t.Errorf("a stand-in URL holding a credential: err = %v, want a refusal by DISPATCH_TEST_MODEL_URL: %s", err, refusal)
			} else if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("the refusal %q holds part of the token", err)
			}
		}
	},
	"DISPATCH_TEST_MODELS": func(t *testing.T) {
		if got := slices.Sorted(maps.Keys(resolveWith(t, testModelsEnv(nil)).Writing.TestModels)); !slices.Equal(got, []string{"claude-haiku-5-5", "grok-4.7"}) {
			t.Errorf("TestModels = %v", got)
		}
		for _, bad := range []string{"grok-4.7", "grok-4.7=openai", "=azure"} {
			refusedWith(t, testModelsEnv(withOverrides(noAzureSignIn, map[string]string{"DISPATCH_TEST_MODELS": bad})), "DISPATCH_TEST_MODELS names "+`"`+bad+`"`)
		}
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS": "grok-4.7=azure,grok-4.7=azure"}), "DISPATCH_TEST_MODELS names grok-4.7 twice")
	},
	"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": " https://other.example/models "})).Writing.TestModels["grok-4.7"].Endpoint; got != "https://other.example/models" {
			t.Errorf("Endpoint = %q", got)
		}
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": ""}), "DISPATCH_TEST_MODELS_AZURE_ENDPOINT missing")
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_ENDPOINT": "http://models.example/models"}), `DISPATCH_TEST_MODELS_AZURE_ENDPOINT="http://models.example/models" (expected an absolute https URL`)
	},
	"DISPATCH_TEST_MODELS_AZURE_API_VERSION": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_API_VERSION": " 2024-05-01-preview "})).Writing.TestModels["grok-4.7"].APIVersion; got != "2024-05-01-preview" {
			t.Errorf("APIVersion = %q", got)
		}
	},
	"DISPATCH_TEST_MODELS_AZURE_SCOPE": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_SCOPE": " https://ai.azure.com/.default "})).Writing.TestModels["grok-4.7"].Scope; got != "https://ai.azure.com/.default" {
			t.Errorf("Scope = %q", got)
		}
		refusedWith(t, testModelsEnv(noAzureSignIn), "needs the keyless Azure sign-in")
	},
	"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": " 90000 "})).Writing.TestModels["grok-4.7"].TokensPerMinute; got != 90000 {
			t.Errorf("TokensPerMinute = %d, want 90000", got)
		}
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": ""}), "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE missing")
	},
	"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": " https://gateway.example "})).Writing.TestModels["claude-haiku-5-5"].Endpoint; got != "https://gateway.example" {
			t.Errorf("Endpoint = %q", got)
		}
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT": "http://gateway.example?x=1"}),
			"DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT cannot be read: it holds a query or a fragment, which an endpoint's URL has none of")
	},
	"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": " /keys/gateway "})).Writing.TestModels["claude-haiku-5-5"].KeyFile; got != "/keys/gateway" {
			t.Errorf("KeyFile = %q", got)
		}
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": ""}), "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE missing")
	},
	"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": func(t *testing.T) {
		if got := resolveWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": " 90000 "})).Writing.TestModels["claude-haiku-5-5"].TokensPerMinute; got != 90000 {
			t.Errorf("TokensPerMinute = %d, want 90000", got)
		}
		refusedWith(t, testModelsEnv(map[string]string{"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": "0"}), `DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE="0" (expected a positive integer)`)
	},
})
