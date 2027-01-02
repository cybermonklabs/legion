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

// dockerStage is what a stage of a Dockerfile holds for a later go build: its working directory
// and the directories of the build context its COPY lines and those of its base stages put in it.
type dockerStage struct {
	workdir string
	copies  []dockerCopy
}

// dockerHeredoc matches the start of a here-document on a RUN or COPY line, with its delimiter.
var dockerHeredoc = regexp.MustCompile(`<<-?\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)

// dockerMains adds to mains each package main of the main module a Dockerfile's builds compile.
func dockerMains(name, text string, sources map[string]string, modules goModules, mains map[string]bool) string {
	stages := map[string]dockerStage{}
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
			if base, ok := stages[args[0]]; ok {
				current = dockerStage{workdir: base.workdir, copies: slices.Clone(base.copies)}
			}
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				stage = args[2]
			}
		case "WORKDIR":
			if len(args) > 0 {
				current.workdir = imagePath(current.workdir, args[0])
			}
		case "COPY", "ADD":
			from := slices.ContainsFunc(flags, func(flag string) bool { return strings.HasPrefix(flag, "--from=") })
			if from || len(args) < 2 || strings.HasPrefix(args[0], "[") {
				continue
			}
			dest := imagePath(current.workdir, args[len(args)-1])
			for _, src := range args[:len(args)-1] {
				src = path.Clean(src)
				if _, file := sources[src]; file || strings.ContainsAny(src, "*?[") {
					continue // a file, which holds no package
				}
				current.copies = append(current.copies, dockerCopy{dest: dest, src: src})
			}
		case "RUN":
			if why := runMains(at, strings.Join(args, " "), current, modules, mains); why != "" {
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

// runMains adds the packages of the main module each go build or go install of a RUN line
// compiles, in the directory the stage, a cd or -C gives.
func runMains(at, script string, stage dockerStage, modules goModules, mains map[string]bool) string {
	dir := stage.workdir
	var outer []string
	for _, words := range shellCommands(script) {
		switch words[0] {
		case "(":
			outer = append(outer, dir)
			continue
		case ")":
			if len(outer) > 0 {
				dir, outer = outer[len(outer)-1], outer[:len(outer)-1]
			}
			continue
		}
		for len(words) > 0 && (shellKeywords[words[0]] || (strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-"))) {
			words = words[1:]
		}
		if len(words) >= 2 && words[0] == "cd" {
			dir = imagePath(dir, words[1])
			continue
		}
		goAt := slices.Index(words, "go")
		if goAt < 0 {
			continue
		}
		rest, buildDir := words[goAt+1:], dir
		if len(rest) >= 2 && rest[0] == "-C" {
			buildDir, rest = imagePath(dir, rest[1]), rest[2:]
		}
		if len(rest) == 0 || (rest[0] != "build" && rest[0] != "install") {
			continue
		}
		var packages []string
		for i := 1; i < len(rest); i++ {
			if word := rest[i]; strings.HasPrefix(word, "-") {
				if flag := strings.TrimLeft(word, "-"); !strings.Contains(flag, "=") && goValueFlags[flag] {
					i++
				}
				continue
			}
			packages = append(packages, rest[i])
		}
		if len(packages) == 0 {
			packages = []string{"."}
		}
		for _, pkg := range packages {
			local := pkg == "." || strings.HasPrefix(pkg, "./") || strings.HasPrefix(pkg, "../")
			module := pkg == modules.path || strings.HasPrefix(pkg, modules.path+"/")
			if !local && !module && !strings.HasPrefix(pkg, "$") {
				continue // a package of another module
			}
			if strings.Contains(pkg, "$") || strings.Contains(pkg, "...") {
				return fmt.Sprintf("%s builds %s, which the check cannot name", at, pkg)
			}
			src := ""
			if local {
				found, ok := copiedFrom(path.Join(buildDir, pkg), stage.copies)
				if !ok {
					return fmt.Sprintf("%s builds %s in %s, which no COPY of the source fills", at, pkg, path.Join(buildDir, pkg))
				}
				src = found
			} else {
				src, _ = modules.dirOf(strings.SplitN(pkg, "@", 2)[0])
			}
			inRoot := src == modules.root || strings.HasPrefix(src, modules.root+"/")
			if modules.root == "." {
				inRoot = src != ".." && !strings.HasPrefix(src, "../") && !path.IsAbs(src)
			}
			if inRoot {
				mains[src] = true
			}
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

// shellCommands splits a shell script into its simple commands, each as its words without quotes,
// with a command of one word "(" or ")" where a subshell starts or ends.
func shellCommands(script string) [][]string {
	var commands [][]string
	var words []string
	var word strings.Builder
	inWord := false
	quote := rune(0)
	endWord := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			commands = append(commands, words)
			words = nil
		}
	}
	for _, r := range script {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == '(' || r == ')':
			endCommand()
			commands = append(commands, []string{string(r)})
		case strings.ContainsRune(";|&\n", r):
			endCommand()
		case r == ' ' || r == '\t':
			endWord()
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	endCommand()
	return commands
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
