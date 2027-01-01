package main

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const agentPassDepth = 8

type agentPass struct {
	w      *world
	fn     *ssa.Function
	name   string
	in     string
	at, to end
	how    string
	outs   []agentPassOut
	guard  agentGuard
}

type agentPassOut struct {
	store string
	sent  end
	how   string
}

type agentSent struct {
	typ    types.Type
	pkgs   []*ssa.Package
	guards []agentGuard
}

func agentPassGuard(s agentSent) agentGuard {
	var out agentGuard
	for i, guard := range s.guards {
		if i == 0 {
			out = guard
		} else {
			out = agentOr(out, guard)
		}
	}
	return out
}

func (aw *agentWire) agentPasses(sent map[string]map[string]agentSent) []agentPass {
	w := aw.w
	var out []agentPass
	for _, fn := range aw.ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				decode, ok := ins.(*ssa.Call)
				if !ok || aw.protocolCall(decode.Common()) != "Decode" {
					continue
				}
				frame, errv := agentExtract(decode, 0), agentExtract(decode, 1)
				test := agentFrameTest(frame)
				if test == nil {
					continue
				}
				in, inHow := aw.readStore(test, "")
				at, ok := w.callSite(decode)
				if !ok {
					continue
				}
				to, ok := w.functionSite(fn.Pos(), fn.String(), fn)
				if !ok {
					to = at
				}
				names := make([]string, 0, len(sent[in]))
				for name := range sent[in] {
					names = append(names, name)
				}
				slices.Sort(names)
				for _, name := range names {
					s := sent[in][name]
					if !slices.ContainsFunc(s.pkgs, func(p *ssa.Package) bool { return p != fn.Pkg }) {
						continue
					}
					writes := aw.agentPassWalk(decode, frame, errv, s.typ)
					lasts := slices.Collect(maps.Keys(writes))
					slices.SortFunc(lasts, func(a, b ssa.CallInstruction) int { return cmp.Compare(a.Pos(), b.Pos()) })
					pass := agentPass{w: w, fn: fn, name: name, in: in, at: at, to: to, guard: agentPassGuard(s),
						how: fmt.Sprintf("%s decodes a line from the %s (%s); when the frame is a %s", shortFunc(fn), in, inHow, types.TypeString(s.typ, shortQualifier))}
					var ways []string
					for _, last := range lasts {
						outStore, outHow := aw.writerStore(writes[last], decode)
						if outStore == "" {
							continue
						}
						sentAt, ok := w.callSite(last)
						if !ok {
							continue
						}
						way := fmt.Sprintf("%s passes the same line on at %s, and it reaches a frame writer on the %s (%s)", shortFunc(last.Parent()), w.reader(nil).agentWhere(last.Parent(), last.Pos()), outStore, outHow)
						ways = append(ways, way)
						pass.outs = append(pass.outs, agentPassOut{outStore, sentAt, pass.how + ", " + way})
					}
					if len(pass.outs) > 0 {
						pass.how += ", " + strings.Join(ways, "; and ")
						out = append(out, pass)
					}
				}
			}
		}
	}
	return out
}

func agentExtract(call *ssa.Call, i int) ssa.Value {
	for _, ref := range referrers(call) {
		if x, ok := ref.(*ssa.Extract); ok && x.Index == i {
			return x
		}
	}
	return nil
}

func agentFrameTest(frame ssa.Value) *ssa.TypeAssert {
	if frame == nil {
		return nil
	}
	for _, ref := range referrers(frame) {
		if ta, ok := ref.(*ssa.TypeAssert); ok {
			return ta
		}
	}
	return nil
}

