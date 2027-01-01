package main

import (
	"go/types"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

type reachability struct {
	prog     *ssa.Program
	methods  map[types.Type]map[string]*ssa.Function
	byMethod map[string][]types.Type
	keys     typeutil.Map
	impl     map[[2]types.Type]bool
}

func newReachability(prog *ssa.Program) *reachability {
	return &reachability{prog: prog, methods: map[types.Type]map[string]*ssa.Function{}, byMethod: map[string][]types.Type{}, impl: map[[2]types.Type]bool{}}
}

func (rc *reachability) canonical(t types.Type) types.Type {
	if k := rc.keys.At(t); k != nil {
		return k.(types.Type)
	}
	rc.keys.Set(t, t)
	return t
}

func (rc *reachability) methodsOf(t types.Type) map[string]*ssa.Function {
	t = rc.canonical(t)
	if m, ok := rc.methods[t]; ok {
		return m
	}
	m := map[string]*ssa.Function{}
	rc.methods[t] = m
	if _, isInterface := t.Underlying().(*types.Interface); isInterface {
		return m
	}
	for _, ty := range []types.Type{t, types.NewPointer(t)} {
		if _, isPointer := t.Underlying().(*types.Pointer); isPointer && ty != t {
			continue
		}
		set := rc.prog.MethodSets.MethodSet(ty)
		for i := range set.Len() {
			sel := set.At(i)
			if _, done := m[sel.Obj().Name()]; done {
				continue
			}
			if fn := rc.methodValue(sel); fn != nil {
				m[sel.Obj().Name()] = fn
			}
		}
	}
	for name := range m {
		rc.byMethod[name] = append(rc.byMethod[name], t)
	}
	return m
}

func (rc *reachability) methodValue(sel *types.Selection) (fn *ssa.Function) {
	defer func() {
		if recover() != nil {
			fn = nil
		}
	}()
	if f, ok := sel.Obj().(*types.Func); ok {
		return rc.prog.FuncValue(f)
	}
	return nil
}

func (rc *reachability) implements(t types.Type, iface *types.Interface, named types.Type) bool {
	key := [2]types.Type{t, rc.canonical(named)}
	if v, ok := rc.impl[key]; ok {
		return v
	}
	v := types.Implements(t, iface) || types.Implements(types.NewPointer(t), iface)
	rc.impl[key] = v
	return v
}

func (rc *reachability) reach(roots []*ssa.Function) map[*ssa.Function]bool {
	reached := map[*ssa.Function]bool{}
	var work []*ssa.Function
	add := func(fn *ssa.Function) {
		if fn != nil && !reached[fn] {
			reached[fn] = true
			work = append(work, fn)
		}
	}
	type call struct {
		iface *types.Interface
		named types.Type
	}
	calls := map[string][]call{}
	made := map[types.Type]bool{}
	madeByMethod := map[string][]types.Type{}
	for _, fn := range roots {
		add(fn)
	}
	var operands []*ssa.Value
	for len(work) > 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				operands = ins.Operands(operands[:0])
				for _, op := range operands {
					if op == nil {
						continue
					}
					if f, ok := (*op).(*ssa.Function); ok {
						add(f)
					}
				}
				switch ins := ins.(type) {
				case *ssa.MakeInterface:
					t := ins.X.Type()
					if _, isInterface := t.Underlying().(*types.Interface); isInterface {
						continue
					}
					t = rc.canonical(t)
					if made[t] {
						continue
					}
					made[t] = true
					for name, m := range rc.methodsOf(t) {
						madeByMethod[name] = append(madeByMethod[name], t)
						for _, c := range calls[name] {
							if rc.implements(t, c.iface, c.named) {
								add(m)
							}
						}
					}
				case ssa.CallInstruction:
					common := ins.Common()
					if !common.IsInvoke() {
						continue
					}
					iface, ok := common.Value.Type().Underlying().(*types.Interface)
					if !ok {
						continue
					}
					name := common.Method.Name()
					named := common.Value.Type()
					known := false
					for _, c := range calls[name] {
						if types.Identical(c.named, named) {
							known = true
							break
						}
					}
					if known {
						continue
					}
					calls[name] = append(calls[name], call{iface, named})
					for _, t := range madeByMethod[name] {
						if rc.implements(t, iface, named) {
							add(rc.methodsOf(t)[name])
						}
					}
				}
			}
		}
	}
	return reached
}
