package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

func (s *sqlStores) batchEnd(r *row, queue ssa.CallInstruction, queued end, statement statementVia) statementVia {
	var ends []end
	for _, send := range s.batchSendCalls(queue) {
		if e, ok := s.w.callSite(send); ok {
			ends = append(ends, e)
		}
	}
	at := fmt.Sprintf("%s:%d:%d", queued.File, queued.Line, queued.Col)
	where := fmt.Sprintf("the statement is queued at %s (%s)", at, calleeName(queue.Common()))
	r.Join.Detail += "; queued at " + at
	if len(ends) == 0 {
		statement.how = joinNonEmpty("; ", where, statement.how)
		statement.endOpen = "no call the analysis finds sends the batch the statement is queued into, so the end is the queue call"
		return statement
	}
	r.From = ends
	statement.how = joinNonEmpty("; ", where+" into the batch the end sends", statement.how)
	return statement
}

func sqlBatchQueue(f *types.Func) bool {
	pkg, recv, name := packagePath(f), receiver(f), f.Name()
	return pkg == pgxPkg && recv == "Batch" && name == "Queue" ||
		pkg == storePkg && recv == "WriteBatch" && (name == "Queue" || name == "QueueBuilt")
}

func sqlWrapperStatement(v ssa.Value) bool {
	p, ok := peel(v).(*ssa.Parameter)
	if !ok {
		return false
	}
	obj, ok := p.Parent().Object().(*types.Func)
	return ok && queryArgument(obj) >= 0
}

const sqlBatchSendDepth = 8

func (s *sqlStores) batchSendCalls(queue ssa.CallInstruction) []ssa.CallInstruction {
	recv := receiverOf(queue.Common())
	if recv == nil {
		return nil
	}
	out, _ := s.sendsOf(recv, sqlBatchSendDepth, map[ssa.Value]bool{})
	slices.SortFunc(out, s.cmpCalls)
	return slices.CompactFunc(out, func(a, b ssa.CallInstruction) bool { return a == b })
}

func (s *sqlStores) sendsOf(v ssa.Value, depth int, active map[ssa.Value]bool) ([]ssa.CallInstruction, bool) {
	v = peel(v)
	if v == nil {
		return nil, false
	}
	if depth == 0 || active[v] {
		return nil, true
	}
	if known, ok := s.sends[v]; ok {
		return known, false
	}
	active[v] = true
	out, cut := s.sendsStep(v, depth, active)
	delete(active, v)
	if !cut {
		s.sends[v] = out
	}
	return out, cut
}

func (s *sqlStores) sendsStep(v ssa.Value, depth int, active map[ssa.Value]bool) ([]ssa.CallInstruction, bool) {
	var out []ssa.CallInstruction
	cut := false
	add := func(calls []ssa.CallInstruction, c bool) {
		out = append(out, calls...)
		cut = cut || c
	}
	switch x := v.(type) {
	case *ssa.Alloc:
		return s.valueSends(x, depth, map[ssa.Value]bool{}), false
	case *ssa.FieldAddr:
		add(s.sendsOf(x.X, depth-1, active))
	case *ssa.UnOp:
		if a, ok := x.X.(*ssa.Alloc); ok && x.Op == token.MUL {
			for _, st := range cellStores(a) {
				add(s.sendsOf(st.Val, depth-1, active))
			}
		}
	case *ssa.FreeVar:
		fn := x.Parent()
		index := slices.Index(fn.FreeVars, x)
		for _, ins := range s.uses[fn] {
			if mc, ok := ins.(*ssa.MakeClosure); ok && mc.Fn == fn && index >= 0 && index < len(mc.Bindings) {
				add(s.sendsOf(mc.Bindings[index], depth-1, active))
			}
		}
	case *ssa.Parameter:
		fn := x.Parent()
		index := slices.Index(fn.Params, x)
		for _, site := range s.staticSites(fn) {
			if args := site.Common().Args; index >= 0 && index < len(args) {
				add(s.sendsOf(args[index], depth-1, active))
			}
		}
		for _, d := range s.dynamicSites(fn) {
			args := d.call.Common().Args
			at := index - d.skip
			if at < 0 || at >= len(args) {
				continue
			}
			sends, c := s.sendsOf(args[at], depth-1, active)
			cut = cut || c
			if len(sends) == 0 {
				continue
			}
			if d.pass != nil {
				out = append(out, d.pass)
				continue
			}
			out = append(out, sends...)
		}
	}
	slices.SortFunc(out, s.cmpCalls)
	return slices.CompactFunc(out, func(a, b ssa.CallInstruction) bool { return a == b }), cut
}

func (s *sqlStores) valueSends(v ssa.Value, depth int, seen map[ssa.Value]bool) []ssa.CallInstruction {
	if v == nil || depth == 0 || seen[v] {
		return nil
	}
	seen[v] = true
	var out []ssa.CallInstruction
	for _, call := range s.callsTaking(v, 3, map[ssa.Value]bool{}) {
		c := call.Common()
		operands := c.Args
		if c.IsInvoke() {
			operands = append([]ssa.Value{c.Value}, operands...)
		}
		for _, op := range operands {
			if !s.batchType(op.Type()) && s.isHandle(op.Type()) {
				out = append(out, call)
				break
			}
		}
	}
	if v.Referrers() == nil {
		return out
	}
	for _, ref := range *v.Referrers() {
		ret, ok := ref.(*ssa.Return)
		if !ok {
			continue
		}
		index := slices.Index(ret.Results, v)
		for _, site := range s.staticSites(ret.Parent()) {
			value := site.Value()
			if value == nil {
				continue
			}
			if len(ret.Results) == 1 {
				out = append(out, s.valueSends(value, depth-1, seen)...)
				continue
			}
			if value.Referrers() == nil {
				continue
			}
			for _, use := range *value.Referrers() {
				if e, ok := use.(*ssa.Extract); ok && e.Index == index {
					out = append(out, s.valueSends(e, depth-1, seen)...)
				}
			}
		}
	}
	return out
}
