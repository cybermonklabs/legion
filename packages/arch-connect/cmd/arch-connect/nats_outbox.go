package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

const (
	outboxBudget = 20000
	outboxDepth  = 48
)

func (w *world) natsOutboxSubjects(call *ssa.CallCommon, f *types.Func, args []ssa.Value) []via {
	if call == nil || f == nil || packagePath(f) != busPkg || receiver(f) != "Sender" {
		return nil
	}
	root, fields, where, ok := outboxSubjectArgument(f, args)
	if !ok {
		return nil
	}
	t := &outboxTrace{
		w: w, budget: outboxBudget, seen: map[outboxKey]bool{},
		census: map[*types.Var]*outboxFieldCensus{}, scans: map[*types.Package]*outboxPackageScan{},
	}
	t.value(root, fields, []string{where}, 0)
	return t.vias()
}

func outboxSubjectArgument(f *types.Func, args []ssa.Value) (ssa.Value, []int, string, bool) {
	params := f.Type().(*types.Signature).Params()
	if params.Len() != len(args) {
		return nil, nil, "", false
	}
	others := 0
	for i := range params.Len() {
		p := params.At(i)
		basic, ok := p.Type().Underlying().(*types.Basic)
		if !ok || basic.Info()&types.IsString == 0 {
			continue
		}
		if p.Name() == "subject" {
			return args[i], nil, fmt.Sprintf("argument %d (subject) of %s", i+1, f.FullName()), true
		}
		others++
	}
	if others > 0 {
		return nil, nil, "", false
	}
	for i := range params.Len() {
		p := params.At(i)
		st, ok := types.Unalias(p.Type()).Underlying().(*types.Struct)
		if !ok {
			continue
		}
		for j := range st.NumFields() {
			field := st.Field(j)
			if basic, ok := field.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 && field.Name() == "Topic" {
				return args[i], []int{j}, fmt.Sprintf("field Topic of argument %d (%s) of %s", i+1, p.Name(), f.FullName()), true
			}
		}
	}
	return nil, nil, "", false
}

type outboxKey struct {
	value  ssa.Value
	fields string
}

type outboxTrace struct {
	w      *world
	budget int
	seen   map[outboxKey]bool
	found  []via
	open   []via
	census map[*types.Var]*outboxFieldCensus
	scans  map[*types.Package]*outboxPackageScan
}

func (t *outboxTrace) value(v ssa.Value, fields []int, steps []string, depth int) {
	if v == nil {
		return
	}
	key := outboxKey{v, fmt.Sprint(fields)}
	if t.seen[key] {
		return
	}
	t.seen[key] = true
	if t.budget <= 0 || depth > outboxDepth {
		t.unresolved(steps, v, "the trace reached its bound")
		return
	}
	t.budget--
	switch x := peel(v).(type) {
	case *ssa.Parameter:
		t.parameter(x, fields, steps, depth)
	case *ssa.Phi:
		for _, edge := range x.Edges {
			t.value(edge, fields, steps, depth+1)
		}
	case *ssa.UnOp:
		if x.Op == token.MUL {
			t.memory(x.X, fields, x, steps, depth+1)
			return
		}
		t.leaf(x, fields, steps)
	case *ssa.Field:
		t.value(x.X, append([]int{x.Field}, fields...), steps, depth+1)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			t.returns(call.Common(), x.Index, fields, steps, depth)
			return
		}
		t.leaf(x, fields, steps)
	case *ssa.Call:
		if len(fields) == 0 && t.resolve(x, steps) {
			return
		}
		t.returns(x.Common(), 0, fields, steps, depth)
	case *ssa.Const:
		if x.Value == nil || len(fields) == 0 && x.Value.Kind() == constant.String && constant.StringVal(x.Value) == "" {
			return
		}
		t.leaf(x, fields, steps)
	default:
		t.leaf(x, fields, steps)
	}
}

