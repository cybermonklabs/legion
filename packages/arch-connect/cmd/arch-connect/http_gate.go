package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type httpSetting struct {
	name, value, read string
}

type httpFound struct {
	setting httpSetting
	steps   []string
}

type httpNeed struct {
	ok       bool
	settings []httpFound
}

type httpPred struct {
	op token.Token
	c  constant.Value
}

func (p httpPred) key() string {
	if p.c == nil {
		return p.op.String() + " nil"
	}
	return p.op.String() + " " + p.c.ExactString()
}

func httpIs(b bool) httpPred { return httpPred{token.EQL, constant.MakeBool(b)} }

func (p httpPred) httpBoolOf() (bool, bool) {
	if p.c == nil || p.c.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(p.c) == (p.op == token.EQL), true
}

func httpAnyWay() httpNeed { return httpNeed{ok: true} }

func httpBoth(a, b httpNeed) httpNeed {
	if !a.ok || !b.ok {
		return httpNeed{}
	}
	out := httpNeed{ok: true, settings: slices.Clone(a.settings)}
	for _, f := range b.settings {
		if i := httpFind(out.settings, f.setting); i >= 0 {
			out.settings[i].steps = httpJoinSteps(out.settings[i].steps, f.steps)
		} else {
			out.settings = append(out.settings, f)
		}
	}
	return out
}

func httpEither(ways []httpNeed) httpNeed {
	var live []httpNeed
	for _, w := range ways {
		if w.ok {
			live = append(live, w)
		}
	}
	if len(live) == 0 {
		return httpNeed{}
	}
	out := httpNeed{ok: true}
	for _, f := range live[0].settings {
		found, inAll := f, true
		for _, other := range live[1:] {
			i := httpFind(other.settings, f.setting)
			if i < 0 {
				inAll = false
				break
			}
			found.steps = httpJoinSteps(found.steps, other.settings[i].steps)
		}
		if inAll {
			out.settings = append(out.settings, found)
		}
	}
	return out
}

func httpFind(settings []httpFound, s httpSetting) int {
	return slices.IndexFunc(settings, func(f httpFound) bool { return f.setting.name == s.name && f.setting.value == s.value })
}

func httpJoinSteps(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func httpStep(n httpNeed, step string) httpNeed {
	if step == "" {
		return n
	}
	out := httpNeed{ok: n.ok}
	for _, f := range n.settings {
		out.settings = append(out.settings, httpFound{f.setting, append([]string{step}, f.steps...)})
	}
	return out
}

func httpConstNeed(c constant.Value, p httpPred) httpNeed {
	if c == nil || p.c == nil {
		if c == nil && p.c == nil {
			return httpNeed{ok: p.op == token.EQL}
		}
		return httpAnyWay()
	}
	numeric := func(k constant.Kind) bool { return k == constant.Int || k == constant.Float }
	if c.Kind() != p.c.Kind() && !(numeric(c.Kind()) && numeric(p.c.Kind())) {
		return httpAnyWay()
	}
	return httpNeed{ok: constant.Compare(c, p.op, p.c)}
}

func httpZeroNeed(t types.Type, p httpPred) httpNeed {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return httpConstNeed(constant.MakeBool(false), p)
		case u.Info()&types.IsString != 0:
			return httpConstNeed(constant.MakeString(""), p)
		case u.Info()&types.IsNumeric != 0:
			return httpConstNeed(constant.MakeInt64(0), p)
		}
	case *types.Pointer, *types.Interface, *types.Slice, *types.Map, *types.Signature, *types.Chan:
		return httpConstNeed(nil, p)
	}
	return httpAnyWay()
}

const httpGateDepth = 40

type httpMemoKey struct {
	v    ssa.Value
	pred string
}

type httpGateCtx struct {
	w       *world
	reach   map[*ssa.Function]bool
	left    map[ssa.Value]bool
	leftOut []string
	memo    map[httpMemoKey]httpNeed
	busy    map[httpMemoKey]bool
	blocks  map[*ssa.BasicBlock]httpNeed
	params  map[httpParamKey]httpParamRead
	maps    map[string]httpMapRead
	values  map[*ssa.Function]bool
	cut     bool
}

