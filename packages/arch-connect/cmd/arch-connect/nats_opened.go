package main

import (
	"go/token"
	"sync"

	"golang.org/x/tools/go/ssa"
)

type natsOpener struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Col    int    `json:"col"`
	Symbol string `json:"symbol"`
}

var natsFunctionsAt sync.Map

type natsPosKey struct {
	w   *world
	pos token.Pos
}

func (w *world) natsFunctionAt(pos token.Pos) *ssa.Function {
	if !pos.IsValid() {
		return nil
	}
	if fn, ok := natsFunctionsAt.Load(natsPosKey{w, pos}); ok {
		return fn.(*ssa.Function)
	}
	var best *ssa.Function
	for _, fn := range w.natsIndex().natsBodies {
		syntax := fn.Syntax()
		if syntax.Pos() > pos || pos >= syntax.End() {
			continue
		}
		if best == nil || syntax.Pos() >= best.Syntax().Pos() && syntax.End() <= best.Syntax().End() {
			best = fn
		}
	}
	natsFunctionsAt.Store(natsPosKey{w, pos}, best)
	return best
}

func natsSharedBus(fn *ssa.Function) bool {
	return fn.Pkg != nil && fn.Pkg.Pkg.Path() == busPkg
}

func (t *natsTracer) natsOpenedSite(h natsHandle, n natsName) token.Pos {
	i := natsConfigArg(h.args)
	if i < 0 {
		i = natsStringArg(h.args, 0)
	}
	outermost := token.NoPos
	if i >= 0 {
		b := binding{h.args[i], h.frame}
		for b.frame != nil {
			next, ok := b.frame.params[b.value]
			if !ok {
				break
			}
			if site := b.frame.natsSite; site.IsValid() {
				if fn := t.w.natsFunctionAt(site); fn != nil && !natsSharedBus(fn) {
					outermost = site
				}
			}
			b = next
		}
	}
	if outermost.IsValid() {
		return outermost
	}
	if fn := t.w.natsFunctionAt(n.pos); fn != nil && !natsSharedBus(fn) {
		return n.pos
	}
	return token.NoPos
}

func (w *world) natsOpenerAt(pos token.Pos) *natsOpener {
	fn := w.natsFunctionAt(pos)
	if fn == nil {
		return nil
	}
	f, ok := w.files[w.fset.File(pos)]
	if !ok {
		return nil
	}
	at := w.fset.PositionFor(pos, false)
	return &natsOpener{File: f.name, Line: at.Line, Col: at.Column, Symbol: fn.String()}
}
