package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The refusals of `answers.providers` and `answers.routes_file` the tests assert, in the loader's
// words.
const (
	providersNoMapping = "answers.providers must be a mapping of provider, by the name answers.routes_file gives it, to its base_url and key"
	noEndpoint         = "answers.providers names no provider with an endpoint: give a provider of answers.routes_file its base_url and its key, or remove the key to leave the loop off"
	noRoutesFile       = "answers.routes_file is required where answers.providers names a provider: the Oh My Pi model-routes file (models.yml) the deployment's agents read, whose names for its providers are the keys of answers.providers"
	routesNoProviders  = "answers.routes_file names a file with no top-level providers mapping, which is where an Oh My Pi model-routes file (models.yml) names each provider"
	// notInRoutes ends the refusal of an answers.providers key the routes file does not name,
	// after the key's field, or its field and line where its name has no key's shape.
	notInRoutes = " is no provider answers.routes_file names: a key of answers.providers is the name the routes file gives a provider (a key of its providers mapping), since the loop calls only a provider of the agents' routes; remove it, or name the provider as the routes file does"
	// notNamedPrice ends the refusal of a price whose provider answers.providers does not name.
	notNamedPrice = "answers.providers does not name, so the loop never calls it; remove it or configure the provider"
)

// lineAfterMinimal is the line of the n-th line written after minimalFile, from 1.
func lineAfterMinimal(n int) int { return strings.Count(minimalFile, "\n") + n }

// A block whose routes file names a provider of each API the loop may call a model through,
// anthropic on Anthropic's Messages, openai on OpenAI's Responses and gateway on a gateway's
// OpenAI Chat Completions, and whose providers name all three, loads with the three and with the
// price of the gateway's model, under Load and LoadForValidation (`legion config check`'s) alike:
// a provider is keyed by the name the routes file gives it, whatever its API. Each call's output
// limit, bounds.output_tokens, is 4,000 where the file sets none.
func TestAnswersLoadsEachProviderTheRoutesFileNamesWhateverItsAPI(t *testing.T) {
	body := minimalFile + answersBlock(anthropicByFile+openaiByCommand+gatewayByFile, opusPrice+gptPrice+kimiPrice, "")
	for name, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
		t.Run(name, func(t *testing.T) {
			path := writeAnswersFile(t, body)
			cfg, err := load(path, noEnv)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if cfg.Answers == nil || len(cfg.Warnings) != 0 {
				t.Fatalf("Answers = %+v, Warnings = %#v; want the loop on and no warning", cfg.Answers, cfg.Warnings)
			}
			dir := filepath.Dir(path)
			providers := map[AnswerProvider]AnswerEndpoint{
				"anthropic": {BaseURL: "https://gateway.internal.example/anthropic", Credential: AnswerCredential{
					File: filepath.Join(dir, "keys/anthropic"), key: "answers.providers.anthropic"}},
				"openai": {BaseURL: "https://gateway.internal.example/openai", Credential: AnswerCredential{
					Command: "printf openai-key", key: "answers.providers.openai"}},
				"gateway": {BaseURL: "https://gateway.internal.example/v1", Credential: AnswerCredential{
					File: filepath.Join(dir, "keys/gateway"), key: "answers.providers.gateway"}},
			}
			if !reflect.DeepEqual(cfg.Answers.Providers, providers) {
				t.Errorf("Providers = %+v\nwant %+v", cfg.Answers.Providers, providers)
			}
			kimi := AnswerPrice{Input: 0.6, Output: 2.5, CacheWrite: 0, CacheRead: 0.15}
			if got, priced := cfg.Answers.Prices["gateway/kimi-k3.1-pro"]; !priced || got != kimi || len(cfg.Answers.Prices) != 3 {
				t.Errorf("Prices = %+v, want the three models, gateway/kimi-k3.1-pro at %+v", cfg.Answers.Prices, kimi)
			}
			if got := cfg.Answers.Bounds.OutputTokens; got != 4000 {
				t.Errorf("Bounds.OutputTokens = %d, want 4000, each call's output limit where the file sets none", got)
			}
			if want := filepath.Join(dir, "models.yml"); cfg.Answers.RoutesFile != want {
				t.Errorf("RoutesFile = %q, want %q", cfg.Answers.RoutesFile, want)
			}
		})
	}
}

