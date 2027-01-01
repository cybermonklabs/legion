package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"sort"

	"golang.org/x/tools/go/ssa"
)

func (w *world) httpEntryTable(c ssa.CallInstruction, at end) ([]route, bool) {
	_, args := callTarget(c.Common())
	if len(args) != 2 {
		return nil, false
	}
	base := httpEntryBase(args[0], nil, 0)
	if base == nil {
		return nil, false
	}
	src := indexedSource(base)
	if src == nil {
		return nil, false
	}
	slice, ok := src.Type().Underlying().(*types.Slice)
	if !ok {
		return nil, false
	}
	call, ok := src.(*ssa.Call)
	if !ok {
		return nil, false
	}
	builder := call.Common().StaticCallee()
	if builder == nil || len(builder.Blocks) == 0 {
		return nil, false
	}
	guard, guarded := w.httpMapGuard(c, args[0])
	fromElement := httpUsesValue(args[1], base, 0)
	fieldsByAddress := structs(builder, namedType(slice.Elem()))
	read := w.httpTableRead(c, base)
	if read.open != "" {
		return []route{w.httpOpenRead(c, at, read.open)}, true
	}
	members, why := read.members(w, builder)
	if why != "" {
		return []route{w.httpOpenRead(c, at, why)}, true
	}
	notes := w.httpReadNotes(c, read)
	var rows []route
	resolved := 0
	for _, value := range members {
		addr := unaddress(value)
		fields := fieldsByAddress[addr]
		pattern, ok := w.httpEntryText(args[0], base, fields, slice.Elem(), 0)
		if !ok {
			continue
		}
		resolved++
		if guarded && !guard(pattern) {
			continue
		}
		method, path := muxPattern(pattern)
		p := w.fset.PositionFor(addr.Pos(), false)
		where := at.File
		if f, ok := w.files[w.fset.File(addr.Pos())]; ok {
			where = f.name
		}
		r := route{method: method, path: path, registration: at, detail: fmt.Sprintf("table entry in %s (%s:%d)", builder.Name(), where, p.Line), mounts: []*ssa.Function{c.Parent()}, value: args[1], httpNotes: notes, httpFields: fields}
		if fromElement {
			h, field, why := w.httpEntryHandler(fields)
			r.handler, r.handlerOpen = h, why
			if field != nil {
				r.value = field
			}
			if h == nil && field == nil {
				if fn, factory := w.routeHandler(args[1]); fn != nil {
					r.handler, r.factory, r.handlerOpen = fn, factory, ""
				}
			}
		} else {
			r.handler, r.factory = w.routeHandler(args[1])
		}
		rows = append(rows, r)
	}
	return rows, resolved > 0
}

func httpEntryBase(v ssa.Value, base ssa.Value, depth int) ssa.Value {
	if v == nil || depth > 8 {
		return nil
	}
	var read ssa.Value
	switch x := peel(v).(type) {
	case *ssa.Const:
		return base
	case *ssa.BinOp:
		if x.Op != token.ADD {
			return nil
		}
		left := httpEntryBase(x.X, base, depth+1)
		if left == nil {
			if _, constant := peel(x.X).(*ssa.Const); !constant {
				return nil
			}
			left = base
		}
		right := httpEntryBase(x.Y, left, depth+1)
		if right == nil {
			if _, constant := peel(x.Y).(*ssa.Const); !constant {
				return nil
			}
			right = left
		}
		return right
	case *ssa.Field:
		read = x.X
	case *ssa.UnOp:
		fa, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return nil
		}
		read = fa.X
	default:
		return nil
	}
	if base != nil && base != read {
		return nil
	}
	return read
}

func (w *world) httpEntryText(v, base ssa.Value, fields map[string]ssa.Value, elem types.Type, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	field := -1
	switch x := peel(v).(type) {
	case *ssa.Const:
		if x.Value == nil || x.Value.Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(x.Value), true
	case *ssa.BinOp:
		left, ok := w.httpEntryText(x.X, base, fields, elem, depth+1)
		if !ok {
			return "", false
		}
		right, ok := w.httpEntryText(x.Y, base, fields, elem, depth+1)
		return left + right, ok
	case *ssa.Field:
		if x.X == base {
			field = x.Field
		}
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && fa.X == base {
			field = fa.Field
		}
	}
	st, ok := elem.Underlying().(*types.Struct)
	if field < 0 || !ok || field >= st.NumFields() {
		return "", false
	}
	name := st.Field(field).Name()
	value, written := fields[name]
	if !written {
		if b, ok := st.Field(field).Type().Underlying().(*types.Basic); ok && b.Info()&types.IsString != 0 {
			return "", true
		}
		return "", false
	}
	return w.text(value)
}