func (w *world) httpGateFor(reach map[*ssa.Function]bool, left map[ssa.Value]bool) *httpGateCtx {
	return &httpGateCtx{w: w, reach: reach, left: left, memo: map[httpMemoKey]httpNeed{}, busy: map[httpMemoKey]bool{},
		blocks: map[*ssa.BasicBlock]httpNeed{}, params: map[httpParamKey]httpParamRead{}, maps: map[string]httpMapRead{}}
}

func (g *httpGateCtx) runs(fn *ssa.Function) bool {
	return fn != nil && (g.reach == nil || g.reach[fn])
}

func (g *httpGateCtx) need(v ssa.Value, p httpPred, depth int) httpNeed {
	if v == nil {
		return httpAnyWay()
	}
	if depth > httpGateDepth {
		g.cut = true
		return httpAnyWay()
	}
	key := httpMemoKey{v, p.key()}
	if n, ok := g.memo[key]; ok {
		return n
	}
	if g.busy[key] {
		return httpAnyWay()
	}
	g.busy[key] = true
	outer := g.cut
	g.cut = false
	n := g.needOf(v, p, depth)
	delete(g.busy, key)
	if !g.cut {
		g.memo[key] = n
	}
	g.cut = g.cut || outer
	return n
}

func (g *httpGateCtx) needOf(v ssa.Value, p httpPred, depth int) httpNeed {
	if n, ok := g.envNeed(v, p, depth); ok {
		return n
	}
	switch x := v.(type) {
	case *ssa.Const:
		return httpConstNeed(x.Value, p)
	case *ssa.ChangeType:
		return g.need(x.X, p, depth+1)
	case *ssa.UnOp:
		switch x.Op {
		case token.NOT:
			if b, ok := p.httpBoolOf(); ok {
				return g.need(x.X, httpIs(!b), depth+1)
			}
		case token.MUL:
			if fa, ok := x.X.(*ssa.FieldAddr); ok {
				return g.fieldNeed(fa.X.Type(), fa.Field, p, depth)
			}
		}
	case *ssa.Field:
		return g.fieldNeed(types.NewPointer(x.X.Type()), x.Field, p, depth)
	case *ssa.BinOp:
		b, ok := p.httpBoolOf()
		if !ok || (x.Op != token.EQL && x.Op != token.NEQ) {
			break
		}
		operand, other := x.X, x.Y
		if _, isConst := operand.(*ssa.Const); isConst {
			operand, other = x.Y, x.X
		}
		k, isConst := other.(*ssa.Const)
		if !isConst {
			break
		}
		op := x.Op
		if !b {
			op = map[token.Token]token.Token{token.EQL: token.NEQ, token.NEQ: token.EQL}[op]
		}
		return g.need(operand, httpPred{op, k.Value}, depth+1)
	case *ssa.Phi:
		var ways []httpNeed
		for i, edge := range x.Edges {
			from := x.Block().Preds[i]
			n := httpBoth(g.need(edge, p, depth+1), g.control(from, depth+1))
			if iff, ok := from.Instrs[len(from.Instrs)-1].(*ssa.If); ok && from.Succs[0] != from.Succs[1] {
				holds := from.Succs[0] == x.Block()
				n = httpBoth(n, httpStep(g.need(iff.Cond, httpIs(holds), depth+1), g.guardText(iff.Cond, holds)))
			}
			ways = append(ways, n)
		}
		return httpEither(ways)
	}
	return httpAnyWay()
}

