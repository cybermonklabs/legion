package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (e *urlEval) httpLocalURL(alloc *ssa.Alloc, f *uframe, depth int) ([]urlPart, bool) {
	pointer, ok := alloc.Type().(*types.Pointer)
	if !ok || types.TypeString(pointer.Elem(), nil) != "net/url.URL" {
		return nil, false
	}
	st, ok := pointer.Elem().Underlying().(*types.Struct)
	if !ok {
		return nil, false
	}
	var source, path ssa.Value
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			load, ok := r.Val.(*ssa.UnOp)
			if r.Addr != alloc || source != nil || !ok || load.Op != token.MUL {
				return nil, false
			}
			source = load.X
		case *ssa.FieldAddr:
			for _, use := range *r.Referrers() {
				store, ok := use.(*ssa.Store)
				if !ok || store.Addr != r {
					continue
				}
				switch st.Field(r.Field).Name() {
				case "Path":
					if path != nil {
						return nil, false
					}
					path = store.Val
				case "RawQuery", "ForceQuery", "Fragment", "RawFragment":
				default:
					return nil, false
				}
			}
		case *ssa.Call, *ssa.UnOp, *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	if source == nil {
		return nil, false
	}
	base := e.urlValue(source, f, depth+1)
	if path == nil {
		return base, true
	}
	origin, ok := httpURLOrigin(base)
	if !ok {
		return nil, false
	}
	return append(origin, e.parts(path, f, depth+1)...), true
}

func httpURLOrigin(parts []urlPart) ([]urlPart, bool) {
	switch {
	case len(parts) == 1 && parts[0].hole:
		return parts, true
	case len(parts) == 1 && hasScheme(parts[0].text):
		scheme, after, _ := strings.Cut(parts[0].text, "://")
		host, _, _ := strings.Cut(after, "/")
		return []urlPart{textPart(scheme + "://" + host)}, true
	}
	return nil, false
}

func (e *urlEval) httpGuardedRequestPath(v ssa.Value) (string, bool) {
	p, ok := httpRequestPathOf(v).(*ssa.Parameter)
	if !ok {
		return "", false
	}
	fn := p.Parent()
	index := slicesIndex(paramValues(fn), p)
	node := e.w.graph.Nodes[fn]
	if index < 0 || node == nil || len(node.In) == 0 {
		return "", false
	}
	path := ""
	for _, edge := range node.In {
		c := edge.Site.Common()
		if c.StaticCallee() != fn || index >= len(c.Args) {
			return "", false
		}
		checked, ok := httpCheckedPath(edge.Site, c.Args[index])
		if !ok || (path != "" && checked != path) {
			return "", false
		}
		path = checked
	}
	e.facts = append(e.facts, "the incoming request's path, which every call of "+fn.String()+" follows a check that it is "+strconv.Quote(path))
	return path, true
}

func paramValues(fn *ssa.Function) []ssa.Value {
	out := make([]ssa.Value, len(fn.Params))
	for i, p := range fn.Params {
		out[i] = p
	}
	return out
}

func httpRequestPathOf(v ssa.Value) ssa.Value {
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil
	}
	pathAddr, ok := load.X.(*ssa.FieldAddr)
	if !ok || httpFieldName(pathAddr) != "net/url.URL.Path" {
		return nil
	}
	urlLoad, ok := pathAddr.X.(*ssa.UnOp)
	if !ok || urlLoad.Op != token.MUL {
		return nil
	}
	urlAddr, ok := urlLoad.X.(*ssa.FieldAddr)
	if !ok || httpFieldName(urlAddr) != "net/http.Request.URL" {
		return nil
	}
	return urlAddr.X
}

func httpFieldName(fa *ssa.FieldAddr) string {
	pointer, ok := fa.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return ""
	}
	st, ok := pointer.Elem().Underlying().(*types.Struct)
	if !ok || fa.Field >= st.NumFields() {
		return ""
	}
	return types.TypeString(pointer.Elem(), nil) + "." + st.Field(fa.Field).Name()
}

func httpCheckedPath(site ssa.CallInstruction, r ssa.Value) (string, bool) {
	for b := site.Block(); b != nil; b = b.Idom() {
		if len(b.Preds) != 1 {
			continue
		}
		pred := b.Preds[0]
		branch, ok := pred.Instrs[len(pred.Instrs)-1].(*ssa.If)
		if !ok || pred.Succs[0] != b {
			continue
		}
		cond, ok := branch.Cond.(*ssa.BinOp)
		if !ok || cond.Op != token.EQL {
			continue
		}
		for _, sides := range [][2]ssa.Value{{cond.X, cond.Y}, {cond.Y, cond.X}} {
			k, isConst := sides[1].(*ssa.Const)
			if isConst && k.Value != nil && k.Value.Kind() == constant.String && httpRequestPathOf(sides[0]) == r {
				return constant.StringVal(k.Value), true
			}
		}
	}
	return "", false
}
