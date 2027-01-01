package main

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const funcFlowLimit = 4000

func (s *sqlStores) valueCalls(fn *ssa.Function) []dynamicSite {
	f := &funcFlow{s: s, seen: map[sqlValuePass]bool{}, sites: map[sqlValuePass]sqlValueSite{}}
	for _, ins := range s.uses[fn] {
		f.use(ins, fn, "", nil)
	}
	var out []dynamicSite
	for key, site := range f.sites {
		out = append(out, dynamicSite{call: key.call, how: site.how, pass: key.pass, chain: site.chain})
	}
	slices.SortFunc(out, func(a, b dynamicSite) int {
		return cmp.Or(s.cmpCalls(a.call, b.call), s.cmpCalls(a.pass, b.pass), strings.Compare(a.how, b.how),
			slices.CompareFunc(a.chain, b.chain, s.cmpCalls))
	})
	return out
}

func (s *sqlStores) cmpCalls(a, b ssa.CallInstruction) int {
	switch {
	case a == nil || b == nil:
		return cmp.Compare(sqlIsCall(a), sqlIsCall(b))
	case a == b:
		return 0
	}
	if c := s.cmpPos(a.Pos(), b.Pos(), "", ""); c != 0 {
		return c
	}
	if c := strings.Compare(a.Parent().String(), b.Parent().String()); c != 0 {
		return c
	}
	return strings.Compare(a.String(), b.String())
}

func sqlIsCall(c ssa.CallInstruction) int {
	if c == nil {
		return 0
	}
	return 1
}

type sqlValuePass struct {
	call ssa.CallInstruction
	v    ssa.Value
	pass ssa.CallInstruction
}

type sqlValueSite struct {
	how   string
	chain sqlPasses
}

type sqlPasses []ssa.CallInstruction

func (c sqlPasses) first() ssa.CallInstruction {
	if len(c) == 0 {
		return nil
	}
	return c[0]
}

type funcFlow struct {
	s     *sqlStores
	seen  map[sqlValuePass]bool
	sites map[sqlValuePass]sqlValueSite
}

func (f *funcFlow) follow(v ssa.Value, how string, chain sqlPasses) {
	key := sqlValuePass{v: v, pass: chain.first()}
	if v == nil || f.seen[key] || len(f.seen) >= funcFlowLimit {
		return
	}
	f.seen[key] = true
	if v.Referrers() == nil {
		return
	}
	for _, ins := range *v.Referrers() {
		f.use(ins, v, how, chain)
	}
}

func (f *funcFlow) use(ins ssa.Instruction, v ssa.Value, how string, chain sqlPasses) {
	at := func(what string) string {
		if how == "" {
			return what
		}
		return how + ", " + what
	}
	switch x := ins.(type) {
	case ssa.CallInstruction:
		c := x.Common()
		if c.Value == v && !c.IsInvoke() {
			if key := (sqlValuePass{call: x, pass: chain.first()}); f.sites[key].how == "" {
				f.sites[key] = sqlValueSite{at(fmt.Sprintf("called at %s", f.s.w.pos(x.Pos()))), chain}
			}
			return
		}
		callee := c.StaticCallee()
		if callee == nil || len(callee.Blocks) == 0 || len(callee.Params) != len(c.Args) {
			return
		}
		next := append(slices.Clip(chain), x)
		for i, arg := range c.Args {
			if arg == v {
				f.follow(callee.Params[i], at(fmt.Sprintf("passed to %s at %s", callee.Name(), f.s.w.pos(x.Pos()))), next)
			}
		}
	case *ssa.MakeClosure:
		fn, ok := x.Fn.(*ssa.Function)
		if !ok {
			return
		}
		if x.Fn == v {
			f.follow(x, how, chain)
			return
		}
		for i, b := range x.Bindings {
			if b == v && i < len(fn.FreeVars) {
				f.follow(fn.FreeVars[i], at("captured by "+fn.Name()), chain)
			}
		}
	case *ssa.Phi, *ssa.ChangeType:
		f.follow(x.(ssa.Value), how, chain)
	case *ssa.UnOp:
		if x.Op == token.MUL && x.X == v {
			f.follow(x, how, chain)
		}
	case *ssa.Store:
		if x.Val != v {
			return
		}
		f.stored(x.Addr, at, chain)
	case *ssa.Return:
		fn := x.Parent()
		for i, result := range x.Results {
			if result != v {
				continue
			}
			for _, site := range f.s.staticSites(fn) {
				value := site.Value()
				if value == nil {
					continue
				}
				what := at(fmt.Sprintf("returned by %s to %s", fn.Name(), f.s.w.pos(site.Pos())))
				if len(x.Results) == 1 {
					f.follow(value, what, chain)
					continue
				}
				if value.Referrers() == nil {
					continue
				}
				for _, ref := range *value.Referrers() {
					if e, ok := ref.(*ssa.Extract); ok && e.Index == i {
						f.follow(e, what, chain)
					}
				}
			}
		}
	}
}

func (f *funcFlow) stored(addr ssa.Value, at func(string) string, chain sqlPasses) {
	switch a := addr.(type) {
	case *ssa.FieldAddr:
		field := fieldOf(a.X.Type(), a.Field)
		if field == nil {
			return
		}
		what := at("stored in field " + field.Name())
		for _, call := range f.s.fieldCalls[field] {
			if key := (sqlValuePass{call: call, pass: chain.first()}); f.sites[key].how == "" {
				f.sites[key] = sqlValueSite{what + fmt.Sprintf(", called at %s", f.s.w.pos(call.Pos())), chain}
			}
		}
		for _, load := range f.s.fieldLoads[field] {
			f.follow(load, what, chain)
		}
	case *ssa.Alloc:
		f.follow(a, at("stored in local "+a.Comment), chain)
	case *ssa.FreeVar:
		f.follow(a, at("stored in captured variable "+a.Name()), chain)
	case *ssa.Global:
		what := at("stored in " + a.Name())
		for _, ins := range f.s.uses[a] {
			if load, ok := ins.(*ssa.UnOp); ok && load.Op == token.MUL && load.X == a {
				f.follow(load, what, chain)
			}
		}
	}
}

func fieldLoad(v ssa.Value) *types.Var {
	switch x := v.(type) {
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			return fieldOf(fa.X.Type(), fa.Field)
		}
	case *ssa.Field:
		return fieldOf(x.X.Type(), x.Field)
	}
	return nil
}
