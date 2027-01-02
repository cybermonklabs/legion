// census lists the cases in the sources supplied to the pinned rules_go test main.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/doc"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

type request struct {
	Label    string
	Files    []string
	Tags     []string
	Arch     string
	Run      string
	Skip     string
	ExactTag string
	Shard    int
	Shards   int
	Race     bool
}

// answer carries the request's label with its names, so a reader pairs the two by name rather
// than by the position of a line in a stream it did not write. Absent holds every other case of
// the request's files with the reason this target does not run it, so that a reader can hold the
// binary's own listing to this answer: a name in neither list is one this census never saw.
type answer struct {
	Label  string
	Names  []string
	Absent []absent
}

// absent is a case the target does not run. OtherShard says that its shard is the reason, which the
// binary's own listing as that shard confirms.
type absent struct {
	Name       string
	Reason     string
	OtherShard bool
}

type parsed struct {
	tests, fuzz, examples []string
	constraint            string
}

func source(file string) (parsed, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return parsed{}, err
	}
	return sourceOf(f), nil
}

// sourceOf reads the cases of f as the pinned rules_go test main takes them.
func sourceOf(f *ast.File) parsed {
	var p parsed
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, comment := range group.List {
			if text, ok := strings.CutPrefix(comment.Text, "//go:build "); ok {
				p.constraint = strings.TrimSpace(text)
			}
		}
	}
	aliases := map[string]bool{}
	for _, imp := range f.Imports {
		if imp.Path.Value == `"testing"` {
			alias := "testing"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			aliases[alias] = true
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.Results != nil || fn.Type.TypeParams != nil || len(fn.Type.Params.List) != 1 {
			continue
		}
		param := fn.Type.Params.List[0]
		if len(param.Names) > 1 {
			continue
		}
		ptr, ok := param.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		var typeName string
		switch typ := ptr.X.(type) {
		case *ast.SelectorExpr:
			if id, ok := typ.X.(*ast.Ident); ok && aliases[id.Name] {
				typeName = typ.Sel.Name
			}
		case *ast.Ident:
			if aliases["."] {
				typeName = typ.Name
			}
		}
		switch {
		case strings.HasPrefix(fn.Name.Name, "Test") && typeName == "T":
			p.tests = append(p.tests, fn.Name.Name)
		case strings.HasPrefix(fn.Name.Name, "Fuzz") && typeName == "F":
			p.fuzz = append(p.fuzz, fn.Name.Name)
		}
	}
	for _, ex := range doc.Examples(f) {
		if ex.Output != "" || ex.EmptyOutput {
			p.examples = append(p.examples, "Example"+ex.Name)
		}
	}
	return p
}

// Go test -run and -skip split unescaped slashes and alternatives outside groups and
// character classes. A child match may run the parent; a child skip cannot skip it.
func topPatterns(pattern string, skip bool) ([]*regexp.Regexp, error) {
	if pattern == "" {
		return nil, nil
	}
	var out []*regexp.Regexp
	start, end, group, class := 0, -1, 0, 0
	for i := 0; i <= len(pattern); i++ {
		if i == len(pattern) || (pattern[i] == '|' && group == 0 && class == 0) {
			stop := end
			if stop < 0 {
				stop = i
			}
			if !skip || end < 0 {
				p, err := regexp.Compile(pattern[start:stop])
				if err != nil {
					return nil, err
				}
				out = append(out, p)
			}
			start, end = i+1, -1
			continue
		}
		switch pattern[i] {
		case '\\':
			i++
		case '[':
			class++
		case ']':
			if class > 0 {
				class--
			}
		case '(':
			if class == 0 {
				group++
			}
		case ')':
			if class == 0 && group > 0 {
				group--
			}
		case '/':
			if class == 0 && group == 0 && end < 0 {
				end = i
			}
		}
	}
	return out, nil
}

func matches(patterns []*regexp.Regexp, name string) bool {
	for _, p := range patterns {
		if p.MatchString(name) {
			return true
		}
	}
	return false
}

