package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

type natsBusRegistration struct {
	value binding
	pos   token.Pos
}

func (w *world) natsBusSubscription(site *natsSite, f *types.Func, args []ssa.Value) bool {
	fn := w.functions[f]
	if fn == nil || len(fn.Blocks) == 0 || len(args) != len(fn.Params) {
		return false
	}
	if !slices.ContainsFunc(fn.Params, func(p *ssa.Parameter) bool { return namedType(p.Type()) == "MsgHandler" }) {
		return false
	}
	core, ok := f.Pkg().Scope().Lookup("coreSubscription").(*types.Const)
	if !ok {
		return false
	}
	top := &frame{params: map[ssa.Value]binding{}}
	for i, p := range fn.Params {
		top.params[p] = binding{value: args[i]}
	}
	var regs []natsBusRegistration
	natsBusRegistrations(fn, top, 0, map[*ssa.Function]bool{fn: true}, &regs)
	if len(regs) == 0 {
		return false
	}
	var handler ssa.Value
	var names []string
	for i, r := range regs {
		transport, ok := natsBusField(r.value, "transport")
		if c, isConst := peel(transport.value).(*ssa.Const); !ok || !isConst || c.Value == nil || !constant.Compare(c.Value, token.EQL, core.Val()) {
			return false
		}
		h, ok := natsBusField(r.value, "handler")
		if !ok || h.frame != nil || i > 0 && h.value != handler {
			return false
		}
		handler = h.value
		var got []string
		for _, n := range w.natsValues(r.value, "subject") {
			got = append(got, n.name)
		}
		if i > 0 && !slices.Equal(got, names) {
			return false
		}
		names = got
	}
	w.setNATSBinding(site, regs[0].value, "subject", fmt.Sprintf("field subject of the core subscription that %s registers with (*Client).subscribeCore at %s (%d registrations, one subject)", fn.String(), w.subjectAt(regs[0].pos), len(regs)))
	if h, ok := w.callback(handler, 12); ok {
		site.receive = &h
		site.crossing.How += ", the caller's handler is the subscription's handler field"
	}
	return true
}

func natsBusRegistrations(fn *ssa.Function, fr *frame, depth int, active map[*ssa.Function]bool, out *[]natsBusRegistration) {
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok || call.Common().IsInvoke() {
				continue
			}
			c := call.Common()
			callee := c.StaticCallee()
			if callee == nil {
				continue
			}
			obj, _ := callee.Object().(*types.Func)
			if obj == nil || packagePath(obj) != busPkg {
				continue
			}
			if receiver(obj) == "Client" && obj.Name() == "subscribeCore" && len(c.Args) == 2 {
				*out = append(*out, natsBusRegistration{binding{c.Args[1], fr}, call.Pos()})
				continue
			}
			if depth >= 2 || active[callee] || receiver(obj) != "" || obj.Exported() || len(callee.Blocks) == 0 || len(c.Args) != len(callee.Params) {
				continue
			}
			next := &frame{params: map[ssa.Value]binding{}}
			for i, p := range callee.Params {
				next.params[p] = binding{c.Args[i], fr}
			}
			active[callee] = true
			natsBusRegistrations(callee, next, depth+1, active, out)
			delete(active, callee)
		}
	}
}

func natsBusField(b binding, name string) (binding, bool) {
	load, ok := peel(b.value).(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return binding{}, false
	}
	alloc, ok := load.X.(*ssa.Alloc)
	if !ok {
		return binding{}, false
	}
	index, ok := subjectFieldIndex(load.Type(), name)
	if !ok {
		return binding{}, false
	}
	slots, ok := subjectWrites(alloc, []int{index})
	if !ok || len(slots) != 1 || len(slots[0].fields) != 0 {
		return binding{}, false
	}
	out := binding{slots[0].value, b.frame}
	for out.frame != nil {
		bound, ok := out.frame.params[peel(out.value)]
		if !ok {
			break
		}
		out = bound
	}
	return out, true
}