func (g *httpGateCtx) fieldNeed(ptr types.Type, field int, p httpPred, depth int) httpNeed {
	pt, ok := ptr.Underlying().(*types.Pointer)
	if !ok {
		return httpAnyWay()
	}
	st, ok := pt.Elem().Underlying().(*types.Struct)
	if !ok || field >= st.NumFields() {
		return httpAnyWay()
	}
	label := httpFieldLabel(pt.Elem(), st.Field(field))
	ways := []httpNeed{httpZeroNeed(st.Field(field).Type(), p)}
	for _, s := range g.w.httpSortedStores(fieldKey{types.TypeString(ptr, nil), field}) {
		if !g.runs(s.Parent()) {
			continue
		}
		if g.left[httpRoot(s.Addr)] {
			if at := g.w.httpWhere(s.Pos()); at != "" && !slices.Contains(g.leftOut, at) {
				g.leftOut = append(g.leftOut, at)
			}
			continue
		}
		n := httpBoth(g.need(s.Val, p, depth+1), g.control(s.Block(), depth+1))
		ways = append(ways, httpStep(n, label+" set at "+g.w.httpWhere(s.Pos())))
	}
	return httpEither(ways)
}

func (g *httpGateCtx) control(b *ssa.BasicBlock, depth int) httpNeed {
	if n, ok := g.blocks[b]; ok {
		return n
	}
	g.blocks[b] = httpAnyWay()
	outer := g.cut
	g.cut = false
	n := httpAnyWay()
	for _, guard := range httpBlockGuards(b) {
		n = httpBoth(n, httpStep(g.need(guard.cond, httpIs(guard.holds), depth+1), g.guardText(guard.cond, guard.holds)))
		if !n.ok {
			break
		}
	}
	if g.cut {
		delete(g.blocks, b)
	} else {
		g.blocks[b] = n
	}
	g.cut = g.cut || outer
	return n
}

type httpBlockGuard struct {
	cond  ssa.Value
	holds bool
}

func httpBlockGuards(b *ssa.BasicBlock) []httpBlockGuard {
	var out []httpBlockGuard
	for d := b.Idom(); d != nil; d = d.Idom() {
		iff, ok := d.Instrs[len(d.Instrs)-1].(*ssa.If)
		if !ok || d.Succs[0] == d.Succs[1] {
			continue
		}
		for i, s := range d.Succs {
			if len(s.Preds) == 1 && s.Dominates(b) {
				out = append(out, httpBlockGuard{iff.Cond, i == 0})
			}
		}
	}
	return out
}

func httpRoot(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.Field:
			v = x.X
		default:
			return v
		}
	}
}

func httpBase(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.Field:
			v = x.X
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return v
			}
			v = x.X
		default:
			return v
		}
	}
}

func httpFieldLabel(t types.Type, f *types.Var) string {
	if named, ok := types.Unalias(t).(*types.Named); ok && named.Obj().Pkg() != nil {
		return named.Obj().Pkg().Name() + "." + named.Obj().Name() + "." + f.Name()
	}
	return f.Name()
}

func (w *world) httpWhere(pos token.Pos) string {
	if !pos.IsValid() {
		return ""
	}
	f, ok := w.files[w.fset.File(pos)]
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d", f.name, w.fset.PositionFor(pos, false).Line)
}

func (g *httpGateCtx) guardText(cond ssa.Value, holds bool) string {
	text, pos := g.describe(cond)
	where := g.w.httpWhere(pos)
	if where != "" {
		where = " (" + where + ")"
	}
	if holds {
		return "under " + text + where
	}
	return "where " + text + " is false" + where
}

func (g *httpGateCtx) describe(v ssa.Value) (string, token.Pos) {
	switch x := v.(type) {
	case *ssa.UnOp:
		if x.Op == token.NOT {
			text, pos := g.describe(x.X)
			return "not " + text, pos
		}
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			st := fa.X.Type().Underlying().(*types.Pointer).Elem()
			return httpFieldLabel(st, st.Underlying().(*types.Struct).Field(fa.Field)), fa.Pos()
		}
	case *ssa.Field:
		return httpFieldLabel(x.X.Type(), x.X.Type().Underlying().(*types.Struct).Field(x.Field)), x.Pos()
	case *ssa.BinOp:
		if e, ok := g.w.nodes[x.Pos()].(*ast.BinaryExpr); ok {
			if text, ok := g.w.httpSource(e); ok {
				return text, x.Pos()
			}
		}
		left, _ := g.describe(x.X)
		right, _ := g.describe(x.Y)
		return left + " " + x.Op.String() + " " + right, x.Pos()
	case *ssa.Const:
		if x.Value == nil {
			return "nil", token.NoPos
		}
		return x.Value.ExactString(), token.NoPos
	case *ssa.Call:
		if callee := x.Common().StaticCallee(); callee != nil {
			return callee.Name() + "(…)", x.Pos()
		}
	}
	return "a condition", v.Pos()
}

