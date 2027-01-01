package main

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

const daemonIntakePkg = "github.com/sjawhar/legion/daemon/internal/intake"

func (w *world) natsDaemonConfigRows(call ssa.CallInstruction) []row {
	f, args := callTarget(call.Common())
	if packagePath(f) != daemonIntakePkg || receiver(f) != "Consumers" || f.Name() != "open" || len(args) != 2 ||
		!w.daemonForwardsConsumerConfig(f) {
		return nil
	}
	config := natsConstruction(args[1])
	if config == nil {
		return nil
	}
	builder, _ := callTarget(config.Common())
	if packagePath(builder) != daemonIntakePkg || builder.Name() != "dispatchConsumerConfig" {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}
	readStream, _ := f.Pkg().Scope().Lookup("readNotificationStream").(*types.Func)
	stream := w.daemonNotificationStream(readStream)
	var vias []via
	var seen []string
	for _, config := range w.daemonConfigReturns(builder) {
		filters := w.natsConfigField(config, "FilterSubjects")
		durable := w.natsConfigField(config, "Durable")
		how := f.FullName() + " forwards the config into consumerNaming.open. " + builder.FullName() + " seeds FilterSubjects before adding project filters"
		if name, ok := w.text(durable); durable != nil && ok && name != "" {
			how += ", durable " + name
		} else if d, ok := durable.(*ssa.Call); ok {
			object, _ := callTarget(d.Common())
			if object != nil {
				how += ", durable from " + object.FullName()
			}
		}
		if stream != "" {
			how += ", stream opened by " + readStream.FullName()
		}
		for _, filter := range w.natsSliceAlternatives(filters) {
			name, ok := w.text(filter)
			if !ok || name == "" || slices.Contains(seen, name) {
				continue
			}
			seen = append(seen, name)
			vias = append(vias, via{Medium: "jetstream", Store: stream, Name: name, Pattern: natsPattern(name), Role: "subscribe", How: how})
		}
	}
	if len(vias) == 0 {
		return nil
	}
	return []row{{
		Kind: "nats", Name: vias[0].Name, From: []end{at}, Via: vias,
		To:   openEnd{"the consumer is opened on the stream here, and SSA did not recover its message handler"},
		Join: join{"call", f.FullName() + " subscription"},
	}}
}

func (w *world) daemonForwardsConsumerConfig(object *types.Func) bool {
	fn := w.functions[object]
	if fn == nil || len(fn.Params) != 3 || namedType(fn.Params[2].Type()) != "ConsumerConfig" {
		return false
	}
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			if call, ok := ins.(*ssa.Call); ok {
				f, args := callTarget(call.Common())
				if packagePath(f) == daemonIntakePkg && receiver(f) == "consumerNaming" && f.Name() == "open" &&
					len(args) == 2 && args[1] == fn.Params[2] {
					return true
				}
			}
		}
	}
	return false
}

func (w *world) daemonNotificationStream(object *types.Func) string {
	fn := w.functions[object]
	if fn == nil {
		return ""
	}
	var store string
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			if call, ok := ins.(*ssa.Call); ok {
				f, args := callTarget(call.Common())
				if packagePath(f) == jetstreamPkg && f.Name() == "Stream" && len(args) == 2 {
					name, ok := w.text(args[1])
					if !ok || store != "" && name != store {
						return ""
					}
					store = name
				}
			}
		}
	}
	return store
}

func (w *world) daemonConfigReturns(object *types.Func) []ssa.Value {
	fn := w.functions[object]
	if fn == nil {
		return nil
	}
	var values []ssa.Value
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && len(ret.Results) == 1 {
			values = append(values, ret.Results[0])
		}
	}
	return values
}

func (w *world) natsConfigField(value ssa.Value, name string) ssa.Value {
	load, ok := value.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil
	}
	alloc, ok := load.X.(*ssa.Alloc)
	if !ok {
		return nil
	}
	field, indices, _ := types.LookupFieldOrMethod(value.Type(), false, nil, name)
	if _, ok := field.(*types.Var); !ok || len(indices) != 1 {
		return nil
	}
	values, ok := w.stored(alloc, indices)
	if !ok {
		return nil
	}
	return values[0]
}
