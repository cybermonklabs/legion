// census lists the cases in the sources supplied to the pinned rules_go test main.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"os"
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

// sourceOf reads the cases of f as the pinned rules_go test main takes them: a func whose parameter
// is *X.T or *X.F, whatever X names, and none whose parameter has no qualifier. It reads no type
// parameters, so its generated list names a generic func too: Go 1.27.5 stops with an internal
// compiler error there, but a compiler that instantiates the func runs it.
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
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.Results != nil || len(fn.Type.Params.List) != 1 {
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
		if typ, ok := ptr.X.(*ast.SelectorExpr); ok {
			typeName = typ.Sel.Name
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

// goCase is a func of a test file that go test or the pinned rules_go test main takes as a case.
// isTestFunc and isTest in cmd/go/internal/load/test.go take a func with no receiver, an empty or
// absent result list, a name with no lower-case letter after its prefix, and one parameter of the
// type *<typeName> or *<qualifier>.<typeName>, T for Test and F for Fuzz, and no type parameters
// unless it is TestMain; the rules_go generator takes *<qualifier>.<typeName> after the prefix with
// no result list, whatever follows the prefix and whatever its type parameters. Each then builds the
// test only where that type, typ under the pointer, is testing's.
type goCase struct {
	name, typeName string
	typ            ast.Expr
}

// goTestName reports whether go test takes name as a case of prefix: the prefix alone, or the prefix
// and a first letter that is not lower case (isTest in cmd/go/internal/load/test.go).
func goTestName(name, prefix string) bool {
	rest := name[len(prefix):]
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

// imports are the names by which a file's imports name packages: testing holds each name of
// testing, dot says that testing is imported with a dot, named holds the explicit name of each
// other import, and unnamed says that some other import has no explicit name, so its package names
// itself.
type imports struct {
	testing, named map[string]bool
	dot, unnamed   bool
}

func importsOf(f *ast.File) imports {
	im := imports{testing: map[string]bool{}, named: map[string]bool{}}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		switch {
		case err != nil:
		case path == "testing" && imp.Name == nil:
			im.testing["testing"] = true
		case path == "testing" && imp.Name.Name == ".":
			im.dot = true
		case path == "testing" && imp.Name.Name != "_":
			im.testing[imp.Name.Name] = true
		case path == "testing":
		case imp.Name == nil:
			im.unnamed = true
		case imp.Name.Name != "_" && imp.Name.Name != ".":
			im.named[imp.Name.Name] = true
		}
	}
	return im
}

// goCases returns the funcs of f that go test or the rules_go generator takes as cases: sure holds
// each whose parameter names testing's type through the file's own import of testing, and open each
// whose parameter names its type another way.
func goCases(f *ast.File) (sure []string, open []goCase) {
	im := importsOf(f)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.Results.NumFields() != 0 ||
			len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
			continue
		}
		name, generic := fn.Name.Name, fn.Type.TypeParams != nil
		ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		var typeName string
		certain, selector := false, false
		switch typ := ptr.X.(type) {
		case *ast.SelectorExpr:
			qualifier, ok := typ.X.(*ast.Ident)
			typeName, certain, selector = typ.Sel.Name, ok && im.testing[qualifier.Name], true
		case *ast.Ident:
			typeName, certain = typ.Name, im.dot || typeParam(fn, typ.Name)
		default:
			continue
		}
		for _, kind := range [...]goCase{{name: "Test", typeName: "T"}, {name: "Fuzz", typeName: "F"}} {
			if typeName != kind.typeName || !strings.HasPrefix(name, kind.name) {
				continue
			}
			goTest := goTestName(name, kind.name) && (!generic || name == "TestMain")
			rulesGo := selector && fn.Type.Results == nil
			switch {
			case !goTest && !rulesGo:
			case certain:
				sure = append(sure, name)
			default:
				open = append(open, goCase{name, typeName, ptr.X})
			}
		}
	}
	return sure, open
}

// typeParam reports whether name is a type parameter of fn, which is testing's type where a compiler
// instantiates fn in the generated list of cases (Go 1.27.5 stops with an internal compiler error).
func typeParam(fn *ast.FuncDecl, name string) bool {
	if fn.Type.TypeParams == nil {
		return false
	}
	for _, field := range fn.Type.TypeParams.List {
		if slices.ContainsFunc(field.Names, func(id *ast.Ident) bool { return id.Name == name }) {
			return true
		}
	}
	return false
}

