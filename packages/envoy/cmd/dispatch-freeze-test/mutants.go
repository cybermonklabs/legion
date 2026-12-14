package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type mutantIdentity struct {
	SourceSHA256 string `json:"source_sha256"`
	Overlay      string `json:"overlay"`
}

// writeMutants writes the six specified wrong builds outside the checkout. Every source
// substitution is checked before the first mutant directory is created, and an existing
// per-mutant directory is refused rather than overwritten.
func writeMutants(root, output string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	source := filepath.Join(root, "packages/envoy/internal/dispatch/hnswfreeze/freeze.go")
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	original := string(data)
	if err := os.MkdirAll(output, 0700); err != nil {
		return err
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return err
	}
	output, err = filepath.EvalSymlinks(output)
	if err != nil {
		return err
	}

	type wrongBuild struct{ name, source string }
	mutants := make([]wrongBuild, 0, 6)
	for _, change := range []struct{ name, old, new string }{
		{"index-cleanup-on", "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)", "VACUUM (FREEZE, INDEX_CLEANUP ON, VERBOSE)"},
		{"no-freeze", "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)", "VACUUM (INDEX_CLEANUP OFF, VERBOSE)"},
		{"no-lock-timeout", "set_config('lock_timeout', '30s', false)", "set_config('lock_timeout', '0', false)"},
		{"server-limit", "current_setting('autovacuum_freeze_max_age')::bigint - $1", "current_setting('autovacuum_freeze_max_age')::bigint - ($1 * 0)"},
		{"omitted-cutoff", `"cutoff", heap.cutoff, "cutoff_age", heap.cutoffAge,`, ""},
	} {
		changed, err := replaceMutantOnce(original, change.old, change.new)
		if err != nil {
			return fmt.Errorf("%s: %w", change.name, err)
		}
		mutants = append(mutants, wrongBuild{change.name, changed})
	}
	cached, err := cachedCatalogMutant(original)
	if err != nil {
		return fmt.Errorf("cached-catalog: %w", err)
	}
	mutants = append(mutants, wrongBuild{"cached-catalog", cached})

	identities := make(map[string]mutantIdentity, len(mutants))
	for _, mutant := range mutants {
		directory := filepath.Join(output, mutant.name)
		if err := os.Mkdir(directory, 0700); err != nil {
			return fmt.Errorf("create mutant %s: %w", mutant.name, err)
		}
		changed := filepath.Join(directory, "freeze.go")
		if err := os.WriteFile(changed, []byte(mutant.source), 0600); err != nil {
			return err
		}
		overlay := filepath.Join(directory, "overlay.json")
		if _, err := writeJSON(overlay, map[string]map[string]string{"Replace": {source: changed}}); err != nil {
			return err
		}
		identities[mutant.name] = mutantIdentity{
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(mutant.source))),
			Overlay:      overlay,
		}
	}
	_, err = writeJSON(filepath.Join(output, "identities.json"), map[string]any{
		"source_sha256": fmt.Sprintf("%x", sha256.Sum256(data)),
		"mutants":       identities,
	})
	return err
}

func replaceMutantOnce(text, old, replacement string) (string, error) {
	if strings.Count(text, old) != 1 {
		return "", fmt.Errorf("expected exactly one substitution site for %q", old)
	}
	return strings.Replace(text, old, replacement, 1), nil
}

// cachedCatalogMutant keeps the original query, scan and error handling together inside the
// first-read branch. Later passes reuse that first inventory, so they miss a newly created heap.
func cachedCatalogMutant(original string) (string, error) {
	fields := regexp.MustCompile(`(?m)^\tinventoried[ \t]+bool$`).FindAllStringIndex(original, -1)
	if len(fields) != 1 {
		return "", fmt.Errorf("worker inventory field changed")
	}
	field := original[fields[0][0]:fields[0][1]]
	cached, err := replaceMutantOnce(original, field, field+"\n\tcachedTables []table")
	if err != nil {
		return "", err
	}
	const beginning = "\trows, err := conn.Query(ctx, catalog)\n"
	const end = "\tordinary = true\n"
	if strings.Count(cached, beginning) != 1 || strings.Count(cached, end) != 1 {
		return "", fmt.Errorf("catalog read boundaries changed")
	}
	first, rest, _ := strings.Cut(cached, beginning)
	body, last, found := strings.Cut(rest, end)
	if !found {
		return "", fmt.Errorf("catalog read boundaries changed")
	}
	body, err = replaceMutantOnce(body, "tables := make([]table, 0)", "tables = make([]table, 0)")
	if err != nil {
		return "", err
	}
	return first + "\ttables := w.cachedTables\n\tif tables == nil {\n" +
		beginning + body + "\tw.cachedTables = tables\n\t}\n" + end + last, nil
}
