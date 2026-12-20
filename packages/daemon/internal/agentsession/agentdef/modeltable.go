package agentdef

import (
	"bytes"
	"fmt"
	"os"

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
	API        string                `yaml:"api"`
	BaseURL    string                `yaml:"base_url"`
	TokenFile  string                `yaml:"token_file"`
	Account    string                `yaml:"account"`
	APIVersion string                `yaml:"api_version"`
	Models     map[string]TableModel `yaml:"models"`
}

// TableModel is one model of a provider: its price in USD per million tokens, whether it reads
// images and how many one request may carry, whether its provider compacts its context remotely,
// and its context window in tokens, 0 where the table does not know it.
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
}

// ReadModelTable reads the model table at path, refusing a key it does not know.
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
	return t, nil
}

// Deployment is the table as the deployment it describes.
func (t ModelTable) Deployment() Deployment {
	d := Deployment{Roles: t.Roles, Providers: make(map[string]Provider, len(t.Providers))}
	for name, p := range t.Providers {
		provider := Provider{API: agentloop.Kind(p.API), BaseURL: p.BaseURL, TokenFile: p.TokenFile, Account: p.Account,
			APIVersion: p.APIVersion, Models: make(map[string]ModelEntry, len(p.Models))}
		for id, m := range p.Models {
			provider.Models[id] = ModelEntry{
				Price:  agentloop.Price{Input: m.Price.Input, Output: m.Price.Output, CacheWrite: m.Price.CacheWrite, CacheRead: m.Price.CacheRead},
				Vision: m.Vision, ImageLimit: m.ImageLimit, RemoteCompaction: m.RemoteCompaction, ContextWindow: m.ContextWindow,
			}
		}
		d.Providers[name] = provider
	}
	return d
}
