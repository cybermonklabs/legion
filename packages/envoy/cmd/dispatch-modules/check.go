package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// remedy is check's advice where write's model holds an entry that a committed rule lacks, as for a
// package added or renamed since write last ran, and check --exact's where a byte of an output
// differs from write's.
var remedy = "run `go run ./cmd/dispatch-modules write` from packages/envoy and commit each file it changed (" +
	lintFile + ", " + crossingFile + ", " + lintPackagesFile + ", " + baselineFile + ", " + crossingListFile + " and " + kitsFile + ")"

// runCheck is check and check --exact, each with or without --base <commit>. check writes nothing:
// it compares what the committed outputs decide with what write makes, prints each warning on
// stdout on a line that starts "warning:", and fails, naming each failure with its cause, where any
// is found. check --exact also compares the bytes of each generated section, of the list and of the
// sorted baseline, crossing list and kit list with write's, and fails on a line of the crossing list
// that no import needs. --base also holds the crossing list and the kit list to the commit it names
// (shrinkOnly).
func runCheck(dir string, args []string, stdout io.Writer) error {
	exact, base := false, ""
	for rest := args; len(rest) > 0; rest = rest[1:] {
		switch {
		case rest[0] == "--exact" && !exact:
			exact = true
		case rest[0] == "--base" && base == "" && len(rest) > 1 && rest[1] != "":
			base, rest = rest[1], rest[1:]
		case strings.HasPrefix(rest[0], "--base=") && base == "" && rest[0] != "--base=":
			base = strings.TrimPrefix(rest[0], "--base=")
		default:
			return fmt.Errorf("%w: check takes --exact and --base <commit>, each once, and got %q", errUsage, args)
		}
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	c := &checker{repo: repo, fsys: os.DirFS(repo.root)}
	c.run(exact, base)
	for _, warning := range c.warnings {
		fmt.Fprintln(stdout, "warning: "+warning)
	}
	if len(c.failures) == 0 {
		return nil
	}
	count := fmt.Sprintf("%d failures", len(c.failures))
	if len(c.failures) == 1 {
		count = "1 failure"
	}
	text := fmt.Sprintf("check found %s:\n%s", count, strings.Join(c.failures, "\n"))
	if c.differs {
		text += "\nthe remedy: " + remedy
	}
	return errors.New(text)
}

// checker holds what check found: each failure and each warning, in the order of its steps.
type checker struct {
	repo     repository
	fsys     fs.FS
	failures []string
	warnings []string
	// differs says that write's model holds an entry that a committed rule lacks, or that check
	// --exact found a byte of an output that differs from write's: running write is the remedy.
	differs bool
}

func (c *checker) fail(format string, args ...any) {
	c.failures = append(c.failures, fmt.Sprintf(format, args...))
}

// warn records a warning of a class, which names what the next pull request that touches the item
// clears.
func (c *checker) warn(class, format string, args ...any) {
	c.warnings = append(c.warnings, class+": "+fmt.Sprintf(format, args...))
}

// decided is one rule as depguard reads it, with the files of check's second step that it matches.
type decided struct {
	rule     rule
	compiled compiledRule
	files    map[string]bool
}

// run runs check's five steps, with exact the comparison of bytes, and with a base shrinkOnly.
func (c *checker) run(exact bool, base string) {
	// 1. The notes: the reader's load error, then OrderProblems.
	set, err := tables.ReadModules(c.fsys)
	if err != nil {
		c.fail("read the module notes: %v", err)
		return
	}
	for _, p := range set.OrderProblems() {
		c.fail("%s", p.Message)
	}
	for _, claim := range set.ClaimsOfNoFile() {
		c.warn("claim of no file", "%s.md claims %s, which names no file", claim.Note, claim.Path)
	}
	m, err := makeModel(c.repo, set)
	if err != nil {
		c.fail("%v", err)
		return
	}
	pol, err := newPolicy(set, c.fsys, c.repo.modulePath)
	if err != nil {
		c.fail("walk %s: %v", tables.EnvoyTree, err)
		return
	}
	listData, err := os.ReadFile(filepath.Join(c.repo.envoy, filepath.FromSlash(lintPackagesFile)))
	if err != nil {
		c.fail("%v", err)
		return
	}
	committedList := listPatterns(listData)

	// 2. The files, and their imports: the module rules decide non-test files of the walk, and the
	// crossing rules every Go file of packages/envoy.
	files, crossing, imports := c.files(set, pol, committedList)
	filesOf := func(name string) []string {
		if name == crossingFile {
			return crossing
		}
		return files
	}
	written := map[string][]*decided{}
	for _, name := range lintFiles {
		rules, _ := m.sections(name)
		written[name] = c.decide("write's model", name, rules, filesOf(name))
	}

	// 3. The lists, by the packages that the lint must load that each covers.
	c.lists(committedList, m.Patterns)

	// 4. The sections of each lint file, by what they decide.
	lintData := map[string][]byte{}
	for _, name := range lintFiles {
		data, err := os.ReadFile(filepath.Join(c.repo.envoy, name))
		if err != nil {
			c.fail("%v", err)
			continue
		}
		lintData[name] = data
		c.sections(name, set, m, written[name], data, filesOf(name), imports)
	}

	// 5. The baseline and the crossing list, against the refused imports; the kits, against
	// Dispatch's imports.
	c.baseline(m, slices.Concat(written[lintFile], written[crossingFile]), imports)
	c.kits(m, written[crossingFile], imports)

	if exact {
		c.bytes(m, lintData, listData)
	}
	if base != "" {
		c.shrinkOnly(set, m, base)
	}
}

// files gives the non-test Go files that the module rules decide (sourceFiles, with the roots of
// the committed list's patterns), every Go file that the crossing rules decide (crossingFiles), and
// the imports of each. A file that does not parse is a failure, and so is a non-test file under
// internal/dispatch, cmd/dispatch* or dispatchwire that no module holds.
func (c *checker) files(set *tables.Set, pol *policy, patterns []string) (files, crossing []string, imports map[string][]string) {
	files, err := sourceFiles(set, c.fsys, patternRoots(patterns))
	if err != nil {
		c.fail("walk %s: %v", tables.EnvoyTree, err)
		return nil, nil, nil
	}
	crossing, err = crossingFiles(c.fsys)
	if err != nil {
		c.fail("walk %s: %v", tables.EnvoyTree, err)
		return nil, nil, nil
	}
	imports = map[string][]string{}
	for _, file := range slices.Concat(files, crossing) {
		if _, read := imports[file]; read {
			continue
		}
		found, err := fileImports(c.fsys, file)
		if err != nil {
			c.fail("%s: the Go file does not parse: %v", file, err)
		}
		imports[file] = found
	}
	for _, file := range files {
		if !dispatchFile(file) {
			continue
		}
		if module, err := pol.fileModule(file); err != nil {
			c.fail("%s: %v", file, err)
		} else if module == "" {
			c.fail("%s: no module holds the file: no claim of a module note covers it", file)
		}
	}
	return files, crossing, imports
}

// lists compares the committed lint-packages.txt with write's list by the packages that the lint
// must load that each covers (tables.SameCoverage), and warns of each committed pattern that covers
// none of them.
func (c *checker) lists(committed, written []string) {
	differences, err := tables.SameCoverage(c.repo.root, committed, written)
	if err != nil {
		c.fail("%s: %v", lintPackagesFile, err)
		return
	}
	for _, difference := range differences {
		c.fail("%s: %s, the first list being the committed one and the second write's", lintPackagesFile, difference)
	}
	coverage, err := tables.CoverageOf(c.repo.root, committed)
	if err != nil {
		c.fail("%s: %v", lintPackagesFile, err)
		return
	}
	for _, pattern := range coverage {
		if !pattern.Lints {
			c.warn("pattern of no package", "%s holds %s, which covers no package that the lint must load", lintPackagesFile, pattern.Pattern)
		}
	}
}

// decide compiles the rules of the lint file named file and matches each to the files, as
// depguard's fileMatch does.
func (c *checker) decide(side, file string, rules []rule, files []string) []*decided {
	var out []*decided
	for _, r := range rules {
		compiled, err := compileRule(r)
		if err != nil {
			c.fail("%s, %s: the rule %s of %s does not compile as depguard compiles it: %v", file, rulesSection.name, r.Name, side, err)
			continue
		}
		d := &decided{rule: r, compiled: compiled, files: map[string]bool{}}
		for _, name := range files {
			if compiled.matchesFile("/" + name) {
				d.files[name] = true
			}
		}
		out = append(out, d)
	}
	return out
}

// sections compares the committed sections of the lint file named file with write's model by what
// they decide: for each file of the second step that the lint file's rules read, the same rules
// match it, each with the same list-mode and the same sets of deny and allow entries, and the same
// exclusions drop the same findings.
func (c *checker) sections(file string, set *tables.Set, m *model, written []*decided, data []byte, files []string, imports map[string][]string) {
	read, err := readSections(file, data)
	if err != nil {
		c.fail("%v", err)
		return
	}
	for _, odd := range read.odd {
		c.fail("%s, the generated sections: %s", file, odd)
	}
	modules := moduleIDs(set)
	for _, r := range read.rules {
		if err := ruleForm(r.Name, modules); err != nil {
			c.fail("%s, %s: %v", file, rulesSection.name, err)
		}
		for _, err := range listProblems(r) {
			c.fail("%s, %s: %v", file, rulesSection.name, err)
		}
	}
	committed := c.decide("the committed section", file, read.rules, files)
	c.compareRules(file, written, committed)
	_, exclusions := m.sections(file)
	c.compareExclusions(file, exclusions, read.exclusions, written, files, imports)
}

// compareRules compares each rule of the two sides of the lint file named file by the files it
// matches and, where it matches one, by its list-mode and its sets of entries.
func (c *checker) compareRules(file string, written, committed []*decided) {
	byName := func(rules []*decided) map[string]*decided {
		out := map[string]*decided{}
		for _, d := range rules {
			out[d.rule.Name] = d
		}
		return out
	}
	writtenBy, committedBy := byName(written), byName(committed)
	section := file + ", " + rulesSection.name
	missing := map[string][]string{} // the lists of committed rules that lack each entry of write's, by entry
	var missingOrder []string

	for _, w := range written {
		name := w.rule.Name
		k, ok := committedBy[name]
		if !ok {
			if len(w.files) == 0 {
				c.warn("unused rule", "%s: write makes the rule %s, which the committed section lacks, and it matches no file", section, name)
			} else {
				c.fail("%s: write makes the rule %s, which the committed section lacks, and it matches %s", section, name, strings.Join(slices.Sorted(maps.Keys(w.files)), ", "))
			}
			continue
		}
		onlyWritten, onlyCommitted := difference(w.files, k.files), difference(k.files, w.files)
		if len(onlyWritten) > 0 {
			c.fail("%s: write's rule %s matches %s, and the committed rule does not", section, name, strings.Join(onlyWritten, ", "))
		}
		if len(onlyCommitted) > 0 {
			c.fail("%s: the committed rule %s matches %s, and write's rule does not", section, name, strings.Join(onlyCommitted, ", "))
		}
		if len(w.files) == 0 && len(k.files) == 0 {
			continue // A rule that both sides hold and that matches no file decides nothing.
		}
		if w.rule.ListMode != k.rule.ListMode {
			c.fail("%s: the committed rule %s has the list-mode %s, and write's has %s", section, name, k.rule.ListMode, w.rule.ListMode)
		}
		for _, list := range []struct {
			name                 string
			written, ofCommitted []string
		}{{"deny", w.rule.Deny, k.rule.Deny}, {"allow", w.rule.Allow, k.rule.Allow}} {
			for _, entry := range compactSorted(list.ofCommitted) {
				if slices.Contains(list.written, entry) {
					continue
				}
				if dir, stale := c.staleEntry(entry, list.ofCommitted); stale {
					c.warn("stale entry", "%s: the committed rule %s holds the %s entry %s, and %s holds no importable package", section, name, list.name, entry, dir)
				} else {
					c.fail("%s: the committed rule %s holds the %s entry %s, and write's rule does not", section, name, list.name, entry)
				}
			}
			for _, entry := range compactSorted(list.written) {
				if slices.Contains(list.ofCommitted, entry) {
					continue
				}
				if missing[entry] == nil {
					missingOrder = append(missingOrder, entry)
				}
				missing[entry] = append(missing[entry], name+"'s "+list.name+" list")
			}
		}
	}
	for _, entry := range missingOrder {
		c.differs = true
		rules := strings.Join(missing[entry], ", ")
		if rel, ok := strings.CutPrefix(strings.TrimSuffix(entry, "$"), c.repo.modulePath+"/"); ok && strings.HasSuffix(entry, "$") {
			c.fail("%s: the package %s/%s has no entry %s in the committed %s, which write's model holds: write has not run since the package was added", section, tables.EnvoyTree, rel, entry, rules)
		} else {
			c.fail("%s: the committed %s lack the entry %s, which write's model holds", section, rules, entry)
		}
	}
	for _, k := range committed {
		if _, ok := writtenBy[k.rule.Name]; ok {
			continue
		}
		if len(k.files) == 0 {
			c.warn("unused rule", "%s: the committed rule %s, which write does not make, matches no file", section, k.rule.Name)
		} else {
			c.fail("%s: the committed rule %s, which write does not make, matches %s", section, k.rule.Name, strings.Join(slices.Sorted(maps.Keys(k.files)), ", "))
		}
	}
}

// staleEntry says whether a committed exact entry that write's model lacks is stale: a path of this
// Go module whose own directory under packages/envoy is absent or holds no non-test .go file,
// outside any directory with a go.mod of its own, and that sorts under no prefix entry of its list,
// so that depguard gives every other import the result it gives without the entry. It returns the
// entry's directory.
func (c *checker) staleEntry(entry string, list []string) (string, bool) {
	exact, ok := strings.CutSuffix(entry, "$")
	if !ok {
		return "", false
	}
	rel, ok := strings.CutPrefix(exact, c.repo.modulePath+"/")
	if !ok || !fs.ValidPath(rel) {
		return "", false
	}
	dir := tables.EnvoyTree + "/" + rel
	for at := rel; at != "."; at = path.Dir(at) {
		if _, err := fs.Stat(c.fsys, tables.EnvoyTree+"/"+at+"/go.mod"); err == nil {
			return "", false // Another Go module's path.
		}
	}
	if !slices.Contains(strings.Split(rel, "/"), "testdata") {
		if entries, err := fs.ReadDir(c.fsys, dir); err == nil && slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return !e.IsDir() && tables.IsNonTestGo(e.Name()) }) {
			return "", false
		}
	}
	prefixes, err := prefixEntries(list)
	if err != nil || len(prefixesOver(entry, prefixes)) > 0 {
		return "", false
	}
	return dir, true
}