func httpUsesValue(v, target ssa.Value, depth int) bool {
	if v == nil || depth > 8 {
		return false
	}
	if v == target {
		return true
	}
	switch x := peel(v).(type) {
	case *ssa.Call:
		for _, arg := range x.Common().Args {
			if httpUsesValue(arg, target, depth+1) {
				return true
			}
		}
	case *ssa.MakeClosure:
		for _, b := range x.Bindings {
			if httpUsesValue(b, target, depth+1) {
				return true
			}
		}
	case *ssa.Alloc:
		for _, stored := range directStores(x) {
			if httpUsesValue(stored, target, depth+1) {
				return true
			}
		}
	case *ssa.UnOp:
		return x == target || httpUsesValue(x.X, target, depth+1)
	case *ssa.Convert:
		return httpUsesValue(x.X, target, depth+1)
	case *ssa.Phi:
		for _, e := range x.Edges {
			if httpUsesValue(e, target, depth+1) {
				return true
			}
		}
	}
	return peel(v) == target
}

func (w *world) httpEntryHandler(fields map[string]ssa.Value) (*end, ssa.Value, string) {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	var found *ssa.Function
	var from ssa.Value
	for _, name := range names {
		fn := w.httpAdapted(fields[name], 0)
		if fn == nil {
			continue
		}
		if found != nil && found != fn {
			return nil, nil, "the table row names two request handlers, " + found.String() + " and " + fn.String()
		}
		found, from = fn, fields[name]
	}
	if found == nil {
		return nil, nil, "no field of the table row is a request handler or an adapter that calls one"
	}
	h, ok := w.handler(found)
	if !ok {
		return nil, nil, "the table row's handler " + found.String() + " has no source in the repository"
	}
	return &h, from, ""
}

func (w *world) httpAdapted(v ssa.Value, depth int) *ssa.Function {
	if v == nil || depth > 4 {
		return nil
	}
	if fn := function(v); fn != nil {
		if httpTakesRequest(fn.Signature) {
			return fn
		}
		return nil
	}
	call, ok := peel(v).(*ssa.Call)
	if !ok {
		return nil
	}
	g := call.Common().StaticCallee()
	if g == nil || len(g.Blocks) == 0 || len(g.Params) != len(call.Common().Args) {
		return nil
	}
	var found *ssa.Function
	for i, arg := range call.Common().Args {
		var h *ssa.Function
		if fn := function(arg); fn != nil && httpTakesRequest(fn.Signature) && httpServesParam(g.Params[i]) {
			h = fn
		} else if _, nested := peel(arg).(*ssa.Call); nested && httpReturnsParam(g, i) {
			h = w.httpAdapted(arg, depth+1)
		}
		if h == nil {
			continue
		}
		if found != nil && found != h {
			return nil
		}
		found = h
	}
	return found
}

func httpServesParam(p *ssa.Parameter) bool {
	if servesValue(p, 0) {
		return true
	}
	for _, ref := range *p.Referrers() {
		if store, ok := ref.(*ssa.Store); ok && store.Val == p {
			if cell, ok := store.Addr.(*ssa.Alloc); ok && servesValue(cell, 0) {
				return true
			}
		}
	}
	return false
}

func httpTakesRequest(sig *types.Signature) bool {
	writer, request := false, false
	for i := range sig.Params().Len() {
		switch types.TypeString(sig.Params().At(i).Type(), nil) {
		case "net/http.ResponseWriter":
			writer = true
		case "*net/http.Request":
			request = true
		}
	}
	return writer && request
}

func httpReturnsParam(g *ssa.Function, i int) bool {
	values := returned(g)
	if len(values) == 0 || i >= len(g.Params) {
		return false
	}
	param := g.Params[i]
	for _, v := range values {
		if v == param {
			continue
		}
		load, ok := v.(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			return false
		}
		a, ok := load.X.(*ssa.Alloc)
		if !ok || !httpCopyOf(a, param) {
			return false
		}
	}
	return true
}

