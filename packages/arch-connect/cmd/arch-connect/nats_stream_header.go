package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const natsExpectedStreamHeader = "Nats-Expected-Stream"

type natsStreamHeader struct {
	stream string
	at     token.Pos
}

const natsHeaderDepth = 4

const natsHeaderBudget = 4000

func (w *world) natsPublishStreamHeader(c *ssa.CallCommon, pkg string, args []ssa.Value) (natsStreamHeader, bool) {
	if pkg == natsPkg || pkg == jetstreamPkg {
		return w.natsExpectStreamOption(args, pkg)
	}
	budget := natsHeaderBudget
	h, found, poisoned := w.natsHeaderFromCall(c, w.text, natsHeaderDepth, nil, &budget)
	return h, found && !poisoned && budget >= 0
}

func (w *world) natsExpectStreamOption(args []ssa.Value, pkg string) (natsStreamHeader, bool) {
	if len(args) == 0 {
		return natsStreamHeader{}, false
	}
	var out natsStreamHeader
	for _, option := range w.evaluator().stringSlice(binding{value: args[len(args)-1]}) {
		call, ok := peel(option.value).(*ssa.Call)
		if !ok {
			continue
		}
		f, optionArgs := callTarget(call.Common())
		if packagePath(f) != pkg || len(optionArgs) != 1 || f.Name() != "ExpectStream" && f.Name() != "WithExpectStream" {
			continue
		}
		stream, ok := w.text(optionArgs[0])
		if !ok || stream == "" || out.stream != "" && out.stream != stream {
			return natsStreamHeader{}, false
		}
		out = natsStreamHeader{stream, call.Pos()}
	}
	return out, out.stream != ""
}

func (w *world) natsHeaderFromCall(c *ssa.CallCommon, value func(ssa.Value) (string, bool), depth int, stack []*ssa.Function, budget *int) (natsStreamHeader, bool, bool) {
	if !c.IsInvoke() {
		arg := func(i int) (string, bool) {
			if i < len(c.Args) {
				return value(c.Args[i])
			}
			return "", false
		}
		return w.natsHeaderIn(c.StaticCallee(), arg, depth, stack, budget)
	}
	arg := func(i int) (string, bool) {
		if i > 0 && i-1 < len(c.Args) {
			return value(c.Args[i-1])
		}
		return "", false
	}
	var out natsStreamHeader
	var found, missing, poisoned bool
	for _, impl := range w.natsImplementations(c) {
		if slices.Contains(stack, impl) {
			continue
		}
		h, f, p := w.natsHeaderIn(impl, arg, depth, stack, budget)
		switch {
		case p || f && found && h.stream != out.stream:
			poisoned = true
		case f:
			out, found = h, true
		default:
			missing = true
		}
	}
	if found && missing {
		poisoned = true
	}
	return out, found, poisoned
}

func (w *world) natsHeaderIn(fn *ssa.Function, arg func(int) (string, bool), depth int, stack []*ssa.Function, budget *int) (natsStreamHeader, bool, bool) {
	if fn == nil || len(fn.Blocks) == 0 || slices.Contains(stack, fn) || !natsRepoFunction(fn) {
		return natsStreamHeader{}, false, false
	}
	if *budget--; *budget < 0 {
		return natsStreamHeader{}, false, true
	}
	value := func(v ssa.Value) (string, bool) {
		switch x := peel(v).(type) {
		case *ssa.Parameter:
			if i := slices.Index(fn.Params, x); i >= 0 {
				return arg(i)
			}
		case *ssa.Const:
			if x.Value != nil && x.Value.Kind() == constant.String {
				return constant.StringVal(x.Value), true
			}
		}
		return "", false
	}
	var out natsStreamHeader
	var found, poisoned bool
	merge := func(h natsStreamHeader) {
		if found && h.stream != out.stream {
			poisoned = true
		}
		if !found {
			out, found = h, true
		}
	}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			elem, ok := natsHeaderWrite(ins)
			if !ok {
				continue
			}
			if stream, ok := value(elem); ok && stream != "" {
				merge(natsStreamHeader{stream, ins.Pos()})
			} else {
				poisoned = true
			}
		}
	}
	if found || poisoned || depth == 0 {
		return out, found, poisoned
	}
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			call, ok := ins.(ssa.CallInstruction)
			if !ok {
				continue
			}
			h, f, p := w.natsHeaderFromCall(call.Common(), value, depth-1, append(stack, fn), budget)
			if p {
				poisoned = true
			}
			if f {
				merge(h)
			}
		}
	}
	return out, found, poisoned
}

