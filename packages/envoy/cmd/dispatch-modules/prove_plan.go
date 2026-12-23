package main

import (
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const (
	scratchRoot       = tables.EnvoyTree + "/internal/dispatch/zzprove"
	scratchNotePrefix = "zzprove-"
	targetFile        = "zzprove.go"
	fileOnlyModule    = "zzfileonly"
)

func scratchDir(m string) string { return scratchRoot + "/" + m + "p" }

// internalTo is the directory whose tree alone may import the package in dir, where an internal
// element of dir's path keeps every package under scratchRoot from importing it (Go's internal
// rule: a path holding .../a/internal/... is importable only from a's tree), and ok is true. The
// bar is judged from scratchRoot alone, so a package it bars is no target of any row, wherever the
// row's file sits.
func internalTo(dir string) (parent string, ok bool) {
	elems := strings.Split(dir, "/")
	for i := len(elems) - 1; i > 0; i-- {
		if elems[i] != "internal" {
			continue
		}
		parent = strings.Join(elems[:i], "/")
		if !under(scratchRoot, parent) {
			return parent, true
		}
	}
	return "", false
}

type proofPlanner struct {
	repo       repository
	fsys       fs.FS
	set        *tables.Set
	modules    []string
	claims     []tables.ModuleClaim
	dirClaims  map[string]string
	closures   map[string][]string
	pkgs       map[string]tables.Package
	targets    map[string]string
	targetDirs []string
	notTargets map[string]string
	includes   map[string]bool
	runs       [2]*proofRun
	leftOut    []leftOut
	problems   []string
}

func newProofPlanner(repo repository) (*proofPlanner, error) {
	fsys := os.DirFS(repo.root)
	set, err := tables.ReadModules(fsys)
	if err != nil {
		return nil, fmt.Errorf("read the module notes: %w", err)
	}
	pkgs, err := set.TreePackages()
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", tables.EnvoyTree, err)
	}
	pl := &proofPlanner{repo: repo, fsys: fsys, set: set, claims: set.ModuleClaims(), closures: map[string][]string{},
		pkgs: map[string]tables.Package{}, targets: map[string]string{}, notTargets: map[string]string{}, includes: map[string]bool{}}
	pl.dirClaims = directoryClaims(pl.claims)
	for _, m := range set.Modules {
		pl.modules = append(pl.modules, m.ID)
	}
	for _, pkg := range pkgs {
		pl.pkgs[pkg.Dir] = pkg
		name, ok := pl.packageName(pkg)
		parent, internal := internalTo(pkg.Dir)
		switch {
		case !ok:
			pl.notTargets[pkg.Dir] = "holds test files only, and Go imports no such directory"
		case name == "main":
			pl.notTargets[pkg.Dir] = "is a main package, and Go imports no command"
		case internal:
			pl.notTargets[pkg.Dir] = "is internal to " + parent + ", and Go imports it from no package outside that tree"
		default:
			pl.targets[pkg.Dir] = name
		}
	}
	pl.targetDirs = slices.Sorted(maps.Keys(pl.targets))
	for _, dir := range slices.Sorted(maps.Keys(pl.notTargets)) {
		if pl.holder(dir) != "" {
			pl.leftOut = append(pl.leftOut, leftOut{dir, pl.notTargets[dir]})
		}
	}
	for i := range pl.runs {
		pl.runs[i] = &proofRun{Number: i + 1, Writes: map[string]*proofWrite{}, Notes: map[string]string{}}
	}
	return pl, nil
}

func (pl *proofPlanner) plan() {
	for _, run := range pl.runs {
		for _, m := range pl.modules {
			pl.scratchNote(run.Number, m)
		}
	}
	pl.pairs()
	pl.nests()
	pl.below()
	pl.starts()
	pl.planNamed()
	pl.fileClaims()
	pl.baseline()
	for _, run := range pl.runs {
		for _, m := range pl.modules {
			pl.target(run.Number, scratchDir(m))
		}
	}
	pl.fixtureTargets()
}

func (pl *proofPlanner) pairs() {
	for _, a := range pl.modules {
		for _, b := range pl.modules {
			if a != b {
				pl.row(1, kindPair, "pair "+a+" to "+b, pl.fixture(a, "zzpairs"), []string{pl.importPath(scratchDir(b))}, nil)
			}
		}
	}
}

func (pl *proofPlanner) scratchNote(run int, m string, more ...string) {
	name := scratchNotePrefix + m + ".md"
	claims := append([]string{scratchDir(m)}, more...)
	if text, ok := pl.runs[run-1].Notes[name]; ok {
		claims = append(noteClaims(text), more...)
	}
	pl.runs[run-1].Notes[name] = proofNote("dispatch-"+m, nil, claims)
}

