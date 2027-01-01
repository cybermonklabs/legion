//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
// acceptance lines. Mains are the package main packages that count: those the release's image
// builds compile, or every one when Images says why the check cannot read which those are.
// Unknown names an import of the module that matches no package, which makes every package of the
// module count as shipped.
type shippedSummary struct {
	Mains    []string
	Images   string `json:",omitempty"`
	Packages int
	Files    int
	Embedded int
	Unknown  string `json:",omitempty"`
}

// shippedCode is the part of the previous release's source that its programs build: the non-test
// Go files of each package that a package main of the module its images compile imports, directly
// or through other packages of the module or of a module its go.mod maps to a local directory, and
// the files those packages embed. It reads each file whatever its build constraints say.
// Conforming lists each place of the source that can turn standard_conforming_strings off.
type shippedCode struct {
	files      map[string]string
	embedded   []embeddedFile
	modules    goModules
	summary    shippedSummary
	conforming []string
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
// directory of each, by its module path, and requires the version of each module the main
// module's go.mod requires, as its replace directives make it.
type goModules struct {
	root, path string
	dirs       map[string]string
	requires   map[string]string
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
		modules := goModules{root: root, path: named[root], dirs: map[string]string{named[root]: root}, requires: goRequires(sources[path.Join(root, "go.mod")])}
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

// goRequires reads the version of each module a go.mod requires. A module a replace directive maps
// to another module or version has that one's, and one it maps to a directory has none the check
// can name.
func goRequires(gomod string) map[string]string {
	requires := map[string]string{}
	var replaced [][]string
	block := ""
	for line := range strings.SplitSeq(gomod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		kind := block
		switch {
		case len(fields) == 0:
			continue
		case block != "":
			if fields[0] == ")" {
				block = ""
				continue
			}
		case (fields[0] == "require" || fields[0] == "replace") && len(fields) == 2 && fields[1] == "(":
			block = fields[0]
			continue
		case fields[0] == "require" || fields[0] == "replace":
			kind, fields = fields[0], fields[1:]
		default:
			continue
		}
		switch {
		case kind == "require" && len(fields) >= 2:
			requires[unquoteModulePath(fields[0])] = fields[1]
		case kind == "replace":
			replaced = append(replaced, fields)
		}
	}
	for _, fields := range replaced {
		arrow := slices.Index(fields, "=>")
		if arrow < 1 || arrow+1 >= len(fields) {
			continue
		}
		module, target := unquoteModulePath(fields[0]), unquoteModulePath(fields[arrow+1])
		switch {
		case arrow+2 < len(fields) && target == module:
			requires[module] = fields[arrow+2]
		case arrow+2 < len(fields):
			requires[module] = "=> " + target + " " + fields[arrow+2]
		default:
			requires[module] = "=> " + target
		}
	}
	return requires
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

// holds says whether name is in the directory of one of the modules.
func (modules goModules) holds(name string) bool {
	for _, dir := range modules.dirs {
		if dir == "." || strings.HasPrefix(name, dir+"/") {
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
	images, why := imageMains(sources, modules)
	for _, dir := range slices.Sorted(maps.Keys(images)) {
		if why == "" && !slices.ContainsFunc(byDir[dir], func(pkg *goPackage) bool { return pkg.name == "main" && mainModule(pkg.dir) }) {
			why = fmt.Sprintf("%s, which an image build compiles, is no package main of the module", dir)
		}
	}
	summary.Images = why
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		if pkg := packages[key]; pkg.name == "main" && mainModule(pkg.dir) && (why != "" || images[pkg.dir]) {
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
	code := shippedCode{files: map[string]string{}, modules: modules, conforming: conformingPlaces(sources)}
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

// imageMains lists the directories of the main module's package main packages that the release's
// image builds compile: each go build or go install a RUN line of a Dockerfile of the source runs,
// in the directory its WORKDIR, cd or -C gives, which a COPY line of the source fills. It says why
// when it cannot read that set: a build of a package it cannot name or place, or no build of the
// module at all.
func imageMains(sources map[string]string, modules goModules) (map[string]bool, string) {
	mains := map[string]bool{}
	var files []string
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		base := path.Base(name)
		if base == "Dockerfile" || strings.HasSuffix(base, ".Dockerfile") || (strings.HasPrefix(base, "Dockerfile.") && !strings.HasSuffix(base, ".dockerignore")) {
			files = append(files, name)
		}
	}
	for _, name := range files {
		if why := dockerMains(name, sources[name], sources, modules, mains); why != "" {
			return nil, why
		}
	}
	switch {
	case len(files) == 0:
		return nil, "the source has no Dockerfile"
	case len(mains) == 0:
		return nil, fmt.Sprintf("none of the %d Dockerfiles of the source builds a package of %s", len(files), modules.path)
	}
	return mains, ""
}

// dockerInstructions are the instructions of a Dockerfile; a line that starts with none of them
// and runs a go build is one the check cannot read.
var dockerInstructions = map[string]bool{
	"FROM": true, "RUN": true, "CMD": true, "LABEL": true, "MAINTAINER": true, "EXPOSE": true, "ENV": true, "ADD": true,
	"COPY": true, "ENTRYPOINT": true, "VOLUME": true, "USER": true, "WORKDIR": true, "ARG": true, "ONBUILD": true,
	"STOPSIGNAL": true, "HEALTHCHECK": true, "SHELL": true,
}

// goBuild matches a go build or go install a line can run.
var goBuild = regexp.MustCompile(`\bgo\s+(-C\s+\S+\s+)?(build|install)\b`)

// dockerCopy is a directory of the build context that a COPY or ADD line puts at a path of the image.
type dockerCopy struct{ dest, src string }

// dockerStage is what a stage of a Dockerfile holds for a later go build: its working directory,
// the directories of the build context its COPY lines and those of its base stages put in it, the
// patterns of the copies a glob names, and whether it holds files the check cannot place: a COPY
// or ADD from an image, from a stage a parameter names or from a stage that can hold the main
// module's source, a COPY of the JSON form, an ADD of anything but a directory of the source,
// which can be an archive it unpacks or a URL, or a base a parameter names.
type dockerStage struct {
	workdir string
	copies  []dockerCopy
	globs   []string
	foreign bool
}

// dockerStages are the stages of a Dockerfile so far, by their names in lower case, as Docker
// reads a stage name.
type dockerStages map[string]dockerStage

// holdsFrom says whether the files a --from of a COPY, ADD or mount names can hold the main
// module's source: those of an image, or of a stage a parameter names, can; those of a stage of
// the Dockerfile can where that stage can.
func (modules goModules) holdsFrom(stages dockerStages, from string) bool {
	stage, known := stages[strings.ToLower(from)]
	return !known || modules.stageHolds(stage)
}

// holdsModule says whether a directory of the build context holds the main module's source, is in
// it, or is a path the check cannot read.
func (modules goModules) holdsModule(src string) bool {
	return modules.root == "." || src == "." || src == modules.root || strings.HasPrefix(src, modules.root+"/") ||
		strings.HasPrefix(modules.root, src+"/") || strings.ContainsAny(src, "$`")
}

// stageHolds says whether a stage can hold the main module's source: a copy of a directory that
// holds it, a glob whose start can name one, or files the check cannot place.
func (modules goModules) stageHolds(stage dockerStage) bool {
	if stage.foreign || slices.ContainsFunc(stage.copies, func(c dockerCopy) bool { return modules.holdsModule(c.src) }) {
		return true
	}
	return slices.ContainsFunc(stage.globs, func(glob string) bool {
		start := glob[:strings.IndexAny(glob, "*?[")]
		return modules.root == "." || strings.HasPrefix(modules.root, start) || strings.HasPrefix(start, modules.root+"/")
	})
}

// mountsModule says whether a --mount flag of a RUN line can put the main module's source in the
// build: a bind mount of a directory that holds it or of the whole context, or a bind or cache
// mount from another stage or an image that can hold it.
func (modules goModules) mountsModule(flags []string, stages dockerStages) bool {
	for _, flag := range flags {
		spec, ok := strings.CutPrefix(flag, "--mount=")
		if !ok {
			continue
		}
		kind, source, from := "bind", ".", ""
		for field := range strings.SplitSeq(spec, ",") {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "type":
				kind = value
			case "source", "src":
				source = path.Clean(value)
			case "from":
				from = value
			}
		}
		switch {
		case from != "":
			if (kind == "bind" || kind == "cache") && modules.holdsFrom(stages, from) {
				return true
			}
		case kind == "bind" && modules.holdsModule(source):
			return true
		}
	}
	return false
}

// flagValue gives the value of a flag of a Dockerfile line, such as --from=.
func flagValue(flags []string, name string) (string, bool) {
	for _, flag := range flags {
		if value, ok := strings.CutPrefix(flag, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

// dockerHeredoc matches the start of a here-document on a RUN or COPY line, with its delimiter.
var dockerHeredoc = regexp.MustCompile(`<<-?\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)

// dockerMains adds to mains each package main of the main module a Dockerfile's builds compile.
func dockerMains(name, text string, sources map[string]string, modules goModules, mains map[string]bool) string {
	stages := dockerStages{}
	current, stage := dockerStage{workdir: "/"}, ""
	var pending []string
	start, heredoc := 0, ""
	for i, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(raw)
		if heredoc != "" {
			if trimmed == heredoc {
				heredoc = ""
			} else if goBuild.MatchString(raw) {
				return fmt.Sprintf("%s:%d runs a go build in a here-document the check does not read", name, i+1)
			}
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if len(pending) == 0 {
			start = i + 1
		}
		if strings.HasSuffix(trimmed, `\`) {
			pending = append(pending, strings.TrimSuffix(trimmed, `\`))
			continue
		}
		line := strings.Join(append(pending, trimmed), " ")
		pending = nil
		at := fmt.Sprintf("%s:%d", name, start)
		fields := strings.Fields(line)
		instruction := strings.ToUpper(fields[0])
		if !dockerInstructions[instruction] {
			if goBuild.MatchString(line) {
				return fmt.Sprintf("%s runs a go build outside a RUN line the check reads", at)
			}
			continue
		}
		if match := dockerHeredoc.FindStringSubmatch(line); match != nil && (instruction == "RUN" || instruction == "COPY" || instruction == "ADD") {
			heredoc = match[1]
			if instruction == "RUN" && goBuild.MatchString(line[strings.Index(line, match[0]):]) {
				return fmt.Sprintf("%s runs a go build in a here-document the check does not read", at)
			}
			line = line[:strings.Index(line, match[0])]
			fields = strings.Fields(line)
		}
		args := fields[1:]
		var flags []string
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			flags, args = append(flags, args[0]), args[1:]
		}
		switch instruction {
		case "FROM":
			if len(args) == 0 {
				continue
			}
			current, stage = dockerStage{workdir: "/"}, ""
			if base, ok := stages[strings.ToLower(args[0])]; ok {
				current = dockerStage{workdir: base.workdir, copies: slices.Clone(base.copies), globs: slices.Clone(base.globs), foreign: base.foreign}
			} else if strings.ContainsAny(args[0], "$`") {
				current.foreign = true // a parameter can name a stage that holds the module's source
			}
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				stage = strings.ToLower(args[2])
			}
		case "WORKDIR":
			if len(args) > 0 {
				current.workdir = imagePath(current.workdir, args[0])
			}
		case "COPY", "ADD":
			if from, ok := flagValue(flags, "--from"); ok {
				current.foreign = current.foreign || modules.holdsFrom(stages, from)
				break
			}
			if len(args) < 2 || strings.HasPrefix(args[0], "[") {
				current.foreign = current.foreign || len(args) > 0
				break
			}
			dest := imagePath(current.workdir, args[len(args)-1])
			for _, src := range args[:len(args)-1] {
				src = path.Clean(src)
				_, file := sources[src]
				switch {
				case instruction == "ADD" && !sourceDir(sources, src):
					current.foreign = true // a file, which can be an archive it unpacks, a URL, or a path the source does not hold
				case strings.ContainsAny(src, "*?["):
					current.globs = append(current.globs, src)
				case !file: // a file holds no package
					current.copies = append(current.copies, dockerCopy{dest: dest, src: src})
				}
			}
		case "RUN":
			script := strings.Join(args, " ")
			commands := shellCommands(script)
			// The JSON form runs its words with no shell.
			var words []string
			if strings.HasPrefix(script, "[") && json.Unmarshal([]byte(script), &words) == nil && len(words) > 0 {
				commands = [][]shellWord{nil}
				for _, text := range words {
					commands[0] = append(commands[0], shellWord{text: text})
				}
			}
			holds := modules.stageHolds(current) || modules.mountsModule(flags, stages)
			if why := runMains(at, commands, current, holds, modules, mains); why != "" {
				return why
			}
		default:
			if goBuild.MatchString(line) {
				return fmt.Sprintf("%s runs a go build outside a RUN line the check reads", at)
			}
		}
		stages[stage] = current
	}
	return ""
}

func imagePath(base, p string) string {
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	return path.Join(base, p)
}

// goValueFlags are the flags of go build and go install that take the next word as their value.
var goValueFlags = map[string]bool{
	"o": true, "tags": true, "ldflags": true, "gcflags": true, "asmflags": true, "gccgoflags": true, "mod": true,
	"modfile": true, "p": true, "pkgdir": true, "toolexec": true, "overlay": true, "pgo": true, "buildmode": true,
	"compiler": true, "installsuffix": true, "covermode": true, "coverpkg": true, "C": true,
}

// shellKeywords are words of the shell that can come before a command's own name.
var shellKeywords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "!": true, "{": true, "}": true, "time": true, "exec": true}

// sourceDir says whether the source holds a directory of the build context.
func sourceDir(sources map[string]string, dir string) bool {
	for name := range sources {
		if dir == "." || strings.HasPrefix(name, dir+"/") {
			return true
		}
	}
	return false
}

// mayName says whether a word whose text starts with literal and goes on with an expansion the
// check cannot read can name a package of the main module: a path of the image, or an import path
// that the module's can start with or that starts with the module's.
func (modules goModules) mayName(literal string) bool {
	return literal == "" || strings.HasPrefix(literal, ".") || strings.HasPrefix(literal, "/") ||
		strings.HasPrefix(modules.path, literal) || strings.HasPrefix(literal, modules.path)
}

// runMains adds the packages of the main module each go build or go install of a RUN line
// compiles, in the directory the stage, a cd or -C gives. Holds says whether the stage or a mount
// of the line can hold the main module's source: a go build where neither does compiles none of
// the module's packages from the source, so a package it builds that the check cannot name or
// place is no main package of the module. A go install can fetch one at a version.
func runMains(at string, commands [][]shellWord, stage dockerStage, holds bool, modules goModules, mains map[string]bool) string {
	dir := stage.workdir
	var outer []string
	for _, words := range commands {
		switch words[0].text {
		case "(":
			outer = append(outer, dir)
			continue
		case ")":
			if len(outer) > 0 {
				dir, outer = outer[len(outer)-1], outer[:len(outer)-1]
			}
			continue
		}
		goAt := slices.IndexFunc(words, func(word shellWord) bool { return word.text == "go" && !word.special })
		if holds && slices.ContainsFunc(words, func(word shellWord) bool { return word.text != "go" && goBuild.MatchString(word.text) }) {
			return fmt.Sprintf("%s runs a go build inside a word, which the check does not read", at)
		}
		for len(words) > 0 && (shellKeywords[words[0].text] || (strings.Contains(words[0].text, "=") && !strings.HasPrefix(words[0].text, "-"))) {
			words, goAt = words[1:], goAt-1
		}
		if len(words) >= 2 && words[0].text == "cd" {
			dir = imagePath(dir, words[1].text)
			continue
		}
		if goAt < 0 {
			continue
		}
		rest, buildDir := words[goAt+1:], dir
		if len(rest) >= 2 && rest[0].text == "-C" {
			buildDir, rest = imagePath(dir, rest[1].text), rest[2:]
		}
		if len(rest) == 0 || (rest[0].text != "build" && rest[0].text != "install") {
			continue
		}
		// unnamed is a word that can make the packages the build compiles ones the check cannot
		// name: an expansion outside quotes, which can split into several words or flags, or a
		// package whose expansion can name one of the main module.
		unnamed := ""
		var packages []shellWord
		for i := 1; i < len(rest); i++ {
			word := rest[i]
			if word.split && unnamed == "" {
				unnamed = word.text
			}
			if strings.HasPrefix(word.text, "-") {
				if flag := strings.TrimLeft(word.text, "-"); !strings.Contains(flag, "=") && goValueFlags[flag] && i+1 < len(rest) {
					i++
					if rest[i].split && unnamed == "" {
						unnamed = rest[i].text
					}
				}
				continue
			}
			packages = append(packages, word)
		}
		if len(packages) == 0 {
			packages = []shellWord{{text: "."}}
		}
		for _, word := range packages {
			pkg := word.text
			if word.special || strings.Contains(pkg, "...") {
				if unnamed == "" && (!word.special || strings.HasSuffix(pkg, ".go") || modules.mayName(word.literal)) {
					unnamed = pkg
				}
				continue
			}
			file := strings.HasSuffix(pkg, ".go") // a file of the package go builds
			if file {
				pkg = path.Dir(pkg)
			}
			local := file || pkg == "." || pkg == ".." || strings.HasPrefix(pkg, "./") || strings.HasPrefix(pkg, "../") || path.IsAbs(pkg)
			module := pkg == modules.path || strings.HasPrefix(pkg, modules.path+"/")
			if !local && !module {
				continue // a package of another module
			}
			src := ""
			if local {
				found, ok := copiedFrom(imagePath(buildDir, pkg), stage.copies)
				if !ok && holds {
					return fmt.Sprintf("%s builds %s in %s, which no COPY of the source fills", at, word.text, imagePath(buildDir, pkg))
				}
				src = found
			} else {
				src, _ = modules.dirOf(strings.SplitN(pkg, "@", 2)[0])
			}
			inRoot := src != "" && (src == modules.root || strings.HasPrefix(src, modules.root+"/"))
			if modules.root == "." {
				inRoot = src != "" && src != ".." && !strings.HasPrefix(src, "../") && !path.IsAbs(src)
			}
			if inRoot {
				mains[src] = true
			}
		}
		if unnamed != "" && (holds || rest[0].text == "install") {
			return fmt.Sprintf("%s builds %s, which the check cannot name", at, unnamed)
		}
	}
	return ""
}

// copiedFrom gives the directory of the build context a COPY put at a path of the image, by the
// last copy with the longest destination that holds it.
func copiedFrom(image string, copies []dockerCopy) (string, bool) {
	best, found := dockerCopy{}, false
	for _, c := range copies {
		if (image == c.dest || strings.HasPrefix(image, c.dest+"/") || c.dest == "/") && (!found || len(c.dest) >= len(best.dest)) {
			best, found = c, true
		}
	}
	if !found {
		return "", false
	}
	return path.Join(best.src, strings.TrimPrefix(strings.TrimPrefix(image, best.dest), "/")), true
}

// shellWord is a word of a shell command without its quotes. It is special when the shell can
// expand it to a text the check does not know: it holds a parameter or command substitution or a
// glob or brace character, or starts with ~; literal is its text before the first expansion. It
// is split when an expansion is outside quotes, which the shell can make several words or none.
type shellWord struct {
	text, literal  string
	special, split bool
}

// shellCommands splits a shell script into its simple commands, each as its words without quotes,
// with a command of one word "(" or ")" where a subshell starts or ends. A substitution stays in
// its word.
func shellCommands(script string) [][]shellWord {
	var commands [][]shellWord
	var words []shellWord
	var word shellWord
	var text strings.Builder
	inWord := false
	quote := rune(0)
	expand := func(split bool) {
		if !word.special {
			word.special, word.literal = true, text.String()
		}
		word.split = word.split || split
	}
	endWord := func() {
		if inWord {
			word.text = text.String()
			words = append(words, word)
			word, inWord = shellWord{}, false
			text.Reset()
		}
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			commands = append(commands, words)
			words = nil
		}
	}
	runes := []rune(script)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				text.WriteRune(r)
			}
		case r == '\\' && i+1 < len(runes) && (quote == 0 || strings.ContainsRune("$`\"\\", runes[i+1])):
			i++
			text.WriteRune(runes[i])
			inWord = true
		case r == '$' || r == '`':
			expand(quote == 0)
			end := substitutionEnd(runes, i)
			text.WriteString(string(runes[i:end]))
			i, inWord = end-1, true
		case quote == '"':
			if r == '"' {
				quote = 0
			} else {
				text.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == '(' || r == ')':
			endCommand()
			commands = append(commands, []shellWord{{text: string(r)}})
		case strings.ContainsRune(";|&\n", r):
			endCommand()
		case r == ' ' || r == '\t':
			endWord()
		default:
			if strings.ContainsRune("*?[{}", r) || r == '~' && !inWord {
				expand(r != '~')
			}
			text.WriteRune(r)
			inWord = true
		}
	}
	endCommand()
	return commands
}

