package fault_test

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
	"golang.org/x/tools/go/cfg"
)

type copiedCode struct {
	boundary string
	name     string
}

type copiedOperand struct {
	expr     ast.Expr
	procOnly bool
}

func copiedCodeOperands(info *types.Info, n ast.Node) []copiedOperand {
	if call, ok := n.(*ast.CallExpr); ok && isFunc(objectOf(info, call.Fun), "errors", "Is") {
		return []copiedOperand{{expr: call.Args[1], procOnly: true}}
	}
	var operands []copiedOperand
	for _, expr := range comparedOperands(n) {
		operands = append(operands, copiedOperand{expr: expr})
	}
	return operands
}

func codeSource(info *types.Info, x ast.Expr) (copiedCode, token.Pos) {
	x = boundaryOperand(info, x)
	pgExpr := x
	if s, ok := x.(*ast.SelectorExpr); ok {
		if obj, ok := objectOf(info, s).(*types.Const); ok && inPackage(obj, pgerrcodePath) {
			pgExpr = s.Sel
		}
	}
	if r, ok := postgresCode(info, pgExpr); ok {
		return copiedCode{"PostgreSQL", r.name}, r.pos
	}
	if r, ok := sqlStateHelperCode(info, x); ok {
		return copiedCode{"PostgreSQL", r.name}, r.pos
	}
	if r, ok := procCode(info, x, true); ok {
		return copiedCode{"/proc", r.name}, r.pos
	}
	if r, ok := providerStatusField(info, x); ok {
		return copiedCode{"provider", r.name}, r.pos
	}
	if r, ok := httpStatusField(info, x); ok {
		return copiedCode{"HTTP", r.name}, r.pos
	}
	if r, ok := dispatchCodeField(info, x); ok {
		return copiedCode{"Dispatch", r.name}, r.pos
	}
	return copiedCode{}, token.NoPos
}

// Each comparison reads the codes that can reach its local operand along the
// function's control flow. Report there, not at the copy, which could just
// supply text or a return value. Calls and writes through pointers aren't copies.
func copiedBoundaryCodes(info *types.Info, file *ast.File) (map[*ast.Ident][]copiedCode, map[token.Pos]bool) {
	uses := make(map[*ast.Ident][]copiedCode)
	copiedAt := make(map[token.Pos]bool)
	for n := range ast.Preorder(file) {
		var body *ast.BlockStmt
		switch fn := n.(type) {
		case *ast.FuncDecl:
			body = fn.Body
		case *ast.FuncLit:
			body = fn.Body
		}
		if body != nil {
			trackFunctionCodes(info, n.Pos(), body, uses, copiedAt)
		}
	}
	return uses, copiedAt
}

type codeBinding struct {
	target *types.Var
	from   *types.Var
	code   copiedCode
}

func trackFunctionCodes(info *types.Info, start token.Pos, body *ast.BlockStmt, uses map[*ast.Ident][]copiedCode, copiedAt map[token.Pos]bool) {
	bindings := make(map[ast.Node][]codeBinding)
	hasSource := false
	ast.Inspect(body, func(n ast.Node) bool {
		if _, nested := n.(*ast.FuncLit); nested {
			return false
		}
		for lhs, rhs := range assignedValues(n) {
			id, ok := ast.Unparen(lhs).(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			target, _ := info.ObjectOf(id).(*types.Var)
			if target == nil || target.Pos() < start || target.Pos() >= body.End() {
				continue
			}
			binding := codeBinding{target: target}
			if rhs != nil {
				binding.from, _ = objectOf(info, boundaryOperand(info, rhs)).(*types.Var)
				if code, pos := codeSource(info, rhs); pos.IsValid() {
					binding.code = code
					copiedAt[pos] = true
					hasSource = true
				}
			}
			bindings[n] = append(bindings[n], binding)
		}
		return true
	})
	if !hasSource {
		return
	}

	graph := cfg.New(body, func(*ast.CallExpr) bool { return true })
	entry := make([]map[*types.Var][]copiedCode, len(graph.Blocks))
	for _, block := range graph.Blocks {
		entry[block.Index] = make(map[*types.Var][]copiedCode)
	}
	for changed := true; changed; {
		changed = false
		for _, block := range graph.Blocks {
			if !block.Live {
				continue
			}
			state := maps.Clone(entry[block.Index])
			for _, n := range block.Nodes {
				ast.Inspect(n, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.FuncLit:
						return false
					case *ast.Ident:
						if v, ok := info.Uses[x].(*types.Var); ok && len(state[v]) != 0 {
							uses[x] = mergeCodes(uses[x], state[v])
						}
					}
					return true
				})
				// All right-hand sides read the same pre-assignment state.
				updates := bindings[n]
				if len(updates) != 0 {
					values := make([][]copiedCode, len(updates))
					for i, b := range updates {
						if b.code.name != "" {
							values[i] = []copiedCode{b.code}
						} else {
							values[i] = state[b.from]
						}
					}
					for i, b := range updates {
						state[b.target] = values[i]
					}
				}
			}
			for _, next := range block.Succs {
				for v, codes := range state {
					old := entry[next.Index][v]
					if merged := mergeCodes(old, codes); len(merged) > len(old) {
						entry[next.Index][v] = merged
						changed = true
					}
				}
			}
		}
	}
}

