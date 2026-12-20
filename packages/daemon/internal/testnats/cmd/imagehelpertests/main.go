// Command imagehelpertests prints each top-level test of the packages it is given that needs the
// NATS image helper: a test whose code reaches imageHelperClient in internal/testnats, the client
// that every start and stop of a nats-server container calls first (container.go). The helper runs
// containers through Docker, and a target names it in LEGION_TEST_NATS_IMAGE_HELPER only where a
// Docker socket is (daemon_nats_grant_servers_test, testnats_container_test). A build Job of
// scripts/e2e/daemon-go-job.sh has no Docker, so its runner runs this command in the step's module,
// runs the step without the tests it prints, and reports each of them UNKNOWN: not run there, run
// by CI.
//
// Usage, in the module's directory: imagehelpertests <package>...
//
// It prints one line for each such test, its name and its package's import path apart by a tab,
// sorted, and nothing when no test reaches the client. It reads the reach from the code, not from
// test names: it loads the packages with their tests, and every package of the module on an import
// path from them to internal/testnats, with their types, and follows from each test every function,
// method and package variable that a body names, its closures' bodies included, and every function
// that a package variable's initializer names. A call through an interface, or through a function
// value that no walked code names, is not followed: a test that reaches the client only that way
// runs, and fails as it does today, naming the helper it lacks. It exits 2, printing why, when the
// packages do not load, or when it loads internal/testnats and finds no imageHelperClient there: a
// client renamed would otherwise leave every test unflagged.
package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/packages"
)

const (
	// testnatsPath is the package that holds the image helper's client.
	testnatsPath = "github.com/sjawhar/legion/daemon/internal/testnats"
	// client is the image helper's client, by its types.Func full name.
	client = testnatsPath + ".imageHelperClient"
)

// Test is one top-level test that reaches client: its name and its package's import path.
type Test struct{ Name, Package string }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: imagehelpertests <package>...")
		os.Exit(2)
	}
	tests, err := load(".", os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "imagehelpertests: %v\n", err)
		os.Exit(2)
	}
	for _, test := range tests {
		fmt.Printf("%s\t%s\n", test.Name, test.Package)
	}
}

// load loads the packages patterns name, from dir, with their tests, and every package of the
// module on an import path from them to testnatsPath, and answers reach's tests of them. No such
// path is no test that reaches client.
func load(dir string, patterns []string) ([]Test, error) {
	graph, err := packages.Load(&packages.Config{
		Dir:   dir,
		Tests: true,
		Mode:  packages.NeedName | packages.NeedImports | packages.NeedDeps | packages.NeedModule,
	}, patterns...)
	if err != nil {
		return nil, err
	}
	if n := packages.PrintErrors(graph); n > 0 {
		return nil, fmt.Errorf("%d errors loading %s", n, strings.Join(patterns, " "))
	}
	requested := map[string]bool{}
	for _, pkg := range graph {
		if !testMain(pkg) {
			requested[strings.TrimSuffix(pkg.PkgPath, "_test")] = true
		}
	}
	reaches := map[*packages.Package]bool{}
	onPath := map[string]bool{}
	var walk func(*packages.Package) bool
	walk = func(pkg *packages.Package) bool {
		if reached, ok := reaches[pkg]; ok {
			return reached
		}
		reaches[pkg] = false
		reached := pkg.PkgPath == testnatsPath
		for _, imported := range pkg.Imports {
			if walk(imported) {
				reached = true
			}
		}
		reaches[pkg] = reached
		if reached && pkg.Module != nil && pkg.Module.Main && !testMain(pkg) {
			onPath[strings.TrimSuffix(pkg.PkgPath, "_test")] = true
		}
		return reached
	}
	for _, pkg := range graph {
		walk(pkg)
	}
	if len(onPath) == 0 {
		return nil, nil
	}
	loaded, err := packages.Load(&packages.Config{
		Dir:   dir,
		Tests: true,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
	}, slices.Sorted(maps.Keys(onPath))...)
	if err != nil {
		return nil, err
	}
	if n := packages.PrintErrors(loaded); n > 0 {
		return nil, fmt.Errorf("%d errors loading the packages on an import path to %s", n, testnatsPath)
	}
	return reach(loaded, requested)
}