// compareExclusions compares the exclusions of the lint file named file by result: for each file
// of the second step and each import that a rule of write's refuses there, the committed exclusions
// drop the finding exactly where write's do, each read with Go's regexp over the file's path from
// packages/envoy and depguard's message.
func (c *checker) compareExclusions(file string, written, committed []exclusion, rules []*decided, files []string, imports map[string][]string) {
	section := file + ", " + exclusionsSection.name
	compile := func(side string, list []exclusion) []compiledExclusion {
		return compileExclusions(list, func(e exclusion, err error) {
			c.fail("%s: %s exclusion of %s for %s does not compile: %v", section, side, e.Path, e.Text, err)
		})
	}
	ofWrite, ofCommitted := compile("write's", written), compile("the committed", committed)
	for _, name := range files {
		rel, _ := tables.EnvoyRel(name)
		for _, imp := range imports[name] {
			for _, d := range rules {
				if !d.files[name] || d.compiled.allows(imp) {
					continue
				}
				message := depguardMessage(imp, d.rule.Name)
				switch byWrite, byCommitted := excluded(ofWrite, rel, message), excluded(ofCommitted, rel, message); {
				case byCommitted && !byWrite:
					c.fail("%s: a committed exclusion drops the finding %q in %s, which write's exclusions keep", section, message, rel)
				case byWrite && !byCommitted:
					c.fail("%s: write's exclusions drop the finding %q in %s, and no committed exclusion does", section, message, rel)
				}
			}
		}
	}
}

