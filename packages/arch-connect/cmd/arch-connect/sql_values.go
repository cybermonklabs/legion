package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type sqlPiece struct {
	text string
	hole bool
	what string
}

const maxAlternatives = 16

type templater struct {
	*evaluator
	s      *sqlStores
	budget *int
}

const templateBudget = 4000

func (e templater) templates(b binding, depth int) [][]sqlPiece {
	if text, ok := e.text(b, nil); ok {
		return [][]sqlPiece{{{text: text}}}
	}
	hole := func(what string) [][]sqlPiece { return [][]sqlPiece{{{hole: true, what: what}}} }
	if depth == 0 || b.value == nil {
		return hole("a value deeper than the template follows")
	}
	if e.budget != nil {
		if *e.budget <= 0 {
			return hole(fmt.Sprintf("a statement template larger than %d steps", templateBudget))
		}
		*e.budget--
	}
	if b.frame != nil {
		if bound, ok := b.frame.params[b.value]; ok {
			return e.templates(bound, depth-1)
		}
	}
	follow := func(v ssa.Value) [][]sqlPiece { return e.templates(binding{v, b.frame}, depth-1) }
	switch v := peel(b.value).(type) {
	case *ssa.BinOp:
		if v.Op == token.ADD {
			out := [][]sqlPiece{{}}
			for _, operand := range sqlConcatOperands(v) {
				out = product(out, follow(operand))
			}
			return out
		}
	case *ssa.Phi:
		if edge := phiEdge(v, b.frame); edge != nil {
			return follow(edge)
		}
		var out [][]sqlPiece
		for _, edge := range v.Edges {
			if c, ok := edge.(*ssa.Const); ok && c.Value == nil {
				continue
			}
			out = append(out, follow(edge)...)
		}
		if len(out) == 0 || len(out) > maxAlternatives {
			return hole(fmt.Sprintf("one of %d values joined at %s", len(v.Edges), e.w.pos(v.Pos())))
		}
		return out
	case *ssa.Convert:
		if basic, ok := v.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
			return follow(v.X)
		}
	case *ssa.Field:
		if load, ok := v.X.(*ssa.UnOp); ok && load.Op == token.MUL {
			if out := e.elementTemplates(binding{load.X, b.frame}, []int{v.Field}, depth); out != nil {
				return out
			}
		}
		if out := e.fieldTemplates(fieldOf(v.X.Type(), v.Field), depth); out != nil {
			return out
		}
	case *ssa.UnOp:
		if v.Op == token.MUL {
			if out := e.elementTemplates(binding{v.X, b.frame}, nil, depth); out != nil {
				return out
			}
			if fa, ok := v.X.(*ssa.FieldAddr); ok {
				if out := e.fieldTemplates(fieldOf(fa.X.Type(), fa.Field), depth); out != nil {
					return out
				}
			}
		}
	case *ssa.Call:
		f, args := callTarget(v.Common())
		if packagePath(f) == "fmt" && f.Name() == "Sprintf" && len(args) == 2 {
			if format, ok := e.text(binding{args[0], b.frame}, nil); ok {
				if items := e.stringSlice(binding{args[1], b.frame}); items != nil {
					if pieces, ok := e.formatTemplate(format, items, depth-1); ok {
						return [][]sqlPiece{pieces}
					}
				}
			}
		}
		if out := e.resultTemplates(v, 0, b.frame, depth); out != nil {
			return out
		}
		return hole(fmt.Sprintf("the result of %s at %s", calleeName(v.Common()), e.w.pos(v.Pos())))
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			if out := e.resultTemplates(call, v.Index, b.frame, depth); out != nil {
				return out
			}
			return hole(fmt.Sprintf("result %d of %s at %s", v.Index, calleeName(call.Common()), e.w.pos(call.Pos())))
		}
	case *ssa.Parameter:
		return hole(fmt.Sprintf("parameter %s of %s", v.Name(), v.Parent().String()))
	}
	return hole(fmt.Sprintf("%s at %s", strings.TrimPrefix(fmt.Sprintf("%T", peel(b.value)), "*ssa."), e.w.pos(b.value.Pos())))
}

func (e templater) resultTemplates(call *ssa.Call, index int, caller *frame, depth int) [][]sqlPiece {
	fn, local := e.callFrame(call.Common(), caller)
	if fn == nil {
		return nil
	}
	if result := e.fixedReturn(fn, local, index); result != nil {
		return e.templates(binding{result, local}, depth-1)
	}
	local.predecessor = nil
	var out [][]sqlPiece
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			out = append(out, e.templates(binding{ret.Results[index], local}, depth-1)...)
		}
	}
	if len(out) == 0 || len(out) > maxAlternatives {
		return nil
	}
	return out
}

func (e templater) template(b binding, depth int) []sqlPiece {
	return e.templates(b, depth)[0]
}

