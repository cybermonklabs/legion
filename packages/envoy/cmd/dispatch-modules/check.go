package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// remedy is check's advice where the markers and write's patterns cover different packages, and
// check --exact's where a byte of a marker or of the sorted baseline differs from write's, where a
// marker that write writes is absent, and where a marker is one that write does not write.
var remedy = "run `go run ./cmd/dispatch-modules write` from packages/envoy and commit each file it wrote or removed (the markers of " +
	lintPackagesDir + " and " + baselineFile + ")"

// oldListFile is the list that the markers of lintPackagesDir replace, from the repository's root.
const oldListFile = tables.PackageDir + "/lint-packages.txt"

// runCheck is check and check --exact. check writes nothing: it compares what the committed
// markers and baseline decide with what write makes, holds the committed lint file's two sections
// empty and lint's fill of them to its refusals, prints each warning on stdout on a line that
// starts "warning:", and fails, naming each failure with its cause, where any is found. check
// --exact also compares the bytes of each marker and of the sorted baseline with write's, and fails
// on a marker that write does not write.
func runCheck(dir string, args []string, stdout io.Writer) error {
	exact := false
	switch {
	case len(args) == 1 && args[0] == "--exact":
		exact = true
	case len(args) > 0:
		return fmt.Errorf("%w: check takes no argument but --exact, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	_, err = checkRepository(repo, exact, stdout)
	return err
}

// checkRepository runs check, or check --exact, over the repository: each warning goes to stdout,
// and the error names each failure. It returns lint's input, nil where check cannot give one.
func checkRepository(repo repository, exact bool, stdout io.Writer) (*lintInput, error) {
	c := &checker{repo: repo, fsys: os.DirFS(repo.root)}
	input := c.run(exact)
	for _, warning := range c.warnings {
		fmt.Fprintln(stdout, "warning: "+warning)
	}
	if len(c.failures) == 0 {
		return input, nil
	}
	count := fmt.Sprintf("%d failures", len(c.failures))
	if len(c.failures) == 1 {
		count = "1 failure"
	}
	text := fmt.Sprintf("check found %s:\n%s", count, strings.Join(c.failures, "\n"))
	if c.differs {
		text += "\nthe remedy: " + remedy
	}
	return input, errors.New(text)
}

// checker holds what check found: each failure and each warning, in the order of its steps.
type checker struct {
	repo     repository
	fsys     fs.FS
	failures []string
	warnings []string
	// differs says that the markers and write's patterns cover different packages, or that check
	// --exact found a byte of a marker or of the baseline that differs from write's, or a marker
	// that is absent or that write does not write: running write is the remedy.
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

// run runs check's five steps, and with exact the comparison of bytes. It returns lint's input: the
// markers' patterns and the lint file filled from write's model, nil where a step could not read
// what it needs, where the fill fails, or where the notes have an order problem, which write
// refuses.
func (c *checker) run(exact bool) *lintInput {
	// 1. The notes: the reader's load error, then OrderProblems.
	set, err := tables.ReadModules(c.fsys)
	if err != nil {
		c.fail("read the module notes: %v", err)
		return nil
	}
	orderProblems := set.OrderProblems()
	for _, p := range orderProblems {
		c.fail("%s", p.Message)
	}
	for _, claim := range set.ClaimsOfNoFile() {
		c.warn("claim of no file", "%s.md claims %s, which names no file", claim.Note, claim.Path)
	}
	m, err := makeModel(c.repo, set)
	if err != nil {
		c.fail("%v", err)
		return nil
	}
	pol, err := newPolicy(set, c.fsys, c.repo.modulePath)
	if err != nil {
		c.fail("walk %s: %v", tables.EnvoyTree, err)
		return nil
	}
	committedList, err := tables.ReadLintPackages(c.fsys)
	if err != nil {
		c.fail("%v", err)
		return nil
	}
	if _, err := fs.Stat(c.fsys, oldListFile); err == nil {
		c.fail("%s: no program reads it, since each pattern is a marker of %s: git rm it and run write", oldListFile, lintPackagesDir)
	}

	// 2. The files, and their imports.
	files, imports := c.files(set, pol, committedList)
	written := c.decide(m.Rules, files)

	// 3. The lists, by the packages that the lint must load that each covers.
	c.lists(committedList, m.Patterns)

	// 4. The lint file, whose two sections lint fills in the copy it lints with.
	filled := c.lintSections(m)

	// 5. The baseline, against the refused imports.
	c.baseline(m, written, files, imports)

	if exact {
		c.bytes(m)
	}
	if filled == nil || len(orderProblems) > 0 {
		return nil
	}
	return &lintInput{patterns: committedList, config: filled}
}

// files gives the non-test Go files that check reads (sourceFiles, with the roots of the committed
// list's patterns) and the imports of each. A file that does not parse is a failure, and so is a
// file under internal/dispatch, cmd/dispatch* or dispatchwire that no module holds.
func (c *checker) files(set *tables.Set, pol *policy, patterns []string) ([]string, map[string][]string) {
	files, err := sourceFiles(set, c.fsys, patternRoots(patterns))
	if err != nil {
		c.fail("walk %s: %v", tables.EnvoyTree, err)
		return nil, nil
	}
	imports := map[string][]string{}
	for _, file := range files {
		found, err := fileImports(c.fsys, file)
		if err != nil {
			c.fail("%s: the Go file does not parse: %v", file, err)
		}
		imports[file] = found
		if !dispatchFile(file) {
			continue
		}
		if module, err := pol.fileModule(file); err != nil {
			c.fail("%s: %v", file, err)
		} else if module == "" {
			c.fail("%s: no module holds the file: no claim of a module note covers it", file)
		}
	}
	return files, imports
}

// lists compares the committed markers' patterns with write's list by the packages that the lint
// must load that each covers (tables.SameCoverage), and warns of each committed pattern that covers
// none of them.
func (c *checker) lists(committed, written []string) {
	differences, err := tables.SameCoverage(c.repo.root, committed, written)
	if err != nil {
		c.fail("%s: %v", lintPackagesDir, err)
		return
	}
	for _, difference := range differences {
		c.differs = true
		c.fail("%s: %s, the first list being the committed one and the second write's", lintPackagesDir, difference)
	}
	coverage, err := tables.CoverageOf(c.repo.root, committed)
	if err != nil {
		c.fail("%s: %v", lintPackagesDir, err)
		return
	}
	for _, pattern := range coverage {
		if !pattern.Lints {
			c.warn("pattern of no package", "%s holds %s, which covers no package that the lint must load", lintPackagesDir, pattern.Pattern)
		}
	}
}

// decide compiles write's rules and matches each to the files, as depguard's fileMatch does.
func (c *checker) decide(rules []rule, files []string) []*decided {
	var out []*decided
	for _, r := range rules {
		compiled, err := compileRule(r)
		if err != nil {
			c.fail("%s, %s: write's rule %s does not compile as depguard compiles it: %v", lintFile, rulesSection.name, r.Name, err)
			continue
		}
		d := &decided{rule: r, compiled: compiled, files: map[string]bool{}}
		for _, file := range files {
			if compiled.matchesFile("/" + file) {
				d.files[file] = true
			}
		}
		out = append(out, d)
	}
	return out
}

// lintSections holds the committed lint file to what lint needs: each of its two sections holds
// nothing but blank lines, since lint fills them in the copy it lints with, and that fill of the
// file with write's model succeeds (lintConfigOf), which fails on a marker line that is absent,
// repeated or out of order and on a fill that does not read back. It returns the fill, nil where
// it fails.
func (c *checker) lintSections(m *model) []byte {
	data, err := os.ReadFile(filepath.Join(c.repo.envoy, lintFile))
	if err != nil {
		c.fail("%v", err)
		return nil
	}
	texts, _ := sectionTexts(lintFile, data) // Its error is lintConfigOf's, which fails below.
	for _, s := range []section{rulesSection, exclusionsSection} {
		if strings.TrimSpace(texts[s.name]) != "" {
			c.fail("%s: %s holds a line, and `go run ./cmd/dispatch-modules lint` fills that section in the copy it lints with: commit the file with nothing between its markers", lintFile, s.name)
		}
	}
	filled, err := lintConfigOf(c.repo, m)
	if err != nil {
		c.fail("%v", err)
		return nil
	}
	return filled
}

// refusedPair is one refused import of a package: the importing package as its path under
// packages/envoy, the import path and the rule.
type refusedPair struct{ importer, imported, rule string }

// baseline compares the refused imports that write's rules make over the files of the second step
// with baseline.txt: a refused import with no line fails, and a line that no import needs is a
// warning, which names its rule where write makes no such rule.
func (c *checker) baseline(m *model, rules []*decided, files []string, imports map[string][]string) {
	refused := map[refusedPair][]string{}
	var order []refusedPair
	for _, file := range files {
		importer, _ := tables.EnvoyRel(path.Dir(file))
		for _, imp := range imports[file] {
			for _, d := range rules {
				if !d.files[file] || d.compiled.allows(imp) {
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
	lines := map[refusedPair]bool{}
	for _, line := range m.Baseline {
		lines[refusedPair{line.Importer, baselineImportPath(c.fsys, c.repo.modulePath, line.Imported), line.Rule}] = true
	}
	slices.SortFunc(order, func(a, b refusedPair) int {
		return strings.Compare(a.importer+" "+a.imported+" "+a.rule, b.importer+" "+b.imported+" "+b.rule)
	})
	for _, key := range order {
		if !lines[key] {
			c.fail("%s: no line holds %s %s %s: the rule %s refuses the import of %s in %s", baselineFile, key.importer,
				baselineName(c.repo.modulePath, key.imported), key.rule, key.rule, key.imported, strings.Join(refused[key], ", "))
		}
	}
	made := map[string]bool{}
	for _, r := range m.Rules {
		made[r.Name] = true
	}
	for _, line := range m.Baseline {
		if _, ok := refused[refusedPair{line.Importer, baselineImportPath(c.fsys, c.repo.modulePath, line.Imported), line.Rule}]; ok {
			continue
		}
		if made[line.Rule] {
			c.warn("unused baseline line", "%s: %s: no import needs it", baselineFile, line)
		} else {
			c.warn("unused baseline line", "%s: %s: write makes no rule %s", baselineFile, line, line.Rule)
		}
	}
}

// bytes is check --exact's comparison of the bytes of each marker and of the sorted baseline with
// write's, and its refusal of each marker that write does not write.
func (c *checker) bytes(m *model) {
	outputs, err := outputsOf(m)
	if err != nil {
		c.fail("%v", err)
		return
	}
	for _, out := range outputs {
		committed, err := os.ReadFile(filepath.Join(c.repo.envoy, filepath.FromSlash(out.name)))
		if errors.Is(err, os.ErrNotExist) && out.name != baselineFile {
			c.differs = true
			c.fail("%s, the marker of %s that write writes, is absent", out.name, bytes.TrimSpace(out.data))
			continue
		}
		if err != nil {
			c.fail("%v", err)
			continue
		}
		if bytes.Equal(committed, out.data) {
			continue
		}
		c.differs = true
		if out.name == baselineFile {
			c.fail("%s differs from its lines sorted, as write writes it", baselineFile)
		} else {
			c.fail("%s differs from the marker that write writes, which holds %s", out.name, bytes.TrimSpace(out.data))
		}
	}
	stale, err := staleMarkers(c.repo, outputs)
	if err != nil {
		c.fail("%v", err)
		return
	}
	for _, name := range stale {
		c.differs = true
		c.fail("%s is a marker that write does not write", name)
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
