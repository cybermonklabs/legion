package main

import (
	"cmp"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/ssa"
)

type reachFieldKey struct {
	typ   string
	field int
}

type reachFieldStore struct {
	value constant.Value
	in    *ssa.Function
	at    token.Pos
}

type reachFieldSets struct {
	g      *reachGraph
	values map[reachFieldKey]map[string]reachFieldStore
	open   map[reachFieldKey]bool
}

type reachParamStore struct {
	key   reachFieldKey
	fn    *ssa.Function
	index int
}

type reachCallsOf struct {
	calls  map[string][]ssa.CallInstruction
	valued map[string]bool
}

const reachParamDepth = 3

func reachPointee(t types.Type) types.Type {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		return p.Elem()
	}
	return nil
}

func (g *reachGraph) typeKey(t types.Type) (string, *types.Named, bool) {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return "", nil, false
	}
	obj := named.Obj()
	if obj.Pkg() == nil || !g.repo[obj.Pkg().Path()] {
		return "", nil, false
	}
	return obj.Pkg().Path() + "." + obj.Name(), named, true
}

func (g *reachGraph) fieldKey(t types.Type, field int) (reachFieldKey, *types.Var, bool) {
	typ, named, ok := g.typeKey(t)
	if !ok {
		return reachFieldKey{}, nil, false
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return reachFieldKey{}, nil, false
	}
	return reachFieldKey{typ, field}, st.Field(field), true
}

func (g *reachGraph) fieldSets(reached map[*ssa.Function]bool) *reachFieldSets {
	reached = g.initialized(reached)
	s := &reachFieldSets{g: g, values: map[reachFieldKey]map[string]reachFieldStore{}, open: map[reachFieldKey]bool{}}
	reflects := map[*ssa.Function]bool{}
	instance := func(fn *ssa.Function) {
		if len(fn.TypeArgs()) == 0 {
			return
		}
		origin := fn.Origin()
		if _, done := reflects[origin]; !done {
			reflects[origin] = g.outside(origin) || reachReflects(origin)
		}
		if reflects[origin] {
			for _, targ := range fn.TypeArgs() {
				s.openType(targ, false, map[string]bool{})
			}
		}
	}
	var params []reachParamStore
	calls := reachCallsOf{calls: map[string][]ssa.CallInstruction{}, valued: map[string]bool{}}
	for fn := range reached {
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				var callee *ssa.Value
				if call, ok := ins.(ssa.CallInstruction); ok {
					callee = &call.Common().Value
					if static := call.Common().StaticCallee(); static != nil {
						key := functionKey(static)
						calls.calls[key] = append(calls.calls[key], call)
					}
				}
				for _, op := range ins.Operands(nil) {
					if used, ok := (*op).(*ssa.Function); ok {
						instance(used)
						if op != callee {
							calls.valued[functionKey(used)] = true
						}
					}
				}
				switch ins := ins.(type) {
				case *ssa.FieldAddr:
					if key, _, ok := g.fieldKey(reachPointee(ins.X.Type()), ins.Field); ok {
						params = append(params, s.addresses(fn, key, ins)...)
					}
				case *ssa.MakeInterface:
					s.openType(ins.X.Type(), false, map[string]bool{})
				case *ssa.ChangeType:
					s.converted(ins.X.Type(), ins.Type())
				case *ssa.Convert:
					s.converted(ins.X.Type(), ins.Type())
				}
			}
		}
	}
	for _, store := range params {
		passed, ok := calls.passed(store.fn, store.index, reachParamDepth)
		if !ok {
			s.open[store.key] = true
			continue
		}
		for _, value := range passed {
			s.add(store.key, reachFieldStore{value.value, value.in, value.at})
		}
	}
	return s
}