func (w *world) httpSource(n ast.Node) (string, bool) {
	tf := w.fset.File(n.Pos())
	f, ok := w.files[tf]
	if !ok {
		return "", false
	}
	start, stop := tf.Offset(n.Pos()), tf.Offset(n.End())
	if start >= stop || stop > len(f.text) {
		return "", false
	}
	return string(f.text[start:stop]), true
}

type httpGate struct {
	onlyWhen, how string
}

func (g httpGate) mark(v via) via {
	if g.onlyWhen != "" {
		v.OnlyWhen = g.onlyWhen
		v.How += g.how
	}
	return v
}

func httpGateOf(n httpNeed, lead string, leftOut []string) httpGate {
	if !n.ok || len(n.settings) == 0 {
		return httpGate{}
	}
	settings := slices.Clone(n.settings)
	sort.Slice(settings, func(a, b int) bool { return settings[a].setting.name < settings[b].setting.name })
	var names, steps []string
	for _, f := range settings {
		names = append(names, fmt.Sprintf("%s=%s (%s)", f.setting.name, f.setting.value, f.setting.read))
		steps = httpJoinSteps(steps, f.steps)
	}
	only := strings.Join(names, " and ")
	how := "; mounted only when " + only + ": " + lead + strings.Join(steps, ", ")
	if len(leftOut) > 0 {
		how += "; left out: the stores at " + strings.Join(leftOut, ", ") + ", into a value that only a call whose routes no mount registers reads"
	}
	return httpGate{onlyWhen: only, how: how}
}

func (g *httpGateCtx) mountGate(site ssa.CallInstruction) httpGate {
	n := g.control(site.Block(), 0)
	return httpGateOf(n, "the registration at "+g.w.httpWhere(site.Pos())+" runs ", nil)
}

func (w *world) httpHookGate(reach map[*ssa.Function]bool, decl types.Type, mounts []*ssa.Function) httpGate {
	st, ok := decl.Underlying().(*types.Struct)
	if !ok {
		return httpGate{}
	}
	field := -1
	for i := range st.NumFields() {
		if st.Field(i).Name() == "TestHook" {
			field = i
		}
	}
	if field < 0 {
		return httpGate{}
	}
	type hookCall struct {
		fn   *ssa.Function
		call ssa.CallInstruction
	}
	var calls []hookCall
	for _, fn := range w.httpOrderedFunctions() {
		if reach != nil && !reach[fn] {
			continue
		}
		for _, b := range fn.Blocks {
			iff, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
			if !ok {
				continue
			}
			read, holds, ok := httpHookRead(iff.Cond, decl, field)
			if !ok {
				continue
			}
			hooked := b.Succs[0]
			if !holds {
				hooked = b.Succs[1]
			}
			if len(hooked.Preds) != 1 {
				continue
			}
			root := httpBase(read)
			for _, bb := range fn.Blocks {
				if !hooked.Dominates(bb) {
					continue
				}
				for _, ins := range bb.Instrs {
					c, ok := ins.(ssa.CallInstruction)
					if !ok {
						continue
					}
					if slices.ContainsFunc(c.Common().Args, func(a ssa.Value) bool {
						return types.Identical(a.Type(), decl) && httpBase(a) == root
					}) {
						calls = append(calls, hookCall{fn, c})
					}
				}
			}
		}
	}
	if len(calls) == 0 {
		return httpGate{}
	}
	left := map[ssa.Value]bool{}
	var mounted []string
	for _, gate := range httpUnique(calls, func(c hookCall) *ssa.Function { return c.fn }) {
		node := w.graph.Nodes[gate]
		if node == nil {
			return httpGate{}
		}
		any := false
		for _, edge := range node.In {
			if reach != nil && !reach[edge.Caller.Func] {
				continue
			}
			if httpFeedsMount(edge.Site, mounts) {
				any = true
				mounted = append(mounted, w.httpWhere(edge.Site.Pos()))
				continue
			}
			for _, a := range edge.Site.Common().Args {
				if alloc, ok := a.(*ssa.Alloc); ok && httpOnlyFeeds(alloc, edge.Site) {
					httpLeaveOut(alloc, left)
				}
			}
		}
		if !any {
			return httpGate{}
		}
	}
	g := w.httpGateFor(reach, left)
	var ways []httpNeed
	var at []string
	for _, c := range calls {
		ways = append(ways, g.control(c.call.Block(), 0))
		at = append(at, c.fn.String()+" passes a declaration whose TestHook is true to a call at "+w.httpWhere(c.call.Pos()))
	}
	lead := strings.Join(at, "; ") + " (its answer reaches the mount at " + strings.Join(mounted, ", ") + ") only "
	return httpGateOf(httpEither(ways), lead, g.leftOut)
}

