//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The databases whose schema_version records the previous release's embedded migrations: the
// daemon store's, whose test template the candidate migrates, and the harness's, which the
// previous release's sessionlog migrations build.
const (
	storeDatabase   = "store"
	harnessDatabase = "harness"
)

// migrationPackages are the embedded migrations of the previous release, by their path under the
// module, each with the database whose schema_version records it.
var migrationPackages = []struct{ files, database string }{
	{"internal/store/migrations/*.up.sql", storeDatabase},
	{"internal/agentsession/sessionlog/migrations/*.up.sql", harnessDatabase},
}

// migrationFile names an embedded migration of the previous release: the database whose
// schema_version records it, its version, and its path, since two files can share a version. All
// are empty for SQL that is not a migration.
type migrationFile struct {
	Database string `json:",omitempty"`
	Version  int64  `json:",omitempty"`
	Path     string `json:",omitempty"`
}

// embeddedMigration is an embedded migration of the previous release, with the SHA-256 of its
// text, which the replay compares with a checksum its version table keeps. SQL is its text, which
// the replay applies to build the harness database.
type embeddedMigration struct {
	migrationFile
	SHA256 string
	SQL    string `json:"-"`
}

// shippedSummary is what the check read of the previous release's shipped code, for the replay's
// acceptance lines. Unknown names an import of the module that matches no package, which makes
// every package of the module count as shipped.
type shippedSummary struct {
	Mains    []string
	Packages int
	Files    int
	Embedded int
	Unknown  string `json:",omitempty"`
}

// shippedCode is the part of the previous release's source that its programs build: the non-test
// Go files of each package that a package main of the module imports, directly or through other
// packages of the module or of a module its go.mod maps to a local directory, and the files those
// packages embed. It reads each file whatever its build constraints say.
type shippedCode struct {
	files    map[string]string
	embedded []embeddedFile
	modules  goModules
	summary  shippedSummary
}

type embeddedFile struct {
	path      string
	text      string
	migration migrationFile
}

var goModule = regexp.MustCompile(`(?m)^module\s+"?([^"\s]+)"?`)

// goEmbed matches a //go:embed directive as go/build finds one: at the start of a line, after
// spaces or tabs, as in a var block.
var goEmbed = regexp.MustCompile(`(?m)^[ \t]*//go:embed[ \t]+(.+)$`)

type goPackage struct {
	dir     string
	name    string
	files   []string
	imports []string
	embeds  []string
}

// goModules are the modules of the previous release's source: the one its outermost go.mod names,
// in root, and each its go.mod maps to a local directory with a replace directive. Dirs has the
// directory of each, by its module path.
type goModules struct {
	root, path string
	dirs       map[string]string
}

// readGoModules reads the modules of the source. The main module is the one whose directory, or a
// directory its go.mod maps a module to, holds every other go.mod that names a module: a module
// beside it, as packages/envoy is beside packages/daemon, is in the source only because the main
// module's go.mod maps it.
func readGoModules(sources map[string]string) (goModules, bool) {
	named := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if path.Base(name) != "go.mod" {
			continue
		}
		if found := goModule.FindStringSubmatch(sources[name]); found != nil {
			named[path.Dir(name)] = found[1]
		}
	}
	for _, root := range slices.Sorted(maps.Keys(named)) {
		modules := goModules{root: root, path: named[root], dirs: map[string]string{named[root]: root}}
		for _, replace := range localReplaces(sources[path.Join(root, "go.mod")]) {
			dir := replace[1]
			if !strings.HasPrefix(dir, "/") {
				dir = path.Join(root, dir)
			}
			modules.dirs[replace[0]] = dir
		}
		holdsAll := true
		for dir := range named {
			holdsAll = holdsAll && modules.holds(path.Join(dir, "go.mod"))
		}
		if holdsAll {
			return modules, true
		}
	}
	return goModules{}, false
}

// localReplaces lists the replace directives of a go.mod that map a module to a local directory,
// one written as a path that starts with ./, ../ or /, each as the module path and the directory.
func localReplaces(gomod string) [][2]string {
	var found [][2]string
	block := false
	for line := range strings.SplitSeq(gomod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
			continue
		case block && fields[0] == ")":
			block = false
			continue
		case !block && len(fields) == 2 && fields[0] == "replace" && fields[1] == "(":
			block = true
			continue
		case !block && fields[0] == "replace":
			fields = fields[1:]
		case !block:
			continue
		}
		arrow := slices.Index(fields, "=>")
		if arrow < 1 || len(fields) != arrow+2 {
			continue
		}
		module, dir := unquoteModulePath(fields[0]), unquoteModulePath(fields[arrow+1])
		if dir == "." || dir == ".." || strings.HasPrefix(dir, "./") || strings.HasPrefix(dir, "../") || strings.HasPrefix(dir, "/") {
			found = append(found, [2]string{module, dir})
		}
	}
	return found
}