// compiledExclusion is an exclusion's path and text, each compiled with Go's regexp.
type compiledExclusion struct{ path, text *regexp.Regexp }

// compileExclusions compiles each exclusion of list, and passes to failed each that does not
// compile, with its error.
func compileExclusions(list []exclusion, failed func(exclusion, error)) []compiledExclusion {
	var out []compiledExclusion
	for _, e := range list {
		pathRe, errPath := regexp.Compile(e.Path)
		textRe, errText := regexp.Compile(e.Text)
		if err := errors.Join(errPath, errText); err != nil {
			failed(e, err)
			continue
		}
		out = append(out, compiledExclusion{pathRe, textRe})
	}
	return out
}

// excluded says whether an exclusion of list drops depguard's finding message in file, a path from
// packages/envoy.
func excluded(list []compiledExclusion, file, message string) bool {
	return slices.ContainsFunc(list, func(e compiledExclusion) bool { return e.path.MatchString(file) && e.text.MatchString(message) })
}

// refusedPair is one refused import: the importer, as a line names it (the importing package's
// path under packages/envoy, or for a crossing rule the importing file's), the import path and the
// rule.
type refusedPair struct{ importer, imported, rule string }

// listOf gives the list that holds the lines of the rule named rule.
func listOf(rule string) string {
	if crossingRule(rule) {
		return crossingListFile
	}
	return baselineFile
}

