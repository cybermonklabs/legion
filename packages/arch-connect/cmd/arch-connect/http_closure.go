package main

import (
	"go/token"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func httpCaptured(fv *ssa.FreeVar) (ssa.Value, bool) {
	fn := fv.Parent()
	outer := fn.Parent()
	index := slices.Index(fn.FreeVars, fv)
	if outer == nil || index < 0 {
		return nil, false
	}
	var made *ssa.MakeClosure
	for _, b := range outer.Blocks {
		for _, ins := range b.Instrs {
			if mc, ok := ins.(*ssa.MakeClosure); ok && mc.Fn == fn {
				if made != nil {
					return nil, false
				}
				made = mc
			}
		}
	}
	if made == nil || index >= len(made.Bindings) {
		return nil, false
	}
	return made.Bindings[index], true
}

func httpEncloses(outer, fn *ssa.Function) bool {
	for ; fn != nil; fn = fn.Parent() {
		if fn == outer {
			return true
		}
	}
	return false
}

func httpFuncValue(v ssa.Value, f *uframe) (ssa.Value, *uframe) {
	for range evalDepth {
		v, f = bind(v, f)
		switch x := v.(type) {
		case *ssa.FreeVar:
			captured, ok := httpCaptured(x)
			if !ok {
				return v, f
			}
			v = captured
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return v, f
			}
			cell, cf := httpFuncValue(x.X, f)
			alloc, ok := cell.(*ssa.Alloc)
			if !ok {
				return v, f
			}
			stored := storedOnce(alloc)
			if stored == nil {
				return v, f
			}
			v, f = stored, cf
		default:
			return v, f
		}
	}
	return v, f
}

func httpLoaded(v ssa.Value, f *uframe) (ssa.Value, *uframe, bool) {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL || f == nil {
		return nil, nil, false
	}
	if _, bound := f.params[load.X]; !bound {
		return nil, nil, false
	}
	cell, cf := bind(load.X, f)
	alloc, ok := cell.(*ssa.Alloc)
	if !ok {
		return nil, nil, false
	}
	stored := storedOnce(alloc)
	return stored, cf, stored != nil
}

func (e *urlEval) httpCallee(call *ssa.CallCommon, f *uframe) (callee *ssa.Function, free []ubind, climb string) {
	if call.IsInvoke() {
		return nil, nil, ""
	}
	value, vf := call.Value, f
	if call.StaticCallee() == nil {
		value, vf = httpFuncValue(call.Value, f)
	}
	switch x := value.(type) {
	case *ssa.Function:
		return x, nil, ""
	case *ssa.MakeClosure:
		fn, _ := x.Fn.(*ssa.Function)
		for _, b := range x.Bindings {
			free = append(free, ubind{b, vf})
		}
		return fn, free, ""
	case *ssa.Parameter:
		if httpEncloses(x.Parent(), e.root) && httpCalledWithin(e.root, x.Parent()) {
			if x.Parent() != e.root {
				e.httpClimb = x.Parent()
			}
			return nil, nil, "param:the request is built by function parameter " + x.Name() + " of " + x.Parent().String()
		}
	}
	return nil, nil, ""
}

func httpHeld(v ssa.Value, f *uframe) (ssa.Value, *uframe, bool) {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, nil, false
	}
	held, hf := httpFuncValue(load, f)
	return held, hf, held != ssa.Value(load)
}

func httpCalledWithin(inner, outer *ssa.Function) bool {
	for fn := inner; fn != outer; fn = fn.Parent() {
		if fn == nil || fn.Parent() == nil {
			return false
		}
		made := false
		for _, b := range fn.Parent().Blocks {
			for _, ins := range b.Instrs {
				mc, ok := ins.(*ssa.MakeClosure)
				if !ok || mc.Fn != fn {
					continue
				}
				made = true
				for _, ref := range *mc.Referrers() {
					switch r := ref.(type) {
					case ssa.CallInstruction, *ssa.DebugRef:
					case *ssa.Store:
						if _, local := r.Addr.(*ssa.Alloc); !local {
							return false
						}
					default:
						return false
					}
				}
			}
		}
		if !made {
			return false
		}
	}
	return true
}