// routes_file resolves against the directory of legion.yaml where it is relative, never against
// the directory the load runs in, and is kept as written where it is absolute.
func TestAnswersRoutesFileResolvesARelativePathAndKeepsAnAbsoluteOne(t *testing.T) {
	block := func(routesFile string) string {
		return minimalFile + "answers:\n  routes_file: " + routesFile + "\n  providers:\n" + gatewayByFile + "  prices:\n" + kimiPrice
	}
	t.Run("relative", func(t *testing.T) {
		path := writeConfigFile(t, block("routes/models.yml"))
		routes := filepath.Join(filepath.Dir(path), "routes", "models.yml")
		if err := os.Mkdir(filepath.Dir(routes), 0o700); err != nil {
			t.Fatal(err)
		}
		writeRoutesFile(t, routes, routesYAML)
		cfg, err := LoadForValidation(path, noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation: %v", err)
		}
		if cfg.Answers.RoutesFile != routes {
			t.Errorf("RoutesFile = %q, want %q, the path under legion.yaml's directory", cfg.Answers.RoutesFile, routes)
		}
	})
	t.Run("absolute", func(t *testing.T) {
		routes := filepath.Join(t.TempDir(), "agents-models.yml")
		writeRoutesFile(t, routes, routesYAML)
		cfg, err := LoadForValidation(writeConfigFile(t, block(routes)), noEnv)
		if err != nil {
			t.Fatalf("LoadForValidation: %v", err)
		}
		if cfg.Answers.RoutesFile != routes {
			t.Errorf("RoutesFile = %q, want %q as written", cfg.Answers.RoutesFile, routes)
		}
	})
}

// Load refuses a block whose routes file it cannot use, each refusal naming answers.routes_file:
// a block that names a provider and no routes file, a routes file that cannot be read, one that
// does not parse as YAML, and one with no top-level providers mapping (none at all, one that is
// no mapping, an empty file). No refusal names the path, nor any text of the file, where an Oh My
// Pi provider can carry its key.
func TestAnswersRefusesARoutesFileItCannotUseNamingItsKey(t *testing.T) {
	block := "  providers:\n" + gatewayByFile + "  prices:\n" + kimiPrice
	for _, tc := range []struct{ name, routesLine, routes, want string }{
		{"a block with providers and no routes_file", "", routesYAML, noRoutesFile},
		{"a routes file that cannot be read", "  routes_file: absent.yml\n", routesYAML,
			"answers.routes_file names a file that could not be read: it does not exist"},
		{"a routes file that is no YAML", routesFileLine, "providers:\n\tgateway: {apiKey: sk-fixture-routes}\n",
			"answers.routes_file names a file that is no Oh My Pi model-routes file: the YAML does not parse at line 2"},
		{"a routes file with no providers", routesFileLine, "models: [{id: kimi-k3.1-pro}]\n", routesNoProviders},
		{"a routes file whose providers is no mapping", routesFileLine, "providers: [gateway]\n", routesNoProviders},
		{"an empty routes file", routesFileLine, "", routesNoProviders},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, minimalFile+"answers:\n"+tc.routesLine+block)
			writeRoutesFile(t, filepath.Join(filepath.Dir(path), "models.yml"), tc.routes)
			_, err := LoadForValidation(path, noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), filepath.Dir(path)) || strings.Contains(err.Error(), "sk-fixture") {
				t.Errorf("the refusal %q names the path or the file's text", err)
			}
		})
	}
}

// Every key of answers.providers must be the name the routes file gives a provider, a key written
// with no value beside a provider among them: a key the routes file does not name is refused by
// its field, and a name of no key's shape by its field's place and its line, never as written,
// since it can be a token pasted where the name goes. A name is the routes file's exactly, so
// `Gateway` is no name of the routes file's gateway.
func TestAnswersRefusesAProviderKeyTheRoutesFileDoesNotName(t *testing.T) {
	for _, tc := range []struct{ name, providers, want, hidden string }{
		{"a provider no routes file names", anthropicByFile + "    gemini: {base_url: https://gateway.internal.example/gemini, api_key_file: keys/gemini}\n",
			"answers.providers.gemini" + notInRoutes, ""},
		{"such a provider written with no value", anthropicByFile + "    gemini: null\n",
			"answers.providers.gemini" + notInRoutes, ""},
		{"a name of no key's shape", anthropicByFile + "    Gateway: {base_url: https://gateway.internal.example/v1, api_key_file: keys/gateway}\n",
			fmt.Sprintf("answers.providers[1] at line %d", lineAfterMinimal(5)) + notInRoutes, "Gateway"},
		{"a token pasted as a name", "    sk-fixture-0123456789abcdef: {base_url: https://gateway.internal.example/v1, api_key_file: keys/gateway}\n" + anthropicByFile,
			fmt.Sprintf("answers.providers[0] at line %d", lineAfterMinimal(4)) + notInRoutes, "sk-fixture"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeAnswersFile(t, minimalFile+answersBlock(tc.providers, opusPrice, "")), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
			if tc.hidden != "" && strings.Contains(err.Error(), tc.hidden) {
				t.Errorf("the refusal %q names %q as written", err, tc.hidden)
			}
		})
	}
}