func (t *outboxTrace) parameter(p *ssa.Parameter, fields []int, steps []string, depth int) {
	fn := p.Parent()
	if why := t.w.natsCallersHidden(fn); why != "" {
		t.unresolved(steps, p, fmt.Sprintf("parameter %s of %s, whose callers this trace does not all see: %s", p.Name(), fn, why))
		return
	}
	obj := fn.Object().(*types.Func)
	if reason := t.indirectCall(fn, obj); reason != "" {
		t.unresolved(steps, p, fmt.Sprintf("parameter %s of %s, whose callers are not all static: %s", p.Name(), fn, reason))
		return
	}
	index := slices.Index(fn.Params, p)
	node := t.w.graph.Nodes[fn]
	if index < 0 || node == nil || len(node.In) == 0 {
		t.unresolved(steps, p, fmt.Sprintf("parameter %s of %s has no static caller", p.Name(), fn))
		return
	}
	edges := slices.Clone(node.In)
	slices.SortStableFunc(edges, func(a, b *callgraph.Edge) int { return t.comparePos(a.Site.Pos(), b.Site.Pos()) })
	for _, edge := range edges {
		args := edge.Site.Common().Args
		step := fmt.Sprintf("parameter %s of %s from the call at %s", p.Name(), obj.Name(), t.where(edge.Site.Pos(), edge.Site.Parent()))
		if index >= len(args) {
			t.unresolved(outboxStep(steps, step), p, "the call passes no argument at this parameter's place")
			continue
		}
		t.value(args[index], fields, outboxStep(steps, step), depth+1)
	}
}

func (t *outboxTrace) memory(addr ssa.Value, fields []int, load *ssa.UnOp, steps []string, depth int) {
	switch a := addr.(type) {
	case *ssa.Alloc:
		t.local(a, fields, load, steps, depth)
	case *ssa.FieldAddr:
		if base, ok := a.X.(*ssa.Alloc); ok {
			t.local(base, append([]int{a.Field}, fields...), load, steps, depth)
			return
		}
		t.privateField(a, fields, steps, depth)
	case *ssa.IndexAddr:
		items := t.w.natsSliceAlternatives(a.X)
		if len(items) == 0 {
			t.unresolved(steps, load, "an element of a slice whose items SSA does not list")
			return
		}
		for _, item := range items {
			from := "a constant"
			if fn := item.Parent(); fn != nil {
				from = fn.Name()
			}
			step := fmt.Sprintf("element of the slice read at %s, built in %s", t.where(load.Pos(), load.Parent()), from)
			t.value(item, fields, outboxStep(steps, step), depth+1)
		}
	default:
		t.leaf(load, fields, steps)
	}
}

func (t *outboxTrace) local(alloc *ssa.Alloc, fields []int, load *ssa.UnOp, steps []string, depth int) {
	if copied := wholeCopy(alloc); copied != nil {
		t.value(copied, fields, steps, depth+1)
		return
	}
	relevant := func(field int) bool { return len(fields) == 0 || field == fields[0] }
	var candidates []*ssa.Store
	var escapes []ssa.Instruction
	kills := map[ssa.Instruction]bool{}
	for _, ref := range *alloc.Referrers() {
		switch ref := ref.(type) {
		case *ssa.Store:
			if ref.Addr == alloc {
				candidates = append(candidates, ref)
				kills[ref] = true
			} else {
				escapes = append(escapes, ref)
			}
		case *ssa.FieldAddr:
			if !relevant(ref.Field) {
				continue
			}
			for _, use := range *ref.Referrers() {
				switch use := use.(type) {
				case *ssa.Store:
					if use.Addr == ref && len(fields) > 0 {
						candidates = append(candidates, use)
						kills[use] = true
					} else {
						escapes = append(escapes, use)
					}
				case *ssa.UnOp, *ssa.DebugRef:
				default:
					escapes = append(escapes, use)
				}
			}
		case *ssa.UnOp, *ssa.DebugRef:
		default:
			escapes = append(escapes, ref)
		}
	}
	name := alloc.Comment
	for _, escape := range escapes {
		if outboxReaches(escape, load, nil) {
			t.unresolved(steps, load, fmt.Sprintf("local %s is written through an address that leaves at %s before the read", name, t.where(escape.Pos(), escape.Parent())))
			return
		}
	}
	for _, store := range candidates {
		others := map[ssa.Instruction]bool{}
		for kill := range kills {
			if kill != store {
				others[kill] = true
			}
		}
		if !outboxReaches(store, load, others) {
			continue
		}
		at := t.where(store.Pos(), store.Parent())
		if store.Addr == alloc {
			t.value(store.Val, fields, outboxStep(steps, fmt.Sprintf("local %s stored at %s", name, at)), depth+1)
		} else {
			step := fmt.Sprintf("field %s of local %s stored at %s", outboxFieldName(alloc.Type(), fields[0]), name, at)
			t.value(store.Val, fields[1:], outboxStep(steps, step), depth+1)
		}
	}
}