func collect(req request, cache map[string]parsed, matched map[string]bool) ([]string, []absent, error) {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "linux", req.Arch, true
	ctx.BuildTags = append(ctx.BuildTags, req.Tags...)
	if req.Race {
		ctx.BuildTags = append(ctx.BuildTags, "race")
	}
	run, err := topPatterns(req.Run, false)
	if err != nil {
		return nil, nil, err
	}
	skip, err := topPatterns(req.Skip, true)
	if err != nil {
		return nil, nil, err
	}
	found, left, seen := []string{}, []absent{}, map[string]bool{}
	index := 0
	config := req.Arch + "\x00" + strings.Join(ctx.BuildTags, "\x00") + "\x00"
	for _, file := range req.Files {
		matchKey := config + file
		match, known := matched[matchKey]
		if !known {
			match, err = ctx.MatchFile(filepath.Dir(file), filepath.Base(file))
			if err != nil {
				return nil, nil, err
			}
			matched[matchKey] = match
		}
		if !match {
			continue
		}
		p, inCache := cache[file]
		if !inCache {
			p, err = source(file)
			if err != nil {
				return nil, nil, err
			}
			cache[file] = p
		}
		eligible := req.ExactTag == "" || req.ExactTag == p.constraint || p.constraint == req.ExactTag+" && testhooks" || req.Run != ""
		add := func(name string, inShard bool) error {
			if seen[name] {
				return fmt.Errorf("ambiguous Go case %s", name)
			}
			seen[name] = true
			reason := ""
			switch {
			case !inShard:
				reason = fmt.Sprintf("it is in another shard: this target runs shard %d of %d", req.Shard, req.Shards)
			case !eligible:
				reason = fmt.Sprintf("the build constraint of %s is %q and this target runs the tests of the files tagged %q", file, p.constraint, req.ExactTag)
			case len(run) > 0 && !matches(run, name):
				reason = fmt.Sprintf("-test.run %s does not match it", req.Run)
			case matches(skip, name):
				reason = fmt.Sprintf("-test.skip %s matches it", req.Skip)
			default:
				found = append(found, name)
				return nil
			}
			left = append(left, absent{Name: name, Reason: reason, OtherShard: !inShard})
			return nil
		}
		for _, name := range p.tests {
			inShard := req.Shards <= 1 || index%req.Shards == req.Shard
			index++
			if err := add(name, inShard); err != nil {
				return nil, nil, err
			}
		}
		// The rules_go generator partitions only testing.InternalTest, not examples or fuzz.
		for _, group := range [][]string{p.fuzz, p.examples} {
			for _, name := range group {
				if err := add(name, true); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return found, left, nil
}

// goCase is a func of a test file that go test takes as a case: isTestFunc and isTest in
// cmd/go/internal/load/test.go take a func with no receiver and no type parameters, an empty or
// absent result list, a name with no lower-case letter after its prefix, and one parameter of the
// type *<typeName> or *<qualifier>.<typeName>, T for Test and F for Fuzz. go test then builds the
// package only where that type is testing's.
type goCase struct{ name, typeName string }

// goTestName reports whether go test takes name as a case of prefix: the prefix alone, or the prefix
// and a first letter that is not lower case (isTest in cmd/go/internal/load/test.go).
func goTestName(name, prefix string) bool {
	rest := name[len(prefix):]
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

// goCases returns the funcs of f that go test takes as cases: sure holds each whose parameter names
// testing's type through the file's own import of testing, and open each that names its type
// another way, which only the package's types can settle.
func goCases(f *ast.File) (sure []string, open []goCase) {
	testing, dot := map[string]bool{}, false
	for _, imp := range f.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err != nil || path != "testing" {
			continue
		}
		switch {
		case imp.Name == nil:
			testing["testing"] = true
		case imp.Name.Name == ".":
			dot = true
		case imp.Name.Name != "_":
			testing[imp.Name.Name] = true
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.TypeParams != nil || fn.Type.Results.NumFields() != 0 ||
			len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
			continue
		}
		ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		var typeName string
		certain := false
		switch typ := ptr.X.(type) {
		case *ast.SelectorExpr:
			qualifier, ok := typ.X.(*ast.Ident)
			typeName, certain = typ.Sel.Name, ok && testing[qualifier.Name]
		case *ast.Ident:
			typeName, certain = typ.Name, dot
		default:
			continue
		}
		name := fn.Name.Name
		for _, kind := range [...]goCase{{"Test", "T"}, {"Fuzz", "F"}} {
			if typeName != kind.typeName || !strings.HasPrefix(name, kind.name) || !goTestName(name, kind.name) {
				continue
			}
			if certain {
				sure = append(sure, name)
			} else {
				open = append(open, goCase{name, typeName})
			}
		}
	}
	return sure, open
}

// declared reads the test files to read, each ended by a NUL byte; then, after an empty name, the
// tracked Go files that a sparse checkout leaves out, each ended by a NUL byte. It writes a line
// "<file>\t<case>" for each case that each test file declares, whatever its build constraint, in the
// order of the input: the Go cases a repository still has. A case is one that the pinned rules_go
// test main or go test runs, since some targets build their binary with go test -c:
// bazel/casecap/prune_stale.py and the stale row check read that. A case whose parameter does not
// name testing's type through its file's own import of testing counts where go test builds it in
// some build configuration (see resolver). A test file that does not parse stops it, since a case it
// holds would then be missed; so does a Go file that the resolver must read and cannot.
func declared(in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	names := strings.Split(string(data), "\x00")
	if names[len(names)-1] != "" {
		return fmt.Errorf("the input does not end with a NUL byte")
	}
	files, omitted := names[:len(names)-1], []string(nil)
	if i := slices.Index(files, ""); i >= 0 {
		files, omitted = files[:i], files[i+1:]
		if slices.Contains(omitted, "") {
			return fmt.Errorf("the input holds more than one empty name")
		}
	}
	type read struct {
		p    parsed
		pkg  string
		sure []string
		open []goCase
		err  error
	}
	found := make([]read, len(files))
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				f, err := parser.ParseFile(token.NewFileSet(), files[i], nil, parser.ParseComments|parser.SkipObjectResolution)
				if err != nil {
					found[i].err = err
					continue
				}
				sure, open := goCases(f)
				found[i] = read{p: sourceOf(f), pkg: f.Name.Name, sure: sure, open: open}
			}
		})
	}
	for i := range files {
		next <- i
	}
	close(next)
	wg.Wait()
	r := newResolver(omitted)
	w := bufio.NewWriter(out)
	for i, file := range files {
		if found[i].err != nil {
			return found[i].err
		}
		if strings.ContainsAny(file, "\t\n") {
			return fmt.Errorf("%q: a path with a tab or a line break cannot be written", file)
		}
		open, err := r.runs(filepath.Clean(file), found[i].open)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, group := range [][]string{found[i].p.tests, found[i].p.fuzz, found[i].p.examples, found[i].sure, open} {
			for _, name := range group {
				if !seen[name] {
					seen[name] = true
					fmt.Fprintf(w, "%s\t%s\n", file, name)
				}
			}
		}
	}
	return w.Flush()
}

