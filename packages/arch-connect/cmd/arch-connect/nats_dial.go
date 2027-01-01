package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const natsConnectBackgroundName = "NATS connection in the background"

func (w *world) natsDialEntry(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	obj, ok := fn.Object().(*types.Func)
	if !ok || packagePath(obj) != busPkg || !obj.Exported() || fn.Signature.Recv() != nil || !fn.Signature.Variadic() {
		return false
	}
	params := fn.Signature.Params()
	last, ok := params.At(params.Len() - 1).Type().(*types.Slice)
	if !ok {
		return false
	}
	named, ok := types.Unalias(last.Elem()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != busPkg || (named.Obj().Name() != "DialOption" && named.Obj().Name() != "ConnectOption") {
		return false
	}
	return w.natsReachesConnect(fn)
}

var natsConnectReach = struct {
	sync.Mutex
	byFunction map[*ssa.Function]bool
}{byFunction: map[*ssa.Function]bool{}}

func (w *world) natsReachesConnect(fn *ssa.Function) bool {
	natsConnectReach.Lock()
	if reached, ok := natsConnectReach.byFunction[fn]; ok {
		natsConnectReach.Unlock()
		return reached
	}
	natsConnectReach.Unlock()
	seen := map[*ssa.Function]bool{}
	queue := []*ssa.Function{fn}
	reached := false
	for len(queue) > 0 && !reached && len(seen) < 4000 {
		f := w.natsBody(queue[0])
		queue = queue[1:]
		if f == nil || seen[f] || f.Pkg == nil || f.Pkg.Pkg.Path() != busPkg {
			continue
		}
		seen[f] = true
		queue = append(queue, f.AnonFuncs...)
		for _, b := range f.Blocks {
			for _, instr := range b.Instrs {
				call, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}
				if target, _ := callTarget(call.Common()); target != nil {
					if _, _, connects := natsConnectAPI(target); connects {
						reached = true
					}
				}
				if callee := call.Common().StaticCallee(); callee != nil {
					queue = append(queue, callee)
				}
			}
		}
	}
	natsConnectReach.Lock()
	natsConnectReach.byFunction[fn] = reached
	natsConnectReach.Unlock()
	return reached
}

func (w *world) natsBody(fn *ssa.Function) *ssa.Function {
	if fn == nil || len(fn.Blocks) > 0 {
		return fn
	}
	if obj, ok := fn.Object().(*types.Func); ok {
		if body := w.functions[obj]; body != nil {
			return body
		}
	}
	return fn
}

func (w *world) natsSetsBackground(fn *ssa.Function) token.Pos {
	fn = w.natsBody(fn)
	if fn == nil {
		return token.NoPos
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			store, ok := instr.(*ssa.Store)
			if !ok || natsFalse(store.Val) {
				continue
			}
			if addr, ok := store.Addr.(*ssa.FieldAddr); ok && natsConnectOptsField(addr) == "background" {
				return store.Pos()
			}
		}
	}
	for _, anon := range fn.AnonFuncs {
		if pos := w.natsSetsBackground(anon); pos.IsValid() {
			return pos
		}
	}
	return token.NoPos
}