func natsHeaderWrite(ins ssa.Instruction) (ssa.Value, bool) {
	switch x := ins.(type) {
	case *ssa.MapUpdate:
		if !natsHeaderType(x.Map.Type()) || !natsHeaderKey(x.Key) {
			return nil, false
		}
		return natsOneElement(x.Value)
	case ssa.CallInstruction:
		c := x.Common()
		fn := c.StaticCallee()
		if fn == nil || fn.Signature.Recv() == nil || !natsHeaderType(fn.Signature.Recv().Type()) ||
			fn.Name() != "Set" && fn.Name() != "Add" || len(c.Args) != 3 || !natsHeaderKey(c.Args[1]) {
			return nil, false
		}
		return c.Args[2], true
	}
	return nil, false
}

func natsHeaderType(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Name() == "Header" && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == natsPkg
}

func natsHeaderKey(v ssa.Value) bool {
	k, ok := peel(v).(*ssa.Const)
	return ok && k.Value != nil && k.Value.Kind() == constant.String && constant.StringVal(k.Value) == natsExpectedStreamHeader
}

func natsOneElement(v ssa.Value) (ssa.Value, bool) {
	s, ok := peel(v).(*ssa.Slice)
	if !ok {
		return nil, false
	}
	alloc, ok := s.X.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	array, ok := alloc.Type().(*types.Pointer).Elem().Underlying().(*types.Array)
	if !ok || array.Len() != 1 {
		return nil, false
	}
	var elem ssa.Value
	for _, ref := range *alloc.Referrers() {
		addr, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		for _, use := range *addr.Referrers() {
			if store, ok := use.(*ssa.Store); ok && store.Addr == addr {
				if elem != nil {
					return nil, false
				}
				elem = store.Val
			}
		}
	}
	return elem, elem != nil
}

var natsMethodIndex sync.Map

func (w *world) natsImplementations(c *ssa.CallCommon) []*ssa.Function {
	iface, ok := c.Value.Type().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	index, ok := natsMethodIndex.Load(w)
	if !ok {
		methods := map[string][]*ssa.Function{}
		for obj, fn := range w.functions {
			if sig, ok := obj.Type().(*types.Signature); ok && sig.Recv() != nil {
				methods[obj.Name()] = append(methods[obj.Name()], fn)
			}
		}
		for _, fns := range methods {
			slices.SortFunc(fns, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })
		}
		index, _ = natsMethodIndex.LoadOrStore(w, methods)
	}
	var out []*ssa.Function
	for _, fn := range index.(map[string][]*ssa.Function)[c.Method.Name()] {
		recv := fn.Signature.Recv().Type()
		if types.Implements(recv, iface) || !types.IsInterface(recv) && types.Implements(types.NewPointer(recv), iface) {
			out = append(out, fn)
		}
	}
	return out
}

func natsRepoFunction(fn *ssa.Function) bool {
	pkg := natsPackageOf(fn)
	if pkg == nil || pkg.Pkg == nil {
		return false
	}
	path := pkg.Pkg.Path()
	first, _, _ := strings.Cut(path, "/")
	return strings.Contains(first, ".") && !strings.HasPrefix(path, "github.com/nats-io/") && !strings.HasPrefix(path, "golang.org/")
}
