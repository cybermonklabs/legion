package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func sqlParamField(v ssa.Value) (*ssa.Parameter, []int, bool) {
	var fields []int
	v = peel(v)
	for {
		switch x := v.(type) {
		case *ssa.Field:
			fields = append([]int{x.Field}, fields...)
			v = peel(x.X)
			continue
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return nil, nil, false
			}
			fa, ok := x.X.(*ssa.FieldAddr)
			if !ok {
				return nil, nil, false
			}
			for {
				fields = append([]int{fa.Field}, fields...)
				inner, ok := fa.X.(*ssa.FieldAddr)
				if !ok {
					break
				}
				fa = inner
			}
			if p, ok := fa.X.(*ssa.Parameter); ok && len(fields) > 0 {
				return p, fields, true
			}
			if local, ok := fa.X.(*ssa.Alloc); ok {
				if stored := storedAt(local, nil); len(stored) == 1 {
					if p, ok := stored[0].(*ssa.Parameter); ok {
						return p, fields, true
					}
				}
			}
			return nil, nil, false
		case *ssa.Parameter:
			if len(fields) == 0 {
				return nil, nil, false
			}
			return x, fields, true
		}
		return nil, nil, false
	}
}

func sqlFieldPath(t types.Type, fields []int) string {
	var names []string
	for _, index := range fields {
		f := fieldOf(t, index)
		if f == nil {
			break
		}
		names = append(names, f.Name())
		t = f.Type()
	}
	return strings.Join(names, ".")
}

func sqlIsPointer(t types.Type) bool {
	_, ok := t.Underlying().(*types.Pointer)
	return ok
}

func (e templater) sqlStructField(b binding, fields []int, address bool, depth int) ([][]sqlPiece, bool) {
	if depth == 0 || b.value == nil {
		return nil, false
	}
	if e.budget != nil {
		if *e.budget <= 0 {
			return nil, false
		}
		*e.budget--
	}
	if b.frame != nil {
		if bound, ok := b.frame.params[b.value]; ok {
			return e.sqlStructField(bound, fields, address, depth-1)
		}
	}
	follow := func(v ssa.Value, f *frame, fields []int, address bool) ([][]sqlPiece, bool) {
		return e.sqlStructField(binding{v, f}, fields, address, depth-1)
	}
	switch v := peel(b.value).(type) {
	case *ssa.Const:
		if v.Value == nil || v.Value.Kind() == constant.Unknown {
			return nil, true
		}
	case *ssa.Phi:
		if edge := phiEdge(v, b.frame); edge != nil {
			return follow(edge, b.frame, fields, address)
		}
		var out [][]sqlPiece
		for _, edge := range v.Edges {
			got, ok := follow(edge, b.frame, fields, address)
			if !ok {
				return nil, false
			}
			out = append(out, got...)
		}
		return sqlCapAlternatives(out)
	case *ssa.Call:
		return e.sqlStructFieldResult(v, 0, b.frame, fields, address, depth)
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return e.sqlStructFieldResult(call, v.Index, b.frame, fields, address, depth)
		}
	case *ssa.Field:
		if !address {
			return follow(v.X, b.frame, append([]int{v.Field}, fields...), false)
		}
	case *ssa.UnOp:
		if v.Op == token.MUL && !address {
			return follow(v.X, b.frame, fields, true)
		}
	case *ssa.FieldAddr:
		if address {
			return follow(v.X, b.frame, append([]int{v.Field}, fields...), true)
		}
	case *ssa.Alloc:
		if address {
			return e.sqlAddressField(v, b.frame, fields, depth)
		}
	}
	return nil, false
}

func (e templater) sqlStructFieldResult(call *ssa.Call, index int, caller *frame, fields []int, address bool, depth int) ([][]sqlPiece, bool) {
	fn, local := e.callFrame(call.Common(), caller)
	if fn == nil {
		return nil, false
	}
	if result := e.fixedReturn(fn, local, index); result != nil {
		return e.sqlStructField(binding{result, local}, fields, address, depth-1)
	}
	local.predecessor = nil
	var out [][]sqlPiece
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			got, ok := e.sqlStructField(binding{ret.Results[index], local}, fields, address, depth-1)
			if !ok {
				return nil, false
			}
			out = append(out, got...)
		}
	}
	return sqlCapAlternatives(out)
}

