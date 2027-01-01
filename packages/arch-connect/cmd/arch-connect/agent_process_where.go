package main

import (
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func agentIsFrame(t types.Type) bool {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	if types.IsInterface(t) {
		return false
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, nil, "FrameType")
	f, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	sig := f.Type().(*types.Signature)
	return sig.Params().Len() == 0 && sig.Results().Len() == 1 && isString(sig.Results().At(0).Type())
}

func (r *reader) agentConcrete(b vb, depth int) []vb {
	if b.v == nil {
		return nil
	}
	if x, ok := b.e.lookup(b.v); ok {
		return r.agentConcrete(x, depth)
	}
	if !types.IsInterface(b.v.Type()) {
		return []vb{b}
	}
	switch x := b.v.(type) {
	case *ssa.MakeInterface:
		return r.agentConcrete(vb{x.X, b.e}, depth)
	case *ssa.ChangeInterface:
		return r.agentConcrete(vb{x.X, b.e}, depth)
	case *ssa.Parameter:
		if x.Parent() == r.root {
			return nil
		}
	case *ssa.Lookup:
		if !x.CommaOk && depth > 0 {
			return r.agentMapValues(x.X.Type(), depth)
		}
	case *ssa.Extract:
		if l, ok := x.Tuple.(*ssa.Lookup); ok && x.Index == 0 && depth > 0 {
			return r.agentMapValues(l.X.Type(), depth)
		}
	}
	if depth <= 0 {
		return nil
	}
	leave, ok := r.enter(b)
	if !ok {
		return nil
	}
	defer leave()
	from, _, ok := r.flow(b)
	if !ok {
		return nil
	}
	var out []vb
	for _, f := range from {
		out = append(out, r.agentConcrete(f, depth-1)...)
	}
	return out
}

func (r *reader) agentMapValues(t types.Type, depth int) []vb {
	updates := r.ix.agentMapUpdates(t)
	if len(updates) == 0 || len(updates) > fieldStoreLimit {
		return nil
	}
	r.note("a value of a %s map, read at the %d places the loaded code puts one in such a map", typeWords(t), len(updates))
	var out []vb
	for _, u := range updates {
		out = append(out, r.agentConcrete(vb{u.Value, nil}, depth-1)...)
	}
	return out
}

func (ix *agentIndex) agentMapUpdates(t types.Type) []*ssa.MapUpdate {
	if ix.mapUpdates == nil {
		ix.mapUpdates = map[string][]*ssa.MapUpdate{}
		for _, fn := range ix.funcs {
			for _, b := range fn.Blocks {
				for _, ins := range b.Instrs {
					if u, ok := ins.(*ssa.MapUpdate); ok {
						k := types.TypeString(u.Map.Type().Underlying(), nil)
						ix.mapUpdates[k] = append(ix.mapUpdates[k], u)
					}
				}
			}
		}
	}
	return ix.mapUpdates[types.TypeString(t.Underlying(), nil)]
}

const agentInvokeNesting = 2

func (r *reader) agentInvokeCallees(c *ssa.CallCommon, e *env) []callee {
	if len(r.ix.funcs) == 0 || r.resolving >= agentInvokeNesting {
		return nil
	}
	r.resolving++
	defer func() { r.resolving-- }()
	prog := r.ix.funcs[0].Prog
	var out []callee
	for _, recv := range r.agentConcrete(vb{c.Value, e}, 4) {
		sel := prog.MethodSets.MethodSet(recv.v.Type()).Lookup(c.Method.Pkg(), c.Method.Name())
		if sel == nil {
			continue
		}
		fn := prog.MethodValue(sel)
		if fn == nil || len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args)+1 {
			continue
		}
		key := bindKey{c, e, recv}
		local, ok := r.binds[key]
		if !ok {
			local = &env{bind: map[ssa.Value]vb{fn.Params[0]: recv}}
			for i, a := range c.Args {
				local.bind[fn.Params[i+1]] = vb{a, e}
			}
			r.binds[key] = local
		}
		if !slices.ContainsFunc(out, func(x callee) bool { return x.fn == fn && x.env == local }) {
			out = append(out, callee{fn, local})
		}
	}
	return out
}

func (r *reader) agentRootReceiver(c *ssa.CallCommon, e *env) *ssa.Parameter {
	v := c.Value
	for {
		x, ok := e.lookup(v)
		if !ok {
			break
		}
		v, e = x.v, x.e
	}
	if p, ok := v.(*ssa.Parameter); ok && p.Parent() == r.root {
		return p
	}
	return nil
}

var agentInvokeIndexes = map[*agentIndex]map[string][]ssa.CallInstruction{}

