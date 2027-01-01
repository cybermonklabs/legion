package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const heldDeliveryPkg = "github.com/sjawhar/envoy/internal/dispatch/delivery"

func (w *world) natsHeldRows(call ssa.CallInstruction) []row {
	f, args := callTarget(call.Common())
	if packagePath(f) != heldDeliveryPkg || receiver(f) != "" || f.Name() != "NewHeldDurable" || len(args) < 5 {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}

	trace := w.natsTracer()
	store := trace.heldStream(f.Pkg())
	base := via{
		Medium: "jetstream", Role: "subscribe", Store: store.name,
		How: f.FullName() + w.natsAt(f.Pos()) + ", FilterSubject of nats.ConsumerConfig returned by argument 3" + store.how,
	}
	crossings := trace.heldConfigVias(args[2], base)
	site := natsSite{at: at, api: f.FullName(), method: f.Name(), crossing: crossings[0], alternatives: crossings[1:]}
	w.setNATSCallback(&site, args, 4)
	return []row{site.row()}
}

func (t *natsTracer) heldConfigVias(callback ssa.Value, base via) []via {
	targets, why := t.callees(&ssa.CallCommon{Value: callback}, nil)
	var crossings []via
	for _, target := range targets {
		for _, config := range natsReturns(target.fn, target.frame, 0) {
			typ := config.value.Type()
			for _, origin := range t.configOrigins(config) {
				v := base
				if durables, _ := t.originStrings(origin, typ, "Durable", false); len(durables) > 0 {
					v.How += ", durable " + strings.Join(natsNameStrings(durables), " or ")
				}
				filters, reasons := t.originStrings(origin, typ, "FilterSubject", false)
				for _, filter := range filters {
					named := v
					named.Name, named.Group, named.Pattern = filter.name, filter.group, natsPattern(filter.name)
					named.How += t.w.natsAt(filter.pos) + natsValueHow(filter.how)
					crossings = append(crossings, named)
				}
				if len(reasons) > 0 || len(filters) == 0 {
					v.Open = strings.Join(natsUniqueSorted(reasons), "; ")
					if v.Open == "" {
						v.Open = "the returned consumer config has no fixed FilterSubject"
					}
					crossings = append(crossings, v)
				}
			}
		}
	}
	if len(crossings) == 0 {
		base.Open = "SSA found no consumer config returned by the callback"
		if why != "" {
			base.Open += ": " + why
		}
		return []via{base}
	}
	crossings = natsMergeVias(crossings)
	if first := slices.IndexFunc(crossings, func(v via) bool { return v.Open == "" }); first > 0 {
		crossings[0], crossings[first] = crossings[first], crossings[0]
	}
	return crossings
}

func (t *natsTracer) heldStream(pkg *types.Package) natsStore {
	unresolved := natsStore{how: ", stream unresolved: SSA did not find the held durable's typed subscription bind"}
	held := pkg.Scope().Lookup("heldDurable")
	if held == nil {
		return unresolved
	}
	method, _, _ := types.LookupFieldOrMethod(types.NewPointer(held.Type()), false, pkg, "subscribeWith")
	obj, _ := method.(*types.Func)
	fn := t.w.functions[obj]
	if fn == nil || len(fn.Params) == 0 {
		return unresolved
	}
	var found natsStore
	for bind := range natsHeldCalls(fn) {
		f, args := callTarget(bind.Common())
		if packagePath(f) != heldDeliveryPkg || receiver(f) != "" || f.Name() != "subscribeDurable" {
			continue
		}
		i := natsConfigArg(args)
		if i < 0 {
			continue
		}
		config := natsConstruction(args[i])
		if config == nil || !natsHeldField(config.Common().Value, fn.Params[0], "config") {
			continue
		}
		targets, _ := t.callees(bind.Common(), nil)
		if len(targets) != 1 {
			continue
		}
		helper := targets[0]
		for call := range natsHeldCalls(helper.fn) {
			api, args := callTarget(call.Common())
			if packagePath(api) != busPkg || receiver(api) != "Client" || api.Name() != "Subscribe" || len(args) < 4 ||
				!natsHeldField(args[0], helper.fn.Params[i], "FilterSubject") ||
				!natsHeldField(args[2], helper.fn.Params[i], "Durable") {
				continue
			}
			name, ok := t.w.evaluator().text(binding{args[1], helper.frame}, nil)
			if !ok || name == "" || (found.name != "" && found.name != name) {
				return natsStore{how: ", stream unresolved: the typed subscription binds do not give a single fixed stream"}
			}
			found = natsStore{name: name, how: fmt.Sprintf(", stream %q from argument 2 of %s%s", name, api.FullName(), t.w.natsAt(call.Pos()))}
		}
	}
	if found.name == "" {
		return unresolved
	}
	return found
}

func natsHeldCalls(fn *ssa.Function) func(func(ssa.CallInstruction) bool) {
	return func(yield func(ssa.CallInstruction) bool) {
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				if call, ok := ins.(ssa.CallInstruction); ok && !yield(call) {
					return
				}
			}
		}
	}
}

func natsHeldField(value, base ssa.Value, field string) bool {
	var object ssa.Value
	var index int
	switch v := value.(type) {
	case *ssa.Field:
		object, index = v.X, v.Field
	case *ssa.UnOp:
		addr, ok := v.X.(*ssa.FieldAddr)
		if v.Op != token.MUL || !ok {
			return false
		}
		object, index = addr.X, addr.Field
	default:
		return false
	}
	if index != natsFieldIndex(base.Type(), field) {
		return false
	}
	switch v := object.(type) {
	case *ssa.UnOp:
		return v.Op == token.MUL && loadedConsumer(v) == base
	case *ssa.Alloc:
		return wholeCopy(v) == base
	default:
		return object == base
	}
}
