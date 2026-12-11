package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// The listener target carries the module tree as data. Read only production files: test-only
// adapters and constructors are not part of any inventory below.
func cacheSources(t *testing.T) (*token.FileSet, map[string][]*ast.File) {
	t.Helper()
	positions := token.NewFileSet()
	packages := map[string][]*ast.File{}
	const root = "../.."
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(positions, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		directory, err := filepath.Rel(root, filepath.Dir(name))
		if err != nil {
			return err
		}
		directory = filepath.ToSlash(directory)
		packages[directory] = append(packages[directory], file)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) == 0 {
		t.Fatal("the listener's runfiles contain no production source")
	}
	return positions, packages
}

func cacheDeclName(decl ast.Decl) string {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return "package declaration"
	}
	if fn.Recv == nil {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	if index, ok := receiver.(*ast.IndexExpr); ok {
		receiver = index.X
	}
	return types.ExprString(receiver) + "." + fn.Name.Name
}

func cacheSourceSite(positions *token.FileSet, file *ast.File, decl ast.Decl) string {
	name, _ := filepath.Rel("../..", positions.Position(file.Pos()).Filename)
	return filepath.ToSlash(name) + " " + cacheDeclName(decl)
}

func cacheImports(file *ast.File) map[string]string {
	imports := map[string]string{}
	for _, spec := range file.Imports {
		importPath, _ := strconv.Unquote(spec.Path.Value)
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = importPath
	}
	return imports
}

// cacheModule is the module the walked sources belong to: an import under it names the package
// of the walked directory below it.
const cacheModule = "github.com/sjawhar/envoy"

// cacheTypes type-checks the walked production packages from their sources, each import of a
// module package resolved to that package checked the same way, so a type declared, embedded or
// named across the module's packages is the real one. Only an import from outside the module is
// an empty package: a type declared through one is invalid, and a method lookup through it finds
// nothing, so such a type can neither hide an adapter nor pass for one.
type cacheTypes struct {
	positions *token.FileSet
	sources   map[string][]*ast.File
	checked   map[string]*types.Package
}

func (c *cacheTypes) Import(importPath string) (*types.Package, error) {
	if importPath == "unsafe" {
		return types.Unsafe, nil
	}
	if pkg := c.checked[importPath]; pkg != nil {
		return pkg, nil
	}
	directory, inModule := strings.CutPrefix(importPath, cacheModule+"/")
	files := c.sources[directory]
	if !inModule || len(files) == 0 {
		pkg := types.NewPackage(importPath, path.Base(importPath))
		pkg.MarkComplete()
		c.checked[importPath] = pkg
		return pkg, nil
	}
	// An empty package stands in while this one is checked, so an import cycle, which the go
	// command refuses anyway, ends rather than recursing.
	placeholder := types.NewPackage(importPath, files[0].Name.Name)
	placeholder.MarkComplete()
	c.checked[importPath] = placeholder
	config := types.Config{Importer: c, IgnoreFuncBodies: true, Error: func(error) {}}
	pkg, _ := config.Check(importPath, c.positions, files, nil)
	if pkg == nil {
		pkg = placeholder
	}
	c.checked[importPath] = pkg
	return pkg, nil
}

// cacheImplements reports whether the method set of typ holds every method of contract with the
// contract's own signature, declared on the type or promoted from a type it embeds. A method must
// be found: unlike types.Implements, which counts a type whose definition is invalid as an
// implementation to avoid follow-on errors, an invalid type implements nothing here.
func cacheImplements(typ types.Type, contract *types.Interface) bool {
	for index := range contract.NumMethods() {
		method := contract.Method(index)
		object, _, _ := types.LookupFieldOrMethod(typ, false, method.Pkg(), method.Name())
		found, ok := object.(*types.Func)
		if !ok || !types.Identical(found.Type(), method.Type()) {
			return false
		}
	}
	return true
}