func (e templater) sqlAddressField(addr ssa.Value, f *frame, fields []int, depth int) ([][]sqlPiece, bool) {
	if addr.Referrers() == nil {
		return nil, true
	}
	var out [][]sqlPiece
	for _, ref := range *addr.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != addr {
				continue
			}
			if len(fields) == 0 {
				out = append(out, e.templates(binding{r.Val, f}, depth-1)...)
				continue
			}
			got, ok := e.sqlStructField(binding{r.Val, f}, fields, false, depth-1)
			if !ok {
				return nil, false
			}
			out = append(out, got...)
		case *ssa.FieldAddr:
			if len(fields) > 0 && r.X == addr && r.Field == fields[0] {
				got, ok := e.sqlAddressField(r, f, fields[1:], depth-1)
				if !ok {
					return nil, false
				}
				out = append(out, got...)
			}
		}
	}
	return sqlCapAlternatives(out)
}

func sqlCapAlternatives(out [][]sqlPiece) ([][]sqlPiece, bool) {
	if len(out) > maxAlternatives {
		return nil, false
	}
	return out, true
}

func (s *sqlStores) sqlFieldStatement(b binding, fields []int, address bool, what string) (statementVia, string) {
	ev := s.w.evaluator()
	ev.formatStrings = true
	budget := templateBudget
	e := templater{ev, s, &budget}
	alternatives, ok := e.sqlStructField(b, fields, address, 24)
	if !ok {
		return statementVia{open: "the statement is " + what + ", and SSA could not follow the struct the caller passes to the code that builds it"}, ""
	}
	if len(alternatives) == 0 {
		return statementVia{open: "the statement is " + what + ", and the code that builds the struct the caller passes stores no statement there"}, ""
	}
	text := ""
	if len(alternatives) == 1 {
		var b strings.Builder
		for _, p := range alternatives[0] {
			if p.hole {
				b.Reset()
				break
			}
			b.WriteString(p.text)
		}
		text = b.String()
	}
	return s.sqlStatementOf(alternatives, ""), text
}

func (s *sqlStores) sqlFieldResolvable(p *ssa.Parameter, fields []int, depth int) bool {
	key := sqlFieldKey{p, fmt.Sprint(fields)}
	if got, ok := s.fieldResolvable[key]; ok {
		return got
	}
	if s.fieldResolvable == nil {
		s.fieldResolvable = map[sqlFieldKey]bool{}
	}
	s.fieldResolvable[key] = false
	got := s.sqlFieldResolvableNow(p, fields, depth)
	s.fieldResolvable[key] = got
	return got
}

type sqlFieldKey struct {
	p    *ssa.Parameter
	path string
}

func (s *sqlStores) sqlFieldResolvableNow(p *ssa.Parameter, fields []int, depth int) bool {
	fn := p.Parent()
	if obj, ok := fn.Object().(*types.Func); ok && queryArgument(obj) >= 0 {
		return false
	}
	index := slices.Index(fn.Params, p)
	var args [][]ssa.Value
	for _, c := range s.staticSites(fn) {
		args = append(args, c.Common().Args[min(index, len(c.Common().Args)):])
	}
	for _, d := range s.dynamicSites(fn) {
		at := index - d.skip
		if at < 0 {
			return false
		}
		args = append(args, d.call.Common().Args[min(at, len(d.call.Common().Args)):])
	}
	if len(args) == 0 || len(args) > sqlCallerLimit {
		return false
	}
	ev := s.w.evaluator()
	ev.formatStrings = true
	for _, rest := range args {
		if len(rest) == 0 {
			return false
		}
		arg := rest[0]
		if q, qFields, ok := sqlPassedOn(arg); ok {
			if depth <= 0 || q.Parent() == fn || len(qFields) > 0 && sqlIsPointer(p.Type()) ||
				!s.sqlFieldResolvable(q, append(slices.Clone(qFields), fields...), depth-1) {
				return false
			}
			continue
		}
		budget := templateBudget
		alternatives, ok := templater{ev, s, &budget}.sqlStructField(binding{value: arg}, fields, sqlIsPointer(p.Type()), 24)
		if !ok || len(alternatives) == 0 {
			return false
		}
	}
	return true
}