func mergeCodes(dst, src []copiedCode) []copiedCode {
	for _, code := range src {
		if !slices.Contains(dst, code) {
			dst = append(dst, code)
		}
	}
	return dst
}

// assignedValues pairs single-value RHSs with their targets. A nil RHS
// overwrites a previous value with an untracked value (e.g. a tuple result).
func assignedValues(n ast.Node) func(func(ast.Expr, ast.Expr) bool) {
	return func(yield func(ast.Expr, ast.Expr) bool) {
		var lhs, rhs []ast.Expr
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok == token.ASSIGN || n.Tok == token.DEFINE {
				lhs, rhs = n.Lhs, n.Rhs
			} else {
				lhs = n.Lhs
			}
		case *ast.ValueSpec:
			rhs = n.Values
			for _, id := range n.Names {
				lhs = append(lhs, id)
			}
		case *ast.IncDecStmt:
			lhs = []ast.Expr{n.X}
		}
		for i, dst := range lhs {
			var src ast.Expr
			if len(lhs) == len(rhs) {
				src = rhs[i]
			}
			if !yield(dst, src) {
				return
			}
		}
	}
}

type procRoots map[*types.Var]bool

func isProcPath(info *types.Info, x ast.Expr) bool {
	v := info.Types[x].Value
	if v == nil || v.Kind() != constant.String {
		return false
	}
	path := constant.StringVal(v)
	return path == "/proc" || strings.HasPrefix(path, "/proc/")
}

func (roots procRoots) hasPath(info *types.Info, x ast.Expr) bool {
	v, _ := objectOf(info, x).(*types.Var)
	return isProcPath(info, x) || roots[v]
}

// A package-local call can pass a proc path into a reader without the reader
// spelling /proc. Follow copies through variables, fields, and parameters
// until no new variable can hold a proc path. Field identity is type-wide.
func passedProcRoots(pkg *testtypes.Package) procRoots {
	info := pkg.Info
	roots := make(procRoots)
	var pending []*types.Var
	mark := func(v *types.Var) {
		if !roots[v] {
			roots[v] = true
			pending = append(pending, v)
		}
	}
	edges := make(map[*types.Var][]*types.Var)
	bind := func(target *types.Var, src ast.Expr) {
		if target == nil || src == nil || target.Type().Underlying() != types.Typ[types.String] {
			return
		}
		src = boundaryOperand(info, src)
		if isProcPath(info, src) {
			mark(target)
		} else if from, ok := objectOf(info, src).(*types.Var); ok {
			edges[from] = append(edges[from], target)
		}
	}
	for _, file := range pkg.Files {
		for n := range ast.Preorder(file) {
			for lhs, rhs := range assignedValues(n) {
				var target *types.Var
				if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
					target, _ = info.ObjectOf(id).(*types.Var)
				} else {
					target, _ = objectOf(info, lhs).(*types.Var)
				}
				bind(target, rhs)
			}
			switch n := n.(type) {
			case *ast.CompositeLit:
				if st, ok := info.TypeOf(n).Underlying().(*types.Struct); ok {
					for i, elt := range n.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							field, _ := objectOf(info, kv.Key).(*types.Var)
							bind(field, kv.Value)
						} else {
							bind(st.Field(i), elt)
						}
					}
				}
			case *ast.CallExpr:
				fn, _ := objectOf(info, n.Fun).(*types.Func)
				if fn == nil || fn.Pkg() != pkg.Types {
					continue
				}
				args := n.Args
				if s, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok {
					if sel := info.Selections[s]; sel != nil && sel.Kind() == types.MethodExpr && len(args) > 0 {
						args = args[1:]
					}
				}
				params := fn.Origin().Signature().Params()
				for i := range min(len(args), params.Len()) {
					bind(params.At(i), args[i])
				}
			}
		}
	}
	for len(pending) != 0 {
		v := pending[0]
		pending = pending[1:]
		for _, dst := range edges[v] {
			mark(dst)
		}
	}
	return roots
}
