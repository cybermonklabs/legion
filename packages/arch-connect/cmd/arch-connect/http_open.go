package main

import (
	"go/types"

	"golang.org/x/tools/go/ssa"
)

func patternFromParam(fn *ssa.Function, v ssa.Value) string {
	p := paramSource(fn, v, 0)
	if p == nil {
		return ""
	}
	return "the pattern comes from parameter " + p.Name() + " of " + fn.String() + ": each call registers its own route"
}

func paramSource(fn *ssa.Function, v ssa.Value, depth int) *ssa.Parameter {
	if v == nil || depth > 8 {
		return nil
	}
	switch x := peel(v).(type) {
	case *ssa.Parameter:
		if x.Parent() == fn {
			return x
		}
	case *ssa.BinOp:
		if p := paramSource(fn, x.X, depth+1); p != nil {
			return p
		}
		return paramSource(fn, x.Y, depth+1)
	case *ssa.Field:
		return paramSource(fn, x.X, depth+1)
	case *ssa.FieldAddr:
		return paramSource(fn, x.X, depth+1)
	case *ssa.UnOp:
		return paramSource(fn, x.X, depth+1)
	case *ssa.Alloc:
		return paramSource(fn, storedOnce(x), depth+1)
	case *ssa.Call:
		for _, arg := range x.Common().Args {
			if p := paramSource(fn, arg, depth+1); p != nil {
				return p
			}
		}
	}
	return nil
}

func (w *world) handlerOpenReason(v ssa.Value) string {
	if v == nil {
		return ""
	}
	x := peel(v)
	if stored := capturedValue(x); stored != nil {
		x = peel(stored)
	}
	if types.TypeString(x.Type(), nil) == "*net/http.ServeMux" {
		return "the handler is a mux (*http.ServeMux): the routes registered on it serve the request"
	}
	const outside = ", which code outside the repository defines (the Go standard library or a module dependency)"
	switch t := x.(type) {
	case *ssa.Function:
		if w.outsideRepository(t) {
			return "the handler is " + t.String() + outside
		}
	case *ssa.Call:
		if g := t.Common().StaticCallee(); g != nil && w.outsideRepository(g) {
			return "the handler is the one " + g.String() + " returns" + outside
		}
	case *ssa.Parameter:
		return "the handler is parameter " + t.Name() + " of " + t.Parent().String() + ", which its callers fill"
	}
	return ""
}

func (w *world) outsideRepository(fn *ssa.Function) bool {
	if fn.Synthetic != "" && fn.Synthetic != "from type information" {
		return false
	}
	_, ok := w.functionSite(fn.Pos(), fn.String(), fn)
	return !ok
}
