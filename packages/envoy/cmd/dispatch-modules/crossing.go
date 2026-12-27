package main

import (
	"errors"
	"fmt"
	"io/fs"
	"math/bits"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/crossingscan"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const (
	internalDir      = tables.EnvoyTree + "/internal"
	crossingListFile = "cmd/dispatch-modules/crossing.txt"
	reachesRule      = "dispatch-reaches-envoy-through-public-packages"
	stayRule         = "dispatch-internal-from-dispatch-only"
)

var dispatchTrees = []string{
	"internal/dispatch", "cmd/dispatch", "cmd/dispatch-seed", "cmd/dispatch-route-adopt", "cmd/spec-check", "cmd/architecture-check",
	"cmd/merge-window", "cmd/merge-window-replay", "cmd/ci-report", "dispatchblocks", "dispatchbody", "steprecord", "subjectforms",
	"going", "loadtest", "cmd/dispatch-readme-guard",
	"cmd/code-rules", "internal/lint", "internal/ordertest", "internal/runnerlog", "internal/stacktest", "internal/testbaseline",
}

var dispatchFilePatterns = []string{
	"internal/cistore/verify_watch*.go",
	"internal/cistore/verify_window_test.go",
	"internal/cistore/marks*.go",
	"internal/cistore/reader*.go",
	"internal/contracts/github_authority_event*.go",
}

func dispatchTreeFile(file string) bool {
	if under(file, tables.EnvoyTree+"/internal/lint/testsleep") {
		return false
	}
	return slices.ContainsFunc(dispatchTrees, func(tree string) bool {
		return under(file, tables.EnvoyTree+"/"+tree)
	})
}

func (p *policy) crossingDispatchFile(file string) (bool, error) {
	if under(file, tables.EnvoyTree+"/internal/lint/testsleep") {
		return false, nil
	}
	if dispatchTreeFile(file) {
		return true, nil
	}
	if relative, ok := strings.CutPrefix(file, tables.EnvoyTree+"/"); ok && slices.ContainsFunc(dispatchFilePatterns, func(pattern string) bool {
		matched, _ := path.Match(pattern, relative)
		return matched
	}) {
		return true, nil
	}
	owner, err := p.fileModule(file)
	return owner != "", err
}

func (p *policy) crossingInternal(dir string) bool {
	if under(dir, tables.EnvoyTree+"/internal/lint/testsleep") {
		return false
	}
	return under(dir, internalDir) && (dispatchTreeFile(dir) || p.holder(dir) != "")
}

func (p *policy) crossingRefusals(file, imp string, kits map[string]bool) ([]string, error) {
	dispatch, err := p.crossingDispatchFile(file)
	if err != nil {
		return nil, err
	}
	target, own := p.packageDir(imp)
	if !own || !under(target, internalDir) {
		return nil, nil
	}
	if !dispatch {
		if p.crossingInternal(target) {
			return []string{stayRule}, nil
		}
		return nil, nil
	}
	if cipherPackage(target) {
		return []string{cipherRule}, nil
	}
	if !p.crossingInternal(target) && !kits[target] {
		return []string{reachesRule}, nil
	}
	return nil, nil
}

func crossingFiles(fsys fs.FS) ([]string, error) {
	var files []string
	eligible := crossingscan.ImporterEligibility(tables.EnvoyTree)
	err := fs.WalkDir(fsys, tables.EnvoyTree, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := entry.Name()
		switch {
		case entry.IsDir() && name != tables.EnvoyTree && (strings.HasPrefix(base, ".") || base == "testdata" || base == "node_modules"):
			return fs.SkipDir
		case !entry.IsDir() && eligible(name):
			if entry.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("eligible Go importer %q is a symbolic link", name)
			}
			files = append(files, name)
		}
		return nil
	})
	return files, err
}

func readCrossing(fsys fs.FS) ([]baselineLine, error) {
	data, err := fs.ReadFile(fsys, tables.EnvoyTree+"/"+crossingListFile)
	if err != nil {
		return nil, err
	}
	return parseCrossing(crossingListFile, data)
}

func parseCrossing(name string, data []byte) ([]baselineLine, error) {
	var lines []baselineLine
	var problems []error
	seen := map[refusedPair]int{}
	number := 0
	for text := range strings.Lines(string(data)) {
		number++
		fail := func(format string, args ...any) {
			problems = append(problems, fmt.Errorf("%s:%d: %s", name, number, fmt.Sprintf(format, args...)))
		}
		fields := strings.Fields(text)
		if len(fields) != 4 {
			fail("a line has four fields, <importing file> <imported package> <rule> <remover>, and this one has %d", len(fields))
			continue
		}
		line := baselineLine{fields[0], fields[1], fields[2], fields[3]}
		if !fs.ValidPath(line.Importer) || !strings.HasSuffix(line.Importer, ".go") || !fs.ValidPath(line.Imported) {
			fail("%q and %q must be clean relative paths, with a Go file as importer", line.Importer, line.Imported)
		}
		if line.Rule != reachesRule && line.Rule != stayRule && line.Rule != cipherRule {
			fail("the rule %s is no crossing rule", line.Rule)
		}
		if !issueKey.MatchString(line.Key) && !partName.MatchString(line.Key) {
			fail("the remover %q is neither an issue key nor a plan part's name", line.Key)
		}
		key := refusedPair{line.Importer, line.Imported, line.Rule}
		if first, ok := seen[key]; ok {
			fail("line %d names the same file/import/rule triple", first)
		}
		seen[key] = number
		lines = append(lines, line)
	}
	sortBaseline(lines)
	return lines, errors.Join(problems...)
}

