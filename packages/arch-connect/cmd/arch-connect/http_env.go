package main

import (
	"cmp"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

type httpEnvSrc struct {
	name    ssa.Value
	param   int
	at      token.Pos
	mapType types.Type
	field   int
	steps   []string
}

type httpParamKey struct {
	fn    *ssa.Function
	index int
}

type httpParamRead struct {
	src httpEnvSrc
	ok  bool
}

type httpMapRead struct {
	steps []string
	ok    bool
}

func (g *httpGateCtx) envNeed(v ssa.Value, p httpPred, depth int) (httpNeed, bool) {
	src, ok := g.envOf(v, 0)
	if !ok {
		return httpNeed{}, false
	}
	if p.op != token.EQL || p.c == nil || p.c.Kind() != constant.String {
		return httpAnyWay(), true
	}
	name, ok := httpFoldString(src.name, nil, 0)
	at := g.w.httpWhere(src.at)
	if !ok || name == "" || at == "" {
		return httpAnyWay(), true
	}
	steps := src.steps
	if src.mapType != nil {
		read, ok := g.mapHolds(src.mapType, src.field, name, p, depth)
		if !ok {
			return httpAnyWay(), true
		}
		steps = append(slices.Clone(steps), read...)
	}
	value := constant.StringVal(p.c)
	step := fmt.Sprintf("%s compared with %q, read from the environment at %s", name, value, at)
	return httpNeed{ok: true, settings: []httpFound{{httpSetting{name, value, at}, append([]string{step}, steps...)}}}, true
}

func (g *httpGateCtx) envOf(v ssa.Value, depth int) (httpEnvSrc, bool) {
	if depth > 8 {
		return httpEnvSrc{}, false
	}
	switch x := v.(type) {
	case *ssa.Call:
		return g.envCall(x, 0, depth)
	case *ssa.Extract:
		switch t := x.Tuple.(type) {
		case *ssa.Call:
			return g.envCall(t, x.Index, depth)
		case *ssa.Lookup:
			if x.Index == 0 {
				return httpMapElem(t, -1)
			}
		}
	case *ssa.Field:
		return httpElemField(x.X, x.Field)
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			if whole, ok := httpWholeValue(fa.X); ok {
				return httpElemField(whole, fa.Field)
			}
		}
	case *ssa.Lookup:
		if !x.CommaOk {
			return httpMapElem(x, -1)
		}
	}
	return httpEnvSrc{}, false
}

func httpElemField(elem ssa.Value, field int) (httpEnvSrc, bool) {
	switch t := elem.(type) {
	case *ssa.Extract:
		if l, ok := t.Tuple.(*ssa.Lookup); ok && t.Index == 0 {
			return httpMapElem(l, field)
		}
	case *ssa.Lookup:
		if !t.CommaOk {
			return httpMapElem(t, field)
		}
	}
	return httpEnvSrc{}, false
}

