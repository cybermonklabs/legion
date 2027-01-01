package main

import (
	"go/ast"
	"go/constant"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const reachBoundLimit = 16

const reachRelevantDepth = 6

type reachPassed struct {
	value constant.Value
	in    *ssa.Function
	at    token.Pos
}

type reachConstants map[int]reachPassed

func (b reachConstants) key() string {
	if len(b) == 0 {
		return ""
	}
	indexes := make([]int, 0, len(b))
	for i := range b {
		indexes = append(indexes, i)
	}
	slices.Sort(indexes)
	var text strings.Builder
	for _, i := range indexes {
		text.WriteString(strconv.Itoa(i))
		text.WriteByte('=')
		text.WriteString(b[i].value.Kind().String())
		text.WriteByte(':')
		text.WriteString(b[i].value.ExactString())
		text.WriteByte(';')
	}
	return text.String()
}

type reachVisit struct {
	fn    *ssa.Function
	bound string
}

type reachTask struct {
	fn    *ssa.Function
	bound reachConstants
}

type reachRelevance struct {
	fn    *ssa.Function
	depth int
}

func reachConstantOf(fn *ssa.Function, bound reachConstants, v ssa.Value) (reachPassed, bool) {
	return reachConstantWith(fn, bound, v, nil, reachPassed{})
}

func reachConstantWith(fn *ssa.Function, bound reachConstants, v, at ssa.Value, value reachPassed) (reachPassed, bool) {
	if at != nil && v == at {
		return value, true
	}
	switch v := v.(type) {
	case *ssa.Const:
		return reachPassed{value: v.Value}, v.Value != nil
	case *ssa.Parameter:
		b, ok := bound[slices.Index(fn.Params, v)]
		return b, ok
	case *ssa.ChangeType:
		return reachConstantWith(fn, bound, v.X, at, value)
	case *ssa.UnOp:
		switch v.Op {
		case token.MUL:
			return reachVariableConstant(fn, bound, v.X)
		case token.NOT:
		default:
			return reachPassed{}, false
		}
		x, ok := reachConstantWith(fn, bound, v.X, at, value)
		if !ok || x.value.Kind() != constant.Bool {
			return reachPassed{}, false
		}
		x.value = constant.UnaryOp(token.NOT, x.value, 0)
		return x, true
	case *ssa.BinOp:
		switch v.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		default:
			return reachPassed{}, false
		}
		x, ok := reachConstantWith(fn, bound, v.X, at, value)
		if !ok {
			return reachPassed{}, false
		}
		y, ok := reachConstantWith(fn, bound, v.Y, at, value)
		if !ok || !reachComparable(x.value, y.value, v.Op) {
			return reachPassed{}, false
		}
		if x.in == nil {
			x.in, x.at = y.in, y.at
		}
		x.value = constant.MakeBool(constant.Compare(x.value, v.Op, y.value))
		return x, true
	}
	return reachPassed{}, false
}

func reachVariableConstant(fn *ssa.Function, bound reachConstants, v ssa.Value) (reachPassed, bool) {
	switch v := v.(type) {
	case *ssa.Alloc:
		if param := reachSpilled(v); param != nil {
			b, ok := bound[slices.Index(fn.Params, param)]
			return b, ok
		}
	case *ssa.FreeVar:
		if i := slices.Index(fn.FreeVars, v); i >= 0 {
			b, ok := bound[len(fn.Params)+i]
			return b, ok
		}
	}
	return reachPassed{}, false
}

func reachReadOnly(v ssa.Value) bool {
	refs := v.Referrers()
	if refs == nil {
		return false
	}
	alloc, isAlloc := v.(*ssa.Alloc)
	stores := 0
	for _, ref := range *refs {
		switch ref := ref.(type) {
		case *ssa.UnOp:
			if ref.Op != token.MUL {
				return false
			}
		case *ssa.DebugRef:
		case *ssa.Store:
			param, isParam := ref.Val.(*ssa.Parameter)
			if !isAlloc || ref.Addr != v || !isParam || param.Parent() != alloc.Parent() {
				return false
			}
			stores++
		case *ssa.MakeClosure:
			closure, ok := ref.Fn.(*ssa.Function)
			if !ok {
				return false
			}
			for j, binding := range ref.Bindings {
				if binding == v && (j >= len(closure.FreeVars) || !reachReadOnly(closure.FreeVars[j])) {
					return false
				}
			}
		default:
			return false
		}
	}
	return !isAlloc || stores == 1
}

func reachSpilled(alloc *ssa.Alloc) *ssa.Parameter {
	if !reachReadOnly(alloc) {
		return nil
	}
	return reachSpillOf(alloc)
}

