package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (e *urlEval) httpEnclosingParam(x *ssa.Parameter, depth int) ([]urlPart, bool) {
	outer := x.Parent()
	if outer == e.root || !httpEncloses(outer, e.root) {
		return nil, false
	}
	index := slices.Index(outer.Params, x)
	what := "parameter " + x.Name() + " of " + outer.String()
	if httpCalledWithin(e.root, outer) {
		if e.httpClimb != nil && e.httpClimb != outer {
			return nil, false
		}
		e.httpClimb = outer
		return []urlPart{{hole: true, param: index, what: what}}, true
	}
	node := e.w.graph.Nodes[outer]
	if node == nil || len(node.In) == 0 || len(node.In) > maxChoices {
		return nil, false
	}
	var alternatives [][]urlPart
	var madeAt [][]ssa.CallInstruction
	var said []string
	seen := map[ssa.CallInstruction]bool{}
	for _, edge := range node.In {
		if seen[edge.Site] {
			continue
		}
		seen[edge.Site] = true
		args := edge.Site.Common().Args
		if index < 0 || index >= len(args) {
			return nil, false
		}
		value := detached(e.parts(args[index], nil, depth+1))
		alternatives = append(alternatives, value)
		madeAt = append(madeAt, []ssa.CallInstruction{edge.Site})
		text := holeText(value)
		if s, ok := partsText(value); ok {
			text = strconv.Quote(s)
		}
		said = append(said, text+" at "+positionOf(e.w, edge.Site))
	}
	fact := what + ", which its callers pass as " + strings.Join(said, " and ")
	if !slices.Contains(e.facts, fact) {
		e.facts = append(e.facts, fact)
	}
	same := !slices.ContainsFunc(alternatives[1:], func(p []urlPart) bool { return !sameParts(p, alternatives[0]) })
	if same {
		return alternatives[0], true
	}
	part := choicePart(fmt.Sprintf("%p", outer), what+" takes the value each caller passes", alternatives)
	part.httpMadeAt = madeAt
	return []urlPart{part}, true
}

func (w *world) httpCallersOf(fn *ssa.Function) []ssa.CallInstruction {
	var out []ssa.CallInstruction
	if node := w.graph.Nodes[fn]; node != nil {
		for _, edge := range node.In {
			out = append(out, edge.Site)
		}
	}
	return append(out, w.httpValueCalls(fn)...)
}

func httpOnlyReadInside(mc *ssa.MakeClosure, fv *ssa.FreeVar) bool {
	inner, ok := mc.Fn.(*ssa.Function)
	if !ok {
		return false
	}
	for i, b := range mc.Bindings {
		if b == ssa.Value(fv) && (i >= len(inner.FreeVars) || !onlyRead(inner.FreeVars[i])) {
			return false
		}
	}
	return true
}

func (w *world) httpValueCalls(fn *ssa.Function) []ssa.CallInstruction {
	outer := fn.Parent()
	if outer == nil {
		return nil
	}
	var out []ssa.CallInstruction
	seen := map[ssa.Value]bool{}
	var queue []ssa.Value
	push := func(v ssa.Value) {
		if v != nil && !seen[v] && len(seen) < 256 {
			seen[v] = true
			queue = append(queue, v)
		}
	}
	var use func(ins ssa.Instruction, v ssa.Value)
	use = func(ins ssa.Instruction, v ssa.Value) {
		switch u := ins.(type) {
		case ssa.CallInstruction:
			common := u.Common()
			if common.IsInvoke() {
				return
			}
			if common.Value == v && common.StaticCallee() == nil && !slices.Contains(out, u) {
				out = append(out, u)
			}
			callee := common.StaticCallee()
			if callee == nil || len(callee.Blocks) == 0 {
				return
			}
			for i, a := range common.Args {
				if a == v && i < len(callee.Params) {
					push(callee.Params[i])
				}
			}
		case *ssa.Return:
			for i, r := range u.Results {
				if r == v {
					w.httpResultsOf(u.Parent(), i, push)
				}
			}
		case *ssa.Phi:
			push(u)
		case *ssa.ChangeType:
			push(u)
		case *ssa.Store:
			if alloc, ok := u.Addr.(*ssa.Alloc); ok && u.Val == v && storedOnce(alloc) == v {
				_, factory := v.(*ssa.Parameter)
				httpCellLoads(alloc, !factory, push)
			}
		}
	}
	for _, b := range outer.Blocks {
		for _, ins := range b.Instrs {
			if mc, ok := ins.(*ssa.MakeClosure); ok && mc.Fn == fn {
				push(mc)
			}
			if len(fn.FreeVars) > 0 {
				continue
			}
			for _, op := range ins.Operands(nil) {
				if op != nil && *op == ssa.Value(fn) {
					use(ins, fn)
					break
				}
			}
		}
	}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		refs := v.Referrers()
		if refs == nil {
			continue
		}
		for _, ins := range *refs {
			use(ins, v)
		}
	}
	return out
}