// knownOS and knownArch are the values of GOOS and GOARCH that go/build reads in a file name
// (internal/syslist in the Go source).
var (
	knownOS = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd " +
		"openbsd plan9 solaris wasip1 windows zos")
	knownArch = strings.Fields("386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 " +
		"mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")
	releaseTag = regexp.MustCompile(`^go1\.[0-9]+$`)
)

// maxConfigs bounds the build configurations read for one package. Beyond it, its open cases count:
// a row is pruned only where its case is known to be gone.
const maxConfigs = 256

var errTooMany = errors.New("too many build configurations")

// config is a build configuration: the GOOS, GOARCH, cgo and build tags that go/build selects files by.
type config struct {
	goos, goarch string
	cgo          bool
	tags         string
}

func (c config) context() build.Context {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled, ctx.GOPATH = c.goos, c.goarch, c.cgo, ""
	ctx.BuildTags = nil
	if c.tags != "" {
		ctx.BuildTags = strings.Split(c.tags, ",")
	}
	return ctx
}

type loadKey struct {
	dir   string
	tests bool
	c     config
}

type loaded struct {
	pkg *types.Package
	// unresolved says that an import in the package's closure is not in this repository, so a type
	// that does not resolve may be one that it gives.
	unresolved bool
	err        error
}

// resolver says whether go test runs a test file's open cases. It reads the package of the file as
// go/build selects its files under each build configuration that the tags of its files, and of the
// files of the packages it imports from this repository, can make, and checks it with go/types. A
// case runs where its file is in the package and its parameter's type is testing's. testing is read
// as a package of its types T, F, B, M and TB; the rest of the standard library gives no such type.
// A package of this repository is read from the directory that its module's go.mod, or a module
// that go.work uses, names. Where a parameter's type does not resolve, and an import in the
// package's closure is of none of these, that import could give the type, so the case counts. A Go
// file that the resolver reads and that a sparse checkout leaves out, or that does not parse, stops
// it.
type resolver struct {
	fset     *token.FileSet
	testing  *types.Package
	omitted  map[string]string
	modules  map[string]string
	looked   map[string]bool
	files    map[string]*ast.File
	dirs     map[loadKey]*build.Package
	dirErrs  map[loadKey]error
	loads    map[loadKey]*loaded
	loading  map[loadKey]bool
	configOf map[string][]config
}

