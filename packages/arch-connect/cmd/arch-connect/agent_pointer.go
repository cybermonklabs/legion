package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

type agentPointerUse struct {
	fn  *ssa.Function
	ins ssa.Instruction
	fa  *ssa.FieldAddr
}

func (ix *agentIndex) agentFieldPointers() map[*types.Var][]agentPointerUse {
	if ix.fieldPointers != nil {
		return ix.fieldPointers
	}
	ix.fieldPointers = map[*types.Var][]agentPointerUse{}
	for _, fn := range ix.funcs {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				fa, ok := ins.(*ssa.FieldAddr)
				if !ok {
					continue
				}
				_, field := structField(fa.X.Type(), fa.Field, true)
				if field == nil {
					continue
				}
				for _, use := range referrers(fa) {
					switch u := use.(type) {
					case *ssa.UnOp, *ssa.FieldAddr, *ssa.IndexAddr, *ssa.DebugRef:
					case *ssa.Store:
						if u.Val == fa {
							ix.fieldPointers[field] = append(ix.fieldPointers[field], agentPointerUse{fn, u, fa})
						}
					default:
						ix.fieldPointers[field] = append(ix.fieldPointers[field], agentPointerUse{fn, u, fa})
					}
				}
			}
		}
	}
	return ix.fieldPointers
}

func (r *reader) agentPointerSets(field *types.Var, owner string) ([]vb, string, bool) {
	uses := r.ix.agentFieldPointers()[field]
	if len(uses) == 0 {
		return nil, "", false
	}
	u := uses[0]
	where := r.agentWhere(u.fn, u.fa.Pos(), u.ins.Pos())
	switch ins := u.ins.(type) {
	case ssa.CallInstruction:
		args := ins.Common().Args
		for i, a := range args {
			if a != u.fa || i+1 >= len(args) {
				continue
			}
			name, ok := agentConstString(args[i+1])
			if !ok {
				break
			}
			if i+2 < len(args) {
				if def, ok := agentConstString(args[i+2]); ok && def != "" {
					r.note("field %s.%s is the flag %q's value, %q unless the flag is given (%s)", owner, field.Name(), name, def, where)
					return []vb{{args[i+2], nil}}, "", true
				}
			}
			return nil, fmt.Sprintf("field %s.%s, which the flag %q sets, empty by default (%s)", owner, field.Name(), name, where), true
		}
		return nil, fmt.Sprintf("field %s.%s, which %s sets through the pointer it hands to a call (%s)", owner, field.Name(), shortFunc(u.fn), where), true
	case *ssa.Store:
		if dst, ok := ins.Addr.(*ssa.FieldAddr); ok {
			for _, ref := range referrers(dst.X) {
				sib, ok := ref.(*ssa.FieldAddr)
				if !ok || sib == dst {
					continue
				}
				for _, use := range referrers(sib) {
					if st, ok := use.(*ssa.Store); ok && st.Addr == sib {
						if name, ok := agentConstString(st.Val); ok && name != "" {
							return nil, fmt.Sprintf("field %s.%s, which %s sets from the setting it names %q, through a pointer (%s)", owner, field.Name(), shortFunc(u.fn), name, where), true
						}
					}
				}
			}
		}
		return nil, fmt.Sprintf("field %s.%s, which %s sets through a pointer it stores (%s)", owner, field.Name(), shortFunc(u.fn), where), true
	case *ssa.MapUpdate:
		if key, ok := agentConstString(ins.Key); ok && key != "" {
			return nil, fmt.Sprintf("field %s.%s, which %s sets through a pointer it puts in a map under the key %q (%s)", owner, field.Name(), shortFunc(u.fn), key, where), true
		}
		return nil, fmt.Sprintf("field %s.%s, which %s sets through a pointer it puts in a map (%s)", owner, field.Name(), shortFunc(u.fn), where), true
	}
	return nil, fmt.Sprintf("field %s.%s, whose address %s hands on (%s)", owner, field.Name(), shortFunc(u.fn), where), true
}

func (r *reader) agentWhere(fn *ssa.Function, at ...token.Pos) string {
	for _, pos := range append(at, fn.Pos()) {
		if !pos.IsValid() {
			continue
		}
		if f := r.w.fset.File(pos); f != nil {
			if sf, ok := r.w.files[f]; ok {
				return fmt.Sprintf("%s:%d", sf.name, f.Line(pos))
			}
		}
	}
	return shortFunc(fn)
}

func agentConstString(v ssa.Value) (string, bool) {
	c, ok := peel(v).(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(c.Value), true
}
