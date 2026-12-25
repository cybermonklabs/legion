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

var remedy = "run `go run ./cmd/dispatch-modules write` from packages/envoy and commit each file it wrote or removed (the markers of " +
	lintPackagesDir + " and " + baselineFile + ")"

const checkCommand = "cd packages/envoy && go run ./cmd/dispatch-modules check"

const oldListFile = tables.PackageDir + "/lint-packages.txt"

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
	if c.refused {
		text += "\ncheck it again: " + checkCommand
	}
	return input, errors.New(text)
}

type checker struct {
	repo     repository
	fsys     fs.FS
	failures []string
	warnings []string
	differs  bool
	refused  bool
}

func (c *checker) fail(format string, args ...any) {
	c.failures = append(c.failures, fmt.Sprintf(format, args...))
}

func (c *checker) warn(class, format string, args ...any) {
	c.warnings = append(c.warnings, class+": "+fmt.Sprintf(format, args...))
}

type decided struct {
	rule     rule
	compiled compiledRule
	files    map[string]bool
}

func (c *checker) run(exact bool) *lintInput {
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

	files, imports := c.files(set, pol, committedList)
	written := c.decide(m.Rules, files)

	c.lists(committedList, m.Patterns)

	filled := c.lintSections(m)

	c.baseline(m, pol, written, files, imports)

	if exact {
		c.bytes(m)
	}
	if filled == nil || len(orderProblems) > 0 {
		return nil
	}
	return &lintInput{patterns: committedList, config: filled}
}

