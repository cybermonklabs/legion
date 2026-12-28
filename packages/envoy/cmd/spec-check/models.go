package main

import (
	"fmt"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

type modelCode struct {
	dir     string
	code    specgraph.ModelCode
	rootErr error
}

func (m *modelCode) Find(t specgraph.Test) (int, error) {
	if m.code.Dir == "" && m.rootErr == nil {
		root, err := modelRepoRoot(m.dir)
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

func modelRepoRoot(dir string) (string, error) {
	parent := filepath.Dir(dir)
	if filepath.Base(dir) == "spec" && filepath.Base(parent) == ".dispatch" {
		return filepath.Dir(parent), nil
	}
	return (specgraph.GitHistory{Dir: dir}).Top()
}
