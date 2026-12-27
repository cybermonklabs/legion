package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

var lintPackagesDir, _ = tables.EnvoyRel(path.Join(tables.PackageDir, tables.LintPackagesDir))

type output struct {
	name string
	data []byte
}

func runWrite(dir string, args []string, stdout io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: write takes no argument, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	m, err := buildModel(repo)
	if err != nil {
		return err
	}
	outputs, err := outputsOf(m)
	if err != nil {
		return err
	}
	return putOutputs(repo, outputs, stdout)
}

func putOutputs(repo repository, outputs []output, stdout io.Writer) error {
	stale, err := staleMarkers(repo, outputs)
	if err != nil {
		return err
	}
	for _, out := range outputs {
		file := filepath.Join(repo.envoy, filepath.FromSlash(out.name))
		if before, err := os.ReadFile(file); err == nil && bytes.Equal(before, out.data) {
			continue
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, out.data, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "wrote %s\n", out.name)
	}
	for _, name := range stale {
		if err := os.Remove(filepath.Join(repo.envoy, filepath.FromSlash(name))); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "removed %s\n", name)
	}
	return nil
}

func staleMarkers(repo repository, outputs []output) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(repo.envoy, filepath.FromSlash(lintPackagesDir)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var stale []string
	for _, entry := range entries {
		name := lintPackagesDir + "/" + entry.Name()
		if !slices.ContainsFunc(outputs, func(out output) bool { return out.name == name }) {
			stale = append(stale, name)
		}
	}
	return stale, nil
}

func outputsOf(m *model) ([]output, error) {
	markers, err := lintMarkers(m.Patterns)
	if err != nil {
		return nil, err
	}
	return append(markers, output{baselineFile, formatBaseline(m.Baseline)}, output{crossingListFile, formatBaseline(m.Crossing)}, output{kitsFile, formatKits(m.Kits)}), nil
}

func lintMarkers(patterns []string) ([]output, error) {
	markers := make([]output, 0, len(patterns))
	owner := make(map[string]string, len(patterns))
	for _, pattern := range patterns {
		name, err := tables.LintMarker(pattern)
		if err != nil {
			return nil, err
		}
		name = lintPackagesDir + "/" + name
		if other, ok := owner[name]; ok {
			return nil, fmt.Errorf("the lint patterns %s and %s both have the marker %s", other, pattern, name)
		}
		owner[name] = pattern
		markers = append(markers, output{name, []byte(pattern + "\n")})
	}
	return markers, nil
}
