package main

import (
	"go/constant"
	"go/token"

	"golang.org/x/tools/go/ssa"
)

func agentTestedNonEmpty(b *ssa.BasicBlock, v ssa.Value) bool {
	if b == nil || v == nil {
		return false
	}
	for d := b; d.Idom() != nil; d = d.Idom() {
		p := d.Idom()
		if len(p.Instrs) == 0 || len(p.Succs) != 2 {
			continue
		}
		test, ok := p.Instrs[len(p.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		cmp, ok := test.Cond.(*ssa.BinOp)
		if !ok || (cmp.Op != token.EQL && cmp.Op != token.NEQ) {
			continue
		}
		if !agentEmptyTest(cmp.X, cmp.Y, v) && !agentEmptyTest(cmp.Y, cmp.X, v) {
			continue
		}
		taken := p.Succs[1]
		if cmp.Op == token.NEQ {
			taken = p.Succs[0]
		}
		if len(taken.Preds) == 1 && taken.Dominates(b) {
			return true
		}
	}
	return false
}

func agentEmptyTest(x, other ssa.Value, v ssa.Value) bool {
	c, ok := other.(*ssa.Const)
	if !ok || c.Value == nil {
		return false
	}
	if x == v {
		return c.Value.Kind() == constant.String && constant.StringVal(c.Value) == ""
	}
	call, ok := x.(*ssa.Call)
	if !ok || len(call.Call.Args) != 1 || call.Call.Args[0] != v {
		return false
	}
	if b, ok := call.Call.Value.(*ssa.Builtin); !ok || b.Name() != "len" {
		return false
	}
	return c.Value.Kind() == constant.Int && c.Value.ExactString() == "0"
}

func agentNonEmpty(alts []phrase) []phrase {
	var out []phrase
	for _, p := range alts {
		if s, ok := p.constant(); ok && s == "" {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return alts
	}
	return out
}
