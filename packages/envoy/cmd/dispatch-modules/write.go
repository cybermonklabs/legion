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

// lintPackagesDir is the directory of the lint's package markers, under packages/envoy.
var lintPackagesDir, _ = tables.EnvoyRel(path.Join(tables.PackageDir, tables.LintPackagesDir))

// output is one file that write writes: its name under packages/envoy and its bytes.
type output struct {
	name string
	data []byte
}

// runWrite is write: it makes every output before it writes any, so a refusal writes nothing, and
// then writes each output whose bytes differ and removes each marker that is no output, naming
// each file.
func runWrite(dir string, args []string, stdout io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: write takes no argument, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	outputs, err := writeOutputs(repo)
	if err != nil {
		return err
	}
	return putOutputs(repo, outputs, stdout)
}

// putOutputs writes each output whose bytes differ, and then removes each marker of
// lintPackagesDir that is no output, naming each file that it writes or removes.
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

// staleMarkers gives each file of lintPackagesDir that is no output, by its name under
// packages/envoy.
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

// writeOutputs makes write's outputs, writing nothing: the lint file with its two generated
// sections, a marker for each lint pattern, and the baseline with its lines sorted.
func writeOutputs(repo repository) ([]output, error) {
	m, err := buildModel(repo)
	if err != nil {
		return nil, err
	}
	return outputsOf(repo, m)
}

// outputsOf prints the model into write's outputs, writing nothing.
func outputsOf(repo repository, m *model) ([]output, error) {
	data, err := os.ReadFile(filepath.Join(repo.envoy, lintFile))
	if err != nil {
		return nil, err
	}
	lint, err := fillSections(lintFile, data, m.Rules, m.Exclusions)
	if err != nil {
		return nil, err
	}
	if err := readBack(lintFile, lint, m); err != nil {
		return nil, err
	}
	markers, err := lintMarkers(m.Patterns)
	if err != nil {
		return nil, err
	}
	outputs := append([]output{{lintFile, lint}}, markers...)
	return append(outputs, output{baselineFile, formatBaseline(m.Baseline)}), nil
}

// lintMarkers gives the marker of each lint pattern, in lintPackagesDir, which holds the pattern.
// Two patterns whose markers have one name are an error: one file cannot hold both.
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
