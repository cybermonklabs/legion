package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const agentGuardDepth = 12

const agentGuardWhere = 3

type agentGuard map[*types.TypeName]agentAllowed

type agentAllowed struct {
	consts []*types.Const
	where  []string
}

func agentAnd(a, b agentGuard) agentGuard {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := agentGuard{}
	for tn, x := range a {
		out[tn] = x
	}
	for tn, y := range b {
		x, ok := out[tn]
		if !ok {
			out[tn] = y
			continue
		}
		var both []*types.Const
		for _, c := range x.consts {
			if slices.Contains(y.consts, c) {
				both = append(both, c)
			}
		}
		if len(both) == 0 {
			delete(out, tn)
			continue
		}
		out[tn] = agentAllowed{both, agentWhereUnion(x.where, y.where)}
	}
	return out
}

func agentOr(a, b agentGuard) agentGuard {
	out := agentGuard{}
	for tn, x := range a {
		y, ok := b[tn]
		if !ok {
			continue
		}
		either := slices.Clone(x.consts)
		for _, c := range y.consts {
			if !slices.Contains(either, c) {
				either = append(either, c)
			}
		}
		slices.SortFunc(either, func(p, q *types.Const) int { return strings.Compare(p.Name(), q.Name()) })
		out[tn] = agentAllowed{either, agentWhereUnion(x.where, y.where)}
	}
	return out
}

func agentWhereUnion(a, b []string) []string {
	out := slices.Clone(a)
	for _, w := range b {
		if !slices.Contains(out, w) && len(out) < agentGuardWhere {
			out = append(out, w)
		}
	}
	return out
}

func agentDisjoint(a, b agentGuard) (*types.TypeName, bool) {
	var names []*types.TypeName
	for tn := range a {
		if _, ok := b[tn]; ok {
			names = append(names, tn)
		}
	}
	slices.SortFunc(names, func(p, q *types.TypeName) int {
		return strings.Compare(p.Pkg().Path()+"."+p.Name(), q.Pkg().Path()+"."+q.Name())
	})
	for _, tn := range names {
		if !slices.ContainsFunc(a[tn].consts, func(c *types.Const) bool { return slices.Contains(b[tn].consts, c) }) {
			return tn, true
		}
	}
	return nil, false
}

func agentGuardWords(g agentGuard, tn *types.TypeName) string {
	x := g[tn]
	names := make([]string, len(x.consts))
	for i, c := range x.consts {
		names[i] = c.Pkg().Name() + "." + c.Name()
	}
	is := "is " + names[0]
	if len(names) > 1 {
		is = "is one of " + strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s.%s %s (%s)", tn.Pkg().Name(), tn.Name(), is, strings.Join(x.where, ", "))
}

type agentGuards struct {
	w       *world
	ix      *agentIndex
	enums   map[*types.TypeName][]*types.Const
	memo    map[*ssa.Function]agentGuard
	busy    map[*ssa.Function]bool
	live    map[*ssa.Function]bool
	refs    map[*ssa.Function][]ssa.Instruction
	makes   []*ssa.MakeInterface
	invokes map[string][]ssa.CallInstruction
	entries []entryPoint
	read    bool
	words   map[string][]ssa.Instruction
}

func (ix *agentIndex) agentGuards() *agentGuards {
	if ix.guards != nil {
		return ix.guards
	}
	g := &agentGuards{w: ix.w, ix: ix, enums: map[*types.TypeName][]*types.Const{}, memo: map[*ssa.Function]agentGuard{},
		busy: map[*ssa.Function]bool{}, live: map[*ssa.Function]bool{}, refs: map[*ssa.Function][]ssa.Instruction{},
		invokes: map[string][]ssa.CallInstruction{}}
	ix.guards = g
	ix.reachBinaries(map[*ssa.Function]bool{})
	for _, reached := range ix.reach {
		for fn := range reached {
			g.live[fn] = true
		}
	}
	for _, fn := range ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if mi, ok := ins.(*ssa.MakeInterface); ok {
					g.makes = append(g.makes, mi)
				}
				var called ssa.Value
				if call, ok := ins.(ssa.CallInstruction); ok {
					if c := call.Common(); c.IsInvoke() {
						g.invokes[c.Method.Name()] = append(g.invokes[c.Method.Name()], call)
					} else {
						called = c.Value
					}
				}
				for _, op := range ins.Operands(nil) {
					if f, ok := (*op).(*ssa.Function); ok && *op != called {
						g.refs[f] = append(g.refs[f], ins)
					}
				}
			}
		}
	}
	return g
}