func (w *world) httpResultsOf(fn *ssa.Function, index int, push func(ssa.Value)) {
	node := w.graph.Nodes[fn]
	if node == nil {
		return
	}
	for _, edge := range node.In {
		call, ok := edge.Site.(*ssa.Call)
		if !ok {
			continue
		}
		if fn.Signature.Results().Len() == 1 {
			push(call)
			continue
		}
		refs := call.Referrers()
		if refs == nil {
			continue
		}
		for _, ref := range *refs {
			if x, ok := ref.(*ssa.Extract); ok && x.Index == index {
				push(x)
			}
		}
	}
}

func httpCellLoads(alloc *ssa.Alloc, closures bool, push func(ssa.Value)) {
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.UnOp:
			if r.Op == token.MUL {
				push(r)
			}
		case *ssa.MakeClosure:
			if !closures {
				continue
			}
			closure, ok := r.Fn.(*ssa.Function)
			if !ok {
				continue
			}
			for i, b := range r.Bindings {
				if b != alloc || i >= len(closure.FreeVars) {
					continue
				}
				for _, load := range *closure.FreeVars[i].Referrers() {
					if u, ok := load.(*ssa.UnOp); ok && u.Op == token.MUL {
						push(u)
					}
				}
			}
		}
	}
}

func httpValueCallNotes(w *world, leaf *ssa.Function, sites []ssa.CallInstruction) []string {
	var notes []string
	for i, site := range sites {
		if site.Common().StaticCallee() != nil {
			continue
		}
		callee := leaf
		if i > 0 {
			callee = sites[i-1].Parent()
		}
		note := positionOf(w, site) + " calls " + callee.String() + " through a function value"
		if callee.Parent() != nil {
			note += " that " + callee.Parent().String() + " makes"
		}
		notes = append(notes, note)
	}
	return notes
}

func (e *urlEval) httpFieldFilled(v ssa.Value, stores []*ssa.Store, flags []httpFlag, alternatives [][]urlPart) (string, bool) {
	if len(flags) > 0 || len(stores) == 0 {
		return "", false
	}
	var said []string
	filledAny := false
	for i, s := range stores {
		if slices.ContainsFunc(alternatives[i], func(p urlPart) bool { return !p.hole }) {
			return "", false
		}
		from := holeText(alternatives[i])
		if filled := httpFilledField(e.w, s.Val); filled != "" {
			from, filledAny = filled, true
		}
		said = append(said, httpPosition(e.w, s.Pos(), s.Parent())+" sets it from "+from)
	}
	if !filledAny {
		return "", false
	}
	slices.Sort(said)
	return e.describe(v) + ", which " + strings.Join(slices.Compact(said), "; "), true
}

func httpFilledField(w *world, v ssa.Value) string {
	v = peel(v)
	if c, ok := v.(*ssa.Convert); ok {
		v = peel(c.X)
	}
	load, ok := v.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return ""
	}
	addr, ok := load.X.(*ssa.FieldAddr)
	if !ok {
		return ""
	}
	alloc, ok := addr.X.(*ssa.Alloc)
	if !ok {
		return ""
	}
	ptr, ok := alloc.Type().Underlying().(*types.Pointer)
	if !ok {
		return ""
	}
	st, ok := ptr.Elem().Underlying().(*types.Struct)
	if !ok || addr.Field >= st.NumFields() {
		return ""
	}
	var fillers []string
	for _, ref := range *alloc.Referrers() {
		passed := []ssa.Instruction{ref}
		if mi, ok := ref.(*ssa.MakeInterface); ok {
			passed = *mi.Referrers()
		}
		for _, p := range passed {
			call, ok := p.(ssa.CallInstruction)
			if !ok {
				continue
			}
			name := "a dynamic call"
			if f, _ := callTarget(call.Common()); f != nil {
				name = f.FullName()
			}
			fillers = append(fillers, name+" fills at "+positionOf(w, call))
		}
	}
	if len(fillers) == 0 {
		return ""
	}
	return "field " + st.Field(addr.Field).Name() + " of local " + alloc.Comment + ", which " + strings.Join(fillers, " and ")
}

func httpPosition(w *world, p token.Pos, fn *ssa.Function) string {
	if !p.IsValid() && fn != nil {
		p = fn.Pos()
	}
	pos := w.fset.PositionFor(p, false)
	if f, ok := w.files[w.fset.File(p)]; ok {
		return fmt.Sprintf("%s:%d", f.name, pos.Line)
	}
	return fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
}