// testMain is whether pkg is the main package go test generates for a package's tests.
func testMain(pkg *packages.Package) bool {
	return pkg.Name == "main" && strings.HasSuffix(pkg.PkgPath, ".test")
}

// reach answers each top-level test in a _test.go file of a package that requested names (an
// external test package by the package it tests) whose references reach client, sorted by name and
// package. pkgs are type-checked from their syntax. A reference is a function or method a body
// names, closures included, by its generic origin, or a package variable it names, which reaches
// every function its initializer names. It refuses pkgs that hold testnatsPath with no client in it.
func reach(pkgs []*packages.Package, requested map[string]bool) ([]Test, error) {
	refs := map[string]map[string]bool{}
	type root struct {
		test Test
		key  string
	}
	var roots []root
	seen := map[Test]bool{}
	holdsTestnats, declared := false, false
	for _, pkg := range pkgs {
		holdsTestnats = holdsTestnats || pkg.PkgPath == testnatsPath
		path := strings.TrimSuffix(pkg.PkgPath, "_test")
		info := pkg.TypesInfo
		for _, file := range pkg.Syntax {
			testFile := strings.HasSuffix(pkg.Fset.File(file.Pos()).Name(), "_test.go")
			for _, decl := range file.Decls {
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					fn, ok := info.Defs[decl.Name].(*types.Func)
					if !ok || decl.Body == nil {
						continue
					}
					key := fn.FullName()
					declared = declared || key == client
					refer(info, decl.Body, key, refs)
					test := Test{Name: decl.Name.Name, Package: path}
					if testFile && requested[path] && isTest(fn) && !seen[test] {
						seen[test] = true
						roots = append(roots, root{test, key})
					}
				case *ast.GenDecl:
					for _, spec := range decl.Specs {
						value, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for _, name := range value.Names {
							if v, ok := info.Defs[name].(*types.Var); ok {
								for _, expr := range value.Values {
									refer(info, expr, variable(v), refs)
								}
							}
						}
					}
				}
			}
		}
	}
	if holdsTestnats && !declared {
		return nil, fmt.Errorf("%s holds no %s: the image helper's client this command reads the reach of is gone, so no test can be told apart", testnatsPath, client)
	}
	// needs is every function and variable whose references reach client, client among them.
	back := map[string][]string{}
	for from, tos := range refs {
		for to := range tos {
			back[to] = append(back[to], from)
		}
	}
	needs := map[string]bool{client: true}
	for queue := []string{client}; len(queue) > 0; queue = queue[1:] {
		for _, from := range back[queue[0]] {
			if !needs[from] {
				needs[from] = true
				queue = append(queue, from)
			}
		}
	}
	var found []Test
	for _, r := range roots {
		if needs[r.key] {
			found = append(found, r.test)
		}
	}
	slices.SortFunc(found, func(a, b Test) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Package, b.Package)
	})
	return found, nil
}

// refer records in refs, from the key from, each function and package variable node names.
func refer(info *types.Info, node ast.Node, from string, refs map[string]map[string]bool) {
	ast.Inspect(node, func(n ast.Node) bool {
		ident, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		var to string
		switch obj := info.Uses[ident].(type) {
		case *types.Func:
			to = obj.Origin().FullName()
		case *types.Var:
			if obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
				return true
			}
			to = variable(obj)
		default:
			return true
		}
		if refs[from] == nil {
			refs[from] = map[string]bool{}
		}
		refs[from][to] = true
		return true
	})
}

// variable is the key of the package variable v in refs.
func variable(v *types.Var) string {
	return "var " + v.Pkg().Path() + "." + v.Name()
}

// isTest is whether fn is a top-level test that go test runs: TestXxx, where Xxx does not start
// with a lower-case letter, a function of one *testing.T that answers nothing.
func isTest(fn *types.Func) bool {
	rest, ok := strings.CutPrefix(fn.Name(), "Test")
	if !ok {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(rest); rest != "" && unicode.IsLower(r) {
		return false
	}
	sig := fn.Signature()
	if sig.Recv() != nil || sig.TypeParams().Len() != 0 || sig.Params().Len() != 1 || sig.Results().Len() != 0 {
		return false
	}
	ptr, ok := types.Unalias(sig.Params().At(0).Type()).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing" && named.Obj().Name() == "T"
}