func httpWholeValue(v ssa.Value) (ssa.Value, bool) {
	alloc, ok := v.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	var whole ssa.Value
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != alloc || whole != nil {
				return nil, false
			}
			whole = r.Val
		case *ssa.FieldAddr:
			for _, use := range *r.Referrers() {
				if load, ok := use.(*ssa.UnOp); !ok || load.Op != token.MUL {
					return nil, false
				}
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	return whole, whole != nil
}

func httpMapElem(l *ssa.Lookup, field int) (httpEnvSrc, bool) {
	if _, ok := l.X.Type().Underlying().(*types.Map); !ok {
		return httpEnvSrc{}, false
	}
	return httpEnvSrc{name: l.Index, at: l.Pos(), mapType: l.X.Type(), field: field}, true
}

func httpIsOSRead(fn *ssa.Function) bool {
	obj, ok := fn.Object().(*types.Func)
	return ok && obj.Pkg() != nil && obj.Pkg().Path() == "os" && (obj.Name() == "Getenv" || obj.Name() == "LookupEnv")
}

func (g *httpGateCtx) envCall(c *ssa.Call, index, depth int) (httpEnvSrc, bool) {
	common := c.Common()
	if common.IsInvoke() {
		return httpEnvSrc{}, false
	}
	fns, ok := g.funcValues(common.Value, 0)
	if !ok || len(fns) == 0 {
		return httpEnvSrc{}, false
	}
	var out httpEnvSrc
	for i, fn := range fns {
		var src httpEnvSrc
		switch {
		case httpIsOSRead(fn) && index == 0 && len(common.Args) == 1:
			src = httpEnvSrc{name: common.Args[0], at: c.Pos(), field: -1}
		case len(fn.Blocks) > 0:
			read := g.envParam(fn, index, depth+1)
			if !read.ok || read.src.param >= len(common.Args) {
				return httpEnvSrc{}, false
			}
			src = read.src
			src.name, src.at = common.Args[read.src.param], c.Pos()
			src.steps = append([]string{"through " + fn.String()}, read.src.steps...)
		default:
			return httpEnvSrc{}, false
		}
		if i > 0 && (src.name != out.name || src.field != out.field || (src.mapType == nil) != (out.mapType == nil) ||
			src.mapType != nil && !types.Identical(src.mapType, out.mapType)) {
			return httpEnvSrc{}, false
		}
		if i == 0 {
			out = src
		}
	}
	return out, true
}

func (g *httpGateCtx) envParam(fn *ssa.Function, index, depth int) httpParamRead {
	key := httpParamKey{fn, index}
	if r, ok := g.params[key]; ok {
		return r
	}
	g.params[key] = httpParamRead{}
	var out httpParamRead
	for _, b := range fn.Blocks {
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok {
			continue
		}
		if index >= len(ret.Results) {
			return httpParamRead{}
		}
		src, ok := g.envOf(ret.Results[index], depth+1)
		param, isParam := src.name.(*ssa.Parameter)
		if !ok || !isParam || param.Parent() != fn {
			return httpParamRead{}
		}
		src.param = slices.Index(fn.Params, param)
		if out.ok && (src.param != out.src.param || src.field != out.src.field || (src.mapType == nil) != (out.src.mapType == nil) ||
			src.mapType != nil && !types.Identical(src.mapType, out.src.mapType)) {
			return httpParamRead{}
		}
		if !out.ok {
			out = httpParamRead{src, true}
		}
	}
	g.params[key] = out
	return out
}

func (g *httpGateCtx) funcValues(v ssa.Value, depth int) ([]*ssa.Function, bool) {
	if depth > 6 {
		return nil, false
	}
	union := func(values []ssa.Value) ([]*ssa.Function, bool) {
		var out []*ssa.Function
		for _, value := range values {
			fns, ok := g.funcValues(value, depth+1)
			if !ok {
				return nil, false
			}
			for _, fn := range fns {
				if !slices.Contains(out, fn) {
					out = append(out, fn)
				}
			}
		}
		return out, len(out) > 0
	}
	switch x := v.(type) {
	case *ssa.Function:
		return []*ssa.Function{x}, true
	case *ssa.MakeClosure:
		if fn, ok := x.Fn.(*ssa.Function); ok {
			return []*ssa.Function{fn}, true
		}
	case *ssa.FreeVar:
		if bound, ok := httpCaptured(x); ok {
			return g.funcValues(bound, depth+1)
		}
	case *ssa.UnOp:
		if x.Op != token.MUL {
			return nil, false
		}
		cell := x.X
		if fv, ok := cell.(*ssa.FreeVar); ok {
			bound, ok := httpCaptured(fv)
			if !ok {
				return nil, false
			}
			cell = bound
		}
		if alloc, ok := cell.(*ssa.Alloc); ok {
			return union(directStores(alloc))
		}
	case *ssa.Parameter:
		fn := x.Parent()
		i := slices.Index(fn.Params, x)
		node := g.w.graph.Nodes[fn]
		if fn.Parent() != nil || g.usedAsValue(fn) || node == nil || i < 0 {
			return nil, false
		}
		var args []ssa.Value
		for _, edge := range node.In {
			if !g.runs(edge.Caller.Func) {
				continue
			}
			if a := edge.Site.Common().Args; i < len(a) {
				args = append(args, a[i])
			} else {
				return nil, false
			}
		}
		return union(args)
	}
	return nil, false
}

func (g *httpGateCtx) usedAsValue(fn *ssa.Function) bool {
	if g.values == nil {
		g.values = map[*ssa.Function]bool{}
		for _, f := range g.w.httpOrderedFunctions() {
			if !g.runs(f) {
				continue
			}
			for _, b := range f.Blocks {
				for _, ins := range b.Instrs {
					var callee *ssa.Value
					if c, ok := ins.(ssa.CallInstruction); ok {
						callee = &c.Common().Value
					}
					for _, op := range ins.Operands(nil) {
						if used, ok := (*op).(*ssa.Function); ok && op != callee {
							g.values[used] = true
						}
					}
				}
			}
		}
	}
	return g.values[fn]
}

func (g *httpGateCtx) mapHolds(mapType types.Type, field int, name string, p httpPred, depth int) ([]string, bool) {
	key := fmt.Sprintf("%s|%d|%s|%s", types.TypeString(mapType, nil), field, name, p.key())
	if r, ok := g.maps[key]; ok {
		return r.steps, r.ok
	}
	g.maps[key] = httpMapRead{}
	fail := func() ([]string, bool) { return nil, false }
	var envAt []string
	for _, u := range g.w.httpMapWrites() {
		if !g.runs(u.Parent()) || !types.Identical(u.Map.Type(), mapType) || httpKeyCannotBe(u.Key, name) {
			continue
		}
		value := u.Value
		if field >= 0 {
			st, ok := value.Type().Underlying().(*types.Struct)
			if !ok || field >= st.NumFields() {
				return fail()
			}
			stored, set, ok := httpStructField(value, field)
			if !ok {
				return fail()
			}
			if !set {
				if httpZeroNeed(st.Field(field).Type(), p).ok {
					return fail()
				}
				continue
			}
			value = stored
		}
		if src, ok := g.envOf(value, 0); ok && src.mapType == nil && src.name == u.Key {
			envAt = append(envAt, g.w.httpWhere(u.Pos()))
			continue
		}
		if !g.need(value, p, depth+1).ok {
			continue
		}
		return fail()
	}
	if len(envAt) == 0 {
		return fail()
	}
	step := fmt.Sprintf("an element of %s at %s holds what os.LookupEnv or os.Getenv answers for its key: the write at %s; every other write of one cannot be at %s or cannot equal it",
		types.TypeString(mapType, func(p *types.Package) string { return p.Name() }), name, strings.Join(envAt, ", "), name)
	g.maps[key] = httpMapRead{[]string{step}, true}
	return []string{step}, true
}

func httpStructField(v ssa.Value, field int) (ssa.Value, bool, bool) {
	if c, ok := v.(*ssa.Const); ok && c.Value == nil {
		return nil, false, true
	}
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, false, false
	}
	alloc, ok := load.X.(*ssa.Alloc)
	if !ok {
		return nil, false, false
	}
	return httpLiteralField(alloc, field)
}

