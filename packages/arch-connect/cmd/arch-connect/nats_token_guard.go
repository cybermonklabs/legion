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

func (w *world) natsGuardedToken(v ssa.Value, at *ssa.BasicBlock) (string, bool) {
	v = peel(v)
	for b := at; b != nil; b = b.Idom() {
		if len(b.Preds) != 1 {
			continue
		}
		from := b.Preds[0]
		if len(from.Succs) != 2 || from.Succs[0] != b || from.Succs[1] == b || len(from.Instrs) == 0 {
			continue
		}
		branch, ok := from.Instrs[len(from.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		test, ok := branch.Cond.(*ssa.Call)
		if !ok {
			continue
		}
		callee := test.Common().StaticCallee()
		for k, arg := range test.Common().Args {
			if peel(arg) != v {
				continue
			}
			if why, ok := w.natsTokenPredicate(callee, k, 0); ok {
				return fmt.Sprintf("the call is reached only where %s is true (%s): %s", callee.Name(), w.subjectAt(test.Pos()), why), true
			}
		}
	}
	return "", false
}

func (w *world) natsTokenPredicate(fn *ssa.Function, param, depth int) (string, bool) {
	if fn == nil || len(fn.Blocks) == 0 || param >= len(fn.Params) || depth > 4 {
		return "", false
	}
	results := fn.Signature.Results()
	if results.Len() != 1 || !types.Identical(results.At(0).Type().Underlying(), types.Typ[types.Bool]) {
		return "", false
	}
	var reasons []string
	for _, block := range fn.Blocks {
		ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !ok {
			continue
		}
		why, ok := w.natsTokenValue(ret.Results[0], fn.Params[param], depth, map[ssa.Value]bool{})
		if !ok {
			return "", false
		}
		reasons = append(reasons, why...)
	}
	if len(reasons) == 0 {
		return "", false
	}
	return fmt.Sprintf("%s (%s) returns true only where %s", fn.Name(), w.subjectAt(fn.Pos()), strings.Join(natsUnique(reasons), ", and ")), true
}

func (w *world) natsTokenValue(v ssa.Value, p *ssa.Parameter, depth int, seen map[ssa.Value]bool) ([]string, bool) {
	switch x := v.(type) {
	case *ssa.Const:
		return nil, x.Value != nil && x.Value.Kind() == constant.Bool && !constant.BoolVal(x.Value)
	case *ssa.Phi:
		if seen[x] {
			return nil, true
		}
		seen[x] = true
		var out []string
		for _, edge := range x.Edges {
			why, ok := w.natsTokenValue(edge, p, depth, seen)
			if !ok {
				return nil, false
			}
			out = append(out, why...)
		}
		return out, true
	case *ssa.Call:
		callee := x.Common().StaticCallee()
		for k, arg := range x.Common().Args {
			if peel(arg) == ssa.Value(p) {
				if why, ok := w.natsTokenPredicate(callee, k, depth+1); ok {
					return []string{why}, true
				}
			}
		}
	case *ssa.UnOp:
		if x.Op != token.NOT {
			return nil, false
		}
		call, ok := x.X.(*ssa.Call)
		if !ok {
			return nil, false
		}
		f, args := callTarget(call.Common())
		if packagePath(f) != "strings" || len(args) != 2 || peel(args[0]) != ssa.Value(p) {
			return nil, false
		}
		text := func() (string, bool) {
			c, ok := peel(args[1]).(*ssa.Const)
			if !ok || c.Value == nil || c.Value.Kind() != constant.String {
				return "", false
			}
			return constant.StringVal(c.Value), true
		}
		switch f.Name() {
		case "ContainsFunc":
			if natsTrueForRune(args[1], '.') {
				return []string{fmt.Sprintf("strings.ContainsFunc finds no rune for which its function (%s) is true, and it is true for '.'", w.subjectAt(peel(args[1]).Pos()))}, true
			}
		case "ContainsAny":
			if set, ok := text(); ok && strings.Contains(set, ".") {
				return []string{fmt.Sprintf("strings.ContainsAny finds none of %q, which holds '.'", set)}, true
			}
		case "Contains":
			if sub, ok := text(); ok && sub == "." {
				return []string{`strings.Contains finds no "."`}, true
			}
		}
	}
	return nil, false
}

func natsTrueForRune(f ssa.Value, r rune) bool {
	var fn *ssa.Function
	switch x := peel(f).(type) {
	case *ssa.Function:
		fn = x
	case *ssa.MakeClosure:
		fn, _ = x.Fn.(*ssa.Function)
	}
	if fn == nil || len(fn.Params) != 1 || len(fn.Blocks) == 0 {
		return false
	}
	param := fn.Params[0]
	block, from := fn.Blocks[0], (*ssa.BasicBlock)(nil)
	for range 64 {
		switch last := block.Instrs[len(block.Instrs)-1].(type) {
		case *ssa.If:
			test, ok := last.Cond.(*ssa.BinOp)
			if !ok || test.Op != token.EQL && test.Op != token.NEQ {
				return false
			}
			other := test.Y
			if test.X != ssa.Value(param) {
				if test.Y != ssa.Value(param) {
					return false
				}
				other = test.X
			}
			c, ok := other.(*ssa.Const)
			if !ok || c.Value == nil || c.Value.Kind() != constant.Int {
				return false
			}
			n, exact := constant.Int64Val(c.Value)
			equal := exact && n == int64(r)
			next := block.Succs[1]
			if equal == (test.Op == token.EQL) {
				next = block.Succs[0]
			}
			block, from = next, block
		case *ssa.Jump:
			block, from = block.Succs[0], block
		case *ssa.Return:
			if len(last.Results) != 1 {
				return false
			}
			v := last.Results[0]
			if phi, ok := v.(*ssa.Phi); ok && phi.Block() == block {
				i := slices.Index(block.Preds, from)
				if i < 0 {
					return false
				}
				v = phi.Edges[i]
			}
			c, ok := v.(*ssa.Const)
			return ok && c.Value != nil && c.Value.Kind() == constant.Bool && constant.BoolVal(c.Value)
		default:
			return false
		}
	}
	return false
}

func (s *subjectEval) natsTokenBound(bound binding, p ssa.Value, proof string) (subjectShape, bool) {
	value, ok := s.shape(bound, nil)
	if value.never {
		return value, ok
	}
	if ok && !slices.ContainsFunc(value.expand(), func(alt subjectShape) bool {
		return alt.open != "" || slices.ContainsFunc(alt.pieces, func(piece subjectPiece) bool { return piece.cycle })
	}) {
		return value, ok
	}
	label := "value"
	if param, ok := p.(*ssa.Parameter); ok {
		label = param.Name()
	}
	return subjectHole(label, label+" is one subject token: "+proof, true), true
}
