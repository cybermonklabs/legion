package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"

	"golang.org/x/tools/go/ssa"
)

func phiEdge(v *ssa.Phi, f *frame) ssa.Value {
	if f != nil {
		for i, pred := range v.Block().Preds {
			if pred == f.predecessor[v.Block()] {
				return v.Edges[i]
			}
		}
	}
	return nil
}

func (e *evaluator) callFrame(c *ssa.CallCommon, outer *frame) (*ssa.Function, *frame) {
	fn := c.StaticCallee()
	if fn == nil && !c.IsInvoke() {
		fn = function(e.selectValue(binding{c.Value, outer}, nil, 32))
	}
	if fn != nil && len(fn.Blocks) == 0 {
		if object, ok := fn.Object().(*types.Func); ok {
			if body := e.w.functions[object]; body != nil {
				fn = body
			}
		}
	}
	if fn == nil || len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args) || len(fn.FreeVars) != 0 {
		return nil, nil
	}
	frame := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
	for i, p := range fn.Params {
		frame.params[p] = binding{c.Args[i], outer}
	}
	return fn, frame
}

func (e *evaluator) fixedReturn(fn *ssa.Function, f *frame, index int) ssa.Value {
	return e.fixedReturnWith(fn, f, index, e.condition)
}

func (e *evaluator) fixedReturnWith(fn *ssa.Function, f *frame, index int, condition func(binding) (bool, bool)) ssa.Value {
	block := fn.Blocks[0]
	for range len(fn.Blocks) {
		var next *ssa.BasicBlock
		switch ins := block.Instrs[len(block.Instrs)-1].(type) {
		case *ssa.Return:
			if index < len(ins.Results) {
				return ins.Results[index]
			}
			return nil
		case *ssa.Jump:
			next = block.Succs[0]
		case *ssa.If:
			b, ok := condition(binding{ins.Cond, f})
			if !ok {
				return nil
			}
			if b {
				next = block.Succs[0]
			} else {
				next = block.Succs[1]
			}
		default:
			return nil
		}
		if _, seen := f.predecessor[next]; seen {
			return nil
		}
		f.predecessor[next] = block
		block = next
	}
	return nil
}

func (e *evaluator) condition(b binding) (bool, bool) {
	if c, ok := b.value.(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.Bool {
		return constant.BoolVal(c.Value), true
	}
	if br, ok := b.value.(*ssa.BinOp); ok && (br.Op == token.EQL || br.Op == token.NEQ) {
		left, lOK := e.text(binding{br.X, b.frame}, nil)
		right, rOK := e.text(binding{br.Y, b.frame}, nil)
		return (left == right) == (br.Op == token.EQL), lOK && rOK
	}
	return false, false
}

func (e *evaluator) selectValue(b binding, fields []int, depth int) ssa.Value {
	if b.value == nil || depth == 0 {
		return nil
	}
	if b.frame != nil {
		if v, ok := b.frame.params[b.value]; ok {
			return e.selectValue(v, fields, depth-1)
		}
	}
	switch v := peel(b.value).(type) {
	case *ssa.Field:
		return e.selectValue(binding{v.X, b.frame}, append([]int{v.Field}, fields...), depth-1)
	case *ssa.FieldAddr:
		return e.selectValue(binding{v.X, b.frame}, append([]int{v.Field}, fields...), depth-1)
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return e.selectValue(binding{v.X, b.frame}, fields, depth-1)
		}
	case *ssa.Alloc:
		if copied := wholeCopy(v); copied != nil {
			return e.selectValue(binding{copied, b.frame}, fields, depth-1)
		}
		if vals, ok := e.w.stored(v, fields); ok {
			return e.selectValue(binding{vals[0], b.frame}, nil, depth-1)
		}
	case *ssa.Function:
		if len(fields) == 0 {
			return v
		}
	}
	return nil
}

