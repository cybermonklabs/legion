package main

import (
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

func (w *world) pgxExecRejectsArguments(list ssa.Value, call ssa.Instruction) bool {
	args := w.evaluator().localPGXArgs(list, call, 8)
	if len(args) < 2 {
		return false
	}
	mode, ok := peel(args[0]).(*ssa.Const)
	if !ok || mode.Value == nil || mode.Value.Kind() != constant.Int {
		return false
	}
	modeType, ok := types.Unalias(mode.Type()).(*types.Named)
	if !ok || modeType.Obj().Pkg() == nil || modeType.Obj().Pkg().Path() != pgxPkg || modeType.Obj().Name() != "QueryExecMode" {
		return false
	}
	execMode, ok := modeType.Obj().Pkg().Scope().Lookup("QueryExecModeExec").(*types.Const)
	if !ok || !constant.Compare(mode.Value, token.EQL, execMode.Val()) {
		return false
	}
	for _, arg := range args[1 : len(args)-1] {
		if arg == nil {
			continue
		}
		if c, ok := arg.(*ssa.Const); !ok || !c.IsNil() {
			return false
		}
	}
	return w.pgxValuerReturnsError(peel(args[len(args)-1]))
}

func (e *evaluator) localPGXArgs(v ssa.Value, use ssa.Instruction, depth int) []ssa.Value {
	refs := v.Referrers()
	if depth == 0 || refs == nil || len(*refs) != 1 || (*refs)[0] != use {
		return nil
	}
	switch v := v.(type) {
	case *ssa.Call:
		call := v.Common()
		builtin, ok := call.Value.(*ssa.Builtin)
		if !ok || builtin.Name() != "append" || len(call.Args) != 2 {
			return nil
		}
		prefix := e.localPGXArgs(call.Args[0], v, depth-1)
		suffix := e.localPGXArgs(call.Args[1], v, depth-1)
		if prefix != nil && suffix != nil && len(prefix)+len(suffix) <= 512 {
			return append(prefix, suffix...)
		}
	case *ssa.Slice:
		array, ok := v.X.(*ssa.Alloc)
		if !ok {
			return nil
		}
		switch array.Comment {
		case "varargs":
			items := e.stringSlice(binding{value: v})
			if items == nil {
				return nil
			}
			args := make([]ssa.Value, len(items))
			for i, item := range items {
				args[i] = item.value
			}
			return args
		case "makeslice":
			if len(*array.Referrers()) != 1 || v.Low != nil || v.Max != nil {
				return nil
			}
			if high, ok := v.High.(*ssa.Const); ok && high.Value != nil {
				if n, ok := constant.Int64Val(high.Value); ok && n >= 0 && n <= 512 {
					return make([]ssa.Value, n)
				}
			}
		}
	}
	return nil
}

func (w *world) pgxValuerReturnsError(value ssa.Value) bool {
	if value == nil {
		return false
	}
	named, ok := types.Unalias(value.Type()).(*types.Named)
	if !ok || named.Obj().Exported() {
		return false
	}
	if s, ok := named.Underlying().(*types.Struct); !ok || s.NumFields() != 0 {
		return false
	}
	obj, _, _ := types.LookupFieldOrMethod(named, false, nil, "Value")
	method, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	fn := w.functions[method]
	if fn == nil || len(fn.Blocks) != 1 || fn.Signature.Params().Len() != 0 || fn.Signature.Results().Len() != 2 {
		return false
	}
	results := fn.Signature.Results()
	first, ok := types.Unalias(results.At(0).Type()).(*types.Named)
	if !ok || first.Obj().Pkg() == nil || first.Obj().Pkg().Path() != "database/sql/driver" || first.Obj().Name() != "Value" ||
		!types.Identical(results.At(1).Type(), types.Universe.Lookup("error").Type()) {
		return false
	}
	ins := fn.Blocks[0].Instrs
	ret, ok := ins[len(ins)-1].(*ssa.Return)
	if !ok {
		return false
	}
	err := peel(ret.Results[1])
	if load, ok := err.(*ssa.UnOp); ok && load.Op == token.MUL {
		if _, ok := load.X.(*ssa.Global); !ok {
			return false
		}
		values, ok := w.stored(load.X, nil)
		if !ok {
			return false
		}
		err = peel(values[0])
	}
	if c, ok := err.(*ssa.Call); ok {
		f, _ := callTarget(c.Common())
		return packagePath(f) == "errors" && f.Name() == "New"
	}
	return false
}
