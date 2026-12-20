package agentdef

import (
	"bytes"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/agentloop"
	"gopkg.in/yaml.v3"
)

// ModelTable is a deployment's model table as its YAML file or configuration key writes it: each
// provider with its models, and the roles.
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

// FillContextWindows gives each model of d whose window is unknown the window a dev box's Oh My
// Pi models.yml names for it (a provider's modelOverrides or models entry's contextWindow). It
// sets no window d knows and adds no model d does not list.
func (d Deployment) FillContextWindows(ompModels []byte) error {
	windows, err := ompContextWindows(ompModels)
	if err != nil {
		return err
	}
	for name, p := range d.Providers {
		for id, entry := range p.Models {
			if w := windows[name][id]; entry.ContextWindow == 0 && w > 0 {
				entry.ContextWindow = w
				p.Models[id] = entry
			}
		}
	}
	return nil
}

// ompContextWindows is the contextWindow each model of an Oh My Pi models.yml names, by provider
// and model id. Its other keys, which the harness does not use, are left unread.
func ompContextWindows(data []byte) (map[string]map[string]int, error) {
	var file struct {
		Providers map[string]struct {
			ModelOverrides map[string]struct {
				ContextWindow int `yaml:"contextWindow"`
			} `yaml:"modelOverrides"`
			Models []struct {
				ID            string `yaml:"id"`
				ContextWindow int    `yaml:"contextWindow"`
			} `yaml:"models"`
		} `yaml:"providers"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("models.yml: %w", err)
	}
	out := map[string]map[string]int{}
	set := func(provider, id string, window int) {
		if window <= 0 {
			return
		}
		if out[provider] == nil {
			out[provider] = map[string]int{}
		}
		out[provider][id] = window
	}
	for provider, p := range file.Providers {
		for _, m := range p.Models {
			set(provider, m.ID, m.ContextWindow)
		}
		for id, m := range p.ModelOverrides {
			set(provider, id, m.ContextWindow)
		}
	}
	return out, nil
}