func agentInvokeCallers(ix *agentIndex, fn *ssa.Function) []ssa.CallInstruction {
	recv := fn.Signature.Recv()
	if recv == nil {
		return nil
	}
	calls, ok := agentInvokeIndexes[ix]
	if !ok {
		calls = map[string][]ssa.CallInstruction{}
		for _, f := range ix.funcs {
			for _, b := range f.Blocks {
				for _, ins := range b.Instrs {
					if call, isCall := ins.(ssa.CallInstruction); isCall && call.Common().IsInvoke() {
						name := call.Common().Method.Name()
						calls[name] = append(calls[name], call)
					}
				}
			}
		}
		agentInvokeIndexes[ix] = calls
	}
	t := recv.Type()
	var out []ssa.CallInstruction
	for _, call := range calls[fn.Name()] {
		iface, ok := call.Common().Value.Type().Underlying().(*types.Interface)
		if !ok {
			continue
		}
		if types.Implements(t, iface) || (!agentIsPointer(t) && types.Implements(types.NewPointer(t), iface)) {
			out = append(out, call)
		}
	}
	return out
}

func agentIsPointer(t types.Type) bool {
	_, ok := t.Underlying().(*types.Pointer)
	return ok
}

const agentSlotDepth = 6

func agentContainerSlot(w *world, a *ssa.Alloc) string {
	ix := w.agentIndex()
	found := map[string]bool{}
	seen := map[ssa.Value]bool{}
	var walk func(v ssa.Value, depth int)
	walk = func(v ssa.Value, depth int) {
		if v == nil || seen[v] || depth > agentSlotDepth || len(seen) > 20000 {
			return
		}
		seen[v] = true
		for _, ref := range referrers(v) {
			switch ins := ref.(type) {
			case *ssa.Store:
				if ins.Val != v {
					continue
				}
				switch addr := ins.Addr.(type) {
				case *ssa.FieldAddr:
					if slot := agentPodSpecSlot(addr.X.Type(), addr.Field); slot != "" {
						found[slot] = true
					}
				case *ssa.IndexAddr:
					walk(addr.X, depth)
				case *ssa.Alloc:
					walk(addr, depth)
				}
			case *ssa.UnOp:
				if ins.Op == token.MUL {
					walk(ins, depth)
				}
			case *ssa.Slice:
				walk(ins, depth)
			case *ssa.Phi:
				walk(ins, depth)
			case *ssa.MakeInterface:
				walk(ins, depth)
			case *ssa.ChangeType:
				walk(ins, depth)
			case *ssa.Return:
				fn := ins.Parent()
				index := slices.Index(ins.Results, v)
				if index < 0 {
					continue
				}
				for _, call := range append(ix.callers(fn), agentInvokeCallers(ix, fn)...) {
					result := call.Value()
					if result == nil {
						continue
					}
					if len(ins.Results) == 1 {
						walk(result, depth+1)
						continue
					}
					for _, use := range referrers(result) {
						if x, ok := use.(*ssa.Extract); ok && x.Index == index {
							walk(x, depth+1)
						}
					}
				}
			case *ssa.Call:
				c := ins.Common()
				if b, ok := c.Value.(*ssa.Builtin); ok && b.Name() == "append" {
					walk(ins, depth)
					continue
				}
				if f, _ := callTarget(c); packagePath(f) == "slices" && (f.Name() == "Concat" || f.Name() == "Clone") {
					walk(ins, depth)
					continue
				}
				if callee := c.StaticCallee(); callee != nil && len(callee.Blocks) > 0 && len(callee.Params) == len(c.Args) {
					for i, arg := range c.Args {
						if arg == v {
							walk(callee.Params[i], depth+1)
						}
					}
				}
			}
		}
	}
	walk(a, 0)
	switch {
	case found["init container"] && !found["container"]:
		return "init container"
	case found["container"] && !found["init container"]:
		return "container"
	case found["container"]:
		return "container (an init container in some pod specs)"
	}
	return ""
}