func (t *outboxTrace) privateField(fa *ssa.FieldAddr, fields []int, steps []string, depth int) {
	named, st := outboxNamedStruct(fa.X.Type())
	if named == nil {
		t.unresolved(steps, fa, "a field of a struct with no declared type")
		return
	}
	field := st.Field(fa.Field)
	label := named.Obj().Name() + "." + field.Name()
	if field.Exported() || named.Obj().Pkg() == nil {
		t.unresolved(steps, fa, fmt.Sprintf("field %s, which code outside its package can write", label))
		return
	}
	census := t.fieldCensus(named, fa.Field)
	for _, escape := range census.escapes {
		if outboxRelated(escape.path, fields) {
			t.unresolved(steps, fa, fmt.Sprintf("the address of field %s leaves at %s", label, t.where(escape.at.Pos(), escape.at.Parent())))
			return
		}
	}
	if census.conversion != nil {
		t.unresolved(steps, fa, fmt.Sprintf("a value of %s is converted from another type at %s", named.Obj().Name(), t.where(census.conversion.Pos(), census.conversion.Parent())))
		return
	}
	for _, write := range census.writes {
		if !outboxRelated(write.path, fields) {
			continue
		}
		at := t.where(write.store.Pos(), write.store.Parent())
		if len(write.path) > len(fields) {
			t.unresolved(steps, fa, fmt.Sprintf("a part of field %s is written at %s", label, at))
			continue
		}
		step := fmt.Sprintf("private field %s stored at %s", label, at)
		t.value(write.store.Val, fields[len(write.path):], outboxStep(steps, step), depth+1)
	}
}

func (t *outboxTrace) returns(call *ssa.CallCommon, index int, fields []int, steps []string, depth int) {
	fn := call.StaticCallee()
	if fn == nil || len(fn.Blocks) == 0 {
		t.unresolved(steps, call.Value, "the result of a call SSA does not resolve to a function body")
		return
	}
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			step := fmt.Sprintf("result of %s returned at %s", fn.Name(), t.where(ret.Pos(), fn))
			t.value(ret.Results[index], fields, outboxStep(steps, step), depth+1)
		}
	}
}

func (t *outboxTrace) leaf(v ssa.Value, fields []int, steps []string) {
	if len(fields) == 0 && t.resolve(v, steps) {
		return
	}
	reason := "SSA resolves no fixed subject token here"
	if len(fields) > 0 {
		reason = "the subject is a field of a value this trace does not follow"
	}
	t.unresolved(steps, v, reason)
}

func (t *outboxTrace) resolve(v ssa.Value, steps []string) bool {
	names := t.w.natsValues(binding{value: v}, "")
	var good []natsRendered
	var open []string
	for _, n := range names {
		if n.name != "" && outboxSubjectForm(n.name) {
			good = append(good, n)
		} else if n.how != "" {
			open = append(open, n.how)
		}
	}
	if len(good) == 0 {
		return false
	}
	chain := strings.Join(outboxStep(steps, t.describe(v)), " <- ")
	for _, n := range good {
		how := chain
		if n.how != "" {
			how += "; " + n.how
		}
		t.found = append(t.found, via{Medium: "nats", Role: "publish", Name: n.name, Pattern: natsPattern(n.name), Group: n.group, How: how})
	}
	if len(open) > 0 {
		t.unresolved(steps, v, strings.Join(natsUnique(open), "; "))
	}
	return true
}

func (t *outboxTrace) unresolved(steps []string, v ssa.Value, reason string) {
	chain := steps
	if v != nil {
		chain = outboxStep(steps, t.describe(v))
	}
	t.open = append(t.open, via{Medium: "nats", Role: "publish", How: strings.Join(chain, " <- "), Open: "a possible subject stays open: " + reason})
}

func (t *outboxTrace) describe(v ssa.Value) string {
	if call, ok := v.(*ssa.Call); ok {
		if fn := call.Common().StaticCallee(); fn != nil {
			return fmt.Sprintf("call of %s at %s", fn.Name(), t.where(call.Pos(), call.Parent()))
		}
	}
	return "value at " + t.where(v.Pos(), v.Parent())
}

