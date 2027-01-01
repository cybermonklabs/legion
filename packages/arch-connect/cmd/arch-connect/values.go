package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type binding struct {
	value ssa.Value
	frame *frame
}
type frame struct {
	params      map[ssa.Value]binding
	predecessor map[*ssa.BasicBlock]*ssa.BasicBlock
	nonEmpty    map[ssa.Value]bool
	natsToken   map[ssa.Value]string
	natsSite    token.Pos
}

type evaluator struct {
	w             *world
	budget        int
	active        map[ssa.Value]bool
	formatStrings bool
}

func (w *world) evaluator() *evaluator {
	return &evaluator{w: w, budget: 12000, active: map[ssa.Value]bool{}}
}

func (w *world) text(v ssa.Value) (string, bool) { return w.evaluator().text(binding{value: v}, nil) }
func (w *world) fieldText(v ssa.Value, name string) (string, bool) {
	t := peel(v).Type().Underlying()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem().Underlying()
	}
	if st, ok := t.(*types.Struct); ok {
		for i := range st.NumFields() {
			if st.Field(i).Name() == name {
				return w.evaluator().text(binding{value: v}, []int{i})
			}
		}
	}
	return "", false
}

func (e *evaluator) text(b binding, fields []int) (string, bool) {
	if b.value == nil || e.budget <= 0 {
		return "", false
	}
	if b.frame != nil {
		if bound, ok := b.frame.params[b.value]; ok {
			return e.text(bound, fields)
		}
	}
	if e.active[b.value] {
		return "", false
	}
	e.budget--
	e.active[b.value] = true
	defer delete(e.active, b.value)
	follow := func(v ssa.Value) (string, bool) { return e.text(binding{v, b.frame}, fields) }
	switch v := peel(b.value).(type) {
	case *ssa.Const:
		if len(fields) == 0 && v.Value != nil && v.Value.Kind() == constant.String {
			return constant.StringVal(v.Value), true
		}
	case *ssa.BinOp:
		if len(fields) == 0 && v.Op == token.ADD {
			a, ok := follow(v.X)
			if !ok {
				return "", false
			}
			b, ok := follow(v.Y)
			if ok {
				return a + b, true
			}
		}
	case *ssa.Phi:
		if edge := phiEdge(v, b.frame); edge != nil {
			return follow(edge)
		}
		return e.agree(v.Edges, b.frame, fields)
	case *ssa.Convert:
		if basic, ok := v.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
			return follow(v.X)
		}
	case *ssa.Field:
		return e.text(binding{v.X, b.frame}, append([]int{v.Field}, fields...))
	case *ssa.FieldAddr:
		return e.text(binding{v.X, b.frame}, append([]int{v.Field}, fields...))
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return follow(v.X)
		}
	case *ssa.Alloc:
		if copied := wholeCopy(v); copied != nil {
			return follow(copied)
		}
		values, ok := e.w.stored(v, fields)
		if ok {
			return e.agree(values, b.frame, nil)
		}
	case *ssa.Global:
		values, ok := e.w.stored(v, fields)
		if ok {
			return e.agree(values, nil, nil)
		}
	case *ssa.Call:
		if e.formatStrings && len(fields) == 0 {
			f, args := callTarget(v.Common())
			switch {
			case packagePath(f) == "fmt" && f.Name() == "Sprintf":
				return e.formatString(args, b.frame)
			case packagePath(f) == "strconv" && f.Name() == "Itoa":
				return formatInt(binding{args[0], b.frame})
			}
		}
		if f, args := callTarget(v.Common()); packagePath(f) == "strings" && f.Name() == "Join" && len(fields) == 0 {
			separator, ok := follow(args[1])
			if !ok {
				return "", false
			}
			var parts []string
			for _, item := range e.stringSlice(binding{args[0], b.frame}) {
				value, ok := e.text(item, nil)
				if !ok {
					return "", false
				}
				parts = append(parts, value)
			}
			if len(parts) > 0 {
				return strings.Join(parts, separator), true
			}
			return "", false
		}
		return e.returnText(v.Common(), 0, b.frame, fields)
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return e.returnText(call.Common(), v.Index, b.frame, fields)
		}
	}
	return "", false
}

func (w *world) stored(addr ssa.Value, fields []int) ([]ssa.Value, bool) {
	if _, ok := addr.(*ssa.Global); ok && addr.Referrers() == nil {
		if len(fields) > 0 {
			return nil, false
		}
		var vals []ssa.Value
		for _, s := range w.globals[addr] {
			vals = append(vals, s.Val)
		}
		return vals, len(vals) == 1 && w.globals[addr][0].Parent().Name() == "init"
	}
	if addr.Referrers() == nil {
		return nil, false
	}
	var vals []ssa.Value
	for _, ins := range *addr.Referrers() {
		switch x := ins.(type) {
		case *ssa.Store:
			if x.Addr != addr {
				return nil, false
			}
			if len(fields) == 0 {
				vals = append(vals, x.Val)
			} else {
				return nil, false
			}
		case *ssa.FieldAddr:
			if len(fields) > 0 && x.Field == fields[0] {
				resolved, ok := w.stored(x, fields[1:])
				if !ok {
					return nil, false
				}
				vals = append(vals, resolved...)
			}
		case *ssa.UnOp, *ssa.DebugRef, *ssa.Return:
		case ssa.CallInstruction:
			f, _ := callTarget(x.Common())
			if packagePath(f) != natsPkg && packagePath(f) != jetstreamPkg {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return vals, len(vals) == 1
}

func (e *evaluator) agree(values []ssa.Value, f *frame, fields []int) (string, bool) {
	if len(values) == 0 {
		return "", false
	}
	first, ok := e.text(binding{values[0], f}, fields)
	if !ok {
		return "", false
	}
	for _, v := range values[1:] {
		if next, ok := e.text(binding{v, f}, fields); !ok || next != first {
			return "", false
		}
	}
	return first, true
}

func (e *evaluator) returnText(c *ssa.CallCommon, index int, outer *frame, fields []int) (string, bool) {
	fn, local := e.callFrame(c, outer)
	if fn == nil {
		return "", false
	}
	if result := e.fixedReturn(fn, local, index); result != nil {
		return e.text(binding{result, local}, fields)
	}
	local.predecessor = nil
	var values []ssa.Value
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			values = append(values, ret.Results[index])
		}
	}
	return e.agree(values, local, fields)
}