func httpKeyCannotBe(key ssa.Value, name string) bool {
	if text, ok := httpFoldString(key, nil, 0); ok {
		return text != name
	}
	b, ok := key.(*ssa.BinOp)
	if !ok || b.Op != token.ADD {
		return false
	}
	if end, ok := httpFoldString(b.Y, nil, 0); ok && !strings.HasSuffix(name, end) {
		return true
	}
	if start, ok := httpFoldString(b.X, nil, 0); ok && !strings.HasPrefix(name, start) {
		return true
	}
	return false
}

func httpLiteralField(a *ssa.Alloc, field int) (ssa.Value, bool, bool) {
	var value ssa.Value
	for _, ref := range *a.Referrers() {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			for _, use := range *r.Referrers() {
				switch u := use.(type) {
				case *ssa.Store:
					if u.Addr != r {
						return nil, false, false
					}
					if r.Field == field {
						if value != nil {
							return nil, false, false
						}
						value = u.Val
					}
				case *ssa.UnOp, *ssa.DebugRef:
				default:
					return nil, false, false
				}
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			return nil, false, false
		}
	}
	return value, value != nil, true
}

var httpMapWriteCache sync.Map

func (w *world) httpMapWrites() []*ssa.MapUpdate {
	if cached, ok := httpMapWriteCache.Load(w); ok {
		return cached.([]*ssa.MapUpdate)
	}
	var out []*ssa.MapUpdate
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if u, ok := ins.(*ssa.MapUpdate); ok {
					out = append(out, u)
				}
			}
		}
	}
	httpMapWriteCache.Store(w, out)
	return out
}

