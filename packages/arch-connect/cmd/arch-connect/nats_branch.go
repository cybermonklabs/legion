package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (t *natsTracer) natsGuarded(at ssa.Instruction) bool {
	if at == nil || at.Block() == nil {
		return false
	}
	for b := at.Block().Idom(); b != nil; b = b.Idom() {
		if branch, ok := natsBranch(b); ok && t.natsDecidable(branch.Cond) {
			return true
		}
	}
	return false
}

func natsBranch(b *ssa.BasicBlock) (*ssa.If, bool) {
	if len(b.Instrs) == 0 {
		return nil, false
	}
	branch, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
	return branch, ok
}

func (t *natsTracer) natsDecidable(cond ssa.Value) bool {
	switch v := cond.(type) {
	case *ssa.Parameter, *ssa.FreeVar:
		return true
	case *ssa.UnOp:
		if v.Op == token.NOT {
			return t.natsDecidable(v.X)
		}
	case *ssa.BinOp:
		if other := natsNilOperand(v); other != nil {
			_, _, ok := t.natsFieldRead(other)
			return ok
		}
	}
	return false
}

func natsNilOperand(v *ssa.BinOp) ssa.Value {
	if v.Op != token.EQL && v.Op != token.NEQ {
		return nil
	}
	if c, ok := v.Y.(*ssa.Const); ok && c.IsNil() {
		return v.X
	}
	if c, ok := v.X.(*ssa.Const); ok && c.IsNil() {
		return v.Y
	}
	return nil
}

func (t *natsTracer) natsFieldRead(v ssa.Value) (natsFieldKey, binding, bool) {
	var base ssa.Value
	var field int
	switch r := v.(type) {
	case *ssa.UnOp:
		addr, ok := r.X.(*ssa.FieldAddr)
		if r.Op != token.MUL || !ok {
			return natsFieldKey{}, binding{}, false
		}
		base, field = addr.X, addr.Field
	case *ssa.Field:
		base, field = r.X, r.Field
	default:
		return natsFieldKey{}, binding{}, false
	}
	key, ok := t.ix.fieldKey(base.Type(), field)
	if !ok || t.ix.fieldLater[key] {
		return natsFieldKey{}, binding{}, false
	}
	return key, binding{value: base}, true
}

func (t *natsTracer) natsDecide(cond binding) (value bool, why string, ok bool) {
	switch v := cond.value.(type) {
	case *ssa.UnOp:
		if v.Op == token.NOT {
			value, why, ok := t.natsDecide(binding{v.X, cond.frame})
			return !value, why, ok
		}
		return false, "", false
	case *ssa.BinOp:
		other := natsNilOperand(v)
		if other == nil {
			return false, "", false
		}
		key, base, ok := t.natsFieldRead(other)
		if !ok {
			return false, "", false
		}
		base.frame = cond.frame
		made, ok := t.natsFieldUnset(base, key)
		if !ok {
			return false, "", false
		}
		name := natsFieldName(key.owner.Type(), key.field)
		why := fmt.Sprintf("field %s of %s is nil, since no value that reaches the comparison sets it (made %s)", name, key.owner.Name(), made)
		return v.Op == token.EQL, why, true
	case *ssa.Parameter, *ssa.FreeVar:
		c, isConst := natsResolve(cond).value.(*ssa.Const)
		if !isConst || c.Value == nil || c.Value.Kind() != constant.Bool {
			return false, "", false
		}
		value := constant.BoolVal(c.Value)
		return value, fmt.Sprintf("%s is %v for this call", v.Name(), value), true
	}
	return false, "", false
}

func (t *natsTracer) natsFieldUnset(base binding, key natsFieldKey) (string, bool) {
	var origins []natsOrigin
	if _, pointer := base.value.Type().Underlying().(*types.Pointer); pointer {
		origins = t.ptrOrigins(base, nil)
	} else {
		origins = t.valueOrigins(base, nil)
	}
	if len(origins) == 0 {
		return "", false
	}
	var made []string
	zero := false
	for _, o := range origins {
		if o.open != "" {
			return "", false
		}
		leaves, reasons := t.fieldLeaves(o, key.field)
		if len(leaves) > 0 || len(reasons) > 0 {
			return "", false
		}
		n := len(o.chain)
		if n == 0 || natsCopied(o.chain[n-1].value) {
			zero = true
			continue
		}
		if place := t.w.natsPlace(o.chain[n-1].value.Pos()); place != "" {
			made = append(made, place)
		}
	}
	var parts []string
	if made = natsUniqueSorted(made); len(made) > 0 {
		parts = append(parts, "at "+strings.Join(made, ", "))
	}
	if zero {
		parts = append(parts, "as a zero value")
	}
	if len(parts) == 0 {
		return "where the trace cannot place", true
	}
	return strings.Join(parts, " or "), true
}