func natsConnectOptsField(addr *ssa.FieldAddr) string {
	ptr, ok := types.Unalias(addr.X.Type()).(*types.Pointer)
	if !ok {
		return ""
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj().Name() != "connectOpts" || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != busPkg {
		return ""
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok || addr.Field >= st.NumFields() {
		return ""
	}
	return st.Field(addr.Field).Name()
}

func (w *world) natsEntryAdds(fn *ssa.Function, seen map[*ssa.Function]bool) token.Pos {
	fn = w.natsBody(fn)
	if fn == nil || seen[fn] {
		return token.NoPos
	}
	seen[fn] = true
	functions := append([]*ssa.Function{fn}, fn.AnonFuncs...)
	for _, f := range functions {
		for _, b := range f.Blocks {
			for _, instr := range b.Instrs {
				call, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}
				callee := call.Common().StaticCallee()
				if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg.Path() != busPkg {
					continue
				}
				if w.natsSetsBackground(callee).IsValid() {
					return call.Pos()
				}
				if w.natsDialEntry(callee) {
					if pos := w.natsEntryAdds(callee, seen); pos.IsValid() {
						return pos
					}
				}
			}
		}
	}
	return token.NoPos
}

type natsDialTrace struct {
	w       *world
	budget  int
	seen    map[ssa.Value]bool
	carries []string
	unknown []string
}

func (t *natsDialTrace) spend(v ssa.Value) bool {
	if v == nil || t.seen[v] {
		return false
	}
	if t.budget--; t.budget < 0 {
		t.unknown = append(t.unknown, "the options run past the trace's budget")
		return false
	}
	t.seen[v] = true
	return true
}

func (t *natsDialTrace) at(v ssa.Value) string {
	if v == nil {
		return ""
	}
	return t.w.natsAt(v.Pos())
}

func (t *natsDialTrace) slice(v ssa.Value) {
	if !t.spend(v) {
		return
	}
	switch x := v.(type) {
	case *ssa.Const:
	case *ssa.Slice:
		if a, ok := x.X.(*ssa.Alloc); ok {
			for _, ref := range *a.Referrers() {
				addr, ok := ref.(*ssa.IndexAddr)
				if !ok {
					continue
				}
				for _, stored := range directStores(addr) {
					t.element(stored)
				}
			}
			return
		}
		t.slice(x.X)
	case *ssa.Call:
		if builtin, ok := x.Call.Value.(*ssa.Builtin); ok {
			if builtin.Name() == "append" {
				for _, arg := range x.Call.Args {
					t.slice(arg)
				}
				return
			}
			t.unknown = append(t.unknown, "the builtin "+builtin.Name()+t.at(x))
			return
		}
		t.returns(x.Common(), 0, false)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			t.returns(call.Common(), x.Index, false)
			return
		}
		t.unknown = append(t.unknown, "a value"+t.at(x)+" this trace does not follow")
	case *ssa.Phi:
		for _, edge := range x.Edges {
			t.slice(edge)
		}
	case *ssa.ChangeType:
		t.slice(x.X)
	case *ssa.Convert:
		t.slice(x.X)
	case *ssa.Parameter:
		t.parameter(x, false)
	case *ssa.UnOp:
		if x.Op == token.MUL {
			t.memory(x.X, false)
			return
		}
		t.unknown = append(t.unknown, "a value"+t.at(x)+" this trace does not follow")
	case *ssa.FreeVar:
		bound := natsClosureBindings(x)
		if len(bound) == 0 {
			t.unknown = append(t.unknown, "captured variable "+x.Name()+" of "+x.Parent().String())
		}
		for _, b := range bound {
			t.slice(b)
		}
	default:
		t.unknown = append(t.unknown, fmt.Sprintf("options held in %s%s", v.String(), t.at(v)))
	}
}

func (t *natsDialTrace) memory(addr ssa.Value, element bool) {
	follow := t.slice
	if element {
		follow = t.element
	}
	switch a := addr.(type) {
	case *ssa.Alloc:
		for _, ref := range *a.Referrers() {
			if store, ok := ref.(*ssa.Store); ok && store.Addr == a {
				follow(store.Val)
			}
		}
	case *ssa.IndexAddr:
		if element {
			t.slice(a.X)
			return
		}
		t.unknown = append(t.unknown, "a slice read from an element"+t.at(a))
	case *ssa.FreeVar:
		bound := natsClosureBindings(a)
		if len(bound) == 0 {
			t.unknown = append(t.unknown, "captured variable "+a.Name()+" of "+a.Parent().String())
		}
		for _, b := range bound {
			t.memory(b, element)
		}
	default:
		t.unknown = append(t.unknown, "memory"+t.at(addr)+" this trace does not follow")
	}
}

func (t *natsDialTrace) element(v ssa.Value) {
	if !t.spend(v) {
		return
	}
	switch x := v.(type) {
	case *ssa.MakeInterface:
		t.element(x.X)
	case *ssa.ChangeType:
		t.element(x.X)
	case *ssa.Convert:
		t.element(x.X)
	case *ssa.Const:
	case *ssa.Call:
		callee := x.Call.StaticCallee()
		if callee == nil {
			t.unknown = append(t.unknown, "an option a call through a value gives"+t.at(x))
			return
		}
		if callee.Pkg != nil && callee.Pkg.Pkg.Path() == busPkg {
			if pos := t.w.natsSetsBackground(callee); pos.IsValid() {
				t.carries = append(t.carries, fmt.Sprintf("%s%s sets background%s", callee.Name(), t.at(x), t.w.natsAt(pos)))
			}
			return
		}
		t.returns(x.Common(), 0, true)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			t.returns(call.Common(), x.Index, true)
			return
		}
		t.unknown = append(t.unknown, "an option"+t.at(x)+" this trace does not follow")
	case *ssa.Phi:
		for _, edge := range x.Edges {
			t.element(edge)
		}
	case *ssa.UnOp:
		if x.Op == token.MUL {
			t.memory(x.X, true)
			return
		}
		t.unknown = append(t.unknown, "an option"+t.at(x)+" this trace does not follow")
	case *ssa.Parameter:
		t.parameter(x, true)
	case *ssa.FreeVar:
		bound := natsClosureBindings(x)
		if len(bound) == 0 {
			t.unknown = append(t.unknown, "captured variable "+x.Name()+" of "+x.Parent().String())
		}
		for _, b := range bound {
			t.element(b)
		}
	case *ssa.Function:
		if pos := t.w.natsSetsBackground(x); pos.IsValid() {
			t.carries = append(t.carries, fmt.Sprintf("%s sets background%s", x.Name(), t.w.natsAt(pos)))
		}
	case *ssa.MakeClosure:
		if fn, ok := x.Fn.(*ssa.Function); ok {
			t.element(fn)
		}
	default:
		t.unknown = append(t.unknown, fmt.Sprintf("the option %s%s", v.String(), t.at(v)))
	}
}