func (t *outboxTrace) vias() []via {
	var out []via
	seen := map[string]bool{}
	names := map[string]bool{}
	for _, v := range t.found {
		key := v.Name + "\x00" + v.Group + "\x00" + v.How
		if seen[key] {
			continue
		}
		seen[key] = true
		names[v.Name] = true
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b via) int { return strings.Compare(a.Name, b.Name) })
	for i := range out {
		out[i].How = fmt.Sprintf("one of %d possible subjects this send can carry, not a guaranteed delivery: %s", len(names), out[i].How)
	}
	opened := map[string]bool{}
	for _, v := range t.open {
		key := v.Open + "\x00" + v.How
		if opened[key] {
			continue
		}
		opened[key] = true
		out = append(out, v)
	}
	return out
}

type outboxFieldWrite struct {
	store *ssa.Store
	path  []int
}

type outboxFieldEscape struct {
	at   ssa.Instruction
	path []int
}

type outboxFieldCensus struct {
	writes     []outboxFieldWrite
	escapes    []outboxFieldEscape
	conversion ssa.Instruction
}

func (t *outboxTrace) fieldCensus(named *types.Named, index int) *outboxFieldCensus {
	field := named.Underlying().(*types.Struct).Field(index)
	if c, ok := t.census[field]; ok {
		return c
	}
	c := &outboxFieldCensus{}
	t.census[field] = c
	for _, fn := range t.packageScan(named.Obj().Pkg()).functions {
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				switch ins := ins.(type) {
				case *ssa.FieldAddr:
					if x, _ := outboxNamedStruct(ins.X.Type()); ins.Field == index && x != nil && types.Identical(x, named) {
						t.fieldUses(c, ins, nil)
					}
				case *ssa.ChangeType:
					if c.conversion == nil && outboxConverts(ins.X.Type(), ins.Type(), named) {
						c.conversion = ins
					}
				case *ssa.Convert:
					if c.conversion == nil && outboxConverts(ins.X.Type(), ins.Type(), named) {
						c.conversion = ins
					}
				}
			}
		}
	}
	slices.SortStableFunc(c.writes, func(a, b outboxFieldWrite) int { return t.comparePos(a.store.Pos(), b.store.Pos()) })
	slices.SortStableFunc(c.escapes, func(a, b outboxFieldEscape) int { return t.comparePos(a.at.Pos(), b.at.Pos()) })
	return c
}

func (t *outboxTrace) fieldUses(c *outboxFieldCensus, addr *ssa.FieldAddr, path []int) {
	for _, use := range *addr.Referrers() {
		switch use := use.(type) {
		case *ssa.Store:
			if use.Addr == addr {
				c.writes = append(c.writes, outboxFieldWrite{use, slices.Clone(path)})
			} else {
				c.escapes = append(c.escapes, outboxFieldEscape{use, slices.Clone(path)})
			}
		case *ssa.FieldAddr:
			t.fieldUses(c, use, append(slices.Clone(path), use.Field))
		case *ssa.UnOp:
			if use.Op != token.MUL {
				c.escapes = append(c.escapes, outboxFieldEscape{use, slices.Clone(path)})
			}
		case *ssa.DebugRef:
		default:
			c.escapes = append(c.escapes, outboxFieldEscape{use, slices.Clone(path)})
		}
	}
}

type outboxPackageScan struct {
	functions []*ssa.Function
	values    map[*ssa.Function]ssa.Instruction
}

func (t *outboxTrace) packageScan(pkg *types.Package) *outboxPackageScan {
	if scan, ok := t.scans[pkg]; ok {
		return scan
	}
	scan := &outboxPackageScan{values: map[*ssa.Function]ssa.Instruction{}}
	t.scans[pkg] = scan
	seen := map[*ssa.Function]bool{}
	var add func(*ssa.Function)
	add = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		scan.functions = append(scan.functions, fn)
		for _, anon := range fn.AnonFuncs {
			add(anon)
		}
	}
	var members *ssa.Package
	for obj, fn := range t.w.functions {
		if obj.Pkg() == pkg {
			add(fn)
			if fn.Pkg != nil {
				members = fn.Pkg
			}
		}
	}
	if members != nil {
		add(members.Func("init"))
	}
	slices.SortStableFunc(scan.functions, func(a, b *ssa.Function) int {
		if c := t.comparePos(a.Pos(), b.Pos()); c != 0 {
			return c
		}
		return strings.Compare(a.String(), b.String())
	})
	var operands []*ssa.Value
	for _, fn := range scan.functions {
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				operands = ins.Operands(operands[:0])
				for _, op := range operands {
					callee, ok := (*op).(*ssa.Function)
					if !ok {
						continue
					}
					if call, ok := ins.(ssa.CallInstruction); ok && !call.Common().IsInvoke() && op == &call.Common().Value {
						continue
					}
					if _, known := scan.values[callee]; !known {
						scan.values[callee] = ins
					}
				}
			}
		}
	}
	return scan
}

