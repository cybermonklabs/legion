package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

type end struct {
	File       string        `json:"file"`
	Line       int           `json:"line"`
	Col        int           `json:"col"`
	Symbol     string        `json:"symbol"`
	Expr       string        `json:"expr"`
	Caller     string        `json:"caller,omitempty"`
	Subscriber string        `json:"subscriber,omitempty"`
	StoreFrom  *[]string     `json:"store_from,omitempty"`
	MadeAt     *[]httpMadeAt `json:"made_at,omitempty"`
	*callerFields
}

type httpMadeAt struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol"`
}

type openEnd struct {
	Reason string `json:"open"`
}
type join struct {
	By     string `json:"by"`
	Detail string `json:"detail"`
}

type via struct {
	Medium   string      `json:"medium"`
	Store    string      `json:"store,omitempty"`
	Name     string      `json:"name"`
	Pattern  bool        `json:"pattern,omitempty"`
	Role     string      `json:"role"`
	Waits    bool        `json:"waits,omitempty"`
	Group    string      `json:"group,omitempty"`
	Owner    string      `json:"owner,omitempty"`
	How      string      `json:"how"`
	Open     string      `json:"open,omitempty"`
	Defines  string      `json:"defines,omitempty"`
	Opened   *natsOpener `json:"opened,omitempty"`
	OnlyWhen string      `json:"only_when,omitempty"`
	Answers  string      `json:"answers,omitempty"`
}

type row struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Call string `json:"call,omitempty"`
	From []end  `json:"from"`
	To   any    `json:"to"`
	Join join   `json:"join"`
	Via  []via  `json:"via,omitempty"`
}

type sourceFile struct {
	name string
	text []byte
	info *types.Info
}

type world struct {
	fset         *token.FileSet
	files        map[*token.File]sourceFile
	nodes        map[token.Pos]ast.Node
	calls        []ssa.CallInstruction
	functions    map[*types.Func]*ssa.Function
	globals      map[ssa.Value][]*ssa.Store
	graph        *callgraph.Graph
	endFunctions map[end]string
	natsRootDir  string
}

func load(repo, module string) (*world, error) {
	cfg := &packages.Config{Dir: module, Mode: packages.LoadSyntax, Fset: natsFileSet, Env: append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")}
	replaced, err := reachReplacedPackages(repo, module, cfg.Env)
	if err != nil {
		return nil, err
	}
	roots, err := packages.Load(cfg, append([]string{"./..."}, replaced...)...)
	if err != nil {
		return nil, err
	}
	if packages.PrintErrors(roots) != 0 || len(roots) == 0 {
		return nil, fmt.Errorf("could not load Go packages in %s", module)
	}
	prog, _ := ssautil.Packages(roots, 0)
	prog.Build()
	w := &world{fset: prog.Fset, files: map[*token.File]sourceFile{}, nodes: map[token.Pos]ast.Node{}, functions: map[*types.Func]*ssa.Function{}, globals: map[ssa.Value][]*ssa.Store{}}
	w.graph = callgraph.New(nil)
	w.endFunctions = make(map[end]string)
	for _, p := range roots {
		for _, f := range p.Syntax {
			tf := prog.Fset.File(f.Pos())
			rel, err := filepath.Rel(repo, tf.Name())
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			text, err := os.ReadFile(tf.Name())
			if err != nil {
				return nil, err
			}
			w.files[tf] = sourceFile{filepath.ToSlash(rel), text, p.TypesInfo}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					w.nodes[n.Lparen] = n
				case *ast.FuncDecl:
					w.nodes[n.Name.Pos()] = n
				case *ast.FuncLit:
					w.nodes[n.Type.Func] = n
				case *ast.BinaryExpr:
					w.nodes[n.OpPos] = n
				case *ast.UnaryExpr:
					if n.Op == token.ARROW {
						w.nodes[n.OpPos] = n
					}
				}
				return true
			})
		}
	}
	if len(w.files) == 0 {
		return nil, fmt.Errorf("no repository Go source loaded in %s", module)
	}
	w.natsRootDir = natsRootOf(w.files)
	for _, fn := range natsSortedFunctions(prog) {
		if obj, ok := fn.Object().(*types.Func); ok && fn.Synthetic == "" {
			w.functions[obj] = fn
		}
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				switch ins := ins.(type) {
				case ssa.CallInstruction:
					if callee := ins.Common().StaticCallee(); callee != nil {
						callgraph.AddEdge(w.graph.CreateNode(fn), ins, w.graph.CreateNode(callee))
					}
					if w.nodes[ins.Pos()] != nil {
						w.calls = append(w.calls, ins)
					}
				case *ssa.Store:
					if _, ok := ins.Addr.(*ssa.Global); ok {
						w.globals[ins.Addr] = append(w.globals[ins.Addr], ins)
					}
				}
			}
		}
	}
	return w, nil
}