// requireCacheAdapterInventory fails the test unless the rows name every production type whose
// method set, its pointer's included, implements internal/kvwatch's own Cache interface, and no
// other.
func requireCacheAdapterInventory(t *testing.T) {
	t.Helper()
	positions, packages := cacheSources(t)
	module := &cacheTypes{positions: positions, sources: packages, checked: map[string]*types.Package{}}
	protocol, _ := module.Import(cacheModule + "/internal/kvwatch")
	object, _ := protocol.Scope().Lookup("Cache").(*types.TypeName)
	if object == nil {
		t.Fatal("internal/kvwatch declares no Cache type")
	}
	contract, ok := object.Type().Underlying().(*types.Interface)
	if !ok || contract.NumMethods() == 0 {
		t.Fatalf("kvwatch.Cache is %v, want an interface with its methods", object.Type().Underlying())
	}
	var found, listed []string
	for directory := range packages {
		pkg, _ := module.Import(cacheModule + "/" + directory)
		for _, name := range pkg.Scope().Names() {
			object, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || object.IsAlias() {
				continue
			}
			named, ok := object.Type().(*types.Named)
			if !ok {
				continue
			}
			if _, isInterface := named.Underlying().(*types.Interface); isInterface {
				continue
			}
			if cacheImplements(types.NewPointer(named), contract) {
				found = append(found, directory+"."+name)
			}
		}
	}
	for _, row := range cacheResumeRows {
		listed = append(listed, row.adapter)
	}
	slices.Sort(found)
	slices.Sort(listed)
	if !slices.Equal(found, listed) {
		t.Fatalf("production Cache implementations are %v, rows name %v; give each real adapter a lifecycle row", found, listed)
	}
}

func requireWatcherInventory(t *testing.T) {
	t.Helper()
	positions, packages := cacheSources(t)
	var found, listed []string
	ages := map[string][]string{}
	for _, files := range packages {
		for _, file := range files {
			imports := cacheImports(file)
			for _, decl := range file.Decls {
				site := cacheSourceSite(positions, file, decl)
				ast.Inspect(decl, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					selector, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					alias, ok := selector.X.(*ast.Ident)
					if !ok || imports[alias.Name] != "github.com/sjawhar/envoy/internal/kvwatch" {
						return true
					}
					switch selector.Sel.Name {
					case "New":
						found = append(found, site)
					case "WithResumeAge":
						if len(call.Args) == 1 {
							ages[site] = append(ages[site], types.ExprString(call.Args[0]))
						}
					}
					return true
				})
			}
		}
	}
	for _, row := range cacheResumeRows {
		listed = append(listed, row.site)
	}
	slices.Sort(found)
	slices.Sort(listed)
	if !slices.Equal(found, listed) {
		t.Fatalf("production New sites are %v, rows name %v; give each watcher its owning move/repair route", found, listed)
	}
	// Finite ages must remain tied to the collector constant, not a second copied duration.
	want := map[string]string{
		"interest registry":   "interestMarkerPurgeAge",
		"role claims":         "roleMarkerPurgeAge",
		"session registry":    "kvwatch.NoMarkerPurge",
		"known session store": "kvchunk.MarkerGrace",
		"cistore":             "kvwatch.NoMarkerPurge",
		"ci verify requests":  "kvwatch.NoMarkerPurge",
	}
	for _, row := range cacheResumeRows {
		expected, declared := want[row.name]
		if !declared {
			t.Errorf("%s declares no expected resume age; name the constant its watcher resumes within", row.name)
		} else if !slices.Equal(ages[row.site], []string{expected}) {
			t.Errorf("%s configures resume ages %v, want %s", row.name, ages[row.site], expected)
		}
	}
}

type markerPurgeRow struct {
	site, bucket, agePackage, ageConstant string
}