func (t *natsDialTrace) returns(c *ssa.CallCommon, index int, element bool) {
	callee := t.w.natsBody(c.StaticCallee())
	if callee == nil || len(callee.Blocks) == 0 {
		t.unknown = append(t.unknown, "the result of a call with no body"+t.w.natsAt(c.Pos()))
		return
	}
	for _, b := range callee.Blocks {
		if len(b.Instrs) == 0 {
			continue
		}
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok || index >= len(ret.Results) {
			continue
		}
		if element {
			t.element(ret.Results[index])
		} else {
			t.slice(ret.Results[index])
		}
	}
}

func (t *natsDialTrace) parameter(p *ssa.Parameter, element bool) {
	args, why := t.w.natsCallerArgs(p)
	if why != "" {
		t.unknown = append(t.unknown, why)
		return
	}
	for _, arg := range args {
		if element {
			t.element(arg.value)
		} else {
			t.slice(arg.value)
		}
	}
}

func (w *world) natsDialRows(call ssa.CallInstruction) []row {
	callee := call.Common().StaticCallee()
	if callee == nil || !w.natsDialEntry(callee) {
		return nil
	}
	if parent := call.Parent(); parent == nil || parent.Pkg == nil || parent.Pkg.Pkg.Path() == busPkg {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}
	api := callee.String()
	how := api + w.natsAt(call.Pos()) + " connects a client to the NATS server through the shared bus"
	if results := callee.Signature.Results(); results.Len() > 0 {
		if _, dial := results.At(0).Type().Underlying().(*types.Signature); dial {
			how += ", when the dial it returns runs"
		}
	}
	t := &natsDialTrace{w: w, budget: 400, seen: map[ssa.Value]bool{}}
	if args := call.Common().Args; len(args) > 0 {
		t.slice(args[len(args)-1])
	}
	if pos := w.natsEntryAdds(callee, map[*ssa.Function]bool{}); pos.IsValid() {
		t.carries = append(t.carries, fmt.Sprintf("%s adds an option that sets background%s", callee.Name(), w.natsAt(pos)))
	}
	r := row{Kind: "nats", From: []end{at}, Join: join{"call", api}}
	v := via{Medium: "nats", Role: "call"}
	switch {
	case len(t.carries) > 0:
		retry := ""
		if pos := natsRetriesFirstConnect(w.natsBody(callee)); pos.IsValid() {
			retry = ", which makes the bus connect with RetryOnFailedConnect" + w.natsAt(pos)
		}
		v.Name, v.Waits = natsConnectBackgroundName, false
		v.How = how + "; its options can hold WithConnectInBackground (" + strings.Join(natsUniqueSorted(t.carries), "; ") + ")" + retry + ", so the connect may return before a server has answered"
		r.To = natsThingEnd{"nats"}
	case len(t.unknown) == 0:
		v.Name, v.Waits = natsConnectName, true
		v.How = how + "; none of its options sets WithConnectInBackground, so the connect returns once a server has answered or every server has failed"
		r.To = natsThingEnd{"nats"}
	default:
		v.Name = natsConnectName
		v.How = how
		v.Open = "whether the options hold WithConnectInBackground, which decides whether the connect waits for a server, is not known: " + strings.Join(natsUniqueSorted(t.unknown), "; ")
		r.To = openEnd{v.Open}
	}
	r.Name = v.Name
	r.Via = []via{v}
	return []row{r}
}

func (w *world) natsBusConnect(fn *ssa.Function) string {
	if fn == nil || fn.Pkg == nil || fn.Pkg.Pkg.Path() != busPkg {
		return ""
	}
	why := "the shared bus connects here for the caller of a dial entry, and whether the connect waits for a server is what that caller's options say (WithConnectInBackground): each call of a dial entry outside the bus is its own row"
	var outside []string
	if o := w.natsOutsideOf(); o != nil {
		for name, at := range o.uses {
			entry, ok := strings.CutPrefix(name, busPkg+".")
			if !ok {
				continue
			}
			if f := fn.Pkg.Func(entry); f != nil && w.natsDialEntry(f) {
				outside = append(outside, "bus."+entry+" by "+at)
			}
		}
	}
	if len(outside) > 0 {
		slices.Sort(outside)
		why += "; the calls of " + strings.Join(outside, ", ") + " are in modules the generator does not analyze, so their connections are not read"
	}
	return why
}