func newResolver(omitted []string) *resolver {
	r := &resolver{
		fset:     token.NewFileSet(),
		testing:  types.NewPackage("testing", "testing"),
		omitted:  map[string]string{},
		modules:  map[string]string{},
		looked:   map[string]bool{},
		files:    map[string]*ast.File{},
		dirs:     map[loadKey]*build.Package{},
		dirErrs:  map[loadKey]error{},
		loads:    map[loadKey]*loaded{},
		loading:  map[loadKey]bool{},
		configOf: map[string][]config{},
	}
	for _, name := range []string{"B", "F", "M", "PB", "T"} {
		obj := types.NewTypeName(token.NoPos, r.testing, name, nil)
		types.NewNamed(obj, types.NewStruct(nil, nil), nil)
		r.testing.Scope().Insert(obj)
	}
	tb := types.NewTypeName(token.NoPos, r.testing, "TB", nil)
	types.NewNamed(tb, types.NewInterfaceType(nil, nil).Complete(), nil)
	r.testing.Scope().Insert(tb)
	r.testing.MarkComplete()
	for _, file := range omitted {
		if dir := filepath.Dir(filepath.Clean(file)); r.omitted[dir] == "" {
			r.omitted[dir] = file
		}
	}
	if uses, err := os.ReadFile("go.work"); err == nil {
		for _, dir := range workUses(string(uses)) {
			r.module(dir)
		}
	}
	return r
}

// workUses returns the directories that the use directives of a go.work name.
func workUses(text string) []string {
	var dirs []string
	block := false
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case block && len(fields) == 1 && fields[0] == ")":
			block = false
		case block && len(fields) == 1:
			dirs = append(dirs, unquote(fields[0]))
		case len(fields) == 2 && fields[0] == "use" && fields[1] == "(":
			block = true
		case len(fields) == 2 && fields[0] == "use":
			dirs = append(dirs, unquote(fields[1]))
		}
	}
	return dirs
}

func unquote(text string) string {
	if unquoted, err := strconv.Unquote(text); err == nil {
		return unquoted
	}
	return text
}

// module records the module of dir: the go.mod of dir or of its nearest parent.
func (r *resolver) module(dir string) {
	for dir = filepath.Clean(dir); !r.looked[dir]; dir = filepath.Dir(dir) {
		r.looked[dir] = true
		if text, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
			for _, line := range strings.Split(string(text), "\n") {
				line, _, _ = strings.Cut(line, "//")
				if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "module" {
					r.modules[unquote(fields[1])] = dir
					return
				}
			}
		}
		if filepath.Dir(dir) == dir {
			return
		}
	}
}

// dirOf returns the directory of a package of this repository by its import path.
func (r *resolver) dirOf(importPath string) (string, bool) {
	best := ""
	for module := range r.modules {
		if (importPath == module || strings.HasPrefix(importPath, module+"/")) && len(module) > len(best) {
			best = module
		}
	}
	if best == "" {
		return "", false
	}
	return filepath.Join(r.modules[best], filepath.FromSlash(strings.TrimPrefix(importPath[len(best):], "/"))), true
}

