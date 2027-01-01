package main

import (
	"fmt"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

type natsDaemonReader struct {
	call    ssa.CallInstruction
	handler end
}

func (w *world) natsDaemonLanes() ([]row, map[ssa.CallInstruction][]via) {
	var rows []row
	readers := make(map[ssa.CallInstruction][]via)
	for _, call := range w.calls {
		configured := w.natsDaemonConfigRows(call)
		if len(configured) == 0 {
			continue
		}
		if reader, ok := w.natsDaemonLaneReader(call); ok {
			if at, found := w.callSite(reader.call); found {
				for i := range configured {
					r := &configured[i]
					r.To = []end{reader.handler}
					r.Join.Detail += fmt.Sprintf("; the opened consumer is placed in the lane that reads with %s:%d:%d", at.File, at.Line, at.Col)
					for j := range r.Via {
						r.Via[j].How += fmt.Sprintf("; opened consumer passed to Consumers.replaceLane and read with %s:%d:%d", at.File, at.Line, at.Col)
						readers[reader.call] = append(readers[reader.call], r.Via[j])
					}
				}
			}
		}
		rows = append(rows, configured...)
	}
	return rows, readers
}

func (w *world) natsDaemonLaneReader(open ssa.CallInstruction) (natsDaemonReader, bool) {
	value, ok := open.(ssa.Value)
	if !ok {
		return natsDaemonReader{}, false
	}
	for _, ref := range natsReferrers(value) {
		result, ok := ref.(*ssa.Extract)
		if !ok || result.Index != 0 {
			continue
		}
		for _, ref := range natsReferrers(result) {
			forward, ok := ref.(*ssa.Call)
			if !ok || natsReceiver(forward.Common()) != natsReceiver(open.Common()) {
				continue
			}
			f, args := callTarget(forward.Common())
			if packagePath(f) != daemonIntakePkg || receiver(f) != "Consumers" || f.Name() != "replaceLane" || len(args) != 2 || args[1] != result {
				continue
			}
			if field := natsDaemonReplacementField(w.functions[f]); field != nil {
				return w.natsDaemonOwnReader(f.Pkg(), field)
			}
		}
	}
	return natsDaemonReader{}, false
}

func natsDaemonReplacementField(fn *ssa.Function) *types.Var {
	if fn == nil || len(fn.Params) != 3 {
		return nil
	}
	var result *types.Var
	for _, block := range fn.Blocks {
		for _, ins := range block.Instrs {
			store, ok := ins.(*ssa.Store)
			if !ok || store.Val != fn.Params[2] {
				continue
			}
			addr, ok := store.Addr.(*ssa.FieldAddr)
			if !ok {
				continue
			}
			index, ok := addr.X.(*ssa.IndexAddr)
			if !ok {
				continue
			}
			base, lanes := natsDaemonField(index.X)
			if base != fn.Params[0] || lanes == nil || lanes.Name() != "lanes" {
				continue
			}
			field := natsDaemonFieldAt(addr.X.Type(), addr.Field)
			if result != nil && result != field {
				return nil
			}
			result = field
		}
	}
	return result
}

func natsDaemonField(v ssa.Value) (ssa.Value, *types.Var) {
	switch x := v.(type) {
	case *ssa.Field:
		return x.X, natsDaemonFieldAt(x.X.Type(), x.Field)
	case *ssa.UnOp:
		if addr, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			return addr.X, natsDaemonFieldAt(addr.X.Type(), addr.Field)
		}
	}
	return nil, nil
}

func natsDaemonFieldAt(ty types.Type, index int) *types.Var {
	if st, ok := subjectStruct(ty); ok {
		return st.Field(index)
	}
	return nil
}

func (w *world) natsDaemonOwnReader(pkg *types.Package, field *types.Var) (natsDaemonReader, bool) {
	obj, _ := pkg.Scope().Lookup("consumeOwn").(*types.Func)
	fn := w.functions[obj]
	if fn == nil || len(fn.Params) == 0 {
		return natsDaemonReader{}, false
	}
	inLane := false
	if node := w.graph.Nodes[fn]; node != nil {
		for _, edge := range node.In {
			caller, _ := edge.Caller.Func.Object().(*types.Func)
			if packagePath(caller) != daemonIntakePkg || receiver(caller) != "Consumers" || len(edge.Site.Common().Args) == 0 {
				continue
			}
			if _, selected := natsDaemonField(edge.Site.Common().Args[0]); selected == field {
				inLane = true
			}
		}
	}
	if !inLane {
		return natsDaemonReader{}, false
	}
	return w.natsDaemonConsumeCallback(fn)
}

func (w *world) natsDaemonConsumeCallback(fn *ssa.Function) (natsDaemonReader, bool) {
	t := w.natsTracer()
	var result natsDaemonReader
	var scan func(*ssa.Function, *frame, int) bool
	scan = func(part *ssa.Function, fr *frame, depth int) bool {
		for _, block := range part.Blocks {
			for _, ins := range block.Instrs {
				call, ok := ins.(ssa.CallInstruction)
				if !ok {
					continue
				}
				c := call.Common()
				f, args := callTarget(c)
				if packagePath(f) == jetstreamPkg && receiver(f) == "Consumer" && f.Name() == "Consume" && len(args) > 0 {
					if natsResolve(binding{natsReceiver(c), fr}).value != fn.Params[0] {
						continue
					}
					h, ok := w.callback(natsResolve(binding{args[0], fr}).value, 12)
					if !ok || result.call != nil && result.call != call {
						return false
					}
					result = natsDaemonReader{call, h}
				} else if depth > 0 {
					callees, _ := t.callees(c, fr)
					for _, callee := range callees {
						if callee.fn.Parent() == fn && !scan(callee.fn, callee.frame, depth-1) {
							return false
						}
					}
				}
			}
		}
		return true
	}
	ok := scan(fn, nil, 2)
	return result, ok && result.call != nil
}