func product(a, b [][]sqlPiece) [][]sqlPiece {
	if len(a)*len(b) > maxAlternatives {
		return [][]sqlPiece{{{hole: true, what: fmt.Sprintf("one of %d combinations", len(a)*len(b))}}}
	}
	var out [][]sqlPiece
	for _, x := range a {
		for _, y := range b {
			out = append(out, merge(append(slices.Clone(x), y...)))
		}
	}
	return out
}

func sqlConcatOperands(v *ssa.BinOp) []ssa.Value {
	var out []ssa.Value
	for _, operand := range []ssa.Value{v.X, v.Y} {
		if inner, ok := peel(operand).(*ssa.BinOp); ok && inner.Op == token.ADD && sqlIsString(inner.Type()) {
			out = append(out, sqlConcatOperands(inner)...)
			continue
		}
		out = append(out, operand)
	}
	return out
}

func sqlIsString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func (e templater) fieldTemplates(field *types.Var, depth int) [][]sqlPiece {
	if field == nil || e.s == nil {
		return nil
	}
	if out, ok := e.s.fieldTexts[field]; ok {
		return out
	}
	stores := e.s.fieldStores[field]
	if len(stores) == 0 || len(stores) > maxAlternatives {
		return nil
	}
	e.s.fieldTexts[field] = nil
	var out [][]sqlPiece
	for _, st := range stores {
		out = append(out, e.templates(binding{value: st.Val}, depth-1)...)
	}
	if len(out) > maxAlternatives {
		out = nil
	}
	e.s.fieldTexts[field] = out
	return out
}

func (e templater) elementTemplates(b binding, fields []int, depth int) [][]sqlPiece {
	values, how := e.addressAlternatives(b, fields)
	if len(values) == 0 || len(values) > maxAlternatives {
		return nil
	}
	var out [][]sqlPiece
	for _, value := range values {
		if value.value == nil {
			out = append(out, []sqlPiece{{hole: true, what: how}})
			continue
		}
		out = append(out, e.templates(value, depth-1)...)
	}
	if len(out) > maxAlternatives {
		return nil
	}
	return out
}

func (e templater) addressAlternatives(b binding, outer []int) ([]binding, string) {
	fields := slices.Clone(outer)
	addr := b.value
	for {
		fa, ok := addr.(*ssa.FieldAddr)
		if !ok {
			break
		}
		fields = append([]int{fa.Field}, fields...)
		addr = fa.X
		if load, ok := addr.(*ssa.UnOp); ok && load.Op == token.MUL {
			break
		}
	}
	if local, ok := addr.(*ssa.Alloc); ok {
		stored := storedAt(local, nil)
		if len(stored) != 1 {
			return nil, ""
		}
		load, ok := stored[0].(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			return nil, ""
		}
		addr = load.X
	}
	index, ok := addr.(*ssa.IndexAddr)
	if !ok {
		return nil, ""
	}
	if _, constant := index.Index.(*ssa.Const); constant {
		return nil, ""
	}
	elements, extended := e.listElements(index.X)
	if elements == nil {
		return nil, ""
	}
	var out []binding
	for _, element := range elements {
		values := storedAt(element, fields)
		if len(values) != 1 {
			return nil, ""
		}
		out = append(out, binding{values[0], b.frame})
	}
	how := ""
	if extended != "" {
		out = append(out, binding{})
		how = extended
	}
	return out, how
}

func (e templater) listElements(list ssa.Value) ([]*ssa.IndexAddr, string) {
	extended := ""
	if call, ok := list.(*ssa.Call); ok {
		if builtin, ok := call.Common().Value.(*ssa.Builtin); ok && builtin.Name() == "append" && len(call.Common().Args) > 0 {
			list = call.Common().Args[0]
			extended = fmt.Sprintf("elements appended at run time to a constant list")
		}
	}
	if load, ok := list.(*ssa.UnOp); ok && load.Op == token.MUL {
		if g, ok := load.X.(*ssa.Global); ok {
			stores := e.w.globals[g]
			if len(stores) != 1 {
				return nil, ""
			}
			list = stores[0].Val
		}
	}
	if g, ok := list.(*ssa.Global); ok {
		if stores := e.w.globals[g]; len(stores) == 1 {
			if load, ok := stores[0].Val.(*ssa.UnOp); ok && load.Op == token.MUL {
				list = load.X
			}
		}
	}
	var array ssa.Value
	var refs []ssa.Instruction
	switch x := list.(type) {
	case *ssa.Slice:
		array = x.X
	case *ssa.Alloc, *ssa.Global:
		array = x
	default:
		return nil, ""
	}
	switch a := array.(type) {
	case *ssa.Alloc:
		if a.Referrers() != nil {
			refs = *a.Referrers()
		}
	case *ssa.Global:
		if e.s != nil {
			refs = e.s.uses[a]
		}
	}
	var out []*ssa.IndexAddr
	for _, ref := range refs {
		if ia, ok := ref.(*ssa.IndexAddr); ok && ia.X == array {
			if _, constant := ia.Index.(*ssa.Const); constant {
				out = append(out, ia)
			}
		}
	}
	return out, extended
}