// importPathOf returns the import path of the package in dir, or a path that names dir alone.
func (r *resolver) importPathOf(dir string) string {
	best, bestDir := "", ""
	for module, moduleDir := range r.modules {
		rel, err := filepath.Rel(moduleDir, dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && len(moduleDir) >= len(bestDir) {
			best, bestDir = path.Join(module, filepath.ToSlash(rel)), moduleDir
		}
	}
	if best == "" {
		return "_" + filepath.ToSlash(dir)
	}
	return best
}

// importDir selects the files of dir under c, as go build does; with c zero, every file whatever its
// build constraint and name, for the tags and imports that it reads.
func (r *resolver) importDir(dir string, c config) (*build.Package, error) {
	key := loadKey{dir: dir, c: c}
	if p, ok := r.dirs[key]; ok {
		return p, r.dirErrs[key]
	}
	ctx := c.context()
	if c == (config{}) {
		ctx = build.Default
		ctx.GOPATH, ctx.UseAllFiles = "", true
	}
	p, err := ctx.ImportDir(dir, 0)
	r.dirs[key], r.dirErrs[key] = p, err
	return p, err
}

// configs returns each build configuration that the tags of the files of dir, and of the packages of
// this repository that they import, can make.
func (r *resolver) configs(dir string) ([]config, error) {
	if c, ok := r.configOf[dir]; ok {
		return c, nil
	}
	tags, seen := map[string]bool{}, map[string]bool{}
	var walk func(dir string, tests bool)
	walk = func(dir string, tests bool) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		r.module(dir)
		p, _ := r.importDir(dir, config{})
		if p == nil {
			return
		}
		for _, tag := range p.AllTags {
			tags[tag] = true
		}
		imports := p.Imports
		if tests {
			imports = slices.Concat(p.Imports, p.TestImports, p.XTestImports)
		}
		for _, importPath := range imports {
			if imported, ok := r.dirOf(importPath); ok {
				walk(imported, false)
			}
		}
	}
	walk(dir, true)
	oses, arches, others := []string{"linux"}, []string{"amd64"}, []string{}
	for tag := range tags {
		switch {
		case slices.Contains(knownOS, tag):
			oses = append(oses, tag)
		case slices.Contains(knownArch, tag):
			arches = append(arches, tag)
		case tag == "cgo" || tag == "unix" || tag == "gc" || tag == "gccgo" || releaseTag.MatchString(tag):
			// The context gives these: cgo is a dimension of its own, unix follows GOOS, and the
			// compiler and the release are the pinned toolchain's.
		default:
			others = append(others, tag)
		}
	}
	slices.Sort(oses)
	slices.Sort(arches)
	slices.Sort(others)
	oses, arches = slices.Compact(oses), slices.Compact(arches)
	if len(others) > 16 || (len(oses)*len(arches)*2)<<len(others) > maxConfigs {
		return nil, errTooMany
	}
	var out []config
	for _, goos := range oses {
		for _, goarch := range arches {
			for _, cgo := range []bool{false, true} {
				for set := range 1 << len(others) {
					var on []string
					for i, tag := range others {
						if set&(1<<i) != 0 {
							on = append(on, tag)
						}
					}
					out = append(out, config{goos, goarch, cgo, strings.Join(on, ",")})
				}
			}
		}
	}
	r.configOf[dir] = out
	return out, nil
}