func (c reachCallsOf) passed(fn *ssa.Function, index, depth int) ([]reachPassed, bool) {
	key := functionKey(fn)
	list := c.calls[key]
	if depth == 0 || fn.Signature.Recv() != nil || c.valued[key] || len(list) == 0 {
		return nil, false
	}
	var out []reachPassed
	for _, call := range list {
		args := call.Common().Args
		if index >= len(args) {
			return nil, false
		}
		caller := call.Parent()
		if value, ok := reachConstantOf(caller, nil, args[index]); ok {
			value.in, value.at = caller, call.Pos()
			out = append(out, value)
			continue
		}
		param, ok := args[index].(*ssa.Parameter)
		if !ok {
			return nil, false
		}
		up, ok := c.passed(caller, slices.Index(caller.Params, param), depth-1)
		if !ok {
			return nil, false
		}
		out = append(out, up...)
	}
	return out, true
}

func (g *reachGraph) initialized(reached map[*ssa.Function]bool) map[*ssa.Function]bool {
	out := maps.Clone(reached)
	var stack []*ssa.Function
	for fn := range reached {
		if fn.Synthetic == "package initializer" {
			stack = append(stack, fn)
		}
	}
	read := map[*ssa.Function]bool{}
	for len(stack) > 0 {
		fn := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if len(fn.Blocks) == 0 {
			if fn.Synthetic == "package initializer" {
				fn = g.inits[fn.Pkg.Pkg.Path()]
			} else {
				fn = g.bodies[functionKey(fn)]
			}
		}
		if fn == nil || read[fn] {
			continue
		}
		read[fn] = true
		out[fn] = true
		for _, b := range fn.Blocks {
			for _, ins := range b.Instrs {
				if call, ok := ins.(ssa.CallInstruction); ok && call.Common().StaticCallee() != nil {
					stack = append(stack, call.Common().StaticCallee())
				}
			}
		}
	}
	return out
}

func reachReflects(fn *ssa.Function) bool {
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			if made, ok := ins.(*ssa.MakeInterface); ok && reachMentionsTypeParam(made.X.Type()) {
				return true
			}
			for _, op := range ins.Operands(nil) {
				if callee, ok := (*op).(*ssa.Function); ok && slices.ContainsFunc(callee.TypeArgs(), reachMentionsTypeParam) {
					return true
				}
			}
		}
	}
	return slices.ContainsFunc(fn.AnonFuncs, reachReflects)
}

func reachMentionsTypeParam(t types.Type) bool {
	switch t := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Named:
		args := t.TypeArgs()
		for i := range args.Len() {
			if reachMentionsTypeParam(args.At(i)) {
				return true
			}
		}
	case *types.Struct:
		for i := range t.NumFields() {
			if reachMentionsTypeParam(t.Field(i).Type()) {
				return true
			}
		}
	case interface{ Elem() types.Type }:
		return reachMentionsTypeParam(t.Elem())
	}
	return false
}

func (s *reachFieldSets) addresses(fn *ssa.Function, key reachFieldKey, at *ssa.FieldAddr) []reachParamStore {
	var params []reachParamStore
	for _, ref := range *at.Referrers() {
		switch ref := ref.(type) {
		case *ssa.UnOp:
			continue
		case *ssa.Store:
			if param, ok := ref.Val.(*ssa.Parameter); ok {
				params = append(params, reachParamStore{key, fn, slices.Index(fn.Params, param)})
				continue
			}
			c, isConst := ref.Val.(*ssa.Const)
			if !isConst || c.Value == nil {
				break
			}
			s.add(key, reachFieldStore{c.Value, fn, ref.Pos()})
			continue
		}
		s.open[key] = true
	}
	return params
}

func (s *reachFieldSets) add(key reachFieldKey, store reachFieldStore) {
	text := store.value.Kind().String() + ":" + store.value.ExactString()
	if s.values[key] == nil {
		s.values[key] = map[string]reachFieldStore{}
	}
	old, seen := s.values[key][text]
	if !seen || cmp.Or(cmp.Compare(store.in.String(), old.in.String()), cmp.Compare(store.at, old.at)) < 0 {
		s.values[key][text] = store
	}
}

func (s *reachFieldSets) converted(from, to types.Type) {
	if reachStructOf(from) == nil && reachStructOf(to) == nil || reachMentionsTypeParam(from) || reachMentionsTypeParam(to) {
		return
	}
	s.openType(from, true, map[string]bool{})
	s.openType(to, true, map[string]bool{})
}