func (g *agentGuards) enumOf(tn *types.TypeName) []*types.Const {
	if got, ok := g.enums[tn]; ok {
		return got
	}
	var out []*types.Const
	if basic, ok := tn.Type().Underlying().(*types.Basic); ok && basic.Info()&(types.IsString|types.IsInteger) != 0 && tn.Pkg() != nil {
		scope := tn.Pkg().Scope()
		for _, name := range scope.Names() {
			if c, ok := scope.Lookup(name).(*types.Const); ok && types.Identical(c.Type(), tn.Type()) {
				out = append(out, c)
			}
		}
	}
	if len(out) < 2 {
		out = nil
	}
	g.enums[tn] = out
	return out
}

func (g *agentGuards) enumConst(v ssa.Value) (*types.TypeName, *types.Const, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil {
		return nil, nil, false
	}
	named, ok := types.Unalias(c.Type()).(*types.Named)
	if !ok {
		return nil, nil, false
	}
	for _, k := range g.enumOf(named.Obj()) {
		if constant.Compare(k.Val(), token.EQL, c.Value) {
			return named.Obj(), k, true
		}
	}
	return nil, nil, false
}

func (g *agentGuards) enumTest(cond ssa.Value, wrapped bool) (tn *types.TypeName, c *types.Const, eq bool, pos token.Pos, ok bool) {
	switch x := cond.(type) {
	case *ssa.BinOp:
		if x.Op != token.EQL && x.Op != token.NEQ {
			return
		}
		if tn, c, ok = g.enumConst(x.Y); !ok {
			tn, c, ok = g.enumConst(x.X)
		}
		return tn, c, x.Op == token.EQL, x.Pos(), ok
	case *ssa.Call:
		callee := x.Call.StaticCallee()
		if wrapped || callee == nil || len(callee.Blocks) != 1 {
			return
		}
		body := callee.Blocks[0].Instrs
		ret, isRet := body[len(body)-1].(*ssa.Return)
		if !isRet || len(ret.Results) != 1 {
			return
		}
		tn, c, eq, _, ok = g.enumTest(ret.Results[0], true)
		return tn, c, eq, x.Pos(), ok
	}
	return
}

