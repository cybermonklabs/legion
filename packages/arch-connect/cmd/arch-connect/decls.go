package main

import (
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

type declaration struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
}

type declaredDocument struct {
	reachDocument
	Functions map[string]declaration `json:"functions"`
}

func withDeclarations(doc reachDocument, worlds ...*world) declaredDocument {
	want := map[string]bool{}
	for _, r := range doc.Rows {
		for _, e := range r.From {
			want[e.Symbol] = true
		}
		if ends, ok := r.To.([]reachEnd); ok {
			for _, e := range ends {
				want[e.Symbol] = true
			}
		}
	}
	found := map[string]declaration{}
	for _, w := range worlds {
		var program *ssa.Program
		for _, fn := range w.functions {
			program = fn.Prog
			break
		}
		if program == nil {
			continue
		}
		for fn := range ssautil.AllFunctions(program) {
			symbol := fn.String()
			if _, done := found[symbol]; done || !want[symbol] || !fn.Pos().IsValid() {
				continue
			}
			if site, ok := w.site(fn.Pos(), symbol); ok {
				found[symbol] = declaration{File: site.File, Line: site.Line, Col: site.Col}
			}
		}
	}
	return declaredDocument{reachDocument: doc, Functions: found}
}
