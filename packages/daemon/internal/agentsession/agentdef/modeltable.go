package agentdef

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/sjawhar/envoy/agentloop"
	"gopkg.in/yaml.v3"
)

// ModelTable is a deployment's model table as its YAML file or configuration key writes it: each
// provider with its models, and the roles. It is the harness's one source of what it knows of a
// model, its context window included; the harness reads no other harness's configuration.
type ModelTable struct {
	Providers map[string]TableProvider `yaml:"providers"`
	Roles     map[string][]string      `yaml:"roles"`
}

// TableProvider is one provider of a model table.
type TableProvider struct {
	API        API                   `yaml:"api"`
	BaseURL    string                `yaml:"base_url"`
	TokenFile  string                `yaml:"token_file"`
	Account    string                `yaml:"account"`
	APIVersion string                `yaml:"api_version"`
	Models     map[string]TableModel `yaml:"models"`
}

// callableAPIs are the API kinds agentloop.Call makes a call on (agentloop's languageModel); the
// harness calls models only through it.
var callableAPIs = []agentloop.Kind{agentloop.AnthropicMessages, agentloop.OpenAIResponses, agentloop.OpenAIChat,
	agentloop.AzureAnthropic}

// API is a provider's API kind as a table writes it. Reading one agentloop.Call makes no call on is
// refused, so a misspelled kind fails when the table is read rather than at each turn's call.
type API agentloop.Kind

func (a *API) UnmarshalYAML(node *yaml.Node) error {
	kind := agentloop.Kind(node.Value)
	if node.Kind != yaml.ScalarNode || !slices.Contains(callableAPIs, kind) {
		return fmt.Errorf("line %d: api %q is none of %q", node.Line, node.Value, callableAPIs)
	}
	*a = API(kind)
	return nil
}

// TableModel is one model of a provider: its price in USD per million tokens, whether it reads
// images and how many one request may carry, whether its provider compacts its context remotely,
// its context window in tokens, 0 where the table does not know it, and whether it takes tool
// changes (agentloop.Model.ToolChanges) on the platform its provider serves it from (ModelEntry).
type TableModel struct {
	Price struct {
		Input      float64 `yaml:"input"`
		Output     float64 `yaml:"output"`
		CacheWrite float64 `yaml:"cache_write"`
		CacheRead  float64 `yaml:"cache_read"`
	} `yaml:"price"`
	Vision           bool `yaml:"vision"`
	ImageLimit       int  `yaml:"image_limit"`
	RemoteCompaction bool `yaml:"remote_compaction"`
	ContextWindow    int  `yaml:"context_window"`
	ToolChanges      bool `yaml:"tool_changes"`
	OutputTokens     int  `yaml:"output_tokens"`
	ThinkingTokens   int  `yaml:"thinking_tokens"`
}

// ReadModelTable reads the model table at path, refusing a key it does not know, an api
// agentloop.Call does not call, and a table Validate refuses.
func ReadModelTable(path string) (ModelTable, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ModelTable{}, err
	}
	var t ModelTable
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return ModelTable{}, fmt.Errorf("model table %s: %w", path, err)
	}
	if err := t.Validate(); err != nil {
		return ModelTable{}, fmt.Errorf("model table %s: %w", path, err)
	}
	return t, nil
}

// Validate refuses a table with a provider that names no api. Decoding already refuses an api
// agentloop.Call does not call (API); an absent key leaves it empty, which only this sees.
func (t ModelTable) Validate() error {
	for _, name := range slices.Sorted(maps.Keys(t.Providers)) {
		if t.Providers[name].API == "" {
			return fmt.Errorf("provider %s names no api, one of %q", name, callableAPIs)
		}
		for _, id := range slices.Sorted(maps.Keys(t.Providers[name].Models)) {
			m := t.Providers[name].Models[id]
			if m.OutputTokens < 0 || m.ThinkingTokens < 0 ||
				m.OutputTokens > 1_000_000 || m.ThinkingTokens > 1_000_000 {
				return fmt.Errorf("provider %s model %s: token allowances must be between 0 and 1000000", name, id)
			}
		}
	}
	return nil
}

// Deployment is the table as the deployment it describes, once Validate accepts it, so a table
// decoded inside another configuration, without ReadModelTable, is checked too.
func (t ModelTable) Deployment() (Deployment, error) {
	if err := t.Validate(); err != nil {
		return Deployment{}, fmt.Errorf("model table: %w", err)
	}
	d := Deployment{Roles: t.Roles, Providers: make(map[string]Provider, len(t.Providers))}
	for name, p := range t.Providers {
		provider := Provider{API: agentloop.Kind(p.API), BaseURL: p.BaseURL, TokenFile: p.TokenFile, Account: p.Account,
			APIVersion: p.APIVersion, Models: make(map[string]ModelEntry, len(p.Models))}
		for id, m := range p.Models {
			provider.Models[id] = ModelEntry{
				Price:  agentloop.Price{Input: m.Price.Input, Output: m.Price.Output, CacheWrite: m.Price.CacheWrite, CacheRead: m.Price.CacheRead},
				Vision: m.Vision, ImageLimit: m.ImageLimit, RemoteCompaction: m.RemoteCompaction, ContextWindow: m.ContextWindow,
				ToolChanges:  m.ToolChanges,
				OutputTokens: m.OutputTokens, ThinkingTokens: m.ThinkingTokens,
			}
		}
		d.Providers[name] = provider
	}
	return d, nil
}