func reachSpillOf(alloc *ssa.Alloc) *ssa.Parameter {
	refs := *alloc.Referrers()
	for _, ins := range alloc.Parent().Blocks[0].Instrs {
		if !slices.Contains(refs, ins) {
			continue
		}
		store, ok := ins.(*ssa.Store)
		if !ok {
			return nil
		}
		param, _ := store.Val.(*ssa.Parameter)
		return param
	}
	return nil
}

func reachComparable(x, y constant.Value, op token.Token) bool {
	numeric := func(k constant.Kind) bool {
		return k == constant.Int || k == constant.Float || k == constant.Complex
	}
	switch {
	case x.Kind() == constant.Unknown || y.Kind() == constant.Unknown:
		return false
	case x.Kind() == y.Kind():
		return x.Kind() != constant.Bool && x.Kind() != constant.Complex || op == token.EQL || op == token.NEQ
	case numeric(x.Kind()) && numeric(y.Kind()):
		return x.Kind() != constant.Complex && y.Kind() != constant.Complex || op == token.EQL || op == token.NEQ
	}
	return false
}

func reachDecided(fn *ssa.Function, bound reachConstants, fields *reachFieldSets, b *ssa.BasicBlock) (closed *ssa.BasicBlock, value reachPassed, ok bool) {
	n := len(b.Instrs)
	if n == 0 || len(b.Succs) != 2 || b.Succs[0] == b.Succs[1] {
		return nil, reachPassed{}, false
	}
	branch, isIf := b.Instrs[n-1].(*ssa.If)
	if !isIf {
		return nil, reachPassed{}, false
	}
	value, ok = reachConstantOf(fn, bound, branch.Cond)
	if !ok && fields != nil {
		value, _, ok = fields.decide(fn, bound, branch.Cond)
	}
	if !ok || value.value.Kind() != constant.Bool {
		return nil, reachPassed{}, false
	}
	if constant.BoolVal(value.value) {
		return b.Succs[1], value, true
	}
	return b.Succs[0], value, true
}

func reachLive(fn *ssa.Function, bound reachConstants, fields *reachFieldSets) []bool {
	live := make([]bool, len(fn.Blocks))
	var stack []*ssa.BasicBlock
	mark := func(b *ssa.BasicBlock) {
		if b != nil && !live[b.Index] {
			live[b.Index] = true
			stack = append(stack, b)
		}
	}
	if len(fn.Blocks) > 0 {
		mark(fn.Blocks[0])
	}
	mark(fn.Recover)
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		closed, _, decided := reachDecided(fn, bound, fields, b)
		for _, next := range b.Succs {
			if !decided || next != closed {
				mark(next)
			}
		}
	}
	return live
}

func (g *reachGraph) relevant(fn *ssa.Function, depth int) []bool {
	if fn == nil {
		return nil
	}
	if len(fn.Blocks) == 0 && fn.Object() != nil {
		if body := g.bodies[functionKey(fn)]; body != nil && body != fn {
			fn = body
		}
	}
	key := reachRelevance{fn, depth}
	if known, ok := g.relevance[key]; ok {
		return known
	}
	out := make([]bool, len(fn.Params)+len(fn.FreeVars))
	g.relevance[key] = out
	for i, param := range fn.Params {
		out[i] = g.branchesOn(fn, param, depth, 0)
	}
	for i, free := range fn.FreeVars {
		out[len(fn.Params)+i] = g.branchesOn(fn, free, depth, 0)
	}
	return out
}

func (g *reachGraph) branchesOn(fn *ssa.Function, v ssa.Value, depth, nested int) bool {
	refs := v.Referrers()
	if refs == nil || nested > 6 {
		return false
	}
	_, isAlloc := v.(*ssa.Alloc)
	_, isFree := v.(*ssa.FreeVar)
	for _, ref := range *refs {
		switch ref := ref.(type) {
		case *ssa.If:
			return true
		case *ssa.UnOp:
			if (ref.Op == token.NOT || ref.Op == token.MUL && (isAlloc || isFree)) && g.branchesOn(fn, ref, depth, nested+1) {
				return true
			}
		case *ssa.Store:
			if alloc, ok := ref.Addr.(*ssa.Alloc); ok && ref.Val == v {
				if param := reachSpilled(alloc); param != nil && ssa.Value(param) == v && g.branchesOn(fn, alloc, depth, nested+1) {
					return true
				}
			}
		case *ssa.MakeClosure:
			closure, ok := ref.Fn.(*ssa.Function)
			if !ok || depth == 0 {
				continue
			}
			relevant := g.relevant(closure, depth-1)
			for j, binding := range ref.Bindings {
				if i := len(closure.Params) + j; binding == v && i < len(relevant) && relevant[i] {
					return true
				}
			}
		case *ssa.ChangeType:
			if g.branchesOn(fn, ref, depth, nested+1) {
				return true
			}
		case *ssa.BinOp:
			switch ref.Op {
			case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
				if g.branchesOn(fn, ref, depth, nested+1) {
					return true
				}
			}
		case ssa.CallInstruction:
			common := ref.Common()
			if depth == 0 || common.IsInvoke() {
				continue
			}
			callee := common.StaticCallee()
			if callee == nil {
				continue
			}
			relevant := g.relevant(callee, depth-1)
			for i, arg := range common.Args {
				if arg == v && i < len(relevant) && relevant[i] {
					return true
				}
			}
		}
	}
	return false
}