func agentPodSpecSlot(t types.Type, index int) string {
	p, ok := t.Underlying().(*types.Pointer)
	if !ok {
		return ""
	}
	named, ok := types.Unalias(p.Elem()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != corev1Pkg || named.Obj().Name() != "PodSpec" {
		return ""
	}
	_, field := structField(t, index, true)
	if field == nil {
		return ""
	}
	switch field.Name() {
	case "InitContainers":
		return "init container"
	case "Containers":
		return "container"
	}
	return ""
}

var agentWaitMethods = map[string][]string{
	"os/exec.Cmd": {"Run", "Output", "CombinedOutput", "Wait"},
	"os.Process":  {"Wait"},
}

func agentWaitsOn(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	obj, ok := fn.Object().(*types.Func)
	if !ok {
		return false
	}
	recv := obj.Type().(*types.Signature).Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return slices.Contains(agentWaitMethods[named.Obj().Pkg().Path()+"."+named.Obj().Name()], obj.Name())
}

const agentWaitDepth = 3

func agentCommandWaits(w *world, call ssa.CallInstruction) bool {
	result := call.Value()
	if result == nil {
		return false
	}
	ix := w.agentIndex()
	seen := map[ssa.Value]bool{}
	var walk func(v ssa.Value, depth int) bool
	walk = func(v ssa.Value, depth int) bool {
		if v == nil || seen[v] || depth > agentWaitDepth || len(seen) > 4000 {
			return false
		}
		seen[v] = true
		for _, ref := range referrers(v) {
			switch ins := ref.(type) {
			case ssa.CallInstruction:
				c := ins.Common()
				callee := c.StaticCallee()
				if callee != nil && callee.Signature.Recv() != nil && len(c.Args) > 0 && c.Args[0] == v && agentWaitsOn(callee) {
					return true
				}
				if callee != nil && len(callee.Blocks) > 0 && len(callee.Params) == len(c.Args) {
					for i, arg := range c.Args {
						if arg == v && walk(callee.Params[i], depth+1) {
							return true
						}
					}
				}
			case *ssa.Store:
				if ins.Val != v {
					continue
				}
				switch addr := ins.Addr.(type) {
				case *ssa.Alloc:
					if walk(addr, depth) {
						return true
					}
				case *ssa.FieldAddr:
					if _, field := structField(addr.X.Type(), addr.Field, true); field != nil {
						reads := agentFieldReads(ix, field)
						if len(reads) <= agentFieldReadLimit {
							for _, read := range reads {
								if walk(read, depth+1) {
									return true
								}
							}
						}
					}
				}
			case *ssa.UnOp:
				if ins.Op == token.MUL && walk(ins, depth) {
					return true
				}
			case *ssa.Phi:
				if walk(ins, depth) {
					return true
				}
			case *ssa.Extract:
				if walk(ins, depth) {
					return true
				}
			case *ssa.MakeClosure:
				fn, _ := ins.Fn.(*ssa.Function)
				if fn == nil {
					continue
				}
				for i, b := range ins.Bindings {
					if b != v {
						continue
					}
					if strings.HasSuffix(fn.Name(), "$bound") && agentWaitsOn(agentBoundMethod(fn)) {
						return true
					}
					if i < len(fn.FreeVars) && walk(fn.FreeVars[i], depth+1) {
						return true
					}
				}
			case *ssa.Return:
				index := slices.Index(ins.Results, v)
				if index < 0 {
					continue
				}
				for _, site := range ix.callers(ins.Parent()) {
					res := site.Value()
					if res == nil {
						continue
					}
					if len(ins.Results) == 1 {
						if walk(res, depth+1) {
							return true
						}
						continue
					}
					for _, use := range referrers(res) {
						if x, ok := use.(*ssa.Extract); ok && x.Index == index && walk(x, depth+1) {
							return true
						}
					}
				}
			}
		}
		return false
	}
	return walk(result, 0)
}

func agentBoundMethod(wrapper *ssa.Function) *ssa.Function {
	for _, b := range wrapper.Blocks {
		for _, ins := range b.Instrs {
			if call, ok := ins.(ssa.CallInstruction); ok {
				if callee := call.Common().StaticCallee(); callee != nil {
					return callee
				}
			}
		}
	}
	return nil
}

const agentFieldReadLimit = 16

var agentFieldReadIndexes = map[*agentIndex]map[*types.Var][]ssa.Value{}

func agentFieldReads(ix *agentIndex, field *types.Var) []ssa.Value {
	reads, ok := agentFieldReadIndexes[ix]
	if !ok {
		reads = map[*types.Var][]ssa.Value{}
		for _, fn := range ix.funcs {
			for _, b := range fn.Blocks {
				for _, ins := range b.Instrs {
					switch x := ins.(type) {
					case *ssa.FieldAddr:
						_, f := structField(x.X.Type(), x.Field, true)
						if f == nil {
							continue
						}
						for _, use := range referrers(x) {
							if load, isLoad := use.(*ssa.UnOp); isLoad && load.Op == token.MUL {
								reads[f] = append(reads[f], load)
							}
						}
					case *ssa.Field:
						if _, f := structField(x.X.Type(), x.Field, false); f != nil {
							reads[f] = append(reads[f], x)
						}
					}
				}
			}
		}
		agentFieldReadIndexes[ix] = reads
	}
	return reads[field]
}
