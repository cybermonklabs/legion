package textcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
)

// readerSite is one function of the daemon that a reader list of this package holds (the news
// ledger's, news_ledger_test.go): the file it is in, relative to the module root, and its name, a
// method's prefixed with its receiver type.
type readerSite struct{ file, fn string }

// loadedDaemonModule caches one packages.Load of the daemon's non-test packages and its declared
// test names across all typed reader inventory tests in this package.
type loadedDaemonModule struct {
	once         sync.Once
	loaded       []*packages.Package
	absoluteRoot string
	declared     map[string]bool
	err          error
}

var sharedDaemonModule loadedDaemonModule

// loadDaemonModule loads the daemon's non-test packages with full type info and its declared top-level
// test names once per test binary, shared by every typed reader inventory in this package.
func loadDaemonModule(t *testing.T) ([]*packages.Package, string, map[string]bool) {
	t.Helper()
	sharedDaemonModule.once.Do(func() {
		root := filepath.Join("..", "..")
		loaded, err := packages.Load(&packages.Config{
			Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
			Dir:  root,
		}, "./...")
		if err != nil {
			sharedDaemonModule.err = fmt.Errorf("UNKNOWN: load the daemon's packages: %w", err)
			return
		}
		for _, pkg := range loaded {
			for _, loadErr := range pkg.Errors {
				sharedDaemonModule.err = fmt.Errorf("UNKNOWN: load %s: %w", pkg.PkgPath, loadErr)
				return
			}
		}
		absoluteRoot, err := filepath.Abs(root)
		if err != nil {
			sharedDaemonModule.err = err
			return
		}
		declared, err := readDeclaredTests(root)
		if err != nil {
			sharedDaemonModule.err = fmt.Errorf("read the daemon's test files: %w", err)
			return
		}
		sharedDaemonModule.loaded = loaded
		sharedDaemonModule.absoluteRoot = absoluteRoot
		sharedDaemonModule.declared = declared
	})
	if sharedDaemonModule.err != nil {
		t.Fatal(sharedDaemonModule.err)
	}
	return sharedDaemonModule.loaded, sharedDaemonModule.absoluteRoot, sharedDaemonModule.declared
}

// inventoryWording names the error templates a typed reader inventory reports when a table row is
// missing from source, its count drifts, its test list is empty, or an unlisted site is found.
type inventoryWording struct {
	missing  string
	count    string
	noTest   string
	unlisted string
}

// inventoryReader is what a typed reader inventory pins for one site (checkReaderInventory): how
// many times the function reads, and the behaviour tests that hold what the site does with it.
type inventoryReader struct {
	calls int
	tests []string
}

// checkReaderInventory walks the daemon's non-test packages once, counts matching AST nodes per
// declaration (package-level declarations too when includePackageLevel is true), and checks the
// counts and named tests against table.
func checkReaderInventory(t *testing.T, table map[readerSite]inventoryReader, includePackageLevel bool,
	inspect func(site readerSite, info *types.Info, node ast.Node) bool, wording inventoryWording) {
	t.Helper()
	loaded, absoluteRoot, declared := loadDaemonModule(t)
	found := map[readerSite]int{}
	for _, pkg := range loaded {
		for _, file := range pkg.Syntax {
			relative, err := filepath.Rel(absoluteRoot, pkg.Fset.Position(file.Pos()).Filename)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				site := readerSite{file: filepath.ToSlash(relative), fn: "(package level)"}
				node := ast.Node(decl)
				if fn, ok := decl.(*ast.FuncDecl); ok {
					if fn.Body == nil {
						continue
					}
					site.fn, node = functionName(fn), fn.Body
				} else if !includePackageLevel {
					continue
				}
				ast.Inspect(node, func(node ast.Node) bool {
					if inspect(site, pkg.TypesInfo, node) {
						found[site]++
					}
					return true
				})
			}
		}
	}

	for _, site := range sortedSites(table) {
		pinned := table[site]
		calls, reads := found[site]
		switch {
		case !reads:
			t.Errorf(wording.missing, site.file, site.fn)
		case calls != pinned.calls:
			t.Errorf(wording.count, site.file, site.fn, calls, pinned.calls)
		}
		if len(pinned.tests) == 0 {
			t.Errorf(wording.noTest, site.file, site.fn)
		}
		for _, test := range pinned.tests {
			if !declared[test] {
				t.Errorf("%s's %s names the behaviour test %s, which no test file of the daemon declares", site.file, site.fn, test)
			}
		}
	}
	for _, site := range sortedSites(found) {
		if _, pinned := table[site]; !pinned {
			t.Errorf(wording.unlisted, site.file, site.fn, found[site])
		}
	}
}

// readDeclaredTests is every top-level Test function the test files under root declare, whatever
// build tag a file carries.
func readDeclaredTests(root string) (map[string]bool, error) {
	declared := map[string]bool{}
	fset := token.NewFileSet()
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && strings.HasPrefix(entry.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				declared[fn.Name.Name] = true
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return declared, nil
}

// functionName is fn's name, a method's prefixed with its receiver type.
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// sortedSites is every key of sites, by file and then by function, so a failure lists the sites
// in one order whatever order the map walk gives.
func sortedSites[V any](sites map[readerSite]V) []readerSite {
	keys := make([]readerSite, 0, len(sites))
	for site := range sites {
		keys = append(keys, site)
	}
	slices.SortFunc(keys, func(a, b readerSite) int {
		if a.file != b.file {
			return strings.Compare(a.file, b.file)
		}
		return strings.Compare(a.fn, b.fn)
	})
	return keys
}