func (c *checker) crossings(exact bool, base *crossingBase) {
	set, err := tables.ReadModules(c.fsys)
	if err != nil {
		c.fail("read the module notes: %v", err)
		return
	}
	pol, err := newPolicy(set, c.fsys, c.repo.modulePath)
	if err != nil {
		c.fail("read crossing ownership: %v", err)
		return
	}
	lines, err := readCrossing(c.fsys)
	if err != nil {
		c.fail("%v", err)
		return
	}
	kits, err := readKits(c.fsys)
	if err != nil {
		c.fail("%v", err)
		return
	}
	files, err := crossingFiles(c.fsys)
	if err != nil {
		c.fail("walk crossing inputs: %v", err)
		return
	}
	c.checkCrossingFiles(pol, lines, kits, files, true)
	if exact {
		for _, out := range []output{{crossingListFile, formatBaseline(lines)}, {kitsFile, formatKits(kits)}} {
			c.checkSortedBytes(out)
		}
	}
	if base != nil {
		c.shrinkOnly(lines, kits, base)
	}
}

func (c *checker) checkCrossingFiles(pol *policy, lines []baselineLine, kits, files []string, complete bool) {
	held := make(map[refusedPair]bool, len(lines))
	for _, line := range lines {
		held[refusedPair{line.Importer, line.Imported, line.Rule}] = true
	}
	refused := map[refusedPair]bool{}
	products := make(map[string]uint8, len(kits))
	allowed := make(map[string]bool, len(kits))
	for _, kit := range kits {
		allowed[tables.EnvoyTree+"/"+kit] = true
	}
	for _, file := range files {
		imports, err := fileImports(c.fsys, file)
		if err != nil {
			c.fail("%s: the Go file does not parse: %v", file, err)
			continue
		}
		dispatch, err := pol.crossingDispatchFile(file)
		if err != nil {
			c.fail("%s: %v", file, err)
			continue
		}
		var product uint8 = 1
		if dispatch {
			product = 2
		} else if cipherSource(file) {
			product = 4
		}
		for _, imp := range imports {
			if target, own := pol.packageDir(imp); own && allowed[target] && path.Dir(file) != target {
				products[imp] |= product
			}
			rules, err := pol.crossingRefusals(file, imp, allowed)
			if err != nil {
				c.fail("%s: %v", file, err)
				continue
			}
			for _, rule := range rules {
				importer, _ := tables.EnvoyRel(file)
				key := refusedPair{importer, baselineName(c.repo.modulePath, imp), rule}
				refused[key] = true
				if !held[key] {
					c.fail("%s: no line holds %s %s %s: the rule %s refuses the import of %s in %s", crossingListFile, importer, key.imported, rule, rule, imp, file)
				}
			}
		}
	}
	if !complete {
		return
	}
	for _, line := range lines {
		if !refused[refusedPair{line.Importer, line.Imported, line.Rule}] {
			c.fail("%s: %s: no import needs it, and the crossing list only shrinks: a change that removes the import deletes its line", crossingListFile, line)
		}
	}
	for _, kit := range kits {
		dir := tables.EnvoyTree + "/" + kit
		importers := products[c.repo.modulePath+"/"+kit]
		switch {
		case pol.crossingInternal(dir) || cipherPackage(dir) || envoyPackage(dir):
			c.fail("%s: the kit %s is product-owned", kitsFile, kit)
		case !pol.importable[dir]:
			c.fail("%s: the kit %s is no importable package", kitsFile, kit)
		case bits.OnesCount8(importers) < 2:
			c.fail("%s: the kit %s has importers in fewer than two products", kitsFile, kit)
		}
	}
}

var cipherSourceRoots = []string{
	"cmd/cipher", "cmd/cipherd", "cmd/cipher-helper", "cmd/cipher-devrelay", "cmd/cipher-refgen", "cmd/dev-oidc-issuer", "cmd/dev-proxy-stands",
	"agentloop", "cipheraddr", "cipherappops", "cipherclient", "cipheroauth", "ciphertest", "cipherwire",
}

func cipherSource(file string) bool {
	if cipherPackage(path.Dir(file)) {
		return true
	}
	relative, ok := strings.CutPrefix(file, tables.EnvoyTree+"/")
	return ok && slices.ContainsFunc(cipherSourceRoots, func(tree string) bool {
		return under(relative, tree)
	})
}
