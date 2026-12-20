package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// carryOutputs makes write --carry's outputs, writing nothing: write's outputs over the tree after a
// move map is applied, with the crossing list and the kit list, which still name what they named
// before the map, rewritten for the map that arg names (registryManifest) by carriedLines and
// carriedKits. Both read the map as check --base does (movesFile, movesPackage, movesKit), so what
// they write passes check --base against the map's base. It refuses a map that readMoveMap refuses,
// and a rewrite that check --base would refuse (unnamedRewrites).
func carryOutputs(repo repository, arg string) ([]output, error) {
	manifest, err := registryManifest(repo, arg)
	if err != nil {
		return nil, err
	}
	fsys := os.DirFS(repo.root)
	mm, err := readMoveMap(fsys, manifest)
	if err != nil {
		return nil, err
	}
	set, err := readNotes(repo)
	if err != nil {
		return nil, err
	}
	baseline, crossing, kits, err := readLists(repo, set)
	if err != nil {
		return nil, err
	}
	files, err := crossingFiles(fsys)
	if err != nil {
		return nil, err
	}
	imports := make(map[string][]string, len(files))
	for _, file := range files {
		if imports[file], err = fileImports(fsys, file); err != nil {
			return nil, fmt.Errorf("%s: the Go file does not parse: %w", file, err)
		}
	}
	m, err := modelOf(repo, set, baseline, nil, carriedKits(mm, kits, files))
	if err != nil {
		return nil, err
	}
	c := &checker{repo: repo, fsys: fsys}
	rules, _ := m.sections(crossingList)
	written := c.decide("write's model", crossingFile, rules, files)
	if len(c.failures) > 0 {
		return nil, errors.New(strings.Join(c.failures, "\n"))
	}
	m.Crossing = carriedLines(mm, crossing, files, imports, refusals(written, imports), repo.modulePath)
	m.CrossingExclusions = lineExclusions(fsys, repo.modulePath, m.Crossing)
	if err := unnamedRewrites(mm, manifest, crossing, m.Crossing, kits, m.Kits); err != nil {
		return nil, err
	}
	return outputsOf(repo, m)
}

// registryManifest gives the manifest of the move map that arg names from packages/envoy, its
// registry directory or its manifest.json, as a path from the repository's root. It refuses any
// other path: check --base exempts the rewrites of a map of the registry alone.
func registryManifest(repo repository, arg string) (string, error) {
	file := arg
	if !filepath.IsAbs(file) {
		file = filepath.Join(repo.envoy, file)
	}
	if rel, err := filepath.Rel(repo.root, file); err == nil {
		rel = filepath.ToSlash(rel)
		if path.Base(rel) != "manifest.json" {
			rel += "/manifest.json"
		}
		if path.Dir(path.Dir(rel)) == movesRegistry {
			return rel, nil
		}
	}
	return "", fmt.Errorf("%w: write --carry takes a move map, %s/<id> or its manifest.json, and got %q", errUsage, movesRegistry, arg)
}

// carriedKits gives the kit list after mm, sorted: a kit whose directory a file_rename pair of mm
// moves to a directory under packages/envoy's internal/ that holds one of files, the Go files of
// the tree after the map, is named by that directory, and every other kit stays.
func carriedKits(mm moveMap, kits, files []string) []string {
	carried := slices.Clone(kits)
	for i, kit := range carried {
		for _, file := range files {
			if dir, _ := tables.EnvoyRel(path.Dir(file)); strings.HasPrefix(dir, "internal/") && mm.movesKit(kit, dir) {
				carried[i] = dir
				break
			}
		}
	}
	slices.Sort(carried)
	return carried
}

// carriedLines gives the crossing list after mm, sorted. A line whose importing file or imported
// package mm moves gives way to a line of its rule and remover for each import that holds it after
// the map: in the importing file, where it still stands, and in each file that mm moves the file's
// code to, of the imported package or of the package that mm moves it to, wherever the line's rule
// refuses that import (refused, over files and their imports). So an import that the moved code
// holds and no line held gets no line, and check still refuses it. Every other line stays. Where
// two lines name one file, import and rule, the one that stays is kept, else the first carried.
func carriedLines(mm moveMap, lines []baselineLine, files []string, imports map[string][]string, refused map[refusedPair][]string, modulePath string) []baselineLine {
	envoy := func(rel string) string { return tables.EnvoyTree + "/" + rel }
	var stay, carried []baselineLine
	for _, line := range lines {
		from, fromPackage := envoy(line.Importer), envoy(line.Imported)
		moved := false
		var holding []baselineLine
		for _, file := range files {
			if file != from {
				if !mm.movesFile(from, file) {
					continue
				}
				moved = true
			}
			importer, _ := tables.EnvoyRel(file)
			for _, imp := range imports[file] {
				imported := baselineName(modulePath, imp)
				if imported != line.Imported {
					if !mm.movesPackage(fromPackage, envoy(imported)) {
						continue
					}
					moved = true
				}
				if refused[refusedPair{importer, imp, line.Rule}] != nil {
					holding = append(holding, baselineLine{Importer: importer, Imported: imported, Rule: line.Rule, Key: line.Key})
				}
			}
		}
		if moved {
			carried = append(carried, holding...)
		} else {
			stay = append(stay, line)
		}
	}
	seen := map[refusedPair]bool{}
	var out []baselineLine
	for _, line := range slices.Concat(stay, carried) {
		if key := (refusedPair{line.Importer, line.Imported, line.Rule}); !seen[key] {
			seen[key] = true
			out = append(out, line)
		}
	}
	sortBaseline(out)
	return out
}

// unnamedRewrites refuses, naming the manifest, each line and kit that the rewrite adds to a list
// that mm does not name among its non_go_targets (lines and kits are the lists before it, newLines
// and newKits after it): check --base exempts a carried map's rewrite of a list that the map names
// alone.
func unnamedRewrites(mm moveMap, manifest string, lines, newLines []baselineLine, kits, newKits []string) error {
	var problems []string
	refuse := func(list string, added []string) {
		if len(added) > 0 {
			problems = append(problems, fmt.Sprintf("%s does not name %s among its non_go_targets, so check --base would refuse what the rewrite adds there: %s",
				manifest, tables.EnvoyTree+"/"+list, strings.Join(added, ", ")))
		}
	}
	if !mm.names(crossingListFile) {
		held := map[refusedPair]bool{}
		for _, line := range lines {
			held[refusedPair{line.Importer, line.Imported, line.Rule}] = true
		}
		var added []string
		for _, line := range newLines {
			if !held[refusedPair{line.Importer, line.Imported, line.Rule}] {
				added = append(added, line.String())
			}
		}
		refuse(crossingListFile, added)
	}
	if !mm.names(kitsFile) {
		refuse(kitsFile, slices.DeleteFunc(slices.Clone(newKits), func(kit string) bool { return slices.Contains(kits, kit) }))
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "\n"))
}