// declared reads the test files to read, each ended by a NUL byte. It writes a line
// "<file>\t<case>" for each case that each test file declares, whatever its build constraint, in
// the order of the input: the Go cases a repository still has. A case is one that the pinned
// rules_go test main or go test runs, since some targets build their binary with go test -c:
// bazel/casecap/prune_stale.py and the stale row check read that. Neither compiles a file whose
// name starts with a dot, or with _ other than _cgo (the rules_go builder compiles a _cgo source
// whatever its build constraint), so declared skips each. A case whose parameter does not name
// testing's type through its file's own import of testing counts unless the census is sure that no
// build of the file makes it testing's: it reads nothing but the file, since go test can build any
// Go file of the directory, whatever its build constraint, and a Bazel target names its own sources
// and the packages it imports. So such a case counts in a file that a build constraint or its name
// can leave out, and elsewhere unless the file's own declarations show its type is not testing's
// (see notTesting). A test file that does not parse stops it, since a case it holds would then be
// missed.
func declared(in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	names := strings.Split(string(data), "\x00")
	if names[len(names)-1] != "" {
		return fmt.Errorf("the input does not end with a NUL byte")
	}
	files := names[:len(names)-1]
	if slices.Contains(files, "") {
		return fmt.Errorf("the input holds an empty name")
	}
	files = slices.DeleteFunc(files, goIgnores)
	type read struct {
		p    parsed
		sure []string
		open []string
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
				counts := constrained(filepath.Base(files[i]), f)
				var names []string
				for _, oc := range open {
					if counts || !notTesting(f, oc.typ, oc.typeName) {
						names = append(names, oc.name)
					}
				}
				// The target census takes each *X.T; here the file-local proof decides Test and Fuzz
				// membership, and sourceOf only sets their order and adds the examples.
				p, cases := sourceOf(f), map[string]bool{}
				for _, name := range slices.Concat(sure, names) {
					cases[name] = true
				}
				noCase := func(name string) bool { return !cases[name] }
				p.tests, p.fuzz = slices.DeleteFunc(p.tests, noCase), slices.DeleteFunc(p.fuzz, noCase)
				found[i] = read{p: p, sure: sure, open: names}
			}
		})
	}
	for i := range files {
		next <- i
	}
	close(next)
	wg.Wait()
	w := bufio.NewWriter(out)
	for i, file := range files {
		if found[i].err != nil {
			return found[i].err
		}
		if strings.ContainsAny(file, "\t\n") {
			return fmt.Errorf("%q: a path with a tab or a line break cannot be written", file)
		}
		seen := map[string]bool{}
		for _, group := range [][]string{found[i].p.tests, found[i].p.fuzz, found[i].p.examples, found[i].sure, found[i].open} {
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

// goIgnores reports whether go test and the rules_go builder compile the Go file at path in no build:
// its name starts with a dot, or with _ other than _cgo (matchFile in go/build; readFileInfo in the
// rules_go builder scans the imports of such a file, and takes a _cgo source without MatchFile).
func goIgnores(path string) bool {
	base := filepath.Base(path)
	return strings.HasPrefix(base, ".") || (strings.HasPrefix(base, "_") && !strings.HasPrefix(base, "_cgo"))
}

// knownOS and knownArch are the values of GOOS and GOARCH that go/build reads in a file name
// (internal/syslist in the Go source).
var (
	knownOS = strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd " +
		"openbsd plan9 solaris wasip1 windows zos")
	knownArch = strings.Fields("386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 " +
		"mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")
)

// constrained reports whether a build can leave out the Go file named base whose syntax is f: a
// GOOS or GOARCH at the end of its name (goodOSArchFile in go/build), or a //go:build or +build line
// before its package clause.
func constrained(base string, f *ast.File) bool {
	name, _, _ := strings.Cut(base, ".")
	if i := strings.Index(name, "_"); i >= 0 {
		parts := strings.Split(name[i:], "_")
		if parts[len(parts)-1] == "test" {
			parts = parts[:len(parts)-1]
		}
		if last := parts[len(parts)-1]; slices.Contains(knownOS, last) || slices.Contains(knownArch, last) {
			return true
		}
	}
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) || constraint.IsPlusBuild(c.Text) {
				return true
			}
		}
	}
	return false
}

// notTesting reports whether typ, the type under a parameter's pointer in f, is testing's type want
// in no build of f, by f's own declarations alone, which no other file of a package can declare
// again: typ is a type that f defines, or a name that f declares as no type; an alias chain of f
// ends at a type literal, or at testing's type of another name; or a qualifier names no import of f.
// A name that f does not declare, predeclared names included, could be any type, and so could a
// generic instance or another package's type.
func notTesting(f *ast.File, typ ast.Expr, want string) bool {
	im := importsOf(f)
	specs, other := map[string]*ast.TypeSpec{}, map[string]bool{}
	for _, decl := range f.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				other[decl.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					specs[spec.Name.Name] = spec
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						other[name.Name] = true
					}
				}
			}
		}
	}
	for range 64 {
		switch t := typ.(type) {
		case *ast.ParenExpr:
			typ = t.X
			continue
		case *ast.Ident:
			spec, ok := specs[t.Name]
			switch {
			case ok && spec.TypeParams != nil:
				return false
			case ok && spec.Assign.IsValid():
				typ = spec.Type
				continue
			case ok:
				return true
			}
			return other[t.Name]
		case *ast.SelectorExpr:
			qualifier, ok := t.X.(*ast.Ident)
			switch {
			case !ok:
				return true
			case im.testing[qualifier.Name]:
				return t.Sel.Name != want
			}
			return !im.named[qualifier.Name] && !im.unnamed
		case *ast.IndexExpr, *ast.IndexListExpr:
			return false
		}
		return true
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
