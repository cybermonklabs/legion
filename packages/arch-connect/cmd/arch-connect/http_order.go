package main

import (
	"cmp"
	"slices"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

func httpFunctionsInOrder(prog *ssa.Program) []*ssa.Function {
	type keyed struct {
		fn           *ssa.Function
		file, name   string
		line, column int
	}
	var all []keyed
	for fn := range ssautil.AllFunctions(prog) {
		p := prog.Fset.Position(fn.Pos())
		all = append(all, keyed{fn, p.Filename, fn.String() + "\x00" + fn.Synthetic, p.Line, p.Column})
	}
	slices.SortFunc(all, func(a, b keyed) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.column, b.column), cmp.Compare(a.name, b.name))
	})
	out := make([]*ssa.Function, len(all))
	for i, k := range all {
		out[i] = k.fn
	}
	return out
}
