package main

import (
	"cmp"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func (w *world) httpMadeAtOf(calls []ssa.CallInstruction) *[]httpMadeAt {
	var out []httpMadeAt
	for _, c := range calls {
		at, ok := w.site(c.Pos(), c.Parent().String())
		if !ok {
			return nil
		}
		out = append(out, httpMadeAt{File: at.File, Line: at.Line, Symbol: at.Symbol})
	}
	return httpSortedMadeAt(out)
}

func httpSortedMadeAt(calls []httpMadeAt) *[]httpMadeAt {
	if len(calls) == 0 {
		return nil
	}
	calls = slices.Clone(calls)
	slices.SortFunc(calls, func(a, b httpMadeAt) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Symbol, b.Symbol))
	})
	calls = slices.Compact(calls)
	return &calls
}

func httpJoinMadeAt(a, b *[]httpMadeAt) *[]httpMadeAt {
	if a == nil || b == nil {
		return nil
	}
	return httpSortedMadeAt(slices.Concat(*a, *b))
}
