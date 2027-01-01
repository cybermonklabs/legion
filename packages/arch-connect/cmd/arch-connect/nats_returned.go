package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"maps"

	"golang.org/x/tools/go/ssa"
)

func (s *subjectEval) natsReturnedPerArgument(fn *ssa.Function, local *frame, index int, fields []int) ([]subjectAlt, bool) {
	p := natsComparedParam(fn)
	if p == nil || local == nil {
		return nil, false
	}
	bound, ok := local.params[p]
	if !ok {
		return nil, false
	}
	given := natsResolve(bound)
	var c *ssa.CallCommon
	at := 0
	switch v := given.value.(type) {
	case *ssa.Call:
		c = v.Common()
	case *ssa.Extract:
		call, isCall := v.Tuple.(*ssa.Call)
		if !isCall {
			return nil, false
		}
		c, at = call.Common(), v.Index
	default:
		return nil, false
	}
	callee, calleeFrame := s.callFrame(c, given.frame)
	if callee == nil {
		return nil, false
	}
	var each []binding
	var guarded []bool
	for _, block := range callee.Blocks {
		ret, isReturn := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !isReturn || at >= len(ret.Results) || subjectFailurePath(callee, ret, at) {
			continue
		}
		each = append(each, binding{ret.Results[at], calleeFrame})
		guarded = append(guarded, natsGuardedNonEmpty(ret.Results[at], block))
	}
	if len(each) == 0 || len(each) > 8 {
		return nil, false
	}
	var alts []subjectAlt
	decided := false
	for i, value := range each {
		copied := *local
		f := &copied
		f.params = maps.Clone(local.params)
		f.predecessor = map[*ssa.BasicBlock]*ssa.BasicBlock{}
		f.params[p] = value
		if guarded[i] {
			f.nonEmpty = maps.Clone(local.nonEmpty)
			if f.nonEmpty == nil {
				f.nonEmpty = map[ssa.Value]bool{}
			}
			f.nonEmpty[p] = true
		}
		if result := s.fixedReturnWith(fn, f, index, s.natsCondition); result != nil {
			decided = true
			alts = append(alts, subjectAlt{b: binding{result, f}, fields: fields})
			continue
		}
		f.predecessor = nil
		for _, block := range fn.Blocks {
			ret, isReturn := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
			if !isReturn || index >= len(ret.Results) || subjectFailurePath(fn, ret, index) {
				continue
			}
			alts = append(alts, subjectAlt{b: binding{ret.Results[index], f}, fields: fields})
		}
	}
	return alts, decided
}

func natsComparedParam(fn *ssa.Function) *ssa.Parameter {
	for _, block := range fn.Blocks {
		branch, ok := natsBranch(block)
		if !ok {
			continue
		}
		test, ok := branch.Cond.(*ssa.BinOp)
		if !ok || test.Op != token.EQL && test.Op != token.NEQ {
			continue
		}
		for _, pair := range [][2]ssa.Value{{test.X, test.Y}, {test.Y, test.X}} {
			p, isParam := pair[0].(*ssa.Parameter)
			call, isCall := pair[1].(*ssa.Call)
			if isParam && isCall && call.Common().StaticCallee() != nil {
				return p
			}
		}
	}
	return nil
}

func (s *subjectEval) natsCondition(b binding) (bool, bool) {
	if test, ok := b.value.(*ssa.BinOp); ok && (test.Op == token.EQL || test.Op == token.NEQ) {
		if g, same := natsSameCall(binding{test.X, b.frame}, binding{test.Y, b.frame}); same {
			result := test.Op == token.EQL
			s.decided = append(s.decided, fmt.Sprintf("the test at %s compares two calls of %s with the same arguments: %t",
				s.w.subjectAt(test.Pos()), g.Name(), result))
			return result, true
		}
	}
	return s.condition(b)
}

func natsSameCall(x, y binding) (*ssa.Function, bool) {
	x, y = natsResolve(x), natsResolve(y)
	cx, okx := x.value.(*ssa.Call)
	cy, oky := y.value.(*ssa.Call)
	if !okx || !oky {
		return nil, false
	}
	g := cx.Common().StaticCallee()
	if g == nil || g != cy.Common().StaticCallee() || len(cx.Common().Args) != len(cy.Common().Args) || !natsPure(g, 0, map[*ssa.Function]bool{}) {
		return nil, false
	}
	for i, ax := range cx.Common().Args {
		ax, ay := natsResolve(binding{ax, x.frame}), natsResolve(binding{cy.Common().Args[i], y.frame})
		if ax == ay {
			continue
		}
		kx, isX := ax.value.(*ssa.Const)
		ky, isY := ay.value.(*ssa.Const)
		if !isX || !isY || kx.Value == nil || ky.Value == nil || !constant.Compare(kx.Value, token.EQL, ky.Value) {
			return nil, false
		}
	}
	return g, true
}