// baseline compares the refused imports that write's rules make over the files of the second step
// with the baseline and the crossing list: a refused import with no line fails; a line of the
// baseline that no import needs is a warning, which names its rule where write makes no such rule;
// and a line of the crossing list that no import needs fails, so that the list shrinks as its
// imports go.
func (c *checker) baseline(m *model, rules []*decided, imports map[string][]string) {
	refused := map[refusedPair][]string{}
	var order []refusedPair
	for _, d := range rules {
		for _, file := range slices.Sorted(maps.Keys(d.files)) {
			importer, _ := tables.EnvoyRel(path.Dir(file))
			if crossingRule(d.rule.Name) {
				importer, _ = tables.EnvoyRel(file)
			}
			for _, imp := range imports[file] {
				if d.compiled.allows(imp) {
					continue
				}
				key := refusedPair{importer, imp, d.rule.Name}
				if _, ok := refused[key]; !ok {
					order = append(order, key)
				}
				refused[key] = append(refused[key], file)
			}
		}
	}
	all := slices.Concat(m.Baseline, m.Crossing)
	pairOf := func(line baselineLine) refusedPair {
		return refusedPair{line.Importer, baselineImportPath(c.fsys, c.repo.modulePath, line.Imported), line.Rule}
	}
	lines := map[refusedPair]bool{}
	for _, line := range all {
		lines[pairOf(line)] = true
	}
	slices.SortFunc(order, func(a, b refusedPair) int {
		return strings.Compare(a.importer+" "+a.imported+" "+a.rule, b.importer+" "+b.imported+" "+b.rule)
	})
	for _, key := range order {
		if !lines[key] {
			c.fail("%s: no line holds %s %s %s: the rule %s refuses the import of %s in %s", listOf(key.rule), key.importer,
				baselineName(c.repo.modulePath, key.imported), key.rule, key.rule, key.imported, strings.Join(refused[key], ", "))
		}
	}
	made := map[string]bool{}
	for _, r := range m.Rules {
		made[r.Name] = true
	}
	for _, line := range all {
		if _, ok := refused[pairOf(line)]; ok {
			continue
		}
		why := "no import needs it"
		if !made[line.Rule] {
			why = "write makes no rule " + line.Rule
		}
		if crossingRule(line.Rule) {
			c.fail("%s: %s: %s, and the crossing list only shrinks: a change that removes the import deletes its line", listOf(line.Rule), line, why)
		} else {
			c.warn("unused baseline line", "%s: %s: %s", listOf(line.Rule), line, why)
		}
	}
}