func (w *world) site(p token.Pos, symbol string) (end, bool) {
	n := w.nodes[p]
	if n == nil {
		return end{}, false
	}
	tf := w.fset.File(p)
	f, ok := w.files[tf]
	if !ok {
		return end{}, false
	}
	start, stop := tf.Offset(n.Pos()), tf.Offset(n.End())
	if body, ok := n.(*ast.FuncDecl); ok && body.Body != nil {
		stop = tf.Offset(body.Body.Lbrace) + 1
	}
	if body, ok := n.(*ast.FuncLit); ok {
		stop = tf.Offset(body.Body.Lbrace) + 1
	}
	if start >= stop || stop > len(f.text) {
		return end{}, false
	}
	pos := w.fset.PositionFor(n.Pos(), false)
	return end{File: f.name, Line: pos.Line, Col: pos.Column, Symbol: symbol, Expr: string(f.text[start:stop])}, true
}

func (w *world) callSite(c ssa.CallInstruction) (end, bool) {
	return w.functionSite(c.Pos(), c.Parent().String(), c.Parent())
}

func callTarget(c *ssa.CallCommon) (*types.Func, []ssa.Value) {
	if c.IsInvoke() {
		return c.Method, c.Args
	}
	fn := c.StaticCallee()
	if fn == nil {
		return nil, nil
	}
	args := c.Args
	obj, _ := fn.Object().(*types.Func)
	if obj == nil {
		if _, ok := c.Value.(*ssa.MakeClosure); !ok || fn.Signature.Recv() == nil {
			return nil, nil
		}
	}
	if fn.Signature.Recv() != nil && len(args) > 0 {
		args = args[1:]
	}
	return obj, args
}

func packagePath(f *types.Func) string {
	if f == nil || f.Pkg() == nil {
		return ""
	}
	return f.Pkg().Path()
}

func receiver(f *types.Func) string {
	if f == nil {
		return ""
	}
	s := f.Type().(*types.Signature)
	if s.Recv() == nil {
		return ""
	}
	return namedType(s.Recv().Type())
}

func namedType(t types.Type) string {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	if named, ok := t.(*types.Named); ok {
		return named.Obj().Name()
	}
	return ""
}

func peel(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.MakeInterface:
			v = x.X
		case *ssa.ChangeInterface:
			v = x.X
		case *ssa.ChangeType:
			v = x.X
		default:
			return v
		}
	}
}

func (w *world) handler(v ssa.Value) (end, bool) {
	var fn *ssa.Function
	switch x := peel(v).(type) {
	case *ssa.Function:
		fn = x
	case *ssa.MakeClosure:
		fn, _ = x.Fn.(*ssa.Function)
	case *ssa.Convert:
		return w.handler(x.X)
	}
	if fn == nil {
		return end{}, false
	}
	if obj, ok := fn.Object().(*types.Func); ok {
		if e, ok := w.functionSite(obj.Pos(), obj.FullName(), fn); ok {
			return e, true
		}
	}
	return w.functionSite(fn.Pos(), fn.String(), fn)
}

func stableEndLess(a, b end) bool {
	if a.File != b.File {
		return a.File < b.File
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	if a.Col != b.Col {
		return a.Col < b.Col
	}
	return strings.Compare(a.Symbol, b.Symbol) < 0
}