func unquoteModulePath(field string) string {
	if unquoted, err := strconv.Unquote(field); err == nil {
		return unquoted
	}
	return field
}

// dirOf is the directory of the package an import path names, when a module of the source holds
// it: the module with the longest path the import path is in.
func (modules goModules) dirOf(importPath string) (string, bool) {
	best, found := "", false
	for module := range modules.dirs {
		if (importPath == module || strings.HasPrefix(importPath, module+"/")) && (!found || len(module) > len(best)) {
			best, found = module, true
		}
	}
	if !found {
		return "", false
	}
	return path.Join(modules.dirs[best], strings.TrimPrefix(strings.TrimPrefix(importPath, best), "/")), true
}

// holds says whether name is in the directory of one of the modules. A source rooted at . holds no
// name outside it, which starts with ../.
func (modules goModules) holds(name string) bool {
	for _, dir := range modules.dirs {
		if dir == "." && name != ".." && !strings.HasPrefix(name, "../") || strings.HasPrefix(name, dir+"/") {
			return true
		}
	}
	return false
}

// shippedSources finds the previous release's shipped code in its daemon source: the files of each
// package its package main packages reach through imports of the module named in its go.mod, and
// of each module that go.mod maps to a local directory, which can import the first one's packages.
func shippedSources(sources map[string]string) (shippedCode, error) {
	modules, ok := readGoModules(sources)
	if !ok {
		return shippedCode{}, errors.New("found no go.mod that names a module in the previous daemon's source, so the check cannot tell which packages it ships")
	}
	// A package main is the main module's when no go.mod below the module's own holds it.
	var moduleRoots []string
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if path.Base(name) == "go.mod" {
			moduleRoots = append(moduleRoots, path.Dir(name))
		}
	}
	mainModule := func(dir string) bool {
		owner := ""
		for _, root := range moduleRoots {
			if (root == "." || dir == root || strings.HasPrefix(dir, root+"/")) && len(root) >= len(owner) {
				owner = root
			}
		}
		return owner == modules.root
	}
	packages := map[string]*goPackage{}
	byDir := map[string][]*goPackage{}
	fileset := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || !modules.holds(name) {
			continue
		}
		file, err := parser.ParseFile(fileset, name, sources[name], parser.ImportsOnly)
		if err != nil {
			return shippedCode{}, fmt.Errorf("parse previous daemon source: %w", err)
		}
		dir := path.Dir(name)
		key := dir + "\x00" + file.Name.Name
		pkg := packages[key]
		if pkg == nil {
			pkg = &goPackage{dir: dir, name: file.Name.Name}
			packages[key] = pkg
			byDir[dir] = append(byDir[dir], pkg)
		}
		pkg.files = append(pkg.files, name)
		for _, spec := range file.Imports {
			if imported, err := strconv.Unquote(spec.Path.Value); err == nil {
				pkg.imports = append(pkg.imports, imported)
			}
		}
		for _, directive := range goEmbed.FindAllStringSubmatch(sources[name], -1) {
			pkg.embeds = append(pkg.embeds, embedPatterns(directive[1])...)
		}
	}
	reached := map[*goPackage]bool{}
	var queue []*goPackage
	var summary shippedSummary
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		if pkg := packages[key]; pkg.name == "main" && mainModule(pkg.dir) {
			reached[pkg] = true
			queue = append(queue, pkg)
			summary.Mains = append(summary.Mains, pkg.dir)
		}
	}
	if len(queue) == 0 {
		return shippedCode{}, errors.New("found no package main in the previous daemon's source, so the check cannot tell which packages it ships")
	}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		for _, imported := range pkg.imports {
			dir, inModule := modules.dirOf(imported)
			if !inModule {
				continue
			}
			found := byDir[dir]
			if len(found) == 0 && summary.Unknown == "" {
				summary.Unknown = fmt.Sprintf("%s, which %s imports,", imported, pkg.files[0])
			}
			for _, next := range found {
				if !reached[next] {
					reached[next] = true
					queue = append(queue, next)
				}
			}
		}
	}
	if summary.Unknown != "" {
		for _, pkg := range packages {
			reached[pkg] = true
		}
	}
	code := shippedCode{files: map[string]string{}, modules: modules}
	seen := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[key]
		if !reached[pkg] {
			continue
		}
		summary.Packages++
		for _, name := range pkg.files {
			code.files[name] = sources[name]
		}
		for _, pattern := range pkg.embeds {
			for _, name := range embeddedBy(sources, pkg.dir, pattern) {
				if seen[name] {
					continue
				}
				seen[name] = true
				code.embedded = append(code.embedded, embeddedFile{path: name, text: sources[name], migration: migrationOf(modules.root, name)})
			}
		}
	}
	slices.SortFunc(code.embedded, func(a, b embeddedFile) int { return strings.Compare(a.path, b.path) })
	summary.Files, summary.Embedded = len(code.files), len(code.embedded)
	code.summary = summary
	return code, nil
}