func (g *reachGraph) bindings(fn *ssa.Function, bound reachConstants, callee *ssa.Function, args []ssa.Value, at token.Pos) reachConstants {
	var out reachConstants
	relevant := g.relevant(callee, reachRelevantDepth)
	for i, arg := range args {
		if i >= len(relevant) || !relevant[i] {
			continue
		}
		if value, ok := reachConstantOf(fn, bound, arg); ok {
			if value.in == nil {
				value.in, value.at = fn, at
			}
			if out == nil {
				out = reachConstants{}
			}
			out[i] = value
		}
	}
	return out
}

func (g *reachGraph) closureBindings(fn *ssa.Function, bound reachConstants, made *ssa.MakeClosure) reachConstants {
	closure, ok := made.Fn.(*ssa.Function)
	if !ok || len(bound) == 0 {
		return nil
	}
	var out reachConstants
	relevant := g.relevant(closure, reachRelevantDepth)
	for j, binding := range made.Bindings {
		if i := len(closure.Params) + j; i >= len(relevant) || !relevant[i] {
			continue
		}
		if value, ok := reachVariableConstant(fn, bound, binding); ok {
			if out == nil {
				out = reachConstants{}
			}
			out[len(closure.Params)+j] = value
		}
	}
	return out
}

func reachReads(v ssa.Value) (string, ssa.Value) {
	switch v := v.(type) {
	case *ssa.Parameter:
		return v.Name(), v
	case *ssa.ChangeType:
		return reachReads(v.X)
	case *ssa.UnOp:
		if v.Op != token.MUL {
			return reachReads(v.X)
		}
		switch x := v.X.(type) {
		case *ssa.Alloc:
			if param := reachSpilled(x); param != nil {
				return param.Name(), v
			}
		case *ssa.FreeVar:
			return x.Name(), v
		}
	case *ssa.BinOp:
		if name, leaf := reachReads(v.X); name != "" {
			return name, leaf
		}
		return reachReads(v.Y)
	}
	return "", nil
}

func reachBranchPos(fn *ssa.Function, b *ssa.BasicBlock) token.Pos {
	branch := b.Instrs[len(b.Instrs)-1].(*ssa.If)
	if cond, ok := branch.Cond.(*ssa.BinOp); ok && cond.Pos().IsValid() {
		return cond.Pos()
	}
	fallback := fn.Pos()
	for _, ins := range b.Instrs {
		if ins.Pos().IsValid() {
			fallback = ins.Pos()
		}
	}
	syntax := fn.Syntax()
	if syntax == nil {
		return fallback
	}
	var firsts []token.Pos
	for _, next := range b.Succs {
		for steps := 0; next != nil && steps < 8; steps++ {
			first := token.NoPos
			for _, ins := range next.Instrs {
				if ins.Pos().IsValid() {
					first = ins.Pos()
					break
				}
			}
			if first.IsValid() {
				firsts = append(firsts, first)
				break
			}
			if len(next.Succs) != 1 {
				break
			}
			next = next.Succs[0]
		}
	}
	within := func(p token.Pos, n ast.Node) bool { return n != nil && n.Pos() <= p && p < n.End() }
	logical := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.ParenExpr:
				e = x.X
			case *ast.UnaryExpr:
				e = x.X
			case *ast.BinaryExpr:
				return x.Op == token.LAND || x.Op == token.LOR
			default:
				return false
			}
		}
	}
	found, span := token.NoPos, token.Pos(0)
	ast.Inspect(syntax, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if lit, ok := n.(*ast.FuncLit); ok && lit != syntax {
			return false
		}
		for _, p := range firsts {
			match := false
			switch n := n.(type) {
			case *ast.IfStmt:
				match = within(p, n.Body) || n.Else != nil && within(p, n.Else) || logical(n.Cond) && within(p, n.Cond)
			case *ast.CaseClause:
				match = n.Colon < p && p < n.End() || len(n.List) > 0 && n.List[0].Pos() <= p && p < n.Colon
			case *ast.ForStmt:
				match = within(p, n.Body) || n.Cond != nil && logical(n.Cond) && within(p, n.Cond)
			}
			if match && (!found.IsValid() || n.End()-n.Pos() < span) {
				found, span = n.Pos(), n.End()-n.Pos()
			}
		}
		return true
	})
	if found.IsValid() {
		return found
	}
	return fallback
}