func (aw *agentWire) agentPassWalk(decode *ssa.Call, frame, errv ssa.Value, t types.Type) map[ssa.CallInstruction][]vb {
	type entry struct {
		frames map[ssa.Value]bool
		runs   map[*ssa.BasicBlock]bool
	}
	fn := decode.Parent()
	frames := map[ssa.Value]bool{frame: true}
	fns := map[*ssa.Function]*entry{fn: {frames, agentFeasible(decode.Block(), frames, errv, t)}}
	seen := map[ssa.Value]bool{}
	writes := map[ssa.CallInstruction][]vb{}
	var walk func(v ssa.Value, depth int, calls []ssa.CallInstruction)
	walk = func(v ssa.Value, depth int, calls []ssa.CallInstruction) {
		if v == nil || seen[v] || depth > agentPassDepth {
			return
		}
		seen[v] = true
		for _, ref := range referrers(v) {
			e := fns[ref.Parent()]
			if e == nil || !e.runs[ref.Block()] {
				continue
			}
			switch ins := ref.(type) {
			case *ssa.Store:
				if local := agentLocal(ins.Addr); local != nil {
					walk(local, depth, calls)
				}
			case *ssa.UnOp, *ssa.Slice, *ssa.Phi, *ssa.IndexAddr, *ssa.FieldAddr:
				walk(ins.(ssa.Value), depth, calls)
			case ssa.CallInstruction:
				c := ins.Common()
				if b, ok := c.Value.(*ssa.Builtin); ok && b.Name() == "append" {
					if result, ok := ins.(ssa.Value); ok {
						walk(result, depth, calls)
					}
					continue
				}
				path := append(slices.Clone(calls), ins)
				if aw.protocolCall(c) == "Writer.WriteLine" {
					var last ssa.CallInstruction
					for _, step := range path {
						if len(fns[step.Parent()].frames) > 0 {
							last = step
						}
					}
					writes[last] = append(writes[last], vb{c.Args[0], nil})
					continue
				}
				callee := c.StaticCallee()
				if callee == nil || len(callee.Blocks) == 0 {
					continue
				}
				if fns[callee] == nil {
					bound := map[ssa.Value]bool{}
					for i, a := range c.Args {
						if e.frames[a] {
							bound[callee.Params[i]] = true
						}
					}
					fns[callee] = &entry{bound, agentFeasible(callee.Blocks[0], bound, nil, t)}
				}
				for i, a := range c.Args {
					if a == v {
						walk(callee.Params[i], depth+1, path)
					}
				}
			}
		}
	}
	walk(decode.Common().Args[0], 0, nil)
	return writes
}

func agentLocal(addr ssa.Value) *ssa.Alloc {
	switch a := addr.(type) {
	case *ssa.IndexAddr:
		addr = a.X
	case *ssa.FieldAddr:
		addr = a.X
	}
	local, _ := addr.(*ssa.Alloc)
	return local
}

func agentFeasible(start *ssa.BasicBlock, frames map[ssa.Value]bool, errv ssa.Value, t types.Type) map[*ssa.BasicBlock]bool {
	runs := map[*ssa.BasicBlock]bool{}
	var visit func(b *ssa.BasicBlock)
	visit = func(b *ssa.BasicBlock) {
		if runs[b] {
			return
		}
		runs[b] = true
		succs := b.Succs
		if iff, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If); ok {
			if taken, ok := agentBranch(iff.Cond, frames, errv, t); ok {
				succs = succs[taken : taken+1]
			}
		}
		for _, s := range succs {
			visit(s)
		}
	}
	visit(start)
	return runs
}

func agentBranch(cond ssa.Value, frames map[ssa.Value]bool, errv ssa.Value, t types.Type) (int, bool) {
	switch c := cond.(type) {
	case *ssa.Extract:
		ta, ok := c.Tuple.(*ssa.TypeAssert)
		if !ok || !frames[ta.X] {
			return 0, false
		}
		if types.Identical(ta.AssertedType, t) {
			return 0, true
		}
		return 1, true
	case *ssa.BinOp:
		if c.X == errv && c.Op == token.NEQ {
			return 1, true
		}
		if c.X == errv && c.Op == token.EQL {
			return 0, true
		}
	}
	return 0, false
}