func (t *outboxTrace) indirectCall(fn *ssa.Function, obj *types.Func) string {
	pkg := obj.Pkg()
	if pkg == nil {
		return "it has no package"
	}
	if at, ok := t.packageScan(pkg).values[fn]; ok {
		return fmt.Sprintf("it is used as a value at %s", t.where(at.Pos(), at.Parent()))
	}
	if obj.Type().(*types.Signature).Recv() == nil {
		return ""
	}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		tn, ok := scope.Lookup(name).(*types.TypeName)
		if !ok {
			continue
		}
		iface, ok := tn.Type().Underlying().(*types.Interface)
		if !ok {
			continue
		}
		for i := range iface.NumMethods() {
			if m := iface.Method(i); m.Name() == obj.Name() && types.Identical(m.Type(), obj.Type()) {
				return fmt.Sprintf("interface %s declares method %s", tn.Name(), m.Name())
			}
		}
	}
	return ""
}

func (t *outboxTrace) where(p token.Pos, fn *ssa.Function) string {
	if !p.IsValid() {
		if fn != nil {
			return fn.String()
		}
		return "an unpositioned value"
	}
	pos := t.w.fset.PositionFor(p, false)
	name := filepath.Base(pos.Filename)
	if f, ok := t.w.natsSourceFile(p); ok {
		name = f.name
	}
	return name + ":" + strconv.Itoa(pos.Line)
}

func (t *outboxTrace) comparePos(a, b token.Pos) int {
	pa, pb := t.w.fset.PositionFor(a, false), t.w.fset.PositionFor(b, false)
	if c := strings.Compare(pa.Filename, pb.Filename); c != 0 {
		return c
	}
	return pa.Offset - pb.Offset
}

func outboxReaches(from, to ssa.Instruction, kills map[ssa.Instruction]bool) bool {
	start, end := from.Block(), to.Block()
	if start == nil || end == nil {
		return true
	}
	if start.Parent() != end.Parent() {
		return true
	}
	scan := func(instrs []ssa.Instruction) (found, stopped bool) {
		for _, ins := range instrs {
			if ins == to {
				return true, true
			}
			if kills[ins] {
				return false, true
			}
		}
		return false, false
	}
	index := slices.Index(start.Instrs, from)
	if index < 0 {
		return true
	}
	if found, stopped := scan(start.Instrs[index+1:]); found || stopped {
		return found
	}
	seen := map[*ssa.BasicBlock]bool{}
	queue := slices.Clone(start.Succs)
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if seen[block] {
			continue
		}
		seen[block] = true
		found, stopped := scan(block.Instrs)
		if found {
			return true
		}
		if !stopped {
			queue = append(queue, block.Succs...)
		}
	}
	return false
}

func outboxStep(steps []string, step string) []string {
	return append(slices.Clip(steps), step)
}

func outboxRelated(a, b []int) bool {
	n := min(len(a), len(b))
	return slices.Equal(a[:n], b[:n])
}

func outboxNamedStruct(t types.Type) (*types.Named, *types.Struct) {
	ptr, ok := types.Unalias(t).Underlying().(*types.Pointer)
	if !ok {
		return nil, nil
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok {
		return nil, nil
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return nil, nil
	}
	return named, st
}

func outboxFieldName(t types.Type, index int) string {
	t = types.Unalias(t)
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if st, ok := t.Underlying().(*types.Struct); ok && index >= 0 && index < st.NumFields() {
		return st.Field(index).Name()
	}
	return fmt.Sprint(index)
}

func outboxConverts(from, to types.Type, named *types.Named) bool {
	target := types.Unalias(to)
	if ptr, ok := target.Underlying().(*types.Pointer); ok {
		target = types.Unalias(ptr.Elem())
	}
	return types.Identical(target, named) && !types.Identical(from, to)
}

func outboxSubjectForm(name string) bool {
	tokens := strings.Split(name, ".")
	for i, token := range tokens {
		if token == "" || strings.ContainsAny(token, " \t\r\n") ||
			(token != "*" && token != ">" && strings.ContainsAny(token, "*>")) ||
			(token == ">" && i != len(tokens)-1) {
			return false
		}
	}
	return true
}
