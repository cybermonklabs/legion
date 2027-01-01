package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type natsNameGuard struct {
	names  []string
	method string
	at     token.Pos
}

func (w *world) natsGuardedStores(call ssa.CallInstruction, cfg ssa.Value, vias []via) []via {
	x := natsConfigSource(cfg)
	if x == nil || len(vias) == 0 {
		return vias
	}
	g, ok := natsGuardOf(x, call)
	if !ok {
		return vias
	}
	quoted := make([]string, len(g.names))
	for i, n := range g.names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	guard := fmt.Sprintf("the call runs only where %s() of the config's source is %s%s", g.method, strings.Join(quoted, " or "), w.natsAt(g.at))
	var kept []via
	for _, v := range vias {
		if v.Store != "" && slices.Contains(g.names, v.Store) {
			v.How += "; " + guard + ", so the configs of other streams are left out"
			kept = append(kept, v)
		}
	}
	if len(kept) > 0 {
		return kept
	}
	first := vias[0]
	return []via{{Medium: first.Medium, Role: first.Role, Defines: first.Defines, How: first.How,
		Open: guard + ", and no config the trace found names that stream"}}
}

func natsConfigSource(cfg ssa.Value) ssa.Value {
	if load, ok := cfg.(*ssa.UnOp); ok && load.Op == token.MUL {
		cfg = load.X
	}
	if alloc, ok := cfg.(*ssa.Alloc); ok {
		var made ssa.Value
		for _, ref := range *alloc.Referrers() {
			if store, ok := ref.(*ssa.Store); ok && store.Addr == alloc {
				if made != nil {
					return nil
				}
				made = store.Val
			}
		}
		cfg = made
	}
	if call, ok := cfg.(*ssa.Call); ok {
		return natsMethodReceiver(call.Common())
	}
	return nil
}

func natsMethodReceiver(c *ssa.CallCommon) ssa.Value {
	fn := c.StaticCallee()
	if fn == nil || fn.Signature.Recv() == nil || len(c.Args) == 0 {
		return nil
	}
	return c.Args[0]
}

func natsGuardOf(x ssa.Value, at ssa.Instruction) (natsNameGuard, bool) {
	if g, ok := natsGuardIn(x, at); ok {
		return g, true
	}
	extract, ok := x.(*ssa.Extract)
	if !ok {
		return natsNameGuard{}, false
	}
	call, ok := extract.Tuple.(*ssa.Call)
	if !ok {
		return natsNameGuard{}, false
	}
	fn := call.Common().StaticCallee()
	if fn == nil || len(fn.Blocks) == 0 {
		return natsNameGuard{}, false
	}
	var out natsNameGuard
	for _, b := range fn.Blocks {
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok || extract.Index >= len(ret.Results) {
			continue
		}
		result := ret.Results[extract.Index]
		if natsZeroValue(result) {
			continue
		}
		g, ok := natsGuardIn(result, ret)
		if !ok || (out.method != "" && out.method != g.method) {
			return natsNameGuard{}, false
		}
		out.method, out.at = g.method, g.at
		out.names = natsUniqueSorted(append(out.names, g.names...))
	}
	return out, len(out.names) > 0
}

func natsZeroValue(v ssa.Value) bool {
	switch x := v.(type) {
	case *ssa.Const:
		return x.Value == nil
	case *ssa.UnOp:
		if alloc, ok := x.X.(*ssa.Alloc); ok && x.Op == token.MUL {
			for _, ref := range *alloc.Referrers() {
				if _, ok := ref.(*ssa.UnOp); !ok {
					return false
				}
			}
			return true
		}
	}
	return false
}

func natsGuardIn(x ssa.Value, at ssa.Instruction) (natsNameGuard, bool) {
	fn, target := at.Parent(), at.Block()
	if fn == nil || target == nil || len(fn.Blocks) == 0 {
		return natsNameGuard{}, false
	}
	type test struct {
		name   string
		method string
		pass   *ssa.BasicBlock
		at     token.Pos
	}
	tests := map[*ssa.BasicBlock]test{}
	for _, b := range fn.Blocks {
		branch, ok := natsBranch(b)
		if !ok {
			continue
		}
		cmp, ok := branch.Cond.(*ssa.BinOp)
		if !ok || (cmp.Op != token.EQL && cmp.Op != token.NEQ) {
			continue
		}
		name, method, ok := natsComparedMethod(cmp, x)
		if !ok {
			continue
		}
		pass := b.Succs[0]
		if cmp.Op == token.NEQ {
			pass = b.Succs[1]
		}
		tests[b] = test{name, method, pass, cmp.Pos()}
	}
	if len(tests) == 0 {
		return natsNameGuard{}, false
	}
	reaches := func(start *ssa.BasicBlock) bool {
		seen := map[*ssa.BasicBlock]bool{start: true}
		work := []*ssa.BasicBlock{start}
		for len(work) > 0 {
			b := work[len(work)-1]
			work = work[:len(work)-1]
			if b == target {
				return true
			}
			for _, s := range b.Succs {
				if t, ok := tests[b]; ok && s == t.pass {
					continue
				}
				if !seen[s] {
					seen[s] = true
					work = append(work, s)
				}
			}
		}
		return false
	}
	if reaches(fn.Blocks[0]) {
		return natsNameGuard{}, false
	}
	var g natsNameGuard
	for _, t := range tests {
		if !reaches(t.pass) {
			continue
		}
		if g.method != "" && g.method != t.method {
			return natsNameGuard{}, false
		}
		if g.method == "" || t.at < g.at {
			g.at = t.at
		}
		g.method = t.method
		g.names = append(g.names, t.name)
	}
	g.names = natsUniqueSorted(g.names)
	return g, len(g.names) > 0
}

func natsComparedMethod(cmp *ssa.BinOp, x ssa.Value) (string, string, bool) {
	for _, pair := range [][2]ssa.Value{{cmp.X, cmp.Y}, {cmp.Y, cmp.X}} {
		call, ok := pair[0].(*ssa.Call)
		k, isConst := pair[1].(*ssa.Const)
		if !ok || !isConst || k.Value == nil || k.Value.Kind() != constant.String {
			continue
		}
		if natsMethodReceiver(call.Common()) != x {
			continue
		}
		return constant.StringVal(k.Value), call.Common().StaticCallee().String(), true
	}
	return "", "", false
}
