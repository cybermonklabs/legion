package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

const allocDepth = 16

type allocSite struct {
	alloc *ssa.Alloc
	frame *frame
}

func (s *sqlStores) allocSites(b binding, depth int, seen map[binding]bool) ([]allocSite, bool) {
	if b.value == nil || depth == 0 || seen[b] {
		return nil, depth != 0 && b.value != nil
	}
	seen[b] = true
	if b.frame != nil {
		if bound, ok := b.frame.params[b.value]; ok {
			return s.allocSites(bound, depth-1, seen)
		}
	}
	union := func(values []binding) ([]allocSite, bool) {
		var out []allocSite
		for _, v := range values {
			sites, ok := s.allocSites(v, depth-1, seen)
			if !ok {
				return nil, false
			}
			out = append(out, sites...)
		}
		return out, true
	}
	switch x := peel(b.value).(type) {
	case *ssa.Alloc:
		return []allocSite{{x, b.frame}}, true
	case *ssa.Const:
		return nil, true
	case *ssa.Phi:
		var edges []binding
		for _, e := range x.Edges {
			edges = append(edges, binding{e, b.frame})
		}
		return union(edges)
	case *ssa.UnOp:
		if x.Op != token.MUL {
			return nil, false
		}
		switch addr := x.X.(type) {
		case *ssa.Alloc:
			if isPointer(x.Type()) {
				var values []binding
				for _, st := range cellStores(addr) {
					values = append(values, binding{st.Val, b.frame})
				}
				return union(values)
			}
			return []allocSite{{addr, b.frame}}, true
		case *ssa.FieldAddr:
			return s.fieldValueSites(binding{addr.X, b.frame}, addr.Field, depth, seen)
		}
		return nil, false
	case *ssa.Field:
		return s.fieldValueSites(binding{x.X, b.frame}, x.Field, depth, seen)
	case *ssa.Call:
		return s.resultSites(x, 0, b.frame, depth, seen)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return s.resultSites(call, x.Index, b.frame, depth, seen)
		}
	case *ssa.Parameter:
		sites := s.staticSites(x.Parent())
		index := slices.Index(x.Parent().Params, x)
		if len(sites) == 0 || len(sites) > 16 || index < 0 {
			return nil, false
		}
		var args []binding
		for _, site := range sites {
			if a := site.Common().Args; index < len(a) {
				args = append(args, binding{value: a[index]})
			}
		}
		return union(args)
	case *ssa.FreeVar:
		fn := x.Parent()
		index := slices.Index(fn.FreeVars, x)
		var bound []binding
		for _, ins := range s.uses[fn] {
			if mc, ok := ins.(*ssa.MakeClosure); ok && mc.Fn == fn && index >= 0 && index < len(mc.Bindings) {
				bound = append(bound, binding{value: mc.Bindings[index]})
			}
		}
		if len(bound) == 0 {
			return nil, false
		}
		return union(bound)
	}
	return nil, false
}

func (s *sqlStores) fieldValueSites(base binding, index, depth int, seen map[binding]bool) ([]allocSite, bool) {
	outer, ok := s.allocSites(base, depth-1, seen)
	if !ok || len(outer) == 0 {
		return nil, false
	}
	var out []allocSite
	for _, site := range outer {
		stores := storesInto(site.alloc, index)
		if len(stores) == 0 {
			return nil, false
		}
		for _, st := range stores {
			got, ok := s.allocSites(binding{st.Val, site.frame}, depth-1, seen)
			if !ok {
				return nil, false
			}
			out = append(out, got...)
		}
	}
	return out, true
}

func (s *sqlStores) resultSites(call *ssa.Call, index int, f *frame, depth int, seen map[binding]bool) ([]allocSite, bool) {
	c := call.Common()
	callee := c.StaticCallee()
	if callee == nil || len(callee.Blocks) == 0 || len(callee.Params) != len(c.Args) {
		return nil, false
	}
	local := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
	for i, p := range callee.Params {
		local.params[p] = binding{c.Args[i], f}
	}
	var out []allocSite
	for _, block := range callee.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			got, ok := s.allocSites(binding{ret.Results[index], local}, depth-1, seen)
			if !ok {
				return nil, false
			}
			out = append(out, got...)
		}
	}
	return out, true
}

func storesInto(alloc *ssa.Alloc, index int) []*ssa.Store {
	var out []*ssa.Store
	if alloc.Referrers() == nil {
		return nil
	}
	for _, ref := range *alloc.Referrers() {
		fa, ok := ref.(*ssa.FieldAddr)
		if !ok || fa.Field != index || fa.Referrers() == nil {
			continue
		}
		for _, use := range *fa.Referrers() {
			if st, ok := use.(*ssa.Store); ok && st.Addr == fa {
				out = append(out, st)
			}
		}
	}
	return out
}

func (s *sqlStores) objectField(base binding, index int, what string, depth int, active map[ssa.Value]bool) (origins, bool) {
	sites, ok := s.allocSites(base, allocDepth, map[binding]bool{})
	if !ok || len(sites) == 0 {
		return origins{}, false
	}
	var result origins
	stored := false
	for _, site := range sites {
		for _, st := range storesInto(site.alloc, index) {
			stored = true
			result.add(s.wrap(s.trace(binding{st.Val, site.frame}, depth, active), fmt.Sprintf("%s of the value made at %s", what, s.w.pos(site.alloc.Pos()))))
		}
	}
	if !stored {
		return origins{}, false
	}
	return result, true
}

func isPointer(t types.Type) bool {
	_, ok := t.Underlying().(*types.Pointer)
	return ok
}