// kits fails on a kit of kitsFile that no file of Dispatch's code imports, by the files that
// dispatch-reaches-envoy-through-public-packages of rules matches: the kit list only shrinks, so
// the change that removes a kit's last import deletes the kit.
func (c *checker) kits(m *model, rules []*decided, imports map[string][]string) {
	imported := map[string]bool{}
	for _, d := range rules {
		if d.rule.Name != reachesRule {
			continue
		}
		for file := range d.files {
			for _, imp := range imports[file] {
				imported[imp] = true
			}
		}
	}
	for _, kit := range m.Kits {
		if !imported[c.repo.modulePath+"/"+kit] {
			c.fail("%s: no file of Dispatch's code imports the kit %s, and the kit list only shrinks: a change that removes the last import deletes the kit", kitsFile, kit)
		}
	}
}

// bytes is check --exact's comparison of each output's bytes with write's.
func (c *checker) bytes(m *model, lintData map[string][]byte, listData []byte) {
	outputs, err := outputsOf(c.repo, m)
	if err != nil {
		c.fail("%v", err)
		return
	}
	for _, out := range outputs {
		committed, lint := lintData[out.name]
		switch {
		case lint:
		case out.name == lintPackagesFile:
			committed = listData
		default:
			if committed, err = os.ReadFile(filepath.Join(c.repo.envoy, filepath.FromSlash(out.name))); err != nil {
				c.fail("%v", err)
				continue
			}
		}
		if bytes.Equal(committed, out.data) {
			continue
		}
		c.differs = true
		switch {
		case lint:
			ofCommitted, errCommitted := sectionTexts(out.name, committed)
			ofWrite, errWrite := sectionTexts(out.name, out.data)
			if err := errors.Join(errCommitted, errWrite); err != nil {
				c.fail("%v", err)
				continue
			}
			for _, s := range []section{rulesSection, exclusionsSection} {
				if ofCommitted[s.name] != ofWrite[s.name] {
					c.fail("%s: %s differs from the bytes that write prints there", out.name, s.name)
				}
			}
		case out.name == lintPackagesFile:
			c.fail("%s differs from the list that write writes", out.name)
		default:
			c.fail("%s differs from its lines sorted, as write writes it", out.name)
		}
	}
}

