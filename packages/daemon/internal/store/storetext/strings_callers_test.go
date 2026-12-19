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
// record.StepRef has no constructor outside record: record makes one only from a run it
// stored or read back (StartRun, Run, OpenRuns, LatestRun), so its task and kind are stored text.
var parserClean = map[string]string{
	daemonModule + "internal/ghrepo.Repository": "ghrepo.Parse",
	daemonModule + "internal/record.StepRef":    "record's stored runs",
}

// The private fields of a cleaned value cannot be changed. These are the
// types already reached there and why they are not stored text.
var allowedPrivateTypes = map[string]string{
	"*time.Location": "time.Time's location is timezone metadata, not stored text",
	"time.Time":      "a time is stored as a timestamp, not its private location data",
	"sync.Mutex":     "a mutex contains synchronization state, not text",
	"bool":           "a boolean contains no text",
	"int":            "an integer contains no text",
	"int64":          "an integer contains no text",
	"uint64":         "an integer contains no text",
	"func()":         "a function is a runtime callback, not stored text",
	"func(" + daemonModule + "internal/wakepace.Let)":  "a function is a runtime callback, not stored text",
	daemonModule + "internal/wakepace.Queue":           "a queue is an integer pacing class",
	daemonModule + "internal/wakepace.placeState":      "a place state is an integer pacing state",
	daemonModule + "internal/wakepace.Joined":          "joined is pacing counts and a timestamp",
	daemonModule + "internal/wakepace.Let":             "let is pacing counts and timestamps",
	"*" + daemonModule + "internal/wakepace.keptToken": "a kept token is a runtime pacing handle",
	"*" + daemonModule + "internal/wakepace.Pacer":     "a pacer is a runtime pacing handle",
	"*" + daemonModule + "internal/supervise.Machine":  "the holder is a runtime machine identity, not stored text",
	"*" + daemonModule + "internal/supervise.sending":  "a send is the runtime identity of one attempt, compared by pointer, not stored text",
}

type textWalker struct {
	concrete []*types.Named
	bad      map[string]bool
	parsers  map[string]bool
	allowed  map[string]bool
}

// canHoldText checks behind an unexported field, including fields reflection
// cannot enter. Cycles are cut only along the current path.
func canHoldText(typ types.Type, active map[types.Type]bool) bool {
	typ = types.Unalias(typ)
	if active[typ] {
		return false
	}
	active[typ] = true
	defer delete(active, typ)
	if named, ok := typ.(*types.Named); ok {
		if _, ok := parserClean[named.String()]; ok {
			return false
		}
		return canHoldText(named.Underlying(), active)
	}
	switch typ := typ.(type) {
	case *types.Basic:
		return typ.Info()&types.IsString != 0
	case *types.Pointer:
		return canHoldText(typ.Elem(), active)
	case *types.Array:
		return canHoldText(typ.Elem(), active)
	case *types.Slice:
		return canHoldText(typ.Elem(), active)
	case *types.Map:
		return canHoldText(typ.Key(), active) || canHoldText(typ.Elem(), active)
	case *types.Struct:
		for i := range typ.NumFields() {
			if canHoldText(typ.Field(i).Type(), active) {
				return true
			}
		}
		return false
	case *types.Interface:
		errorType := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
		return !types.Implements(typ, errorType)
	case *types.Signature, *types.Chan:
		// Strings cannot inspect a function's closure or values held by a channel.
		return false
	default:
		// Unknown type forms must not silently pass this check.
		return true
	}
}

func (w *textWalker) walk(typ types.Type, path string, root bool, active map[types.Type]bool) {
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
			w.walk(named.Underlying(), path, root, active)
			return
		}
		typ = named.Underlying()
	}
	switch typ := typ.(type) {
	case *types.Pointer:
		w.walk(typ.Elem(), path+"*", root, active)
	case *types.Array:
		w.walk(typ.Elem(), path+"[]", root, active)
	case *types.Slice:
		w.walk(typ.Elem(), path+"[]", root, active)
	case *types.Map:
		w.walk(typ.Key(), path+"[key]", root, active)
		w.walk(typ.Elem(), path+"[value]", root, active)
	case *types.Interface:
		errorType := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
		if !root && types.Implements(typ, errorType) {
			return
		}
		if !root {
			w.bad["unaccounted interface: "+path] = true
			return
		}
		if typ.NumMethods() == 0 {
			w.bad["unaccounted root interface: "+path] = true
			return
		}
		matched := false
		for _, named := range w.concrete {
			matched = matched || types.Implements(named, typ) || types.Implements(types.NewPointer(named), typ)
			if types.Implements(named, typ) {
				w.walk(named, path+"("+named.String()+")", false, active)
			}
			if types.Implements(types.NewPointer(named), typ) {
				w.walk(types.NewPointer(named), path+"(*"+named.String()+")", false, active)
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
				if named, ok := types.Unalias(f.Type()).(*types.Named); ok {
					if _, clean := parserClean[named.String()]; clean {
						w.parsers[named.String()] = true
						continue
					}
				}
				if iface, ok := types.Unalias(f.Type()).Underlying().(*types.Interface); ok {
					if !types.Implements(iface, types.Universe.Lookup("error").Type().Underlying().(*types.Interface)) {
						w.bad["unaccounted interface: "+fieldPath] = true
					}
					continue
				}
				name := f.Type().String()
				if reason, ok := allowedPrivateTypes[name]; ok && reason != "" {
					w.allowed[name] = true
					continue
				}
				if canHoldText(f.Type(), map[types.Type]bool{}) {
					w.bad["unexported field can hold text: "+fieldPath+" ("+name+")"] = true
				} else {
					w.bad["unaccounted private type: "+fieldPath+" ("+name+")"] = true
				}
				continue
			}
			w.walk(f.Type(), fieldPath, false, active)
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
	w := textWalker{bad: make(map[string]bool), parsers: make(map[string]bool), allowed: make(map[string]bool)}
	seen := make(map[*types.Named]bool)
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
		}
	}
	if len(w.concrete) == 0 {
		t.Fatal("UNKNOWN: no named production types found")
	}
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
				w.walk(typ, typ.String(), true, map[types.Type]bool{})
				return true
			})
		}
	}
	// Eight callers: the ninth, the child routes' answer in api/architect.go, went with those routes.
	if calls < 8 {
		t.Errorf("UNKNOWN: found %d storetext.Strings calls, want at least 8", calls)
	}
	for name := range parserClean {
		if !w.parsers[name] {
			t.Errorf("UNKNOWN: parser-clean type %s was not reached", name)
		}
	}
	for name := range allowedPrivateTypes {
		if !w.allowed[name] {
			t.Errorf("UNKNOWN: allowed private type %s was not reached", name)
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