// parse returns the syntax of a file that go build selects, which must parse.
func (r *resolver) parse(file string) (*ast.File, error) {
	if f, ok := r.files[file]; ok {
		return f, nil
	}
	if left, ok := r.omitted[filepath.Dir(file)]; ok {
		return nil, fmt.Errorf("%s is outside the sparse checkout, and the types of the package in %s need it", left, filepath.Dir(file))
	}
	f, err := parser.ParseFile(r.fset, file, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	r.files[file] = f
	return f, nil
}

// load checks the package of dir under c: its files, with its test files where tests is set. A
// load that cannot say which files the package has under c, as a directory of two packages, has no
// package: go build fails there.
func (r *resolver) load(dir string, tests bool, c config) (*loaded, error) {
	key := loadKey{dir, tests, c}
	if l, ok := r.loads[key]; ok {
		return l, l.err
	}
	if r.loading[key] {
		return &loaded{unresolved: true}, nil
	}
	r.loading[key] = true
	defer delete(r.loading, key)
	l := &loaded{}
	p, err := r.importDir(dir, c)
	var noGo *build.NoGoError
	switch {
	case p == nil || errors.As(err, new(*build.MultiplePackageError)) || errors.As(err, &noGo):
		r.loads[key] = l
		return l, nil
	case err != nil:
		l.err = err
	}
	names := slices.Concat(p.GoFiles, p.CgoFiles)
	if tests {
		names = append(names, p.TestGoFiles...)
	}
	l.pkg, l.unresolved, err = r.check(dir, names, "", c)
	if l.err == nil {
		l.err = err
	}
	r.loads[key] = l
	return l, l.err
}

// check type-checks the files of dir named names under c; none make no package. self is the import
// path that names the package under test with its test files, for an external test package.
func (r *resolver) check(dir string, names []string, self string, c config) (*types.Package, bool, error) {
	if len(names) == 0 {
		return nil, false, nil
	}
	var files []*ast.File
	for _, base := range names {
		f, err := r.parse(filepath.Join(dir, base))
		if err != nil {
			return nil, false, err
		}
		files = append(files, f)
	}
	im := &importer{r: r, c: c, dir: dir, self: self}
	conf := types.Config{Importer: im, IgnoreFuncBodies: true, FakeImportC: true, Error: func(error) {}}
	pkg, _ := conf.Check(r.importPathOf(dir), r.fset, files, nil)
	return pkg, im.unresolved, im.err
}

type importer struct {
	r          *resolver
	c          config
	dir, self  string
	unresolved bool
	err        error
}

func (im *importer) Import(importPath string) (*types.Package, error) {
	if importPath == "testing" {
		return im.r.testing, nil
	}
	dir, tests := "", false
	if importPath == im.self && im.self != "" {
		dir, tests = im.dir, true
	} else if d, ok := im.r.dirOf(importPath); ok {
		dir = d
	}
	if dir != "" {
		l, err := im.r.load(dir, tests, im.c)
		if err != nil && im.err == nil {
			im.err = err
		}
		im.unresolved = im.unresolved || l.unresolved || l.pkg == nil
		if l.pkg == nil {
			return nil, fmt.Errorf("%s: no package", importPath)
		}
		return l.pkg, nil
	}
	if first, _, _ := strings.Cut(importPath, "/"); !strings.Contains(first, ".") {
		// A package of the standard library other than testing gives no type of testing.
		pkg := types.NewPackage(importPath, path.Base(importPath))
		pkg.MarkComplete()
		return pkg, nil
	}
	im.unresolved = true
	return nil, fmt.Errorf("%s: not in this repository", importPath)
}

// runs returns the open cases of file that go test runs in some build configuration.
func (r *resolver) runs(file string, open []goCase) ([]string, error) {
	if len(open) == 0 {
		return nil, nil
	}
	dir := filepath.Dir(file)
	configs, err := r.configs(dir)
	if errors.Is(err, errTooMany) {
		names := make([]string, len(open))
		for i, oc := range open {
			names[i] = oc.name
		}
		return names, nil
	}
	counted := map[string]bool{}
	for _, c := range configs {
		p, err := r.importDir(dir, c)
		if p == nil || errors.As(err, new(*build.MultiplePackageError)) {
			continue
		}
		var noGo *build.NoGoError
		if err != nil && !errors.As(err, &noGo) {
			return nil, err
		}
		base := filepath.Base(file)
		var pkg *types.Package
		var unresolved bool
		switch {
		case slices.Contains(p.TestGoFiles, base):
			l, err := r.load(dir, true, c)
			if err != nil {
				return nil, err
			}
			pkg, unresolved = l.pkg, l.unresolved
		case slices.Contains(p.XTestGoFiles, base):
			pkg, unresolved, err = r.check(dir, p.XTestGoFiles, r.importPathOf(dir), c)
			if err != nil {
				return nil, err
			}
		default:
			continue
		}
		if pkg == nil {
			continue
		}
		for _, oc := range open {
			if !counted[oc.name] && r.takes(pkg, file, oc, unresolved) {
				counted[oc.name] = true
			}
		}
	}
	var names []string
	for _, oc := range open {
		if counted[oc.name] {
			names = append(names, oc.name)
		}
	}
	return names, nil
}

// takes reports whether pkg gives file's func c.name a parameter of testing's type c.typeName, or
// one that does not resolve where an import could give it.
func (r *resolver) takes(pkg *types.Package, file string, c goCase, unresolved bool) bool {
	fn, ok := pkg.Scope().Lookup(c.name).(*types.Func)
	if !ok || r.fset.Position(fn.Pos()).Filename != file {
		return false
	}
	sig := fn.Type().(*types.Signature)
	if sig.Params().Len() != 1 {
		return false
	}
	typ := types.Unalias(sig.Params().At(0).Type())
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(ptr.Elem())
	}
	switch typ := typ.(type) {
	case *types.Named:
		return typ.Obj().Pkg() == r.testing && typ.Obj().Name() == c.typeName
	case *types.Basic:
		return typ.Kind() == types.Invalid && unresolved
	}
	return false
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "-declared" {
		if err := declared(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "census -declared: %v\n", err)
			os.Exit(1)
		}
		return
	}
	d := json.NewDecoder(os.Stdin)
	e := json.NewEncoder(os.Stdout)
	cache := map[string]parsed{}
	matched := map[string]bool{}
	for {
		var req request
		err := d.Decode(&req)
		if err == io.EOF {
			return
		}
		names, left := []string{}, []absent{}
		if err == nil {
			names, left, err = collect(req, cache, matched)
		}
		if err == nil {
			err = e.Encode(answer{Label: req.Label, Names: names, Absent: left})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", req.Label, err)
			os.Exit(1)
		}
	}
}
