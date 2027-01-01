package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"sync"

	"golang.org/x/tools/go/ssa"
)

const maxChoices = 8

func choicePart(origin, what string, choices [][]urlPart) urlPart {
	return urlPart{hole: true, param: -1, what: what, origin: origin, choices: choices}
}

func expand(parts []urlPart) ([][]urlPart, bool) {
	out, _, ok := httpExpandMade(parts)
	return out, ok
}

func httpExpandMade(parts []urlPart) ([][]urlPart, [][]ssa.CallInstruction, bool) {
	var out [][]urlPart
	var made [][]ssa.CallInstruction
	var walk func(rest, acc []urlPart, calls []ssa.CallInstruction, chosen map[string]int) bool
	walk = func(rest, acc []urlPart, calls []ssa.CallInstruction, chosen map[string]int) bool {
		for len(rest) > 0 && rest[0].choices == nil {
			acc = append(acc, rest[0])
			rest = rest[1:]
		}
		if len(rest) == 0 {
			out = append(out, slices.Clone(acc))
			made = append(made, slices.Clone(calls))
			return len(out) <= maxChoices
		}
		p := rest[0]
		pick := func(i int) bool {
			next := maps.Clone(chosen)
			next[p.origin] = i
			taken := slices.Clip(calls)
			if i < len(p.httpMadeAt) {
				taken = append(taken, p.httpMadeAt[i]...)
			}
			return walk(append(slices.Clone(p.choices[i]), rest[1:]...), slices.Clone(acc), taken, next)
		}
		if i, ok := chosen[p.origin]; ok && i < len(p.choices) {
			return pick(i)
		}
		for i := range p.choices {
			if !pick(i) {
				return false
			}
		}
		return true
	}
	ok := walk(parts, nil, nil, map[string]int{})
	return out, made, ok
}

func bind(v ssa.Value, f *uframe) (ssa.Value, *uframe) {
	for f != nil {
		b, ok := f.params[v]
		if !ok {
			break
		}
		v, f = b.value, b.frame
	}
	return peel(v), f
}

var globalStoreCache sync.Map

func (w *world) globalStores() map[ssa.Value][]*ssa.Store {
	if cached, ok := globalStoreCache.Load(w); ok {
		return cached.(map[ssa.Value][]*ssa.Store)
	}
	index := map[ssa.Value][]*ssa.Store{}
	for _, fn := range w.httpOrderedFunctions() {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if store, ok := ins.(*ssa.Store); ok {
					if g, ok := store.Addr.(*ssa.Global); ok {
						index[g] = append(index[g], store)
					}
				}
			}
		}
	}
	globalStoreCache.Store(w, index)
	return index
}

func (w *world) elementFields(array ssa.Value, k int64) (map[int]ssa.Value, bool) {
	if g, ok := array.(*ssa.Global); ok {
		stores := w.globalStores()[g]
		if len(stores) != 1 {
			return nil, false
		}
		load, ok := stores[0].Val.(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			return nil, false
		}
		array = load.X
	}
	a, ok := array.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	fields := map[int]ssa.Value{}
	note := func(field int, v ssa.Value) {
		if _, seen := fields[field]; seen {
			fields[field] = nil
		} else {
			fields[field] = v
		}
	}
	for _, ref := range *a.Referrers() {
		ia, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		if n, isConst := intConst(ia.Index); !isConst || n != k {
			continue
		}
		for _, use := range *ia.Referrers() {
			switch u := use.(type) {
			case *ssa.Store:
				if u.Addr != ia {
					return nil, false
				}
				load, ok := u.Val.(*ssa.UnOp)
				if !ok || load.Op != token.MUL {
					return nil, false
				}
				element, ok := load.X.(*ssa.Alloc)
				if !ok {
					return nil, false
				}
				for _, r := range *element.Referrers() {
					fa, ok := r.(*ssa.FieldAddr)
					if !ok {
						continue
					}
					for _, s := range *fa.Referrers() {
						if st, ok := s.(*ssa.Store); ok && st.Addr == fa {
							note(fa.Field, st.Val)
						}
					}
				}
			case *ssa.FieldAddr:
				for _, s := range *u.Referrers() {
					if st, ok := s.(*ssa.Store); ok && st.Addr == u {
						note(u.Field, st.Val)
					}
				}
			}
		}
	}
	return fields, true
}

func (e *urlEval) table(v ssa.Value, f *uframe) (array ssa.Value, lo, hi int64, param *ssa.Parameter, ok bool) {
	v, f = bind(v, f)
	switch x := v.(type) {
	case *ssa.Slice:
		array, lo, hi, param, ok = e.table(x.X, f)
		if !ok || param != nil {
			return array, lo, hi, param, ok
		}
		start := lo
		if x.Low != nil {
			n, isConst := intConst(x.Low)
			if !isConst {
				return nil, 0, 0, nil, false
			}
			lo = start + n
		}
		if x.High != nil {
			n, isConst := intConst(x.High)
			if !isConst {
				return nil, 0, 0, nil, false
			}
			hi = start + n
		}
		return array, lo, hi, nil, true
	case *ssa.Global, *ssa.Alloc:
		if ptr, isPtr := x.Type().Underlying().(*types.Pointer); isPtr {
			if arr, isArray := ptr.Elem().Underlying().(*types.Array); isArray {
				return x, 0, arr.Len(), nil, true
			}
		}
	case *ssa.Parameter:
		if x.Parent() == e.root {
			return nil, 0, 0, x, true
		}
	}
	return nil, 0, 0, nil, false
}

