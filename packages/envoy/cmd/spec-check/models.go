package main

import (
	"fmt"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// modelOptions gives Validate the caller's models manifest, for tree and print alike. The standard
// layout, a spec directory <root>/.dispatch/spec, identifies the caller's root, even inside another
// Git work tree: <root>/tests/models/manifest.json answers each models selector, and each property
// it lists needs a program check that names it (specgraph.Options.ModelManifest). One ModelCode
// does both, so the manifest is read once. Elsewhere the manifest of the Git work tree that holds
// dir answers models selectors alone, and that tree is found only when a check has one.
func modelOptions(dir string) specgraph.Options {
	if parent := filepath.Dir(dir); filepath.Base(dir) == "spec" && filepath.Base(parent) == ".dispatch" {
		code := &specgraph.ModelCode{Dir: filepath.Dir(parent)}
		return specgraph.Options{ModelCode: code, ModelManifest: code}
	}
	return specgraph.Options{ModelCode: &modelCode{dir: dir}}
}

// modelCode finds the Git work tree that holds dir only when specgraph looks up a models selector.
type modelCode struct {
	dir     string
	code    specgraph.ModelCode
	rootErr error
}

func (m *modelCode) Find(t specgraph.Test) (int, error) {
	if m.code.Dir == "" && m.rootErr == nil {
		root, err := (specgraph.GitHistory{Dir: m.dir}).Top()
		if err != nil {
			m.rootErr = fmt.Errorf("cannot locate a repository: %w", err)
		} else {
			m.code.Dir = root
		}
	}
	if m.rootErr != nil {
		return 0, m.rootErr
	}
	return m.code.Find(t)
}