func reachStructOf(t types.Type) types.Type {
	if elem := reachPointee(t); elem != nil {
		t = elem
	}
	if _, ok := t.Underlying().(*types.Struct); ok {
		return t
	}
	return nil
}

func (s *reachFieldSets) openType(t types.Type, all bool, seen map[string]bool) {
	name := types.TypeString(t, nil)
	if seen[name] {
		return
	}
	seen[name] = true
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for i := range u.NumFields() {
			field := u.Field(i)
			if !all && !field.Exported() {
				continue
			}
			if key, _, ok := s.g.fieldKey(t, i); ok {
				s.open[key] = true
			}
			s.openType(field.Type(), all, seen)
		}
	case interface{ Elem() types.Type }:
		s.openType(u.Elem(), all, seen)
	}
}

func reachParamBase(v ssa.Value) (string, bool) {
	if load, ok := v.(*ssa.UnOp); ok {
		v = load.X
	}
	switch v := v.(type) {
	case *ssa.Parameter:
		return v.Name(), true
	case *ssa.Alloc:
		if param := reachSpillOf(v); param != nil {
			return param.Name(), true
		}
	case *ssa.FreeVar:
		return v.Name(), true
	}
	return "", false
}

func reachFieldBase(v ssa.Value) (string, bool) {
	if name, ok := reachParamBase(v); ok {
		return name, true
	}
	if load, ok := v.(*ssa.UnOp); ok {
		v = load.X
	}
	at, ok := v.(*ssa.FieldAddr)
	if !ok {
		return "", false
	}
	base, ok := reachFieldBase(at.X)
	if !ok {
		return "", false
	}
	if field := reachPointee(at.X.Type()).Underlying().(*types.Struct).Field(at.Field); !field.Embedded() {
		base += "." + field.Name()
	}
	return base, true
}

func (g *reachGraph) fieldRead(v ssa.Value) (ssa.Value, reachFieldKey, string, bool) {
	switch v := v.(type) {
	case *ssa.BinOp:
		if read, key, name, ok := g.fieldRead(v.X); ok {
			return read, key, name, true
		}
		return g.fieldRead(v.Y)
	case *ssa.UnOp:
		if v.Op == token.NOT {
			return g.fieldRead(v.X)
		}
		if at, ok := v.X.(*ssa.FieldAddr); ok {
			if base, ok := reachFieldBase(at.X); ok {
				if key, field, ok := g.fieldKey(reachPointee(at.X.Type()), at.Field); ok {
					return v, key, base + "." + field.Name(), true
				}
			}
		}
	}
	return nil, reachFieldKey{}, "", false
}

func reachZero(t types.Type) constant.Value {
	basic, ok := t.Underlying().(*types.Basic)
	if !ok {
		return nil
	}
	switch info := basic.Info(); {
	case info&types.IsBoolean != 0:
		return constant.MakeBool(false)
	case info&types.IsInteger != 0:
		return constant.MakeInt64(0)
	case info&types.IsString != 0:
		return constant.MakeString("")
	}
	return nil
}

func (s *reachFieldSets) possible(key reachFieldKey, t types.Type) []reachFieldStore {
	zero := reachZero(t)
	if zero == nil || s.open[key] {
		return nil
	}
	out := []reachFieldStore{{value: zero}}
	for _, text := range slices.Sorted(maps.Keys(s.values[key])) {
		out = append(out, s.values[key][text])
	}
	return out
}

func (s *reachFieldSets) decide(fn *ssa.Function, bound reachConstants, cond ssa.Value) (reachPassed, ssa.Value, bool) {
	read, key, _, ok := s.g.fieldRead(cond)
	if !ok {
		return reachPassed{}, nil, false
	}
	values := s.possible(key, read.Type())
	if values == nil {
		return reachPassed{}, nil, false
	}
	var out reachPassed
	for i, value := range values {
		result, ok := reachConstantWith(fn, bound, cond, read, reachPassed{value: value.value})
		if !ok {
			return reachPassed{}, nil, false
		}
		if i > 0 && constant.BoolVal(result.value) != constant.BoolVal(out.value) {
			return reachPassed{}, nil, false
		}
		out = result
	}
	out.in, out.at = nil, token.NoPos
	return out, read, true
}