var httpOrderedCache sync.Map

func (w *world) httpOrderedFunctions() []*ssa.Function {
	if cached, ok := httpOrderedCache.Load(w); ok {
		return cached.([]*ssa.Function)
	}
	var out []*ssa.Function
	for fn := range w.functionSet() {
		out = append(out, fn)
	}
	slices.SortFunc(out, func(a, b *ssa.Function) int {
		pa, pb := w.fset.PositionFor(a.Pos(), false), w.fset.PositionFor(b.Pos(), false)
		return cmp.Or(cmp.Compare(pa.Filename, pb.Filename), cmp.Compare(pa.Line, pb.Line), cmp.Compare(pa.Column, pb.Column),
			cmp.Compare(a.String(), b.String()))
	})
	httpOrderedCache.Store(w, out)
	return out
}

var httpFunctionKeyCache sync.Map

func (w *world) httpFunctionOfEnd(e end) *ssa.Function {
	var index map[string]*ssa.Function
	if cached, ok := httpFunctionKeyCache.Load(w); ok {
		index = cached.(map[string]*ssa.Function)
	} else {
		index = map[string]*ssa.Function{}
		seen := map[string]bool{}
		for _, fn := range w.httpOrderedFunctions() {
			k := functionKey(fn)
			if seen[k] {
				index[k] = nil
				continue
			}
			seen[k] = true
			index[k] = fn
		}
		httpFunctionKeyCache.Store(w, index)
	}
	key, ok := w.endFunctions[e]
	if !ok {
		return nil
	}
	return index[key]
}

func (w *world) httpServeMarks(routes []route) {
	reachOf := map[string]map[*ssa.Function]bool{}
	for _, p := range w.programs() {
		reachOf[p.dir] = p.reachable
	}
	gates := map[string]*httpGateCtx{}
	hooks := map[string]httpGate{}
	for i := range routes {
		r := &routes[i]
		if r.handler != nil {
			if fn := w.httpFunctionOfEnd(*r.handler); fn != nil {
				r.httpNotFound = w.httpNotFoundHow(fn)
			}
		}
		if r.httpHook == nil && r.httpSite == nil {
			continue
		}
		keys := r.stores
		if r.inProcess != "" || len(keys) == 0 {
			keys = []string{""}
		}
		for _, k := range keys {
			reach := reachOf[k]
			var gate httpGate
			if r.httpHook != nil {
				hk := k + "\x00" + types.TypeString(r.httpHook, nil)
				cached, ok := hooks[hk]
				if !ok {
					cached = w.httpHookGate(reach, r.httpHook, r.mounts)
					hooks[hk] = cached
				}
				gate = cached
			} else {
				g := gates[k]
				if g == nil {
					g = w.httpGateFor(reach, nil)
					gates[k] = g
				}
				gate = g.mountGate(r.httpSite)
			}
			if gate.onlyWhen != "" {
				if r.httpGates == nil {
					r.httpGates = map[string]httpGate{}
				}
				r.httpGates[k] = gate
			}
		}
	}
}
