// Package routegraph loads Envoy's packages into one SSA program and maps each of Dispatch's API
// routes to the functions that serve it, for the commands that walk the code a route runs: the read
// census (cmd/identifier-read-census) and the shard reach (cmd/identifier-shard-reach).
//
// The module's packages are built from their syntax and every other package from its declarations
// alone: a dependency's file keeps its declarations and loses its function bodies as it is parsed,
// so the program holds the module's code and only the signatures it calls.
package routegraph

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

// ModulePath is the module whose packages the program builds from their syntax.
const ModulePath = "github.com/sjawhar/envoy"

// APIPath is the package that declares Dispatch's API routes.
const APIPath = ModulePath + "/internal/dispatch/api"

// Program is the SSA program of a load: Infos holds the types of each module package, Packages the
// module's packages in the order the load visited them, and API the package that declares
// Dispatch's routes, nil where the load holds none.
type Program struct {
	SSA      *ssa.Program
	Infos    map[*types.Package]*types.Info
	Packages []*packages.Package
	API      *packages.Package
}

// LoadConfig is how Load loads: Dir, the module's root, absolute; Tests, whether each package of
// the patterns that is a command comes with its tests, built as the test binary builds it;
// BuildFlags and Env, the go command's (a nil Env is the process's own); and Errors, where each
// module package's load errors are written, one a line.
type LoadConfig struct {
	Dir        string
	Tests      bool
	BuildFlags []string
	Env        []string
	Errors     io.Writer
}

// Load loads patterns, every module package they reach from its syntax and each other package from
// its declarations, and builds the SSA program. With Tests, a command's test variant stands in for
// the command, as its test binary holds the command's own files too, and the generated test mains
// are left out.
func Load(cfg LoadConfig, patterns ...string) (*Program, error) {
	fset := token.NewFileSet()
	moduleDir := cfg.Dir + string(filepath.Separator)
	pcfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo |
			packages.NeedEmbedFiles | packages.NeedForTest,
		Dir:        cfg.Dir,
		Tests:      cfg.Tests,
		BuildFlags: cfg.BuildFlags,
		Env:        cfg.Env,
		Fset:       fset,
		ParseFile: func(fset *token.FileSet, filename string, src []byte) (*ast.File, error) {
			f, err := parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil || strings.HasPrefix(filename, moduleDir) {
				return f, err
			}
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					fn.Body = nil
				}
			}
			return f, nil
		},
	}
	pkgs, err := packages.Load(pcfg, patterns...)
	if err != nil {
		return nil, err
	}
	tested := map[string]bool{}
	if cfg.Tests {
		packages.Visit(pkgs, nil, func(p *packages.Package) {
			if p.Name == "main" && p.ForTest == p.PkgPath {
				tested[p.PkgPath] = true
			}
		})
	}
	// Dependencies keep their declarations alone, so ssautil would count every module package
	// ill-typed through them and build none: each module package is built from its own syntax, and
	// every other package from its types.
	prog := ssa.NewProgram(fset, ssa.InstantiateGenerics)
	out := &Program{SSA: prog, Infos: map[*types.Package]*types.Info{}}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Types == nil || strings.HasSuffix(p.PkgPath, ".test") || tested[p.PkgPath] && p.ID == p.PkgPath {
			return
		}
		importable := p.ID == p.PkgPath || tested[p.PkgPath]
		if strings.HasPrefix(p.PkgPath, ModulePath) && p.TypesInfo != nil {
			for _, e := range p.Errors {
				fmt.Fprintf(cfg.Errors, "load %s: %v\n", p.PkgPath, e)
			}
			prog.CreatePackage(p.Types, p.Syntax, p.TypesInfo, importable)
			out.Infos[p.Types] = p.TypesInfo
			out.Packages = append(out.Packages, p)
			if p.PkgPath == APIPath && p.ID == p.PkgPath {
				out.API = p
			}
			return
		}
		prog.CreatePackage(p.Types, nil, nil, importable)
	})
	prog.Build()
	return out, nil
}

// Route is one route a route file declares: its method, its pattern, the versions it is mounted
// under, and the functions its handler names.
type Route struct {
	Method, Pattern, Versions string
	Roots                     []*ssa.Function
}

// FullPatterns is each path the route is mounted at: its own pattern where that names its version,
// under /api/v2 alone for a route only that version serves, and under both versions otherwise.
func (r Route) FullPatterns() []string {
	switch {
	case strings.HasPrefix(r.Pattern, "/api/"):
		return []string{r.Pattern}
	case r.Versions == "onlyV2":
		return []string{"/api/v2" + r.Pattern}
	}
	return []string{"/api/v1" + r.Pattern, "/api/v2" + r.Pattern}
}