func httpHookRead(cond ssa.Value, decl types.Type, field int) (ssa.Value, bool, bool) {
	holds := true
	if not, ok := cond.(*ssa.UnOp); ok && not.Op == token.NOT {
		cond, holds = not.X, false
	}
	switch x := cond.(type) {
	case *ssa.Field:
		if x.Field == field && types.Identical(x.X.Type(), decl) {
			return x.X, holds, true
		}
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL && fa.Field == field && types.Identical(fa.X.Type(), types.NewPointer(decl)) {
			return fa.X, holds, true
		}
	}
	return nil, false, false
}

func httpFeedsMount(site ssa.CallInstruction, mounts []*ssa.Function) bool {
	call, ok := site.(*ssa.Call)
	if !ok || call.Referrers() == nil {
		return false
	}
	for _, ref := range *call.Referrers() {
		if c, ok := ref.(ssa.CallInstruction); ok && slices.Contains(mounts, c.Common().StaticCallee()) && slices.Contains(c.Common().Args, ssa.Value(call)) {
			return true
		}
	}
	return false
}

func httpOnlyFeeds(alloc *ssa.Alloc, site ssa.Instruction) bool {
	var fieldsOnly func(v ssa.Value) bool
	fieldsOnly = func(v ssa.Value) bool {
		for _, ref := range *v.Referrers() {
			switch r := ref.(type) {
			case *ssa.FieldAddr:
				if !fieldsOnly(r) {
					return false
				}
			case *ssa.Store:
				if r.Addr != v {
					return false
				}
			case *ssa.DebugRef:
			default:
				return false
			}
		}
		return true
	}
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			if !fieldsOnly(r) {
				return false
			}
		case *ssa.DebugRef:
		default:
			if r != site {
				return false
			}
		}
	}
	return true
}

func httpLeaveOut(alloc *ssa.Alloc, left map[ssa.Value]bool) {
	if left[alloc] {
		return
	}
	left[alloc] = true
	var walk func(v ssa.Value)
	walk = func(v ssa.Value) {
		for _, ref := range *v.Referrers() {
			switch r := ref.(type) {
			case *ssa.FieldAddr:
				walk(r)
			case *ssa.Store:
				load, ok := r.Val.(*ssa.UnOp)
				if !ok || load.Op != token.MUL || r.Addr != v {
					continue
				}
				part, ok := load.X.(*ssa.Alloc)
				if ok && len(*load.Referrers()) == 1 && httpOnlyFeeds(part, load) {
					httpLeaveOut(part, left)
				}
			}
		}
	}
	walk(alloc)
}

func httpUnique[T any, K comparable](items []T, key func(T) K) []K {
	var out []K
	for _, item := range items {
		if k := key(item); !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}
