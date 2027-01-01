package main

import (
	"go/token"
	"sync"

	"golang.org/x/tools/go/ssa"
)

type natsFieldUses struct {
	reads   []ssa.Value
	escapes bool
}

var (
	natsFieldUsesMu sync.Mutex
	natsFieldUseSet = map[*world]map[natsFieldKey]*natsFieldUses{}
)

func (w *world) natsFieldUsesOf() map[natsFieldKey]*natsFieldUses {
	natsFieldUsesMu.Lock()
	defer natsFieldUsesMu.Unlock()
	if uses := natsFieldUseSet[w]; uses != nil {
		return uses
	}
	uses := map[natsFieldKey]*natsFieldUses{}
	natsFieldUseSet[w] = uses
	ix := w.natsIndex()
	prog := natsOwnProgram(w)
	if prog == nil {
		return uses
	}
	of := func(key natsFieldKey) *natsFieldUses {
		if uses[key] == nil {
			uses[key] = &natsFieldUses{}
		}
		return uses[key]
	}
	for _, fn := range natsSortedFunctions(prog) {
		if !ix.repo[natsPackageOf(fn)] {
			continue
		}
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				switch x := ins.(type) {
				case *ssa.Field:
					if key, ok := ix.fieldKey(x.X.Type(), x.Field); ok {
						of(key).reads = append(of(key).reads, x)
					}
				case *ssa.FieldAddr:
					key, ok := ix.fieldKey(x.X.Type(), x.Field)
					if !ok {
						continue
					}
					for _, ref := range natsReferrers(x) {
						switch r := ref.(type) {
						case *ssa.Store:
							if r.Addr != ssa.Value(x) {
								of(key).escapes = true
							}
						case *ssa.UnOp:
							if r.Op != token.MUL {
								of(key).escapes = true
								continue
							}
							of(key).reads = append(of(key).reads, r)
						case *ssa.DebugRef:
						default:
							of(key).escapes = true
						}
					}
				}
			}
		}
	}
	return uses
}

func (w *world) natsFieldCalls(fn *ssa.Function) ([]natsCallSite, bool) {
	if fn.Object() != nil || fn.Parent() == nil {
		return nil, false
	}
	ix := w.natsIndex()
	var key natsFieldKey
	found := false
	holds := func(v ssa.Value) bool {
		for _, ref := range natsReferrers(v) {
			switch r := ref.(type) {
			case *ssa.Store:
				addr, ok := r.Addr.(*ssa.FieldAddr)
				if !ok || r.Val != v {
					return false
				}
				k, ok := ix.fieldKey(addr.X.Type(), addr.Field)
				if !ok || found && k != key {
					return false
				}
				key, found = k, true
			case ssa.CallInstruction:
				c := r.Common()
				if c.Value != v || c.IsInvoke() {
					return false
				}
				for _, arg := range c.Args {
					if arg == v {
						return false
					}
				}
			case *ssa.DebugRef:
			default:
				return false
			}
		}
		return true
	}
	for _, ref := range natsReferrers(fn) {
		switch r := ref.(type) {
		case *ssa.MakeClosure:
			if r.Fn != ssa.Value(fn) || !holds(r) {
				return nil, false
			}
			for _, bound := range r.Bindings {
				if bound == ssa.Value(fn) {
					return nil, false
				}
			}
		case *ssa.Store:
			if r.Val != ssa.Value(fn) || !holds(fn) {
				return nil, false
			}
		case ssa.CallInstruction:
			if r.Common().Value != ssa.Value(fn) {
				return nil, false
			}
		case *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	if !found {
		return nil, false
	}
	for _, write := range ix.fields[key] {
		v := peel(write.at.value)
		if made, ok := v.(*ssa.MakeClosure); ok {
			v = made.Fn
		}
		if v != ssa.Value(fn) {
			return nil, false
		}
	}
	use := w.natsFieldUsesOf()[key]
	if use == nil || use.escapes {
		return nil, false
	}
	var out []natsCallSite
	for _, read := range use.reads {
		for _, ref := range natsReferrers(read) {
			switch r := ref.(type) {
			case ssa.CallInstruction:
				c := r.Common()
				if c.Value != read || c.IsInvoke() || len(c.Args) != len(fn.Params) {
					return nil, false
				}
				out = append(out, natsCallSite{r, c.Args})
			case *ssa.DebugRef:
			default:
				return nil, false
			}
		}
	}
	return out, true
}