func (c *checker) files(set *tables.Set, pol *policy, patterns []string) ([]string, map[string][]fileImport) {
	files, err := sourceFiles(set, c.fsys, patternRoots(patterns))
	if err != nil {
		c.fail("walk %s: %v", tables.EnvoyTree, err)
		return nil, nil
	}
	imports := map[string][]fileImport{}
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

func (c *checker) lintSections(m *model) []byte {
	data, err := os.ReadFile(filepath.Join(c.repo.envoy, lintTemplateFile))
	if err != nil {
		c.fail("%v", err)
		return nil
	}
	texts, _ := sectionTexts(lintFile, data)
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

type refusedPair struct{ importer, imported, rule string }

func (c *checker) baseline(m *model, pol *policy, rules []*decided, files []string, imports map[string][]fileImport) {
	lines := map[refusedPair]bool{}
	for _, line := range m.Baseline {
		lines[refusedPair{line.Importer, baselineImportPath(c.fsys, c.repo.modulePath, line.Imported), line.Rule}] = true
	}
	refused := map[refusedPair]bool{}
	for _, file := range files {
		importer, _ := tables.EnvoyRel(path.Dir(file))
		for _, imp := range imports[file] {
			for _, d := range rules {
				if !d.files[file] || d.compiled.allows(imp.path) {
					continue
				}
				key := refusedPair{importer, imp.path, d.rule.Name}
				refused[key] = true
				if !lines[key] {
					c.refused = true
					c.fail("%s", c.refusal(pol, file, imp, importer, d.rule.Name))
				}
			}
		}
	}
	made := map[string]bool{}
	for _, r := range m.Rules {
		made[r.Name] = true
	}
	for _, line := range m.Baseline {
		if refused[refusedPair{line.Importer, baselineImportPath(c.fsys, c.repo.modulePath, line.Imported), line.Rule}] {
			continue
		}
		if made[line.Rule] {
			c.warn("unused baseline line", "%s: %s: no import needs it", baselineFile, line)
		} else {
			c.warn("unused baseline line", "%s: %s: write makes no rule %s", baselineFile, line, line.Rule)
		}
	}
}

func (c *checker) refusal(pol *policy, file string, imp fileImport, importer, rule string) string {
	module, _ := pol.fileModule(file)
	note := tables.ArchitectureDir + "/dispatch-" + module + ".md"
	why, fix := refusalReason(pol, rule, module, note, imp.path)
	line := strings.Join([]string{importer, baselineName(c.repo.modulePath, imp.path), rule, "<ISSUE-KEY>"}, " ")
	return fmt.Sprintf("%s:%d: the rule %s refuses the import of %s.\n"+
		"  The module %s holds the file (note %s): %s.\n"+
		"  To fix it, %s.\n"+
		"  Only an import that an issue will remove may stay, by the line %q in %s.",
		file, imp.line, rule, imp.path, module, note, why, fix, line, tables.EnvoyTree+"/"+baselineFile)
}

func refusalReason(pol *policy, rule, module, note, imp string) (why, fix string) {
	const remove = "remove the import, or move the code that needs it"
	switch {
	case strings.HasPrefix(rule, orderPrefix):
		held := ""
		if target, own := pol.packageDir(imp); own {
			held = pol.holder(target)
		}
		if held == "" {
			return module + " imports neither pgx nor net/http", remove + " out of " + module
		}
		edge := "dispatch-" + held
		why := fmt.Sprintf("its depends_on does not reach %s, which holds the imported package", edge)
		move := fmt.Sprintf("%s into %s", remove, edge)
		if pol.reachedByAnother(held, module) {
			move += " or into a module whose depends_on reaches it"
		}
		if problems := pol.set.EdgeProblems(module, held); len(problems) > 0 {
			messages := make([]string, 0, len(problems))
			for _, p := range problems {
				messages = append(messages, p.Message)
			}
			return fmt.Sprintf("%s, and the order of the notes refuses that edge: %s", why, strings.Join(messages, "; ")), move
		}
		return why, fmt.Sprintf("%s; or add %s to depends_on in %s", move, edge, note)
	case rule == libEnvoyRule:
		target, _ := pol.packageDir(imp)
		why := fmt.Sprintf("lib imports a package of Envoy only where a module holds it or a note in its depends_on claims it, and neither is true of %s", target)
		if claimer := pol.set.NoteClaiming(target); claimer != "" {
			return why, fmt.Sprintf("%s out of lib; or add %s to depends_on in %s, since that note claims %s", remove, claimer, note, target)
		}
		return why, fmt.Sprintf("%s out of lib, since no note claims %s by its own path", remove, target)
	case strings.HasPrefix(rule, contractPrefix):
		return "a contract package imports only the standard library but net/http, routing, model, the packages of lib and the wire families of its module's closure",
			remove + " out of the contract package"
	case strings.HasPrefix(rule, usecasePrefix):
		return "a use case imports neither pgx nor another use case", remove + " out of the use case"
	case rule == wireRule:
		return "a wire family imports only the standard library but net/http, and dispatchwire", remove + " out of the wire family"
	case rule == cipherRule:
		return "Dispatch imports only the published packages of Cipher, never internal/cipher or internal/ciphertoken",
			"import the published package of Cipher that serves it, or remove the import"
	default:
		return "only a test imports a package of test support",
			"move the import into a _test.go file, or move the code that needs it into a package of test support"
	}
}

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

type fileImport struct {
	path string
	line int
}

func fileImports(fsys fs.FS, file string) ([]fileImport, error) {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, data, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var imports []fileImport
	for _, spec := range parsed.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil || slices.ContainsFunc(imports, func(found fileImport) bool { return found.path == imp }) {
			continue
		}
		imports = append(imports, fileImport{imp, fset.Position(spec.Path.Pos()).Line})
	}
	return imports, nil
}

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

func dispatchFile(file string) bool {
	rel, _ := tables.EnvoyRel(file)
	first, rest, _ := strings.Cut(rel, "/")
	second, _, nested := strings.Cut(rest, "/")
	return strings.HasPrefix(rel, "internal/dispatch/") || first == "dispatchwire" && rest != "" ||
		first == "cmd" && nested && strings.HasPrefix(second, "dispatch")
}

func baselineName(modulePath, imp string) string {
	if rel, ok := strings.CutPrefix(imp, modulePath+"/"); ok {
		return rel
	}
	return imp
}
