package main

import (
	"go/constant"
	"go/token"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsSliceAlternatives(v ssa.Value) []ssa.Value {
	var items []ssa.Value
	seenValues := map[ssa.Value]bool{}
	budget := 160
	var visit func(ssa.Value)
	returns := func(call *ssa.Call, index int) {
		c := call.Common()
		if fn, ok := c.Value.(*ssa.Builtin); ok && fn.Name() == "append" {
			for _, arg := range c.Args {
				visit(arg)
			}
			return
		}
		fn := c.StaticCallee()
		if fn == nil {
			return
		}
		for _, block := range fn.Blocks {
			if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
				visit(ret.Results[index])
			}
		}
	}
	visit = func(v ssa.Value) {
		v = peel(v)
		if v == nil || seenValues[v] || budget == 0 {
			return
		}
		seenValues[v] = true
		budget--
		switch value := v.(type) {
		case *ssa.Phi:
			for _, edge := range value.Edges {
				visit(edge)
			}
		case *ssa.Slice:
			for _, item := range natsLiteralSlice(value) {
				if !slices.Contains(items, item) {
					items = append(items, item)
				}
			}
		case *ssa.UnOp:
			if value.Op == token.MUL {
				visit(value.X)
			}
		case *ssa.Global:
			if values, ok := w.stored(value, nil); ok {
				visit(values[0])
			}
		case *ssa.Call:
			returns(value, 0)
		case *ssa.Extract:
			if call, ok := value.Tuple.(*ssa.Call); ok {
				returns(call, value.Index)
			}
		}
	}
	visit(v)
	return items
}

func natsLiteralSlice(slice *ssa.Slice) []ssa.Value {
	alloc, ok := slice.X.(*ssa.Alloc)
	if !ok || (alloc.Comment != "varargs" && alloc.Comment != "slicelit") ||
		slice.Low != nil || slice.High != nil || slice.Max != nil {
		return nil
	}
	type literalElement struct {
		index int64
		value ssa.Value
	}
	var elements []literalElement
	for _, ref := range *alloc.Referrers() {
		if ref == slice {
			continue
		}
		addr, ok := ref.(*ssa.IndexAddr)
		if !ok || len(*addr.Referrers()) != 1 {
			return nil
		}
		index, ok := addr.Index.(*ssa.Const)
		if !ok || index.Value == nil {
			return nil
		}
		i, ok := constant.Int64Val(index.Value)
		store, stored := (*addr.Referrers())[0].(*ssa.Store)
		if !ok || !stored || store.Addr != addr {
			return nil
		}
		elements = append(elements, literalElement{i, store.Val})
	}
	slices.SortFunc(elements, func(a, b literalElement) int {
		if a.index < b.index {
			return -1
		}
		if a.index > b.index {
			return 1
		}
		return 0
	})
	items := make([]ssa.Value, 0, len(elements))
	for _, elem := range elements {
		items = append(items, elem.value)
	}
	return items
}
