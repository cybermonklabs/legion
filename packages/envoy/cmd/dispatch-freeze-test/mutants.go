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
	File         string `json:"file"`
	SourceSHA256 string `json:"source_sha256"`
	Overlay      string `json:"overlay"`
}

// writeMutants writes the eleven specified wrong builds outside the checkout: cf-scenarios' seven,
// each a wrong freeze.go, and cf-freeze-all's four, each a wrong freeze.go or population.go. Every
// source substitution is checked before the first mutant directory is created, and an existing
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
	sources := map[string]string{}
	for _, file := range []string{"freeze.go", "population.go"} {
		data, err := os.ReadFile(filepath.Join(root, "packages/envoy/internal/dispatch/hnswfreeze", file))
		if err != nil {
			return err
		}
		sources[file] = string(data)
	}
	original := sources["freeze.go"]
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

	type wrongBuild struct{ name, file, source string }
	mutants := make([]wrongBuild, 0, 11)
	for _, change := range []struct{ name, file, old, new string }{
		{"index-cleanup-on", "freeze.go", "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)", "VACUUM (FREEZE, INDEX_CLEANUP ON, VERBOSE)"},
		{"no-freeze", "freeze.go", "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)", "VACUUM (INDEX_CLEANUP OFF, VERBOSE)"},
		{"no-lock-timeout", "freeze.go", "set_config('lock_timeout', '30s', false)", "set_config('lock_timeout', '0', false)"},
		{"server-limit", "freeze.go", "current_setting('autovacuum_freeze_max_age')::bigint - $1", "current_setting('autovacuum_freeze_max_age')::bigint - ($1 * 0)"},
		{"omitted-cutoff", "freeze.go", `"cutoff", heap.cutoff, "cutoff_age", heap.cutoffAge,`, ""},
		// cf-freeze-all's: the catalog over the HNSW tables alone, each relation judged by its own
		// age alone, and the population with the catalogs every database shares.
		{"hnsw-only", "freeze.go", "\twhere ` + FreezePopulation + ` order by n.nspname, c.relname`", "\twhere ` + FreezePopulation + ` and ` + HNSWIndexed + ` order by n.nspname, c.relname`"},
		{"main-age-only", "freeze.go", "c.relname), ` + Age + `, ` + HNSWIndexed + `", "c.relname), pg_catalog.age(c.relfrozenxid)::bigint, ` + HNSWIndexed + `"},
		{"shared-catalogs", "population.go", " and not c.relisshared", ""},
	} {
		changed, err := replaceMutantOnce(sources[change.file], change.old, change.new)
		if err != nil {
			return fmt.Errorf("%s: %w", change.name, err)
		}
		mutants = append(mutants, wrongBuild{change.name, change.file, changed})
	}
	cached, err := cachedCatalogMutant(original)
	if err != nil {
		return fmt.Errorf("cached-catalog: %w", err)
	}
	mutants = append(mutants, wrongBuild{"cached-catalog", "freeze.go", cached})
	known, err := knownTablesOnlyMutant(original)
	if err != nil {
		return fmt.Errorf("known-tables-only: %w", err)
	}
	mutants = append(mutants, wrongBuild{"known-tables-only", "freeze.go", known})
	before, err := oldestBeforeMutant(original)
	if err != nil {
		return fmt.Errorf("oldest-before: %w", err)
	}
	mutants = append(mutants, wrongBuild{"oldest-before", "freeze.go", before})

	identities := make(map[string]mutantIdentity, len(mutants))
	for _, mutant := range mutants {
		directory := filepath.Join(output, mutant.name)
		if err := os.Mkdir(directory, 0700); err != nil {
			return fmt.Errorf("create mutant %s: %w", mutant.name, err)
		}
		changed := filepath.Join(directory, mutant.file)
		if err := os.WriteFile(changed, []byte(mutant.source), 0600); err != nil {
			return err
		}
		overlay := filepath.Join(directory, "overlay.json")
		source := filepath.Join(root, "packages/envoy/internal/dispatch/hnswfreeze", mutant.file)
		if _, err := writeJSON(overlay, map[string]map[string]string{"Replace": {source: changed}}); err != nil {
			return err
		}
		identities[mutant.name] = mutantIdentity{
			File:         mutant.file,
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(mutant.source))),
			Overlay:      overlay,
		}
	}
	originals := make(map[string]string, len(sources))
	for file, text := range sources {
		originals[file] = fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	}
	_, err = writeJSON(filepath.Join(output, "identities.json"), map[string]any{
		"sources": originals,
		"mutants": identities,
	})
	return err
}

// oldestBeforeMutant moves the pass's read of the oldest relation from after its table loop to just
// before it, so the line logs a relation and an age read before the pass's vacuums. It moves one
// statement, and each of its two sites must match exactly once.
func oldestBeforeMutant(original string) (string, error) {
	const read = "\toldest, oldestErr := w.readOldest(ctx)\n"
	const loop = "\tordinary = true\n"
	if strings.Count(original, read) != 1 || strings.Count(original, loop) != 1 {
		return "", fmt.Errorf("the oldest-relation read or the table loop's boundary changed")
	}
	return strings.Replace(strings.Replace(original, read, "", 1), loop, loop+read, 1), nil
}

func replaceMutantOnce(text, old, replacement string) (string, error) {
	if strings.Count(text, old) != 1 {
		return "", fmt.Errorf("expected exactly one substitution site for %q", old)
	}
	return strings.Replace(text, old, replacement, 1), nil
}

// cachedCatalogMutant keeps the original query, scan and error handling together inside the
// first-read branch. Later passes reuse that first inventory, ages included, so they vacuum a heap
// the first read found past the threshold again and miss a newly created heap.
func cachedCatalogMutant(original string) (string, error) {
	return firstReadMutant(original, "")
}

// knownTablesOnlyMutant reads the catalog once, as cachedCatalogMutant does, but each later pass
// reads the current age of each heap that first read found. It never vacuums a heap that has been
// frozen meanwhile; a heap created after the first pass is the case b difference (a heap dropped
// after it would differ too).
func knownTablesOnlyMutant(original string) (string, error) {
	return firstReadMutant(original, "\t} else {\n"+
		"\t\trefreshed := make([]table, 0, len(tables))\n"+
		"\t\tfor _, t := range tables {\n"+
		"\t\t\tif err := conn.QueryRow(ctx, `select pg_catalog.age(relfrozenxid)::bigint from pg_catalog.pg_class where oid = $1`, t.OID).Scan(&t.Age); err != nil {\n"+
		"\t\t\t\tw.log().Error(\"dispatch: HNSW freeze pass\", \"error\", err)\n"+
		"\t\t\t\treturn\n"+
		"\t\t\t}\n"+
		"\t\t\trefreshed = append(refreshed, t)\n"+
		"\t\t}\n"+
		"\t\ttables = refreshed\n")
}

// firstReadMutant moves the original catalog query, scan and error handling into a branch that
// runs at the first pass alone and keeps its tables on the worker; later, inserted before the
// branch closes, runs at each later pass with those tables in tables.
func firstReadMutant(original, later string) (string, error) {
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
		beginning + body + "\tw.cachedTables = tables\n" + later + "\t}\n" + end + last, nil
}