func intConst(v ssa.Value) (int64, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.Int {
		return 0, false
	}
	n, exact := constant.Int64Val(c.Value)
	return n, exact
}

func (e *urlEval) elementField(v ssa.Value, f *uframe, depth int) ([]urlPart, bool) {
	var base ssa.Value
	var field int
	pointer := false
	switch x := v.(type) {
	case *ssa.Field:
		base, field = x.X, x.Field
	case *ssa.UnOp:
		fa, ok := x.X.(*ssa.FieldAddr)
		if !ok || x.Op != token.MUL {
			return nil, false
		}
		base, field, pointer = fa.X, fa.Field, true
	default:
		return nil, false
	}
	return e.httpFieldOf(base, field, pointer, f, depth)
}

func (e *urlEval) httpFieldOf(base ssa.Value, field int, pointer bool, f *uframe, depth int) ([]urlPart, bool) {
	if depth > evalDepth {
		return nil, false
	}
	bv, bf := bind(base, f)
	if a, ok := bv.(*ssa.Alloc); ok && pointer {
		stored := storedOnce(a)
		if stored == nil {
			stored = httpCopiedFrom(a, field)
		}
		if stored != nil {
			bv, bf = bind(stored, bf)
			pointer = false
		}
	}
	if load, ok := bv.(*ssa.UnOp); ok && load.Op == token.MUL && !pointer {
		if v, vf := httpFuncValue(bv, bf); v != bv {
			bv, bf = v, vf
		}
	}
	if p, ok := e.httpValueField(bv, bf, field, pointer, depth); ok {
		return p, true
	}
	if !pointer {
		load, ok := bv.(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			return nil, false
		}
		bv = load.X
	}
	if a, ok := bv.(*ssa.Alloc); ok {
		if value := literalField(a, field); value != nil {
			return e.parts(value, bf, depth+1), true
		}
		return nil, false
	}
	ia, ok := bv.(*ssa.IndexAddr)
	if !ok {
		return nil, false
	}
	ptr, ok := ia.Type().Underlying().(*types.Pointer)
	if !ok {
		return nil, false
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok || field >= st.NumFields() {
		return nil, false
	}
	array, lo, hi, param, ok := e.table(ia.X, bf)
	if !ok {
		return nil, false
	}
	if param != nil {
		return []urlPart{{hole: true, param: slices.Index(e.root.Params, param), what: "an element of parameter " + param.Name() + " of " + e.root.String()}}, true
	}
	var indexes []int64
	if k, isConst := intConst(ia.Index); isConst {
		indexes = []int64{lo + k}
	} else {
		for k := lo; k < hi; k++ {
			indexes = append(indexes, k)
		}
	}
	if len(indexes) == 0 || len(indexes) > maxChoices {
		return nil, false
	}
	var choices [][]urlPart
	for _, k := range indexes {
		element, known := e.w.elementFields(array, k)
		if !known {
			return nil, false
		}
		value, written := element[field]
		switch {
		case !written:
			b, isBasic := st.Field(field).Type().Underlying().(*types.Basic)
			if !isBasic || b.Info()&types.IsString == 0 {
				return nil, false
			}
			choices = append(choices, []urlPart{textPart("")})
		case value == nil:
			return nil, false
		default:
			choices = append(choices, e.parts(value, nil, depth+1))
		}
	}
	if len(choices) == 1 {
		return choices[0], true
	}
	what := fmt.Sprintf("field %s of one of %d elements of %s", st.Field(field).Name(), len(choices), tableName(array))
	return []urlPart{choicePart(fmt.Sprintf("%p/%p", ia, bf), what, choices)}, true
}

func tableName(v ssa.Value) string {
	if g, ok := v.(*ssa.Global); ok {
		return g.Pkg.Pkg.Path() + "." + g.Name()
	}
	return "a local array"
}

func literalField(a *ssa.Alloc, field int) ssa.Value {
	var value ssa.Value
	for _, ref := range *a.Referrers() {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			for _, use := range *r.Referrers() {
				switch u := use.(type) {
				case *ssa.Store:
					if u.Addr != r {
						return nil
					}
					if r.Field == field {
						if value != nil {
							return nil
						}
						value = u.Val
					}
				case *ssa.UnOp, *ssa.DebugRef:
				default:
					return nil
				}
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			return nil
		}
	}
	return value
}