// embedPatterns splits the patterns of a //go:embed directive as go/build does: separated by
// spaces, each bare or a Go string in double quotes or backquotes, which can hold spaces. A
// directive go/build cannot read gives none, since no build embeds it.
func embedPatterns(text string) []string {
	var patterns []string
	for {
		text = strings.TrimLeftFunc(text, unicode.IsSpace)
		if text == "" {
			return patterns
		}
		var pattern string
		switch text[0] {
		case '`':
			end := strings.IndexByte(text[1:], '`')
			if end < 0 {
				return nil
			}
			pattern, text = text[1:1+end], text[2+end:]
		case '"':
			end := 1
			for ; end < len(text) && text[end] != '"'; end++ {
				if text[end] == '\\' {
					end++
				}
			}
			if end >= len(text) {
				return nil
			}
			unquoted, err := strconv.Unquote(text[:end+1])
			if err != nil {
				return nil
			}
			pattern, text = unquoted, text[end+1:]
		default:
			end := strings.IndexFunc(text, unicode.IsSpace)
			if end < 0 {
				end = len(text)
			}
			pattern, text = text[:end], text[end:]
		}
		if next, _ := utf8.DecodeRuneInString(text); text != "" && !unicode.IsSpace(next) {
			return nil
		}
		patterns = append(patterns, pattern)
	}
}

// embeddedBy lists the files a //go:embed pattern of the package in dir embeds: those it matches,
// and those below a directory it matches, except hidden ones unless the pattern starts with all:.
func embeddedBy(sources map[string]string, dir, pattern string) []string {
	pattern, all := strings.CutPrefix(pattern, "all:")
	var matched []string
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		rel := name
		if dir != "." {
			var below bool
			if rel, below = strings.CutPrefix(name, dir+"/"); !below {
				continue
			}
		}
		if ok, _ := path.Match(pattern, rel); ok {
			matched = append(matched, name)
			continue
		}
		for parent := path.Dir(rel); parent != "."; parent = path.Dir(parent) {
			if ok, _ := path.Match(pattern, parent); ok {
				hidden := slices.ContainsFunc(strings.Split(strings.TrimPrefix(rel, parent+"/"), "/"), func(part string) bool {
					return strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_")
				})
				if all || !hidden {
					matched = append(matched, name)
				}
				break
			}
		}
	}
	return matched
}

// migrationOf names the embedded file as a migration of the previous release when one of its
// migration packages embeds it under a <version>_<name>.up.sql name.
func migrationOf(root, name string) migrationFile {
	rel := name
	if root != "." {
		rel = strings.TrimPrefix(name, root+"/")
	}
	for _, migrations := range migrationPackages {
		if ok, _ := path.Match(migrations.files, rel); !ok {
			continue
		}
		base := path.Base(rel)
		number, _, found := strings.Cut(base, "_")
		version, err := strconv.ParseInt(number, 10, 64)
		if !found || err != nil || version <= 0 {
			return migrationFile{}
		}
		return migrationFile{Database: migrations.database, Version: version, Path: name}
	}
	return migrationFile{}
}

// use reads what the shipped code's Go SQL and embedded files write and which tables they name.
func (code shippedCode) use() (sqlUse, error) {
	reader := newSQLReader(false)
	if err := previousSQL(code.files, code.modules, reader.read, reader.unknown); err != nil {
		return sqlUse{}, err
	}
	for _, file := range code.embedded {
		reader.migration = file.migration
		for _, statement := range sqlStatements(file.text) {
			reader.read(statement, file.path)
		}
	}
	reader.migration = migrationFile{}
	return reader.use, nil
}

// migrations lists the shipped code's embedded migrations.
func (code shippedCode) migrations() []embeddedMigration {
	var migrations []embeddedMigration
	for _, file := range code.embedded {
		if file.migration.Database == "" {
			continue
		}
		sum := sha256.Sum256([]byte(file.text))
		migrations = append(migrations, embeddedMigration{migrationFile: file.migration, SHA256: hex.EncodeToString(sum[:]), SQL: file.text})
	}
	return migrations
}
