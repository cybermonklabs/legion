package main

import (
	"fmt"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func (e *urlEval) httpValueField(bv ssa.Value, f *uframe, field int, pointer bool, depth int) ([]urlPart, bool) {
	switch x := bv.(type) {
	case *ssa.Parameter:
		if pointer || !httpEncloses(x.Parent(), e.root) {
			return nil, false
		}
		st, ok := x.Type().Underlying().(*types.Struct)
		if !ok || field >= st.NumFields() {
			return nil, false
		}
		index := slices.Index(x.Parent().Params, x)
		if x.Parent() != e.root {
			if httpCalledWithin(e.root, x.Parent()) {
				e.httpClimb = x.Parent()
			} else {
				index = -1
			}
		}
		return []urlPart{{hole: true, param: -1, structParam: true, structIndex: index,
			what: "field " + st.Field(field).Name() + " of parameter " + x.Name() + " of " + x.Parent().String()}}, true
	case *ssa.Call:
		return e.httpReturnedField(x.Common(), 0, field, pointer, f, depth)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return e.httpReturnedField(call.Common(), x.Index, field, pointer, f, depth)
		}
	}
	return nil, false
}

func (e *urlEval) httpReturnedField(c *ssa.CallCommon, index, field int, pointer bool, f *uframe, depth int) ([]urlPart, bool) {
	fn := c.StaticCallee()
	if fn == nil || len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args) || len(fn.FreeVars) != 0 {
		return nil, false
	}
	if _, local := e.w.files[e.w.fset.File(fn.Pos())]; !local {
		return nil, false
	}
	frame := &uframe{params: map[ssa.Value]ubind{}}
	for i, p := range fn.Params {
		frame.params[p] = ubind{c.Args[i], f}
	}
	var alternatives [][]urlPart
	for _, block := range fn.Blocks {
		ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !ok || index >= len(ret.Results) || httpFailingReturn(fn, ret) {
			continue
		}
		parts, ok := e.httpFieldOf(ret.Results[index], field, pointer, frame, depth+1)
		if !ok {
			return nil, false
		}
		alternatives = append(alternatives, parts)
	}
	if len(alternatives) == 0 {
		return nil, false
	}
	return oneOf(alternatives, fn.String()+" returns structs whose field differs", fmt.Sprintf("%p/%p/%d", c, f, field)), true
}

func httpFailingReturn(fn *ssa.Function, ret *ssa.Return) bool {
	results := fn.Signature.Results()
	if results.Len() < 2 || types.TypeString(results.At(results.Len()-1).Type(), nil) != "error" {
		return false
	}
	return !isNilConst(ret.Results[len(ret.Results)-1])
}

func httpFieldParams(parts []urlPart) []int {
	var out []int
	for _, p := range parts {
		if p.hole && p.structParam && p.structIndex >= 0 {
			out = append(out, p.structIndex)
		}
	}
	return out
}

func httpCopiedFrom(a *ssa.Alloc, field int) ssa.Value {
	var whole ssa.Value
	for _, ref := range *a.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != a || whole != nil {
				return nil
			}
			whole = r.Val
		case *ssa.FieldAddr:
			if r.Field == field && !onlyLoaded(r) {
				return nil
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			return nil
		}
	}
	return whole
}
