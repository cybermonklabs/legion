package main

import (
	"go/ast"
	"go/types"
	"sort"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

type httpFlag struct {
	name, value string
	known       bool
}

var httpFlagCache sync.Map

func (w *world) httpFlagsOf(key fieldKey) []httpFlag {
	if cached, ok := httpFlagCache.Load(w); ok {
		return cached.(map[fieldKey][]httpFlag)[key]
	}
	index := map[fieldKey][]httpFlag{}
	for _, c := range w.calls {
		f, args := callTarget(c.Common())
		if f == nil || packagePath(f) != "flag" || f.Name() != "StringVar" || len(args) != 4 {
			continue
		}
		if r := receiver(f); r != "" && r != "FlagSet" {
			continue
		}
		fa, ok := peel(args[0]).(*ssa.FieldAddr)
		if !ok {
			continue
		}
		k := fieldKey{types.TypeString(fa.X.Type(), nil), fa.Field}
		name, _ := w.text(args[1])
		value, known := w.text(args[2])
		index[k] = append(index[k], httpFlag{name, value, known})
	}
	for k := range index {
		sort.Slice(index[k], func(a, b int) bool { return index[k][a].name < index[k][b].name })
	}
	httpFlagCache.Store(w, index)
	return index[key]
}

func httpFlagPart(fl httpFlag, what string) urlPart {
	what += ", set by the flag -" + fl.name
	if !fl.known {
		return holePart(what)
	}
	p := holePart(what + " (by default " + fl.value + ")")
	if hasScheme(fl.value) {
		p.fallback = fl.value
		p.httpOverride = "the flag -" + fl.name
	}
	return p
}

func (e *urlEval) httpCmpOr(c *ssa.CallCommon, f *uframe, depth int) ([]urlPart, bool) {
	fn := c.StaticCallee()
	if fn == nil || len(c.Args) != 1 {
		return nil, false
	}
	obj, _ := fn.Object().(*types.Func)
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "cmp" || obj.Name() != "Or" {
		return nil, false
	}
	items := e.w.sliceItems(c.Args[0])
	if len(items) < 2 {
		return nil, false
	}
	last, ok := partsText(e.parts(items[len(items)-1], f, depth+1))
	if !ok || !hasScheme(last) {
		return nil, false
	}
	if n, ok := e.w.nodes[c.Pos()].(*ast.CallExpr); ok {
		for _, arg := range n.Args {
			e.noteConstants(arg)
		}
	}
	var whats, overrides []string
	always := true
	for _, item := range items[:len(items)-1] {
		what := holeText(e.parts(item, f, depth+1))
		whats = append(whats, what)
		unset, name := e.w.httpUnset(item, f, depth+1)
		always = always && unset
		if name == "" {
			name = what
		}
		overrides = append(overrides, name)
	}
	p := holePart(strings.Join(whats, ", or ") + " (by default " + last + ")")
	p.fallback = last
	p.httpAlways, p.httpOverride = always, strings.Join(overrides, ", or ")
	return []urlPart{p}, true
}