func natsCopied(v ssa.Value) bool {
	if _, ok := v.(*ssa.Alloc); !ok {
		return false
	}
	for _, ref := range natsReferrers(v) {
		if store, ok := ref.(*ssa.Store); ok && store.Addr == v {
			return true
		}
	}
	return false
}

func (t *natsTracer) natsDeadAt(fn *ssa.Function, at ssa.Instruction, f *frame) string {
	target := at.Block()
	if target == nil || len(fn.Blocks) == 0 {
		return ""
	}
	type cut struct {
		branch *ssa.If
		taken  int
		why    string
	}
	var cuts []cut
	seen := map[*ssa.BasicBlock]bool{fn.Blocks[0]: true}
	work := []*ssa.BasicBlock{fn.Blocks[0]}
	if fn.Recover != nil {
		seen[fn.Recover] = true
		work = append(work, fn.Recover)
	}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		if b == target {
			return ""
		}
		succs := b.Succs
		if branch, ok := natsBranch(b); ok && b.Dominates(target) && t.natsDecidable(branch.Cond) {
			if value, why, ok := t.natsDecide(binding{branch.Cond, f}); ok {
				taken := 0
				if !value {
					taken = 1
				}
				succs = b.Succs[taken : taken+1]
				cuts = append(cuts, cut{branch, taken, why})
			}
		}
		for _, s := range succs {
			if !seen[s] {
				seen[s] = true
				work = append(work, s)
			}
		}
	}
	if len(cuts) == 0 {
		return ""
	}
	c := cuts[len(cuts)-1]
	for _, each := range cuts {
		if each.branch.Block().Succs[1-each.taken].Dominates(target) {
			c = each
			break
		}
	}
	text := c.why
	if place := t.w.natsPlace(c.branch.Cond.Pos()); place != "" {
		text = fmt.Sprintf("the branch at %s goes only one way: %s", place, c.why)
	}
	if instead := t.w.natsInstead(at, c.branch.Block().Succs[c.taken]); instead != "" {
		text += "; " + instead
	}
	return text
}

func (w *world) natsInstead(at ssa.Instruction, taken *ssa.BasicBlock) string {
	var calls []ssa.CallInstruction
	if mc, ok := at.(*ssa.MakeClosure); ok {
		for _, ref := range natsReferrers(mc) {
			phi, ok := ref.(*ssa.Phi)
			if !ok {
				continue
			}
			for _, edge := range phi.Edges {
				var other *ssa.Function
				switch e := edge.(type) {
				case *ssa.MakeClosure:
					other, _ = e.Fn.(*ssa.Function)
				case *ssa.Function:
					other = e
				}
				if other == nil || edge == ssa.Value(mc) {
					continue
				}
				for _, b := range other.Blocks {
					calls = append(calls, natsResourceCalls(b)...)
				}
			}
		}
	} else {
		for _, b := range at.Parent().Blocks {
			if taken.Dominates(b) {
				calls = append(calls, natsResourceCalls(b)...)
			}
		}
	}
	var names []string
	for _, call := range calls {
		site, ok := w.callSite(call)
		if !ok {
			continue
		}
		names = append(names, site.Expr+w.natsAt(call.Pos()))
	}
	if names = natsUniqueSorted(names); len(names) == 0 {
		return ""
	}
	return "the call that runs instead is " + strings.Join(names, ", ")
}

func natsResourceCalls(b *ssa.BasicBlock) []ssa.CallInstruction {
	var out []ssa.CallInstruction
	for _, ins := range b.Instrs {
		call, ok := ins.(ssa.CallInstruction)
		if !ok {
			continue
		}
		if f, _ := callTarget(call.Common()); f != nil {
			if kind, _ := natsResourceKind(f); kind != natsNoResource {
				out = append(out, call)
			}
		}
	}
	return out
}