func wholeCopy(a *ssa.Alloc) ssa.Value {
	var value ssa.Value
	initialized := false
	for _, ref := range *a.Referrers() {
		switch ref := ref.(type) {
		case *ssa.Store:
			if ref.Addr != a || initialized || ref.Block() != a.Block() {
				return nil
			}
			value = ref.Val
			initialized = true
		case *ssa.FieldAddr:
			if !initialized || !a.Block().Dominates(ref.Block()) {
				return nil
			}
			for _, use := range *ref.Referrers() {
				if _, ok := use.(*ssa.UnOp); !ok {
					return nil
				}
			}
		case *ssa.UnOp:
			if !initialized || !a.Block().Dominates(ref.Block()) {
				return nil
			}
		case *ssa.DebugRef:
		default:
			return nil
		}
	}
	return value
}

func (e *evaluator) stringSlice(b binding) []binding {
	if b.value == nil || e.budget <= 0 || e.active[b.value] {
		return nil
	}
	e.budget--
	e.active[b.value] = true
	defer delete(e.active, b.value)
	if b.frame != nil {
		if v, ok := b.frame.params[b.value]; ok {
			return e.stringSlice(v)
		}
	}
	switch v := b.value.(type) {
	case *ssa.Phi:
		return e.stringSlice(binding{phiEdge(v, b.frame), b.frame})
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return e.stringSlice(binding{v.X, b.frame})
		}
	case *ssa.Global:
		if values, ok := e.w.stored(v, nil); ok {
			return e.stringSlice(binding{value: values[0]})
		}
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return e.returnStrings(call.Common(), v.Index, b.frame)
		}
	case *ssa.Call:
		return e.returnStrings(v.Common(), 0, b.frame)
	case *ssa.Slice:
		a, ok := v.X.(*ssa.Alloc)
		if !ok || v.Low != nil || v.High != nil || v.Max != nil {
			return nil
		}
		array, ok := a.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Array)
		if !ok || array.Len() > 512 {
			return nil
		}
		items := make([]binding, array.Len())
		for _, ref := range *a.Referrers() {
			if ref == v {
				continue
			}
			addr, ok := ref.(*ssa.IndexAddr)
			if !ok {
				return nil
			}
			index, ok := addr.Index.(*ssa.Const)
			if !ok {
				return nil
			}
			i, ok := constant.Int64Val(index.Value)
			if !ok || i < 0 || i >= array.Len() || items[i].value != nil {
				return nil
			}
			stores := directStores(addr)
			if len(stores) != 1 || len(*addr.Referrers()) != 1 {
				return nil
			}
			items[i] = binding{stores[0], b.frame}
		}
		return items
	}
	return nil
}

func (e *evaluator) returnStrings(c *ssa.CallCommon, index int, outer *frame) []binding {
	fn, f := e.callFrame(c, outer)
	if fn == nil {
		return nil
	}
	return e.stringSlice(binding{e.fixedReturn(fn, f, index), f})
}

func (e *evaluator) formatString(args []ssa.Value, f *frame) (string, bool) {
	format, ok := e.text(binding{args[0], f}, nil)
	if !ok {
		return "", false
	}
	items := e.stringSlice(binding{args[1], f})
	if items == nil {
		return "", false
	}
	values := make([]any, 0, len(items))
	for _, item := range items {
		value := peel(item.value)
		if value == nil || !types.Identical(value.Type(), types.Typ[types.String]) {
			return "", false
		}
		text, ok := e.text(binding{value, item.frame}, nil)
		if !ok {
			return "", false
		}
		values = append(values, text)
	}
	return fmt.Sprintf(format, values...), true
}

func formatInt(b binding) (string, bool) {
	for b.frame != nil {
		next, ok := b.frame.params[b.value]
		if !ok {
			break
		}
		b = next
	}
	if c, ok := b.value.(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.Int {
		if n, ok := constant.Int64Val(c.Value); ok {
			return strconv.FormatInt(n, 10), true
		}
	}
	return "", false
}
