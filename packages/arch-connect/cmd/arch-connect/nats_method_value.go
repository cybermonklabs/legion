package main

import (
	"fmt"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type natsMethodValues struct {
	methods map[*types.Func]token.Pos
	order   []*types.Func
	others  int
}

func (w *world) natsMethodValueCall(c *ssa.CallCommon) (*types.Func, []ssa.Value, string) {
	if c.IsInvoke() || c.StaticCallee() != nil {
		return nil, nil, ""
	}
	values := &natsMethodValues{methods: map[*types.Func]token.Pos{}}
	if !natsFunctionValues(c.Value, 0, map[ssa.Value]bool{}, values) || len(values.order) != 1 {
		return nil, nil, ""
	}
	method := values.order[0]
	how := fmt.Sprintf("the call goes through a function value, which is the method value %s made at %s", method.FullName(), w.subjectAt(values.methods[method]))
	if values.others > 0 {
		how += fmt.Sprintf("; on %d other path(s) the value is another function, which this row does not cover", values.others)
	}
	return method, c.Args, how
}

func natsFunctionValues(v ssa.Value, depth int, seen map[ssa.Value]bool, out *natsMethodValues) bool {
	v = peel(v)
	if seen[v] {
		return true
	}
	seen[v] = true
	if depth > 8 {
		return false
	}
	switch x := v.(type) {
	case *ssa.Phi:
		for _, edge := range x.Edges {
			if !natsFunctionValues(edge, depth+1, seen, out) {
				return false
			}
		}
		return true
	case *ssa.MakeClosure:
		fn, _ := x.Fn.(*ssa.Function)
		if fn == nil || !strings.HasPrefix(fn.Synthetic, "bound method wrapper") {
			out.others++
			return true
		}
		obj, _ := fn.Object().(*types.Func)
		if obj == nil {
			out.others++
			return true
		}
		switch packagePath(obj) {
		case natsPkg, jetstreamPkg, busPkg, envoyBusPkg, webhookPkg:
			if _, ok := out.methods[obj]; !ok {
				out.methods[obj] = x.Pos()
				out.order = append(out.order, obj)
			}
		default:
			out.others++
		}
		return true
	case *ssa.UnOp:
		if x.Op != token.MUL {
			out.others++
			return true
		}
		return natsVariableValues(x.X, depth+1, seen, out)
	case *ssa.FreeVar:
		bound := natsClosureBindings(x)
		if len(bound) == 0 {
			return false
		}
		for _, value := range bound {
			if !natsFunctionValues(value, depth+1, seen, out) {
				return false
			}
		}
		return true
	default:
		out.others++
		return true
	}
}

func natsVariableValues(addr ssa.Value, depth int, seen map[ssa.Value]bool, out *natsMethodValues) bool {
	switch a := addr.(type) {
	case *ssa.FreeVar:
		bound := natsClosureBindings(a)
		if len(bound) == 0 {
			return false
		}
		for _, value := range bound {
			if !natsVariableValues(value, depth+1, seen, out) {
				return false
			}
		}
		return true
	case *ssa.Alloc:
		if seen[a] {
			return true
		}
		seen[a] = true
		for _, ref := range natsReferrers(a) {
			switch r := ref.(type) {
			case *ssa.Store:
				if r.Addr != ssa.Value(a) {
					return false
				}
				if !natsFunctionValues(r.Val, depth+1, seen, out) {
					return false
				}
			case *ssa.UnOp, *ssa.DebugRef:
			case *ssa.MakeClosure:
				fn, _ := r.Fn.(*ssa.Function)
				for i, bound := range r.Bindings {
					if bound != ssa.Value(a) {
						continue
					}
					if fn == nil || i >= len(fn.FreeVars) {
						return false
					}
					for _, use := range natsReferrers(fn.FreeVars[i]) {
						switch u := use.(type) {
						case *ssa.Store:
							if !natsFunctionValues(u.Val, depth+1, seen, out) {
								return false
							}
						case *ssa.UnOp, *ssa.DebugRef:
						default:
							return false
						}
					}
				}
			default:
				return false
			}
		}
		return true
	default:
		out.others++
		return true
	}
}