// sourceFiles gives the non-test Go files that check reads, sorted: each of every package of
// tables.Set.Packages' walk and of every package at or under one of roots, and each existing
// non-test Go file under packages/envoy that a file claim names or a glob claim matches, whatever
// its build constraint.
func sourceFiles(set *tables.Set, fsys fs.FS, roots []string) ([]string, error) {
	pkgs, err := set.Packages()
	if err != nil {
		return nil, err
	}
	if len(roots) > 0 {
		tree, err := set.TreePackages()
		if err != nil {
			return nil, err
		}
		for _, pkg := range tree {
			if slices.ContainsFunc(roots, func(root string) bool { return under(pkg.Dir, root) }) {
				pkgs = append(pkgs, pkg)
			}
		}
	}
	var files []string
	for _, pkg := range pkgs {
		for _, name := range pkg.Files {
			if tables.IsNonTestGo(name) {
				files = append(files, pkg.Dir+"/"+name)
			}
		}
	}
	for _, c := range set.ModuleClaims() {
		if _, ok := tables.EnvoyRel(c.Path); !ok || !tables.IsNonTestGo(c.Path) {
			continue
		}
		switch c.Kind {
		case tables.FileClaim:
			files = append(files, c.Path)
		case tables.GlobClaim:
			matches, err := fs.Glob(fsys, c.Path)
			if err != nil {
				return nil, fmt.Errorf("%s.md: expand the claim %q: %w", c.Note, c.Path, err)
			}
			for _, name := range matches {
				if info, err := fs.Stat(fsys, name); err == nil && !info.IsDir() && tables.IsNonTestGo(name) {
					files = append(files, name)
				}
			}
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

// crossingFiles gives every Go file that the crossing rules decide, sorted: each .go file under
// packages/envoy, test files and the module infra among them, outside testdata and outside each
// file and directory whose name starts with . or _, which go's ... wildcard and go/build leave out.
// It reads no build constraint, so a file that only a tag no lint run sets builds, such as
// odatrace or race, is decided all the same.
func crossingFiles(fsys fs.FS) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, tables.EnvoyTree, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := entry.Name()
		skip := name != tables.EnvoyTree && (strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") || entry.IsDir() && base == "testdata")
		switch {
		case skip && entry.IsDir():
			return fs.SkipDir
		case !skip && !entry.IsDir() && strings.HasSuffix(base, ".go"):
			files = append(files, name)
		}
		return nil
	})
	return files, err
}

// fileImports reads the import paths of a Go file with go/parser, reading its imports only.
func fileImports(fsys fs.FS, file string) ([]string, error) {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return nil, err
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, data, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var imports []string
	for _, spec := range parsed.Imports {
		if imp, err := strconv.Unquote(spec.Path.Value); err == nil && !slices.Contains(imports, imp) {
			imports = append(imports, imp)
		}
	}
	return imports, nil
}

// patternRoots gives the directory, under packages/envoy, at which each pattern of a list starts.
func patternRoots(patterns []string) []string {
	var roots []string
	for _, pattern := range patterns {
		rest, ok := strings.CutPrefix(pattern, "./")
		if !ok {
			continue
		}
		rest, _, _ = strings.Cut(rest, "...")
		if rest = strings.TrimSuffix(rest, "/"); rest == "" {
			roots = append(roots, tables.EnvoyTree)
		} else {
			roots = append(roots, tables.EnvoyTree+"/"+rest)
		}
	}
	return roots
}

// listPatterns reads the patterns of a lint list, one on each line.
func listPatterns(data []byte) []string {
	var patterns []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" {
			patterns = append(patterns, line)
		}
	}
	return patterns
}

// dispatchFile says whether file is under internal/dispatch, a cmd/dispatch* or dispatchwire, where
// a module holds every file.
func dispatchFile(file string) bool {
	rel, _ := tables.EnvoyRel(file)
	first, rest, _ := strings.Cut(rel, "/")
	second, _, nested := strings.Cut(rest, "/")
	return strings.HasPrefix(rel, "internal/dispatch/") || first == "dispatchwire" && rest != "" ||
		first == "cmd" && nested && strings.HasPrefix(second, "dispatch")
}

// baselineName writes an import as a baseline line does: a package of this Go module as its path
// under packages/envoy, any other as its import path.
func baselineName(modulePath, imp string) string {
	if rel, ok := strings.CutPrefix(imp, modulePath+"/"); ok {
		return rel
	}
	return imp
}

func difference(a, b map[string]bool) []string {
	var only []string
	for file := range a {
		if !b[file] {
			only = append(only, file)
		}
	}
	slices.Sort(only)
	return only
}

func compactSorted(list []string) []string {
	sorted := slices.Clone(list)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}