// substitutionEnd gives the index just past the parameter expansion, command substitution or
// backquoted command that starts at runes[i].
func substitutionEnd(runes []rune, i int) int {
	if runes[i] == '`' {
		for j := i + 1; j < len(runes); j++ {
			switch runes[j] {
			case '\\':
				j++
			case '`':
				return j + 1
			}
		}
		return len(runes)
	}
	if i+1 >= len(runes) {
		return i + 1
	}
	opening, closing := runes[i+1], rune(0)
	switch opening {
	case '(':
		closing = ')'
	case '{':
		closing = '}'
	default:
		j := i + 1
		for j < len(runes) && (runes[j] == '_' || unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j])) {
			j++
		}
		if j == i+1 && strings.ContainsRune("@*#?$!-", opening) {
			j++
		}
		return j
	}
	depth := 0
	for j := i + 1; j < len(runes); j++ {
		switch runes[j] {
		case opening:
			depth++
		case closing:
			if depth--; depth == 0 {
				return j + 1
			}
		}
	}
	return len(runes)
}

// conformingOff matches each way a line of the source can turn standard_conforming_strings off or
// say a connection can have it off: a SET or set_config of off; a Go string that pairs the
// setting's name with the value off, as a pool's runtime parameters or a list of the settings a
// pooled connection can carry do; and a connection string or option of off.
var conformingOff = []struct {
	pattern *regexp.Regexp
	what    string
}{
	{regexp.MustCompile(`(?i)\bset\s+(session\s+|local\s+)?standard_conforming_strings\s*(=|\bto\b)\s*'?(off|false|no|0)\b|set_config\s*\(\s*'standard_conforming_strings'\s*,\s*'(off|false|no|0)'`),
		"sets standard_conforming_strings off in SQL"},
	{regexp.MustCompile(`(?i)"standard_conforming_strings".*"(off|false|no|0)"`),
		"pairs standard_conforming_strings with the value off, as a pool's configuration or a pooled connection's left settings do"},
	{regexp.MustCompile(`(?i)standard_conforming_strings\s*=\s*'?(off|false|no|0)\b`),
		"sets standard_conforming_strings=off in a connection string or option"},
}

// conformingPlaces lists each line of the source that conformingOff matches, by the first pattern
// that matches it, as "<file>:<line> <what>".
func conformingPlaces(sources map[string]string) []string {
	var places []string
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if !strings.Contains(strings.ToLower(sources[name]), "standard_conforming_strings") {
			continue
		}
		for i, line := range strings.Split(sources[name], "\n") {
			for _, off := range conformingOff {
				if off.pattern.MatchString(line) {
					places = append(places, fmt.Sprintf("%s:%d %s", name, i+1, off.what))
					break
				}
			}
		}
	}
	return places
}

// conformingScope is the first place that can turn standard_conforming_strings off, for goScope.
func conformingScope(places []string) string {
	if len(places) == 0 {
		return ""
	}
	return places[0]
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

// use reads what the SQL the shipped code's Go calls send to PostgreSQL, and its embedded files,
// write and which tables they name.
func (code shippedCode) use() (sqlUse, error) {
	reader := newSQLReader(false)
	data := map[string]string{}
	for _, file := range code.embedded {
		data[file.path] = file.text
	}
	flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
	if err != nil {
		return sqlUse{}, err
	}
	if err := flow.read(reader); err != nil {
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