// Routes is each route the route files of api declare (routeDecl and routeRow literals), sorted by
// method and pattern.
func Routes(prog *ssa.Program, api *packages.Package) []Route {
	var out []Route
	info := api.TypesInfo
	for i, f := range api.Syntax {
		if !strings.HasPrefix(filepath.Base(api.CompiledGoFiles[i]), "route_") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, ok := types.Unalias(info.TypeOf(lit)).(*types.Named)
			if !ok || named.Obj().Name() != "routeDecl" && named.Obj().Name() != "routeRow" {
				return true
			}
			var r Route
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				switch key.Name {
				case "Method":
					r.Method = constString(info, kv.Value)
				case "Pattern":
					r.Pattern = constString(info, kv.Value)
				case "Versions":
					if id, ok := kv.Value.(*ast.Ident); ok {
						r.Versions = id.Name
					}
				case "Handler":
					r.Roots = handlerRoots(prog, info, kv.Value)
				}
			}
			if r.Method != "" && r.Pattern != "" && len(r.Roots) > 0 {
				out = append(out, r)
			}
			return true
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Method+out[i].Pattern < out[j].Method+out[j].Pattern })
	return out
}

func constString(info *types.Info, e ast.Expr) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	return ""
}

func handlerRoots(prog *ssa.Program, info *types.Info, e ast.Expr) []*ssa.Function {
	var obj types.Object
	switch v := e.(type) {
	case *ast.ParenExpr:
		return handlerRoots(prog, info, v.X)
	case *ast.CallExpr:
		return handlerRoots(prog, info, v.Fun)
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[v]; ok {
			obj = sel.Obj()
		} else {
			obj = info.Uses[v.Sel]
		}
	case *ast.Ident:
		obj = info.Uses[v]
	}
	if fn, ok := obj.(*types.Func); ok {
		if f := prog.FuncValue(fn); f != nil {
			return []*ssa.Function{f}
		}
	}
	return nil
}

// ServerMethod is the method name of api's server, which every route runs in where it is one of
// the route layers; nil where the server has none.
func ServerMethod(prog *ssa.Program, api *packages.Package, name string) *ssa.Function {
	obj := api.Types.Scope().Lookup("server")
	if obj == nil {
		return nil
	}
	if sel := prog.MethodSets.MethodSet(types.NewPointer(obj.Type())).Lookup(api.Types, name); sel != nil {
		return prog.MethodValue(sel)
	}
	return nil
}

// Walkable reports whether a walk enters fn: a function of the module, or a wrapper the program
// made, which calls one.
func Walkable(fn *ssa.Function) bool {
	if fn.Synthetic != "" {
		return true
	}
	p := fn.Pkg
	if p == nil && fn.Origin() != nil {
		p = fn.Origin().Pkg
	}
	return p != nil && strings.HasPrefix(p.Pkg.Path(), ModulePath)
}

// Successors is each function fn calls statically, each module function it calls on an interface
// the module declares (Implementations), each function it refers to as a value, and its closures.
func Successors(prog *ssa.Program, fn *ssa.Function, moduleTypes []types.Type) []*ssa.Function {
	var next []*ssa.Function
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			if call, ok := instr.(ssa.CallInstruction); ok {
				c := call.Common()
				if callee := c.StaticCallee(); callee != nil {
					next = append(next, callee)
				} else if c.IsInvoke() {
					next = append(next, Implementations(prog, c, moduleTypes)...)
				}
			}
			for _, op := range instr.Operands(nil) {
				if op == nil || *op == nil {
					continue
				}
				if f, ok := (*op).(*ssa.Function); ok {
					next = append(next, f)
				}
			}
		}
	}
	return append(next, fn.AnonFuncs...)
}

// Implementations is the method c invokes, on an interface the module declares, of each of
// moduleTypes that implements it.
func Implementations(prog *ssa.Program, c *ssa.CallCommon, moduleTypes []types.Type) []*ssa.Function {
	named, ok := types.Unalias(c.Value.Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !strings.HasPrefix(named.Obj().Pkg().Path(), ModulePath) {
		return nil
	}
	iface, ok := named.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	var out []*ssa.Function
	for _, t := range moduleTypes {
		if !types.Implements(t, iface) {
			continue
		}
		if sel := prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name()); sel != nil {
			if f := prog.MethodValue(sel); f != nil {
				out = append(out, f)
			}
		}
	}
	return out
}

// ModuleTypes is each named type the module's packages declare that is neither an interface nor
// generic, and a pointer to each.
func ModuleTypes(prog *ssa.Program) []types.Type {
	var out []types.Type
	for _, p := range prog.AllPackages() {
		if !strings.HasPrefix(p.Pkg.Path(), ModulePath) {
			continue
		}
		for _, m := range p.Members {
			t, ok := m.(*ssa.Type)
			if !ok {
				continue
			}
			named, ok := t.Type().(*types.Named)
			if !ok || named.TypeParams().Len() > 0 {
				continue
			}
			if _, isIface := named.Underlying().(*types.Interface); isIface {
				continue
			}
			out = append(out, named, types.NewPointer(named))
		}
	}
	return out
}