func (g *agentGuards) local(b *ssa.BasicBlock) agentGuard {
	var out agentGuard
	for d := b; d.Idom() != nil; d = d.Idom() {
		p := d.Idom()
		iff, ok := p.Instrs[len(p.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		tn, c, eq, pos, ok := g.enumTest(iff.Cond, false)
		if !ok {
			continue
		}
		taken := -1
		for i, s := range p.Succs {
			if len(s.Preds) == 1 && s.Dominates(b) {
				taken = i
			}
		}
		if taken < 0 {
			continue
		}
		set := []*types.Const{c}
		if eq != (taken == 0) {
			set = slices.DeleteFunc(slices.Clone(g.enumOf(tn)), func(k *types.Const) bool { return k == c })
		}
		where := g.w.reader(nil).agentWhere(b.Parent(), pos)
		out = agentAnd(out, agentGuard{tn: {set, []string{where}}})
	}
	return out
}

func (g *agentGuards) at(ins ssa.Instruction, depth int) agentGuard {
	return agentAnd(g.local(ins.Block()), g.ofFunc(ins.Parent(), depth))
}

func (g *agentGuards) entered(ins ssa.Instruction, depth int) (agentGuard, bool) {
	if !g.live[ins.Parent()] {
		return nil, false
	}
	return g.at(ins, depth), true
}

type agentGuardUnion struct {
	out agentGuard
	n   int
}

func (u *agentGuardUnion) add(x agentGuard, ok bool) {
	if !ok {
		return
	}
	if u.n == 0 {
		u.out = x
	} else {
		u.out = agentOr(u.out, x)
	}
	u.n++
}

func (g *agentGuards) ofFunc(fn *ssa.Function, depth int) agentGuard {
	if got, ok := g.memo[fn]; ok {
		return got
	}
	if depth > agentGuardDepth || g.busy[fn] {
		return nil
	}
	g.busy[fn] = true
	defer delete(g.busy, fn)
	var u agentGuardUnion
	if node := g.w.graph.Nodes[fn]; node != nil {
		for _, edge := range node.In {
			u.add(g.entered(edge.Site, depth+1))
		}
	}
	u.add(g.valueGuard(fn, depth+1))
	if recv := fn.Signature.Recv(); recv != nil {
		for _, call := range g.invokes[fn.Name()] {
			if iface, ok := call.Common().Value.Type().Underlying().(*types.Interface); ok &&
				(types.Implements(recv.Type(), iface) || types.Implements(types.NewPointer(recv.Type()), iface)) {
				x, ok := g.entered(call, depth+1)
				u.add(agentAnd(x, g.makeGuard(recv.Type(), depth+1)), ok)
			}
		}
	}
	g.memo[fn] = u.out
	return u.out
}

func (g *agentGuards) valueGuard(fn *ssa.Function, depth int) (agentGuard, bool) {
	var u agentGuardUnion
	for _, ref := range g.refs[fn] {
		x, ok := g.entered(ref, depth)
		if tn, c, at, isKey := g.mapKey(ref, fn); isKey {
			x = agentAnd(x, agentGuard{tn: {[]*types.Const{c}, []string{g.w.reader(nil).agentWhere(ref.Parent(), at)}}})
		}
		u.add(x, ok)
	}
	return u.out, u.n > 0
}

func (g *agentGuards) mapKey(ref ssa.Instruction, fn *ssa.Function) (*types.TypeName, *types.Const, token.Pos, bool) {
	var v ssa.Value = fn
	if conv, ok := ref.(*ssa.ChangeType); ok {
		v = conv
	}
	updates := []ssa.Instruction{ref}
	if val, ok := ref.(ssa.Value); ok {
		updates = referrers(val)
	}
	for _, u := range updates {
		if mu, ok := u.(*ssa.MapUpdate); ok && mu.Value == v {
			tn, c, ok := g.enumConst(mu.Key)
			return tn, c, mu.Pos(), ok
		}
	}
	return nil, nil, token.NoPos, false
}

func (g *agentGuards) makeGuard(t types.Type, depth int) agentGuard {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	var u agentGuardUnion
	for _, mi := range g.makes {
		x := mi.X.Type()
		if p, ok := x.(*types.Pointer); ok {
			x = p.Elem()
		}
		if types.Identical(x, t) {
			u.add(g.entered(mi, depth))
		}
	}
	return u.out
}

func (g *agentGuards) programOf(fn *ssa.Function) (agentGuard, []string) {
	if !g.read {
		g.entries, g.read = g.w.receivers(), true
	}
	byFn := map[*ssa.Function][]entryPoint{}
	for _, e := range g.entries {
		byFn[e.fn] = append(byFn[e.fn], e)
	}
	var found []entryPoint
	seen := map[*ssa.Function]bool{}
	next := []*ssa.Function{fn}
	for depth := 0; len(next) > 0 && depth <= agentGuardDepth; depth++ {
		var later []*ssa.Function
		for _, f := range next {
			if seen[f] {
				continue
			}
			seen[f] = true
			found = append(found, byFn[f]...)
			later = append(later, g.callersOf(f)...)
		}
		next = later
	}
	var progs agentGuardUnion
	var names []string
	for _, e := range found {
		fields := strings.Fields(e.name)
		if e.binary != agentLegionBinary || len(fields) < 2 {
			return nil, nil
		}
		var sites agentGuardUnion
		for _, site := range g.wordSites(fields[len(fields)-1]) {
			sites.add(g.at(site, 0), true)
		}
		progs.add(sites.out, true)
		names = append(names, e.prog)
	}
	slices.Sort(names)
	return progs.out, slices.Compact(names)
}

func (g *agentGuards) callersOf(fn *ssa.Function) []*ssa.Function {
	var out []*ssa.Function
	for _, call := range g.ix.callers(fn) {
		out = append(out, call.Parent())
	}
	if recv := fn.Signature.Recv(); recv != nil {
		for _, call := range g.invokes[fn.Name()] {
			if iface, ok := call.Common().Value.Type().Underlying().(*types.Interface); ok &&
				(types.Implements(recv.Type(), iface) || types.Implements(types.NewPointer(recv.Type()), iface)) {
				out = append(out, call.Parent())
			}
		}
	}
	return out
}

func (g *agentGuards) wordSites(word string) []ssa.Instruction {
	if g.words == nil {
		g.words = map[string][]ssa.Instruction{}
	}
	if got, ok := g.words[word]; ok {
		return got
	}
	var out []ssa.Instruction
	for _, fn := range g.ix.funcs {
		if !g.live[fn] {
			continue
		}
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if st, ok := ins.(*ssa.Store); ok {
					if fa, ok := st.Addr.(*ssa.FieldAddr); ok && isCobraCommand(fa.X.Type()) && agentFieldName(fa) == "Use" {
						continue
					}
				}
				if op, ok := ins.(*ssa.BinOp); ok && (op.Op == token.EQL || op.Op == token.NEQ) {
					continue
				}
				for _, op := range ins.Operands(nil) {
					if *op == nil {
						continue
					}
					if s, ok := agentConstString(*op); ok && s == word {
						out = append(out, ins)
						break
					}
				}
			}
		}
	}
	g.words[word] = out
	return out
}
