package daemon

import (
	"strings"
	"testing"
)

// providerFamilies is each vendor family a model role can name, with the prefixes of its models'
// names: google, openai and anthropic, three of the groups of
// scripts/search-measure/quality_judge.py's _FAMILIES, with their chat models' prefixes alone. The
// one-provider driver (one_provider_live_test.go, behind the e2e tag) reads each default model role
// with modelFamily. This file carries no tag, so the daemon's ordinary test run runs
// TestModelFamilyIsTheVendor.
var providerFamilies = []struct {
	family   string
	prefixes []string
}{
	{"google", []string{"gemini"}},
	{"openai", []string{"gpt", "o1", "o3", "o4"}},
	{"anthropic", []string{"claude"}},
}

// modelFamily is a model's vendor family, one of the three of providerFamilies: the provider
// before the slash where it names one of them, else the family whose prefix begins the model's
// name, whatever its version or its `:<level>` (anthropic/claude-fable-5-1:xhigh and claude-opus-5
// are anthropic; openai/gpt-5.5 and openai/gpt-6.1-sol:high are openai). A model under any other
// provider, or whose name begins with no prefix of those three, has none: ok is false.
// quality_judge.py's model_family also reads other families, and LiteLLM's bedrock and vertex_ai
// routes, which no Oh My Pi provider takes. Here a model of another family has none, and so does a
// model under either route, which is another provider.
func modelFamily(model string) (family string, ok bool) {
	name, _, _ := strings.Cut(strings.ToLower(model), ":")
	if provider, _, routed := strings.Cut(name, "/"); routed {
		for _, f := range providerFamilies {
			if provider == f.family {
				return f.family, true
			}
		}
		return "", false
	}
	for _, f := range providerFamilies {
		for _, prefix := range f.prefixes {
			if strings.HasPrefix(name, prefix) {
				return f.family, true
			}
		}
	}
	return "", false
}

// A model's family is its vendor: two Claude lines are one family, two GPT versions one family,
// and a model of no family the check knows has none, so it can show no split.
func TestModelFamilyIsTheVendor(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]string{
		"anthropic/claude-fable-5-1:xhigh": "anthropic",
		"anthropic/claude-opus-5:high":     "anthropic",
		"claude-opus-5-5":                  "anthropic",
		"openai/gpt-5.5":                   "openai",
		"openai/gpt-6.1-sol:high":          "openai",
		"gemini-3.1-pro":                   "google",
		"google/gemini-3.1-pro-preview":    "google",
		"fake/m1":                          "",
		"github-copilot/claude-opus-4.8":   "",
		"grok-4.7":                         "",
	} {
		if family, ok := modelFamily(model); family != want || ok != (want != "") {
			t.Errorf("modelFamily(%q) = %q, %t; want %q", model, family, ok, want)
		}
	}
}