func storedAt(addr ssa.Value, fields []int) []ssa.Value {
	if addr.Referrers() == nil {
		return nil
	}
	var out []ssa.Value
	for _, ref := range *addr.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != addr {
				continue
			}
			if len(fields) == 0 {
				out = append(out, r.Val)
			} else if load, ok := r.Val.(*ssa.UnOp); ok && load.Op == token.MUL {
				out = append(out, storedAt(load.X, fields)...)
			}
		case *ssa.FieldAddr:
			if len(fields) > 0 && r.Field == fields[0] {
				out = append(out, storedAt(r, fields[1:])...)
			}
		}
	}
	return out
}

func (e templater) formatTemplate(format string, items []binding, depth int) ([]sqlPiece, bool) {
	var out []sqlPiece
	next := 0
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' {
			out = append(out, sqlPiece{text: string(c)})
			continue
		}
		i++
		if i >= len(format) {
			return nil, false
		}
		if format[i] == '%' {
			out = append(out, sqlPiece{text: "%"})
			continue
		}
		arg := next
		if format[i] == '[' {
			j := strings.IndexByte(format[i:], ']')
			if j < 0 {
				return nil, false
			}
			var n int
			if _, err := fmt.Sscanf(format[i+1:i+j], "%d", &n); err != nil || n < 1 {
				return nil, false
			}
			arg = n - 1
			i += j + 1
			if i >= len(format) {
				return nil, false
			}
		}
		verb := format[i]
		if arg >= len(items) {
			return nil, false
		}
		next = arg + 1
		switch verb {
		case 's', 'v', 'd':
			value := peel(items[arg].value)
			if verb == 'd' {
				if text, ok := formatInt(binding{value, items[arg].frame}); ok {
					out = append(out, sqlPiece{text: text})
					continue
				}
				out = append(out, sqlPiece{hole: true, what: "an integer argument of fmt.Sprintf"})
				continue
			}
			out = append(out, e.template(binding{value, items[arg].frame}, depth)...)
		case 'q':
			if text, ok := e.text(binding{peel(items[arg].value), items[arg].frame}, nil); ok {
				out = append(out, sqlPiece{text: fmt.Sprintf("%q", text)})
			} else {
				out = append(out, sqlPiece{hole: true, what: "a quoted argument of fmt.Sprintf"})
			}
		default:
			return nil, false
		}
	}
	return merge(out), true
}

func merge(pieces []sqlPiece) []sqlPiece {
	var out []sqlPiece
	for _, p := range pieces {
		if !p.hole && len(out) > 0 && !out[len(out)-1].hole {
			out[len(out)-1].text += p.text
			continue
		}
		out = append(out, p)
	}
	return out
}

const holeMark = "__runtime_piece_"

func templateUses(pieces []sqlPiece) (uses []tableUse, runtimeTables int, holes []string, err error) {
	pieces = merge(pieces)
	var holeIndex []int
	for i, p := range pieces {
		if p.hole {
			holeIndex = append(holeIndex, i)
			holes = append(holes, p.what)
		}
	}
	if len(holeIndex) == 0 || len(holeIndex) > 6 {
		return nil, 0, holes, fmt.Errorf("%d runtime pieces", len(holeIndex))
	}
	constant := false
	for _, p := range pieces {
		if !p.hole && strings.TrimSpace(p.text) != "" {
			constant = true
		}
	}
	if !constant {
		return nil, 0, holes, fmt.Errorf("no constant text")
	}
	choice := make([]int, len(holeIndex))
	var lastErr error
	for {
		var b strings.Builder
		k := 0
		for _, p := range pieces {
			if !p.hole {
				b.WriteString(p.text)
				continue
			}
			switch choice[k] {
			case 0:
				fmt.Fprintf(&b, "$%d", 9001+k)
			case 1:
				fmt.Fprintf(&b, "%s%d", holeMark, k)
			}
			k++
		}
		parsed, err := sqlUses(b.String())
		if err == nil && len(parsed.kinds) == 0 {
			err = fmt.Errorf("no statement")
		}
		if err == nil {
			for _, u := range parsed.uses {
				if strings.Contains(u.name, holeMark) {
					runtimeTables++
					continue
				}
				uses = append(uses, u)
			}
			return uses, runtimeTables, holes, nil
		}
		lastErr = err
		i := len(choice) - 1
		for i >= 0 && choice[i] == 2 {
			choice[i] = 0
			i--
		}
		if i < 0 {
			return nil, 0, holes, lastErr
		}
		choice[i]++
	}
}
