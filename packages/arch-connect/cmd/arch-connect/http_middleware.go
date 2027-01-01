package main

import (
	"go/token"
	"go/types"
	"slices"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const middlewareDepth = 16

var forwardsCache sync.Map

type forwardsKey struct {
	w  *world
	fn *ssa.Function
}

func (w *world) forwards(fn *ssa.Function) int {
	if fn == nil || len(fn.Blocks) == 0 {
		return -1
	}
	key := forwardsKey{w, fn}
	if cached, ok := forwardsCache.Load(key); ok {
		return cached.(int)
	}
	forwardsCache.Store(key, -1)
	index := -1
	for i, value := range returned(fn) {
		k := w.forwarded(fn, value, 0)
		if k < 0 || i > 0 && k != index {
			index = -1
			break
		}
		index = k
	}
	forwardsCache.Store(key, index)
	return index
}

func (w *world) forwarded(fn *ssa.Function, v ssa.Value, depth int) int {
	return w.forwardedIn(fn, v, depth, map[ssa.Value]bool{})
}

const selfForward = -2

func (w *world) forwardedIn(fn *ssa.Function, v ssa.Value, depth int, vars map[ssa.Value]bool) int {
	if v == nil || depth > middlewareDepth {
		return -1
	}
	v = peel(v)
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		if a, ok := load.X.(*ssa.Alloc); ok {
			return w.forwardedVar(fn, a, depth, vars)
		}
	}
	switch x := v.(type) {
	case *ssa.Parameter:
		if x.Parent() == fn && handlerType(x.Type()) {
			return slices.Index(fn.Params, x)
		}
	case *ssa.MakeClosure:
		closure, ok := x.Fn.(*ssa.Function)
		if !ok {
			return -1
		}
		if serveHTTPValue(closure) {
			return w.forwardedIn(fn, x.Bindings[0], depth+1, vars)
		}
		found := -1
		for i, binding := range x.Bindings {
			if i >= len(closure.FreeVars) || !servesValue(closure.FreeVars[i], 0) {
				continue
			}
			var k int
			if a, ok := binding.(*ssa.Alloc); ok {
				k = w.forwardedVar(fn, a, depth+1, vars)
			} else {
				k = w.forwardedIn(fn, binding, depth+1, vars)
			}
			if k >= 0 {
				if found >= 0 && found != k {
					return -1
				}
				found = k
			}
		}
		return found
	case *ssa.Call:
		if k := w.calleesForward(x.Common()); k >= 0 && k < len(x.Common().Args) {
			return w.forwardedIn(fn, x.Common().Args[k], depth+1, vars)
		}
	case *ssa.Phi:
		if vars[x] {
			return selfForward
		}
		vars[x] = true
		defer delete(vars, x)
		return w.forwardedAll(fn, x.Edges, depth, vars)
	}
	return -1
}

func (w *world) forwardedVar(fn *ssa.Function, a *ssa.Alloc, depth int, vars map[ssa.Value]bool) int {
	if vars[a] {
		return selfForward
	}
	vars[a] = true
	defer delete(vars, a)
	var values []ssa.Value
	for _, ref := range *a.Referrers() {
		if store, ok := ref.(*ssa.Store); ok && store.Addr == a {
			values = append(values, store.Val)
		}
	}
	return w.forwardedAll(fn, values, depth, vars)
}

func (w *world) forwardedAll(fn *ssa.Function, values []ssa.Value, depth int, vars map[ssa.Value]bool) int {
	found := -1
	for _, value := range values {
		k := w.forwardedIn(fn, value, depth+1, vars)
		switch {
		case k == selfForward:
		case k < 0 || found >= 0 && k != found:
			return -1
		default:
			found = k
		}
	}
	if found < 0 && len(vars) > 0 && len(values) > 0 {
		return selfForward
	}
	return found
}

func (w *world) calleesForward(c *ssa.CallCommon) int {
	callees := w.callees(c)
	if len(callees) == 0 {
		return -1
	}
	index := -1
	for i, g := range callees {
		k := w.forwards(g)
		if k < 0 || i > 0 && k != index {
			return -1
		}
		index = k
	}
	return index
}

func (w *world) callees(c *ssa.CallCommon) []*ssa.Function {
	if c.IsInvoke() {
		return nil
	}
	if fn := c.StaticCallee(); fn != nil {
		return []*ssa.Function{fn}
	}
	var key fieldKey
	switch x := peel(c.Value).(type) {
	case *ssa.Field:
		key = fieldKey{types.TypeString(types.NewPointer(x.X.Type()), nil), x.Field}
	case *ssa.UnOp:
		addr, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return nil
		}
		key = fieldKey{types.TypeString(addr.X.Type(), nil), addr.Field}
	default:
		return nil
	}
	var out []*ssa.Function
	for _, value := range w.fieldStores()[key] {
		fn := function(value)
		if fn == nil {
			return nil
		}
		out = append(out, fn)
	}
	return out
}

func serveHTTPValue(closure *ssa.Function) bool {
	return closure.Synthetic != "" && len(closure.FreeVars) == 1 && closure.Name() == "ServeHTTP$bound"
}

func servesValue(v ssa.Value, depth int) bool {
	refs := v.Referrers()
	if refs == nil || depth > 6 {
		return false
	}
	for _, ref := range *refs {
		switch r := ref.(type) {
		case *ssa.UnOp:
			if r.Op == token.MUL && servesValue(r, depth) {
				return true
			}
		case *ssa.ChangeType, *ssa.MakeInterface, *ssa.ChangeInterface, *ssa.Convert:
			if servesValue(r.(ssa.Value), depth) {
				return true
			}
		case *ssa.MakeClosure:
			closure, ok := r.Fn.(*ssa.Function)
			if !ok {
				continue
			}
			for i, binding := range r.Bindings {
				if binding == v && i < len(closure.FreeVars) && servesValue(closure.FreeVars[i], depth+1) {
					return true
				}
			}
		case ssa.CallInstruction:
			c := r.Common()
			if c.Value == v && (!c.IsInvoke() || c.Method.Name() == "ServeHTTP") {
				return true
			}
			g := c.StaticCallee()
			if g == nil || len(g.Blocks) == 0 {
				continue
			}
			for j, arg := range c.Args {
				if arg == v && j < len(g.Params) && servesValue(g.Params[j], depth+1) {
					return true
				}
			}
		}
	}
	return false
}
