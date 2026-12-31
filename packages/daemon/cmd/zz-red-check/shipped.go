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
// schema_version records it, and its version. Both are empty for SQL that is not a migration.
type migrationFile struct {
	Database string `json:",omitempty"`
	Version  int64  `json:",omitempty"`
}

// embeddedMigration is an embedded migration of the previous release, with the SHA-256 of its
// text, which the replay compares with a checksum its version table keeps. SQL is its text, which
// the replay applies to build the harness database.
type embeddedMigration struct {
	migrationFile
	Path   string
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
// packages of the module, and the files those packages embed. It reads each file whatever its
// build constraints say.
type shippedCode struct {
	files    map[string]string
	embedded []embeddedFile
	summary  shippedSummary
}

type embeddedFile struct {
	path      string
	text      string
	migration migrationFile
}

var goModule = regexp.MustCompile(`(?m)^module\s+"?([^"\s]+)"?`)

var goEmbed = regexp.MustCompile(`(?m)^//go:embed\s+(.+)$`)

type goPackage struct {
	dir     string
	name    string
	files   []string
	imports []string
	embeds  []string
}

// shippedSources finds the previous release's shipped code in its daemon source: the files of each
// package its package main packages reach through imports of the module named in its go.mod.
func shippedSources(sources map[string]string) (shippedCode, error) {
	root, module := "", ""
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if path.Base(name) != "go.mod" {
			continue
		}
		found := goModule.FindStringSubmatch(sources[name])
		if found == nil {
			continue
		}
		if dir := path.Dir(name); module == "" || len(dir) < len(root) {
			root, module = dir, found[1]
		}
	}
	if module == "" {
		return shippedCode{}, errors.New("found no go.mod that names a module in the previous daemon's source, so the check cannot tell which packages it ships")
	}
	within := func(name string) bool { return root == "." || strings.HasPrefix(name, root+"/") }
	packages := map[string]*goPackage{}
	byDir := map[string][]*goPackage{}
	fileset := token.NewFileSet()
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || !within(name) {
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
		if pkg := packages[key]; pkg.name == "main" {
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
			rest, inModule := strings.CutPrefix(imported, module)
			if !inModule || rest != "" && !strings.HasPrefix(rest, "/") {
				continue
			}
			found := byDir[path.Join(root, strings.TrimPrefix(rest, "/"))]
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
	code := shippedCode{files: map[string]string{}}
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
				code.embedded = append(code.embedded, embeddedFile{path: name, text: sources[name], migration: migrationOf(root, name)})
			}
		}
	}
	slices.SortFunc(code.embedded, func(a, b embeddedFile) int { return strings.Compare(a.path, b.path) })
	summary.Files, summary.Embedded = len(code.files), len(code.embedded)
	code.summary = summary
	return code, nil
}

// embedPatterns splits the patterns of a //go:embed directive, each bare or quoted.
func embedPatterns(text string) []string {
	var patterns []string
	for _, field := range strings.Fields(text) {
		if unquoted, err := strconv.Unquote(field); err == nil {
			field = unquoted
		}
		patterns = append(patterns, field)
	}
	return patterns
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
		return migrationFile{Database: migrations.database, Version: version}
	}
	return migrationFile{}
}

// use reads what the shipped code's Go SQL and embedded files write and which tables they name.
func (code shippedCode) use() (sqlUse, error) {
	reader := newSQLReader(false)
	if err := previousSQL(code.files, reader.read); err != nil {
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
		migrations = append(migrations, embeddedMigration{migrationFile: file.migration, Path: file.path, SHA256: hex.EncodeToString(sum[:]), SQL: file.text})
	}
	return migrations
}