var natsPurePackages = map[string]bool{"strings": true, "strconv": true, "unicode": true, "unicode/utf8": true, "regexp": true}

func natsPure(fn *ssa.Function, depth int, active map[*ssa.Function]bool) bool {
	if fn.Pkg != nil && natsPurePackages[fn.Pkg.Pkg.Path()] {
		return true
	}
	if obj := fn.Object(); obj != nil && obj.Pkg() != nil && natsPurePackages[obj.Pkg().Path()] {
		return true
	}
	if depth > 4 || len(fn.FreeVars) > 0 || len(fn.Blocks) == 0 || active[fn] {
		return false
	}
	active[fn] = true
	defer delete(active, fn)
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			switch v := ins.(type) {
			case *ssa.Store:
				if _, global := v.Addr.(*ssa.Global); global {
					return false
				}
			case *ssa.Go, *ssa.Defer, *ssa.Send, *ssa.MakeClosure:
				return false
			case ssa.CallInstruction:
				if _, builtin := v.Common().Value.(*ssa.Builtin); builtin {
					continue
				}
				callee := v.Common().StaticCallee()
				if callee == nil || !natsPure(callee, depth+1, active) {
					return false
				}
			}
		}
	}
	return true
}

func (s *subjectEval) natsPhiByResult(v *ssa.Phi, f *frame, fields []int) ([]subjectAlt, bool) {
	join := v.Block()
	test := join.Idom()
	if f == nil || test == nil {
		return nil, false
	}
	branch, ok := natsBranch(test)
	if !ok || test.Succs[0] == test.Succs[1] {
		return nil, false
	}
	cond, negated := branch.Cond, false
	if not, isNot := cond.(*ssa.UnOp); isNot && not.Op == token.NOT {
		cond, negated = not.X, true
	}
	result, ok := cond.(*ssa.Extract)
	if !ok {
		return nil, false
	}
	call, ok := result.Tuple.(*ssa.Call)
	if !ok || call.Parent() != v.Parent() || natsInLoop(call.Block()) {
		return nil, false
	}
	outcome := make([]bool, len(v.Edges))
	for i, pred := range join.Preds {
		switch {
		case pred == test:
			outcome[i] = test.Succs[0] == join
		case test.Succs[0] != join && len(test.Succs[0].Preds) == 1 && test.Succs[0].Dominates(pred):
			outcome[i] = true
		case test.Succs[1] != join && len(test.Succs[1].Preds) == 1 && test.Succs[1].Dominates(pred):
			outcome[i] = false
		default:
			return nil, false
		}
	}
	callee, calleeFrame := s.callFrame(call.Common(), f)
	if callee == nil {
		return nil, false
	}
	var results []*ssa.Extract
	for _, ref := range *call.Referrers() {
		if r, isResult := ref.(*ssa.Extract); isResult {
			results = append(results, r)
		}
	}
	var alts []subjectAlt
	for _, block := range callee.Blocks {
		ret, isReturn := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !isReturn || result.Index >= len(ret.Results) {
			continue
		}
		taken, isConst := natsResolve(binding{ret.Results[result.Index], calleeFrame}).value.(*ssa.Const)
		if !isConst || taken.Value == nil || taken.Value.Kind() != constant.Bool {
			return nil, false
		}
		want := constant.BoolVal(taken.Value) != negated
		copied := *f
		g := &copied
		g.params = maps.Clone(f.params)
		for _, r := range results {
			g.params[r] = binding{ret.Results[r.Index], calleeFrame}
		}
		for i, edge := range v.Edges {
			if outcome[i] == want {
				alts = append(alts, subjectAlt{b: binding{edge, g}, fields: fields, nonEmpty: len(fields) == 0 && natsEdgeNonEmpty(v, i)})
			}
		}
	}
	return alts, len(alts) > 0
}

func natsInLoop(block *ssa.BasicBlock) bool {
	seen := map[*ssa.BasicBlock]bool{}
	work := append([]*ssa.BasicBlock(nil), block.Succs...)
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		if b == block {
			return true
		}
		if seen[b] {
			continue
		}
		seen[b] = true
		work = append(work, b.Succs...)
	}
	return false
}