// A price whose provider answers.providers does not name is refused naming the price, a provider
// the routes file names and the block leaves out among them (gateway, which the loop then never
// calls); where that provider has no key's shape the price is named by its place and its line,
// never as written.
func TestAnswersRefusesAPriceOfAProviderTheBlockDoesNotName(t *testing.T) {
	for _, tc := range []struct{ name, prices, want, hidden string }{
		{"a provider of the routes file the block leaves out", opusPrice + kimiPrice,
			"answers.prices.gateway/kimi-k3.1-pro prices a model of gateway, which " + notNamedPrice, ""},
		{"a provider of no key's shape", opusPrice + "    Gateway/kimi-k3.1-pro: {input: 0.6, output: 2.5, cache_write: 0, cache_read: 0.15}\n",
			fmt.Sprintf("answers.prices[1] at line %d prices a model of a provider ", lineAfterMinimal(7)) + notNamedPrice, "Gateway"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeAnswersFile(t, minimalFile+answersBlock(anthropicByFile, tc.prices, "")), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
			if tc.hidden != "" && strings.Contains(err.Error(), tc.hidden) {
				t.Errorf("the refusal %q names %q as written", err, tc.hidden)
			}
		})
	}
}

// A provider the routes file names with no key's shape, as a name holding a "-" has
// (`openai-codex`), loads under that name, and every refusal of it names it by its place, never as
// written: its entry (`answers.providers[1]`) and the reads of its key, a provider written twice,
// and a price of one of its models (`answers.prices[1]`), a model priced twice among them.
func TestAnswersNamesAProviderOfNoKeysShapeByItsPlace(t *testing.T) {
	routes := routesYAML + "  openai-codex:\n    baseUrl: https://gateway.internal.example/codex\n    api: openai-responses\n    models: [{id: gpt-6.1-codex}]\n"
	const (
		codex      = "    openai-codex: {base_url: https://gateway.internal.example/codex, api_key_file: keys/codex}\n"
		codexPrice = "    openai-codex/gpt-6.1-codex: {input: 1.25, output: 10, cache_write: 0, cache_read: 0.125}\n"
	)
	load := func(t *testing.T, providers, prices string) (Config, error) {
		t.Helper()
		path := writeConfigFile(t, minimalFile+answersBlock(providers, prices, ""))
		writeRoutesFile(t, filepath.Join(filepath.Dir(path), "models.yml"), routes)
		return LoadForValidation(path, noEnv)
	}
	t.Run("loads", func(t *testing.T) {
		cfg, err := load(t, anthropicByFile+codex, opusPrice+codexPrice)
		if err != nil {
			t.Fatalf("LoadForValidation: %v", err)
		}
		endpoint, named := cfg.Answers.Providers["openai-codex"]
		if !named || endpoint.BaseURL != "https://gateway.internal.example/codex" {
			t.Fatalf("Providers = %+v, want openai-codex at its base URL", cfg.Answers.Providers)
		}
		if _, priced := cfg.Answers.Prices["openai-codex/gpt-6.1-codex"]; !priced {
			t.Errorf("Prices = %+v, want openai-codex/gpt-6.1-codex priced", cfg.Answers.Prices)
		}
		const want = "answers.providers[1].api_key_file names a file that could not be read: it does not exist"
		if _, err := endpoint.Credential.Read(context.Background()); err == nil || err.Error() != want {
			t.Errorf("Read with no key file = %v, want %q", err, want)
		}
	})
	for _, tc := range []struct{ name, providers, prices, want string }{
		{"its entry with no base_url", anthropicByFile + "    openai-codex: {api_key_file: keys/codex}\n", opusPrice,
			"answers.providers[1].base_url is required: the provider's API endpoint, an http or https URL"},
		{"its entry written twice", anthropicByFile + codex + codex, opusPrice,
			"answers.providers[2] names the provider answers.providers[1] names: a provider is written once"},
		{"its price with a field missing", anthropicByFile + codex, opusPrice + "    openai-codex/gpt-6.1-codex: {input: 1.25, output: 10, cache_write: 0}\n",
			"answers.prices[1].cache_read is required: USD per million tokens, 0 when the provider charges nothing for it"},
		{"its model priced twice", anthropicByFile + codex, opusPrice + codexPrice + codexPrice,
			"answers.prices[2] names the model answers.prices[1] names: a model is priced once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, tc.providers, tc.prices)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("LoadForValidation = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "openai-codex") {
				t.Errorf("the refusal %q names openai-codex as written", err)
			}
		})
	}
}