func requireMarkerPurgeInventory(t *testing.T) {
	t.Helper()
	rows := []markerPurgeRow{
		{"internal/store/interest_markers.go markerCollector.pass PurgeStream", bus.InterestBucket, "internal/store", "interestMarkerPurgeAge"},
		// The role collector's seam and raw send each cover both floor and sequence-bounded subject forms.
		{"internal/store/role_markers.go markerCollector.purgeRoleMarkers PurgeStream", bus.RoleClaimBucket, "internal/store", "roleMarkerPurgeAge"},
		{"internal/store/role_markers.go requestMarkerPurge RequestWithContext", bus.RoleClaimBucket, "internal/store", "roleMarkerPurgeAge"},
		{"internal/kvchunk/markers.go PurgeMarkers Purge", bus.KnownSessionBucket, "internal/kvchunk", "MarkerGrace"},
		{"internal/session/known_chunks.go KnownSessions.purgeChunkMarkers PurgeMarkers", bus.KnownSessionBucket, "internal/kvchunk", "MarkerGrace"},
		{"internal/bus/stream.go purgeLegacyRoleMessages PurgeStream", "", "", ""},
		{"internal/bus/kv.go KeyValue.Purge Purge", "", "", ""},
		{"internal/bus/reconnecting.go namedRequests.PurgeStream PurgeStream", "", "", ""},
		{"internal/bus/refusal_reads.go refusalReads.PurgeStream PurgeStream", "", "", ""},
		{"internal/bus/requests_under.go contextRequests.PurgeStream PurgeStream", "", "", ""},
	}
	positions, packages := cacheSources(t)
	var found, listed []string
	for directory, files := range packages {
		// RacedKeyValue is a fault-injection fixture, not a production purge authority.
		if strings.HasPrefix(directory, "internal/testnats") {
			continue
		}
		for _, file := range files {
			for _, decl := range file.Decls {
				// Raw sends use a literal subject or literal-prefix concatenation, directly or
				// through one local assignment. No other subject construction is resolved here.
				subjects := map[string]ast.Expr{}
				ast.Inspect(decl, func(node ast.Node) bool {
					if assign, ok := node.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 && len(assign.Rhs) == 1 {
						if name, ok := assign.Lhs[0].(*ast.Ident); ok {
							subjects[name.Name] = assign.Rhs[0]
						}
					}
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					selector, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					switch selector.Sel.Name {
					case "PurgeStream", "Purge", "PurgeMarkers":
					case "RequestWithContext":
						if len(call.Args) < 2 {
							return true
						}
						subject := call.Args[1]
						if name, ok := subject.(*ast.Ident); ok {
							subject = subjects[name.Name]
						}
						if joined, ok := subject.(*ast.BinaryExpr); ok && joined.Op == token.ADD {
							subject = joined.X
						}
						literal, ok := subject.(*ast.BasicLit)
						if !ok || literal.Kind != token.STRING {
							return true
						}
						prefix, err := strconv.Unquote(literal.Value)
						if err != nil || !strings.HasPrefix(prefix, "$JS.API.STREAM.PURGE.") {
							return true
						}
					default:
						return true
					}
					found = append(found, cacheSourceSite(positions, file, decl)+" "+selector.Sel.Name)
					return true
				})
			}
		}
	}
	for _, row := range rows {
		listed = append(listed, row.site)
	}
	slices.Sort(found)
	slices.Sort(listed)
	if !slices.Equal(found, listed) {
		t.Fatalf("production purge calls are %v, rows name %v; every new purge needs its bucket and retention age", found, listed)
	}
	for _, row := range rows {
		if row.bucket == "" {
			continue
		}
		age := cacheDurationConstant(t, packages, row.agePackage, row.ageConstant)
		for _, watcher := range cacheResumeRows {
			if watcher.bucket == row.bucket && age < watcher.age {
				t.Errorf("%s purges at %s before %s's resume age %s", row.site, age, watcher.name, watcher.age)
			}
		}
	}
	for _, row := range cacheResumeRows {
		if row.age == kvwatch.NoMarkerPurge {
			continue
		}
		var pkg, name string
		switch row.name {
		case "interest registry":
			pkg, name = "internal/store", "interestMarkerPurgeAge"
		case "role claims":
			pkg, name = "internal/store", "roleMarkerPurgeAge"
		case "known session store":
			pkg, name = "internal/kvchunk", "MarkerGrace"
		default:
			t.Errorf("%s has the finite resume age %s, and this check names no retention constant for it; name the constant its collector purges at", row.name, row.age)
			continue
		}
		if got := cacheDurationConstant(t, packages, pkg, name); got != row.age {
			t.Errorf("%s's retention constant is %s, inventory age is %s", row.name, got, row.age)
		}
	}
}

// Evaluate the simple expressions used by the actual retention constants. Unknown syntax fails
// instead of silently retaining a copied test value.
func cacheDurationConstant(t *testing.T, packages map[string][]*ast.File, directory, name string) time.Duration {
	t.Helper()
	var evaluate func(ast.Expr) time.Duration
	evaluate = func(expr ast.Expr) time.Duration {
		switch expr := expr.(type) {
		case *ast.BasicLit:
			value, err := strconv.ParseInt(expr.Value, 0, 64)
			if err != nil {
				t.Fatal(err)
			}
			return time.Duration(value)
		case *ast.ParenExpr:
			return evaluate(expr.X)
		case *ast.BinaryExpr:
			a, b := evaluate(expr.X), evaluate(expr.Y)
			switch expr.Op {
			case token.MUL:
				return a * b
			case token.ADD:
				return a + b
			case token.SUB:
				return a - b
			case token.QUO:
				return a / b
			}
		case *ast.SelectorExpr:
			switch types.ExprString(expr) {
			case "time.Second":
				return time.Second
			case "time.Minute":
				return time.Minute
			case "time.Hour":
				return time.Hour
			case "bus.RequestTimeout":
				return bus.RequestTimeout
			case "math.MaxInt64":
				return time.Duration(math.MaxInt64)
			}
		}
		t.Fatalf("cannot evaluate retention expression %s", types.ExprString(expr))
		return 0
	}
	for _, file := range packages[directory] {
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				for index, id := range value.Names {
					if id.Name == name && index < len(value.Values) {
						return evaluate(value.Values[index])
					}
				}
			}
		}
	}
	t.Fatalf("no production constant %s.%s", directory, name)
	return 0
}
