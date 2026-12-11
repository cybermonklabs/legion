package storetext

import (
	"go/ast"
	"go/types"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

const daemonModule = "github.com/sjawhar/legion/daemon/"

// These types have private strings, but their constructors admit only storable text.
// TestParseRefusesNulAndInvalidUTF8 checks ghrepo.Parse, the constructor for Repository.
var parserClean = map[string]string{
	daemonModule + "internal/ghrepo.Repository": "ghrepo.Parse",
}

// GraphQLError.Path comes from json.Unmarshal, which produces these values recursively.
var jsonFields = map[string]string{
	daemonModule + "internal/githubrest.GraphQLError.Path": "githubrest.exchange/json.Unmarshal",
}

type textWalker struct {
	concrete []*types.Named
	bad      map[string]bool
	parsers  map[string]bool
	jsonSeen map[string]bool
}

func (w *textWalker) walk(typ types.Type, path, field string, root, jsonValue bool, active map[types.Type]bool) {
	typ = types.Unalias(typ)
	if active[typ] {
		return
	}
	active[typ] = true
	defer delete(active, typ)
	if named, ok := typ.(*types.Named); ok {
		if _, ok := parserClean[named.String()]; ok {
			w.parsers[named.String()] = true
			return
		}
		if _, ok := named.Underlying().(*types.Interface); !ok {
			w.walk(named.Underlying(), path, named.String(), root, jsonValue, active)
			return
		}
		typ = named.Underlying()
	}
	switch typ := typ.(type) {
	case *types.Pointer:
		w.walk(typ.Elem(), path+"*", field, root, jsonValue, active)
	case *types.Array:
		w.walk(typ.Elem(), path+"[]", field, root, jsonValue, active)
	case *types.Slice:
		w.walk(typ.Elem(), path+"[]", field, root, jsonValue, active)
	case *types.Map:
		w.walk(typ.Key(), path+"[key]", field, root, jsonValue, active)
		w.walk(typ.Elem(), path+"[value]", field, root, jsonValue, active)
	case *types.Interface:
		errorType := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
		if types.Implements(typ, errorType) {
			return
		}
		if !root {
			if !jsonValue {
				if _, ok := jsonFields[field]; !ok || typ.NumMethods() != 0 {
					w.bad["unaccounted interface: "+path] = true
					return
				}
				w.jsonSeen[field] = true
			}
			// encoding/json uses nil, bool, float64, string, []any and map[string]any.
			// The active set ends the recursive slice and map cases after checking their shape.
			for _, value := range []types.Type{types.Typ[types.Bool], types.Typ[types.Float64], types.Typ[types.String], types.NewSlice(typ), types.NewMap(types.Typ[types.String], typ)} {
				w.walk(value, path+"(JSON)", field, false, true, active)
			}
			return
		}
		if typ.NumMethods() == 0 {
			w.bad["unaccounted root interface: "+path] = true
			return
		}
		matched := false
		for _, named := range w.concrete {
			matched = matched || types.Implements(named, typ) || types.Implements(types.NewPointer(named), typ)
			if types.Implements(named, typ) && !types.Implements(named, errorType) {
				w.walk(named, path+"("+named.String()+")", "", false, false, active)
			}
			if types.Implements(types.NewPointer(named), typ) && !types.Implements(types.NewPointer(named), errorType) {
				w.walk(types.NewPointer(named), path+"(*"+named.String()+")", "", false, false, active)
			}
		}
		if !matched {
			w.bad["no module implementation of interface: "+path] = true
		}
	case *types.Struct:
		for i := range typ.NumFields() {
			f := typ.Field(i)
			fieldPath := path + "." + f.Name()
			if !f.Exported() {
				if basic, ok := f.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
					w.bad["unexported string field: "+fieldPath] = true
				}
				continue
			}
			w.walk(f.Type(), fieldPath, field+"."+f.Name(), false, false, active)
		}
	case *types.TypeParam:
		w.bad["unaccounted type parameter: "+path] = true
	}
}

