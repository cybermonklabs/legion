package api

// going_route_landings_test.go answers one question the route table cannot: does the handler of
// a route an approved plan row calls record that row's outcome? A row lands only where the
// handler, in the route's own transaction, calls goingRouteMutation.keep (through keepIssue,
// keepFollower, keepSetting or the mutation itself). Without that call the run refuses the row
// with "the canonical route did not record the row's outcome", so an operation bound to such a
// route is not built, whatever the registry says.
//
// The walk reads this package's own sources. Where it cannot read them it says so and fails:
// an inventory that enumerated nothing must never read as a clean one.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// goingLandingMarkers are the methods of goingRouteMutation that record a plan row's landing,
// and goingLandingHolders the names the handlers hold that mutation under. A call of one on the
// other is the one shape this walk reads as recording a row.
var (
	goingLandingMarkers = []string{"keep", "keepIssue", "keepFollower", "keepSetting"}
	goingLandingHolders = []string{"m", "mutation"}
)

// goingPackageDirectories are where this package's sources stand: the package's own directory
// under `go test`, and its workspace path under a Bazel runfiles tree.
var goingPackageDirectories = []string{".", filepath.FromSlash("packages/envoy/internal/dispatch/api")}

// EveryBoundRouteRecordsItsRow holds every route the command bar's operations bind to a handler
// that records the row's outcome.
func EveryBoundRouteRecordsItsRow(t *testing.T) {
	t.Helper()
	sources := goingPackageSources(t)
	handlers := goingRouteHandlers(t, sources)
	records := goingHandlersThatRecord(sources)
	bound := goingBoundRouteNames()
	if len(bound) == 0 {
		t.Fatal("the registry binds no route, so this walk asserts nothing")
	}
	var missing, unread []string
	for _, name := range bound {
		handler, found := handlers[name]
		if !found {
			unread = append(unread, name+": no routeRow of this package declares its handler")
			continue
		}
		if !records[handler] {
			missing = append(missing, name+": its handler "+handler+" records no plan row's outcome, so an approved row on it cannot land")
		}
	}
	sort.Strings(missing)
	sort.Strings(unread)
	for _, line := range unread {
		t.Errorf("the walk could not read a bound route's handler, %s", line)
	}
	for _, line := range missing {
		t.Errorf("%s", line)
	}
}

// BoundRouteLandingControls breaks the walk one fault at a time and holds it to naming each.
func BoundRouteLandingControls(t *testing.T) {
	t.Helper()
	sources := goingPackageSources(t)
	records := goingHandlersThatRecord(sources)
	if len(records) == 0 {
		t.Fatal("no handler of this package records a landing, so the walk above asserts nothing")
	}
	if !records["writeProjectAccess"] {
		t.Error("writeProjectAccess records no landing, and the access routes are bound: the walk reads the wrong names")
	}
	if records["getProjectAccess"] {
		t.Error("getProjectAccess reads a project and writes nothing, yet the walk says it records a landing")
	}
	handlers := goingRouteHandlers(t, sources)
	if handlers["PUT /api/v2/projects/{key}/access"] != "putProjectAccess" {
		t.Errorf("the walk reads the access route's handler as %q, want putProjectAccess",
			handlers["PUT /api/v2/projects/{key}/access"])
	}
}

func goingBoundRouteNames() []string {
	var names []string
	for _, tool := range goingtools.Writes() {
		for _, route := range tool.Routes {
			name := route.Method + " " + route.Pattern
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func goingPackageSources(t *testing.T) []*ast.File {
	t.Helper()
	for _, directory := range goingPackageDirectories {
		entries, err := os.ReadDir(directory)
		if err != nil {
			continue
		}
		set := token.NewFileSet()
		var files []*ast.File
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(set, filepath.Join(directory, name), nil, 0)
			if err != nil {
				t.Fatalf("read %s: %v", filepath.Join(directory, name), err)
			}
			files = append(files, parsed)
		}
		if len(files) != 0 {
			return files
		}
	}
	t.Fatalf("the walk read no source of this package in any of %v, so it can say nothing about any route", goingPackageDirectories)
	return nil
}

// goingHandlersThatRecord names every function of this package that reaches a call recording a
// plan row's landing, through any number of calls to functions of this package.
func goingHandlersThatRecord(files []*ast.File) map[string]bool {
	calls, direct := map[string][]string{}, map[string]bool{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			name := function.Name.Name
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch called := call.Fun.(type) {
				case *ast.Ident:
					calls[name] = append(calls[name], called.Name)
				case *ast.SelectorExpr:
					calls[name] = append(calls[name], called.Sel.Name)
					held, holds := called.X.(*ast.Ident)
					if holds && slices.Contains(goingLandingHolders, held.Name) && slices.Contains(goingLandingMarkers, called.Sel.Name) {
						direct[name] = true
					}
				}
				return true
			})
		}
	}
	records := map[string]bool{}
	var reaches func(name string, seen map[string]bool) bool
	reaches = func(name string, seen map[string]bool) bool {
		if answer, known := records[name]; known {
			return answer
		}
		if seen[name] {
			return false
		}
		seen[name] = true
		if direct[name] {
			records[name] = true
			return true
		}
		for _, called := range calls[name] {
			if reaches(called, seen) {
				records[name] = true
				return true
			}
		}
		return false
	}
	for name := range calls {
		if reaches(name, map[string]bool{}) {
			records[name] = true
		}
	}
	return records
}

// goingRouteHandlers reads, from every routeRow this package declares, the handler each route
// of /api/v2 is served by.
func goingRouteHandlers(t *testing.T, files []*ast.File) map[string]string {
	t.Helper()
	handlers := map[string]string{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if name, ok := literal.Type.(*ast.Ident); !ok || name.Name != "routeRow" {
				return true
			}
			method, pattern, handler := "", "", ""
			for _, element := range literal.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				key, named := pair.Key.(*ast.Ident)
				if !ok || !named {
					continue
				}
				switch key.Name {
				case "Method":
					method = goingHTTPMethod(pair.Value)
				case "Pattern":
					pattern = goingStringValue(pair.Value)
				case "Handler":
					if selected, ok := pair.Value.(*ast.SelectorExpr); ok {
						handler = selected.Sel.Name
					}
				}
			}
			if method != "" && pattern != "" && handler != "" {
				handlers[method+" /api/v2"+pattern] = handler
			}
			return true
		})
	}
	return handlers
}

func goingHTTPMethod(value ast.Expr) string {
	selected, ok := value.(*ast.SelectorExpr)
	if !ok {
		return goingStringValue(value)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if selected.Sel.Name == "Method"+strings.ToUpper(method[:1])+strings.ToLower(method[1:]) {
			return method
		}
	}
	return ""
}

func goingStringValue(value ast.Expr) string {
	literal, ok := value.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	return strings.Trim(literal.Value, `"`)
}
