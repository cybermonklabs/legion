package config

import (
	"errors"
	"io"
	"iter"
	"os"
	"sync"

	"gopkg.in/yaml.v3"
)

// SharedStoreState is an arm's derived overlay classification, never a setting.
// Unknown is deliberately distinct from a completed read that found no shared-store key.
type SharedStoreState uint8

const (
	SharedStoreUnknown SharedStoreState = iota
	SharedStoreSafe
	SharedStorePresent
)

type overlayClassifications struct {
	mu    sync.RWMutex
	files map[string]bool
}

// InitExperimentPolicy gives value copies of cfg one classification holder. Call it
// before copying a hand-built Config into runtime, workflow or launch closures.
func (cfg *Config) InitExperimentPolicy() {
	if cfg.overlayClassifications == nil {
		cfg.overlayClassifications = &overlayClassifications{files: make(map[string]bool)}
	}
}

// RecordOverlaySharedStore merges a successful image probe's explicit per-file
// verdicts. Missing entries remain unknown; an empty private probe cannot erase a
// public probe's results. The report is copied rather than retained.
func (cfg Config) RecordOverlaySharedStore(files map[string]bool) {
	if cfg.overlayClassifications == nil || len(files) == 0 {
		return
	}
	c := cfg.overlayClassifications
	c.mu.Lock()
	defer c.mu.Unlock()
	for file, shared := range files {
		c.files[file] = shared
	}
}

func (cfg Config) classifyExperiments(declared []Experiment) []Experiment {
	c := cfg.overlayClassifications
	if c != nil {
		c.mu.RLock()
		defer c.mu.RUnlock()
	}
	for i := range declared {
		for j := range declared[i].Variants {
			variant := &declared[i].Variants[j]
			variant.SharedStore = SharedStoreSafe
			for _, file := range variant.ConfigFiles {
				shared, known := false, false
				if c != nil {
					shared, known = c.files[file]
				}
				if shared {
					variant.SharedStore = SharedStorePresent
					break
				}
				if !known {
					variant.SharedStore = SharedStoreUnknown
				}
			}
		}
	}
	return declared
}

// PrivateExperiments returns an independent policy snapshot. Excluded arms keep
// their identities and weights: drawing their original bucket records no arm,
// rather than rerandomizing it into a safe sibling. Fileless arms need no probe.
func PrivateExperiments(declared []Experiment) []Experiment {
	out := make([]Experiment, len(declared))
	for i, experiment := range declared {
		out[i] = experiment
		out[i].Variants = make([]Variant, len(experiment.Variants))
		for j, variant := range experiment.Variants {
			variant.privateExcluded = len(variant.ConfigFiles) > 0 && variant.SharedStore != SharedStoreSafe
			out[i].Variants[j] = variant
		}
	}
	return out
}

// Excluded is whether this policy snapshot withholds the arm from a draw or launch.
func (variant Variant) Excluded() bool { return variant.privateExcluded }

// ClassifyOverlayFiles reads each path once. Failed reads stay absent, not safe, and
// are deduplicated too. Callers supply individual arm files, never merged settings.
func ClassifyOverlayFiles(paths iter.Seq[string]) map[string]bool {
	files := make(map[string]bool)
	var failed map[string]struct{}
	for file := range paths {
		if _, known := files[file]; known {
			continue
		}
		if _, unread := failed[file]; unread {
			continue
		}
		shared, err := OverlaySharedStore(file)
		if err != nil {
			if failed == nil {
				failed = make(map[string]struct{})
			}
			failed[file] = struct{}{}
			continue
		}
		files[file] = shared
	}
	return files
}

// OverlaySharedStore reads an individual settings overlay where it is mounted
// (inside the image probe for Kubernetes, locally for tmux). Only key presence
// counts, including null/false values and nested, dotted or mixed key paths.
// A read or YAML error supplies no classification, never a safe verdict.
func OverlaySharedStore(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("overlay is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	var root map[string]any
	if err := decoder.Decode(&root); err != nil && err != io.EOF {
		return false, errors.New("overlay is not a YAML mapping")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return false, errors.New("overlay must contain one YAML document")
	}
	return sharedStoreKeys(root, ""), nil
}

// yaml.v3 expands aliases and merge keys and rejects duplicate keys. A nested
// mapping can have non-string keys beside a setting, so walk both mapping forms.
func sharedStoreKeys(value any, prefix string) bool {
	contains := func(key string, value any) bool {
		path := prefix + key
		switch path {
		case "memory.backend", "hindsight.apiUrl", "session.storage", "session.sql.dsnFile":
			return true
		}
		return sharedStoreKeys(value, path+".")
	}
	switch mapping := value.(type) {
	case map[string]any:
		for key, value := range mapping {
			if contains(key, value) {
				return true
			}
		}
	case map[any]any:
		for key, value := range mapping {
			if name, ok := key.(string); ok && contains(name, value) {
				return true
			}
		}
	}
	return false
}
