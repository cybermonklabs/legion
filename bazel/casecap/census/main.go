// census lists the cases in the sources supplied to the pinned rules_go test main.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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
	// goTest holds each Test and Fuzz func that go test runs and the pinned rules_go test main does
	// not, whose parameter's type has a qualifier; a target that builds its binary with go test -c
	// runs it. bare holds each that go test takes with a parameter *T or *F and no qualifier, which
	// it runs only where that type is testing's (see namesTesting).
	goTest     []string
	bare       []bareCase
	constraint string
	pkg        string
	// dotTesting says that the file imports testing with a dot, testing holds each other name that
	// it gives that import, and aliases each type alias that it declares at the top level.
	dotTesting bool
	testing    map[string]bool
	aliases    map[string]ast.Expr
}

type bareCase struct{ name, typeName string }

// alias is a type alias of a package, with the names of testing in the file that declares it.
type alias struct {
	typ        ast.Expr
	testing    map[string]bool
	dotTesting bool
}

// namesTesting reports whether typeName, written with no qualifier in a file of a package that
// imports no testing with a dot, is testing's type of that name: through a chain of the package's
// aliases that ends at testing.<typeName>, or at <typeName> in a file that imports testing with a dot.
func namesTesting(typeName string, aliases map[string]alias) bool {
	name := typeName
	for range len(aliases) + 1 {
		a, ok := aliases[name]
		if !ok {
			return false
		}
		switch typ := ast.Unparen(a.typ).(type) {
		case *ast.SelectorExpr:
			qualifier, ok := typ.X.(*ast.Ident)
			return ok && a.testing[qualifier.Name] && typ.Sel.Name == typeName
		case *ast.Ident:
			if _, local := aliases[typ.Name]; !local {
				return a.dotTesting && typ.Name == typeName
			}
			name = typ.Name
		default:
			return false
		}
	}
	return false
}

// goTestName reports whether go test takes name as a case of prefix: the prefix alone, or the prefix
// and a first letter that is not lower case (isTest in cmd/go/internal/load/test.go).
func goTestName(name, prefix string) bool {
	rest := name[len(prefix):]
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

func source(file string) (parsed, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return parsed{}, err
	}
	p := parsed{pkg: f.Name.Name, testing: map[string]bool{}, aliases: map[string]ast.Expr{}}
	for _, imp := range f.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err != nil || path != "testing" {
			continue
		}
		switch {
		case imp.Name == nil:
			p.testing["testing"] = true
		case imp.Name.Name == ".":
			p.dotTesting = true
		case imp.Name.Name != "_":
			p.testing[imp.Name.Name] = true
		}
	}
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
	// The pinned rules_go test main (go/tools/builders/generate_test_main.go) takes a func with no
	// receiver, one parameter of the type *<qualifier>.T and no result list as a test. It reads no
	// import, so a renamed testing counts, and it takes no *T without a qualifier, even under a dot
	// import. go test (isTestFunc in cmd/go/internal/load/test.go) also takes an empty result list
	// and a *T without a qualifier, but no name whose letter after the prefix is lower case; it then
	// builds the package only where that T is testing.T. goTest holds each case with a qualifier that
	// only go test takes, and bare each with none.
	for _, decl := range f.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
			for _, spec := range gen.Specs {
				if ts := spec.(*ast.TypeSpec); ts.Assign.IsValid() && ts.TypeParams == nil {
					p.aliases[ts.Name.Name] = ts.Type
				}
			}
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.TypeParams != nil || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) > 1 {
			continue
		}
		ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		typeName, qualified := "", false
		switch typ := ptr.X.(type) {
		case *ast.SelectorExpr:
			typeName, qualified = typ.Sel.Name, true
		case *ast.Ident:
			typeName = typ.Name
		}
		name := fn.Name.Name
		for _, kind := range []struct {
			prefix, typeName string
			list             *[]string
		}{{"Test", "T", &p.tests}, {"Fuzz", "F", &p.fuzz}} {
			if !strings.HasPrefix(name, kind.prefix) || typeName != kind.typeName {
				continue
			}
			switch {
			case qualified && fn.Type.Results == nil:
				*kind.list = append(*kind.list, name)
			case !goTestName(name, kind.prefix) || fn.Type.Results.NumFields() != 0:
			case qualified:
				p.goTest = append(p.goTest, name)
			default:
				p.bare = append(p.bare, bareCase{name, kind.typeName})
			}
		}
	}
	for _, ex := range doc.Examples(f) {
		if ex.Output != "" || ex.EmptyOutput {
			p.examples = append(p.examples, "Example"+ex.Name)
		}
	}
	return p, nil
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

// declared reads file paths, each ended by a NUL byte, and writes a line "<file>\t<case>" for each
// case that each file declares, whatever its build constraint, in the order of the input: the Go
// cases a repository, or a commit of it, still has. A case is one that the pinned rules_go test main
// or go test runs, since some targets build their binary with go test -c:
// bazel/casecap/prune_stale.py and the stale row check read that. A parameter *T or *F with no
// qualifier makes a case only where it names testing's type: under a dot import of testing, or
// through a type alias of the package, which any file of the package can declare; the files beside
// such a file are read where it needs them. A file that does not parse stops it, since a case it
// holds would then be missed.
func declared(in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	files := strings.Split(string(data), "\x00")
	if files[len(files)-1] != "" {
		return fmt.Errorf("the input does not end with a NUL byte")
	}
	files = files[:len(files)-1]
	found := make([]parsed, len(files))
	failed := make([]error, len(files))
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				found[i], failed[i] = source(files[i])
			}
		})
	}
	for i := range files {
		next <- i
	}
	close(next)
	wg.Wait()
	type pkgKey struct{ dir, pkg string }
	inputs := map[string]bool{}
	for i, file := range files {
		if failed[i] != nil {
			return failed[i]
		}
		inputs[filepath.Clean(file)] = true
	}
	aliases := map[pkgKey]map[string]alias{}
	for i, p := range found {
		key := pkgKey{filepath.Dir(files[i]), p.pkg}
		if _, read := aliases[key]; read || len(p.bare) == 0 || p.dotTesting {
			continue
		}
		table := map[string]alias{}
		add := func(q parsed) {
			for name, typ := range q.aliases {
				table[name] = alias{typ, q.testing, q.dotTesting}
			}
		}
		for j, q := range found {
			if filepath.Dir(files[j]) == key.dir && q.pkg == key.pkg {
				add(q)
			}
		}
		entries, err := os.ReadDir(key.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			path := filepath.Join(key.dir, entry.Name())
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || inputs[path] {
				continue
			}
			q, err := source(path)
			if err != nil {
				return err
			}
			if q.pkg == key.pkg {
				add(q)
			}
		}
		aliases[key] = table
	}
	w := bufio.NewWriter(out)
	for i, p := range found {
		if strings.ContainsAny(files[i], "\t\n") {
			return fmt.Errorf("%q: a path with a tab or a line break cannot be written", files[i])
		}
		var bare []string
		for _, c := range p.bare {
			if p.dotTesting || namesTesting(c.typeName, aliases[pkgKey{filepath.Dir(files[i]), p.pkg}]) {
				bare = append(bare, c.name)
			}
		}
		for _, group := range [][]string{p.tests, p.fuzz, p.examples, p.goTest, bare} {
			for _, name := range group {
				fmt.Fprintf(w, "%s\t%s\n", files[i], name)
			}
		}
	}
	return w.Flush()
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