func proofNote(parent string, dependsOn, claims []string) string {
	text := "---\ntitle: A scratch note of dispatch-modules prove\nparent: " + parent + "\n"
	if len(dependsOn) > 0 {
		text += "depends_on: [" + strings.Join(dependsOn, ", ") + "]\n"
	}
	text += "paths:\n"
	for _, c := range claims {
		text += "  - '" + strings.ReplaceAll(c, "'", "''") + "'\n"
	}
	return text + "---\nThe proof's scratch claims.\n"
}

func noteClaims(text string) []string {
	var claims []string
	for line := range strings.Lines(text) {
		if c, ok := strings.CutPrefix(strings.TrimSpace(line), "- '"); ok {
			claims = append(claims, strings.ReplaceAll(strings.TrimSuffix(c, "'"), "''", "'"))
		}
	}
	return claims
}

func (pl *proofPlanner) row(run int, kind, name, file string, imports []string, want map[string][]string) *proofRow {
	r := &proofRow{Run: run, Kind: kind, Name: name, File: file, Imports: imports, Want: want}
	r.GOOS, r.GOARCH = tables.FileContext(path.Base(file))
	pl.write(run, file).add(r)
	pl.runs[run-1].Rows = append(pl.runs[run-1].Rows, r)
	return r
}

func (pl *proofPlanner) write(run int, file string) *proofWrite {
	writes := pl.runs[run-1].Writes
	if w, ok := writes[file]; ok {
		return w
	}
	w := &proofWrite{File: file, Package: pl.packageFor(run, file)}
	writes[file] = w
	return w
}

func (pl *proofPlanner) target(run int, dir string) {
	if _, ok := pl.targets[dir]; ok || pl.writesIn(run, dir) {
		return
	}
	pl.write(run, dir+"/"+targetFile)
}

func (pl *proofPlanner) writesIn(run int, dir string) bool {
	for file := range pl.runs[run-1].Writes {
		if path.Dir(file) == dir {
			return true
		}
	}
	return false
}

func (pl *proofPlanner) packageFor(run int, file string) string {
	if name, err := pl.clause(file); err == nil {
		return name
	}
	dir := path.Dir(file)
	for _, w := range pl.runs[run-1].Writes {
		if path.Dir(w.File) == dir {
			return w.Package
		}
	}
	if name, ok := pl.targets[dir]; ok {
		return name
	}
	if pkg, ok := pl.pkgs[dir]; ok {
		if name, ok := pl.packageName(pkg); ok {
			return name
		}
	}
	return identifier(path.Base(dir))
}

func (pl *proofPlanner) fixture(m, group string) string {
	return scratchDir(m) + "/" + group + "/" + group + ".go"
}

func (pl *proofPlanner) importPath(dir string) string {
	return envoyImportPath(pl.repo.modulePath, dir)
}

func (pl *proofPlanner) holder(dir string) string { return packageHolder(pl.set, pl.dirClaims, dir) }

func (pl *proofPlanner) closure(m string) []string {
	closure, ok := pl.closures[m]
	if !ok {
		closure = pl.set.Closure(m)
		pl.closures[m] = closure
	}
	return closure
}

func (pl *proofPlanner) reaches(m, n string) bool { return m == n || slices.Contains(pl.closure(m), n) }

func (pl *proofPlanner) problem(format string, args ...any) {
	pl.problems = append(pl.problems, fmt.Sprintf(format, args...))
}

func (pl *proofPlanner) packageName(pkg tables.Package) (string, bool) {
	first := ""
	for _, name := range pkg.Files {
		if !tables.IsNonTestGo(name) {
			continue
		}
		clause, err := pl.clause(pkg.Dir + "/" + name)
		if err != nil {
			continue
		}
		if first == "" {
			first = clause
		}
		if ok, err := build.Default.MatchFile(filepath.Join(pl.repo.root, filepath.FromSlash(pkg.Dir)), name); err == nil && ok {
			return clause, true
		}
	}
	return first, first != ""
}

func (pl *proofPlanner) clause(file string) (string, error) {
	return packageClause(pl.fsys, file)
}

func packageClause(fsys fs.FS, file string) (string, error) {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return "", err
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, data, parser.PackageClauseOnly)
	if err != nil {
		return "", err
	}
	return parsed.Name.Name, nil
}

func identifier(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	id := b.String()
	if id == "" || unicode.IsDigit(rune(id[0])) {
		id = "p" + id
	}
	if token.IsKeyword(id) {
		id += "_"
	}
	return id
}