func httpCopyOf(a *ssa.Alloc, v ssa.Value) bool {
	initialized := false
	for _, ref := range *a.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != a || initialized || r.Val != v {
				return false
			}
			initialized = true
		case *ssa.FieldAddr:
			for _, use := range *r.Referrers() {
				switch u := use.(type) {
				case *ssa.Store:
					if _, fn := u.Val.Type().Underlying().(*types.Signature); fn || u.Addr != r {
						return false
					}
				case *ssa.UnOp, *ssa.DebugRef:
				default:
					return false
				}
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			return false
		}
	}
	return initialized
}

func (w *world) httpMapGuard(c ssa.CallInstruction, pattern ssa.Value) (func(string) bool, bool) {
	fn := c.Parent()
	var lookup *ssa.Lookup
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			if l, ok := ins.(*ssa.Lookup); ok && l.CommaOk && l.Index == pattern {
				lookup = l
			}
		}
	}
	if lookup == nil {
		return nil, false
	}
	entries, ok := w.httpMapEntries(lookup.X)
	if !ok {
		return func(string) bool { return false }, true
	}
	present, nilValue := 0, 0
	for _, b := range fn.Blocks {
		branch, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
		if !ok || !b.Dominates(c.Block()) {
			continue
		}
		taken := 0
		switch {
		case branch.Block().Succs[0].Dominates(c.Block()) && branch.Block().Succs[0] != branch.Block().Succs[1]:
			taken = 1
		case branch.Block().Succs[1].Dominates(c.Block()):
			taken = -1
		default:
			continue
		}
		switch cond := httpUncaptured(branch.Cond).(type) {
		case *ssa.Extract:
			if cond.Tuple == lookup && cond.Index == 1 {
				present = taken
			}
		case *ssa.BinOp:
			x, other := cond.X, cond.Y
			if isNilConst(x) {
				x, other = other, x
			}
			e, ok := httpUncaptured(x).(*ssa.Extract)
			if !ok || e.Tuple != lookup || e.Index != 0 || !isNilConst(other) {
				continue
			}
			switch cond.Op {
			case token.EQL:
				nilValue = taken
			case token.NEQ:
				nilValue = -taken
			}
		}
	}
	return func(key string) bool {
		isNil, held := entries[key]
		switch {
		case present == 1 && !held, present == -1 && held:
			return false
		case held && nilValue == 1 && !isNil, held && nilValue == -1 && isNil:
			return false
		}
		return true
	}, true
}

func httpUncaptured(v ssa.Value) ssa.Value {
	if stored := capturedValue(v); stored != nil {
		return stored
	}
	return v
}

func (w *world) httpMapEntries(v ssa.Value) (map[string]bool, bool) {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, false
	}
	g, ok := load.X.(*ssa.Global)
	if !ok {
		return nil, false
	}
	stores := w.globalStores()[g]
	if len(stores) != 1 {
		return nil, false
	}
	m, ok := stores[0].Val.(*ssa.MakeMap)
	if !ok {
		return nil, false
	}
	entries := map[string]bool{}
	for _, ref := range *m.Referrers() {
		switch r := ref.(type) {
		case *ssa.MapUpdate:
			key, ok := r.Key.(*ssa.Const)
			if !ok || key.Value == nil || key.Value.Kind() != constant.String {
				return nil, false
			}
			entries[constant.StringVal(key.Value)] = isNilConst(r.Value) || httpNilFunc(r.Value)
		case *ssa.Store, *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	if httpMapWritten(w, g) {
		return nil, false
	}
	return entries, true
}

func httpNilFunc(v ssa.Value) bool {
	c, ok := peel(v).(*ssa.Const)
	return ok && c.IsNil()
}

func httpMapWritten(w *world, g *ssa.Global) bool {
	for fn := range w.functionSet() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				switch x := ins.(type) {
				case *ssa.MapUpdate:
					if load, ok := x.Map.(*ssa.UnOp); ok && load.X == g {
						return true
					}
				case ssa.CallInstruction:
					if b, ok := x.Common().Value.(*ssa.Builtin); ok && (b.Name() == "delete" || b.Name() == "clear") {
						if slices.ContainsFunc(x.Common().Args, func(a ssa.Value) bool {
							load, ok := a.(*ssa.UnOp)
							return ok && load.X == g
						}) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func httpOneHandler(cs []candidate) bool {
	first := cs[0].r
	if first.handler == nil || len(first.stores) == 0 {
		return false
	}
	for _, c := range cs[1:] {
		h := c.r.handler
		if h == nil || h.File != first.handler.File || h.Line != first.handler.Line || h.Symbol != first.handler.Symbol ||
			c.r.group != first.group || !slices.Equal(c.r.stores, first.stores) {
			return false
		}
	}
	return true
}
