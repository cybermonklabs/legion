package main

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

const callerLimit = 20

type caller struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Col    int    `json:"col"`
	Symbol string `json:"symbol"`
}

type callerFields struct {
	Callers     []caller `json:"callers"`
	CallersMore int      `json:"callersMore,omitempty"`
}

func (w *world) functionSite(pos token.Pos, symbol string, fn *ssa.Function) (end, bool) {
	site, ok := w.site(pos, symbol)
	if ok {
		w.endFunctions[site] = functionKey(fn)
	}
	return site, ok
}

func functionOrigin(fn *ssa.Function) *ssa.Function {
	if origin := fn.Origin(); origin != nil {
		return origin
	}
	return fn
}

func functionKey(fn *ssa.Function) string {
	fn = functionOrigin(fn)
	if decl, ok := fn.Object().(*types.Func); ok {
		return decl.FullName()
	}
	return fn.String()
}

func addCallers(rows []row, worlds ...*world) {
	owners := map[end]string{}
	locations := map[string][]caller{}
	for _, w := range worlds {
		for end, key := range w.endFunctions {
			owners[end] = key
			locations[key] = nil
		}
	}
	for _, w := range worlds {
		for fn, node := range w.graph.Nodes {
			if fn == nil {
				continue
			}
			key := functionKey(fn)
			if _, ok := locations[key]; !ok {
				continue
			}
			for _, edge := range node.In {
				if c, ok := w.directCaller(fn, edge); ok {
					locations[key] = append(locations[key], c)
				}
			}
		}
	}
	metadata := map[string]*callerFields{}
	for key, sites := range locations {
		slices.SortFunc(sites, func(a, b caller) int {
			return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Col, b.Col), cmp.Compare(a.Symbol, b.Symbol))
		})
		sites = slices.Compact(sites)
		if len(sites) == 0 {
			continue
		}
		count := min(len(sites), callerLimit)
		metadata[key] = &callerFields{Callers: sites[:count], CallersMore: len(sites) - count}
	}
	empty := &callerFields{Callers: []caller{}}
	attach := func(ends []end) {
		for i := range ends {
			end := &ends[i]
			if end.callerFields != nil {
				continue
			}
			key := *end
			key.MadeAt = nil
			end.callerFields = metadata[owners[key]]
			if end.callerFields == nil {
				end.callerFields = empty
			}
		}
	}
	for _, r := range rows {
		attach(r.From)
		if ends, ok := r.To.([]end); ok {
			attach(ends)
		}
	}
}

func (w *world) directCaller(callee *ssa.Function, edge *callgraph.Edge) (caller, bool) {
	pos := edge.Site.Common().Pos()
	call, ok := w.nodes[pos].(*ast.CallExpr)
	if !ok {
		return caller{}, false
	}
	file := w.files[w.fset.File(pos)]
	if file.info == nil {
		return caller{}, false
	}
	if callee.Object() != nil || callee.Parent() == nil {
		if !namedCall(file.info, call.Fun) {
			return caller{}, false
		}
	}
	at := w.fset.PositionFor(call.Pos(), false)
	return caller{File: file.name, Line: at.Line, Col: at.Column, Symbol: functionOrigin(edge.Caller.Func).String()}, true
}

func namedCall(info *types.Info, expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		_, ok := info.Uses[expr].(*types.Func)
		return ok
	case *ast.SelectorExpr:
		_, ok := info.Uses[expr.Sel].(*types.Func)
		return ok
	case *ast.IndexExpr:
		return namedCall(info, expr.X)
	case *ast.IndexListExpr:
		return namedCall(info, expr.X)
	default:
		return false
	}
}