// TestEveryTypeThatStringsCleansHasNoUnexportedStringField checks each production
// call, expanding its interface argument to the module's named implementations.
func TestEveryTypeThatStringsCleansHasNoUnexportedStringField(t *testing.T) {
	t.Parallel()
	cfg := &packages.Config{
		Dir: testcheckout.In(t, "../../.."),
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax |
			packages.NeedImports | packages.NeedDeps,
	}
	loaded, err := packages.Load(cfg, daemonModule+"...")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) == 0 {
		t.Fatal("UNKNOWN: no production packages loaded")
	}
	var loadErrors []string
	packages.Visit(loaded, nil, func(p *packages.Package) {
		for _, issue := range p.Errors {
			loadErrors = append(loadErrors, issue.Error())
		}
	})
	if len(loadErrors) != 0 {
		t.Fatalf("load production packages: %s", strings.Join(loadErrors, "\n"))
	}
	w := textWalker{bad: make(map[string]bool), parsers: make(map[string]bool), jsonSeen: make(map[string]bool)}
	seen := make(map[*types.Named]bool)
	var graphQLError types.Type
	for _, p := range loaded {
		if p.TypesInfo == nil || !strings.HasPrefix(p.PkgPath, daemonModule) {
			continue
		}
		for _, obj := range p.TypesInfo.Defs {
			name, ok := obj.(*types.TypeName)
			if !ok || name.IsAlias() {
				continue
			}
			named, ok := name.Type().(*types.Named)
			if !ok || seen[named] {
				continue
			}
			seen[named] = true
			if _, isInterface := named.Underlying().(*types.Interface); !isInterface {
				w.concrete = append(w.concrete, named)
			}
			if named.String() == daemonModule+"internal/githubrest.GraphQLError" {
				graphQLError = named
			}
		}
	}
	if len(w.concrete) == 0 || graphQLError == nil {
		t.Fatal("UNKNOWN: named production types or GraphQLError not found")
	}
	// The error field is a leaf; also check the declared JSON row itself, even
	// when GraphQLError is reachable only through such a field.
	w.walk(graphQLError, graphQLError.String(), "", false, false, map[types.Type]bool{})
	calls := 0
	for _, p := range loaded {
		if p.TypesInfo == nil {
			continue
		}
		for _, file := range p.Syntax {
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				fun := call.Fun
				for {
					switch node := fun.(type) {
					case *ast.IndexExpr:
						fun = node.X
					case *ast.IndexListExpr:
						fun = node.X
					case *ast.ParenExpr:
						fun = node.X
					default:
						goto unwrapped
					}
				}
			unwrapped:
				var obj types.Object
				switch fun := fun.(type) {
				case *ast.SelectorExpr:
					obj = p.TypesInfo.Uses[fun.Sel]
				case *ast.Ident:
					obj = p.TypesInfo.Uses[fun]
				}
				if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != daemonModule+"internal/store/storetext" || obj.Name() != "Strings" {
					return true
				}
				if len(call.Args) != 1 || p.TypesInfo.TypeOf(call.Args[0]) == nil {
					t.Errorf("%s: Strings argument type unavailable", p.Fset.Position(call.Pos()))
					return true
				}
				typ := p.TypesInfo.TypeOf(call.Args[0])
				calls++
				w.walk(typ, typ.String(), "", true, false, map[types.Type]bool{})
				return true
			})
		}
	}
	if calls < 9 {
		t.Errorf("UNKNOWN: found %d storetext.Strings calls, want at least 9", calls)
	}
	for name := range parserClean {
		if !w.parsers[name] {
			t.Errorf("UNKNOWN: parser-clean type %s was not reached", name)
		}
	}
	for name := range jsonFields {
		if !w.jsonSeen[name] {
			t.Errorf("UNKNOWN: JSON field %s was not reached", name)
		}
	}
	var paths []string
	for path := range w.bad {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		t.Error(path)
	}
}
