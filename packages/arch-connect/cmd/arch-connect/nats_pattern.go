package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (w *world) natsValue(v ssa.Value, field string) (name, group, how string) {
	names := w.natsValues(binding{value: v}, field)
	if len(names) == 0 {
		return "", "", ""
	}
	return names[0].name, names[0].group, names[0].how
}

type natsRendered struct{ name, group, how string }

const natsUnionLimit = 16

func (w *world) natsValues(b binding, field string) []natsRendered {
	v := b.value
	if v == nil {
		return nil
	}
	var fields []int
	var exact string
	var fixed bool
	if field == "" {
		exact, fixed = w.evaluator().text(b, nil)
	} else {
		index, ok := subjectFieldIndex(peel(v).Type(), field)
		if !ok {
			return []natsRendered{{how: "the value has no field " + field}}
		}
		fields = []int{index}
		exact, fixed = w.evaluator().text(b, fields)
	}
	s := &subjectEval{evaluator: w.evaluator()}
	value, ok := s.shape(b, fields)
	if fixed && exact != "" {
		if text, whole := value.literal(); !ok || !whole || text != exact {
			value = subjectFixed(exact)
		}
		return []natsRendered{{exact, value.group(exact), value.how("SSA resolves the value to the constant " + strconv.Quote(exact))}}
	}
	value, ok = w.natsFieldWritesRetry(b, fields, value, ok)
	if !ok {
		return []natsRendered{{how: value.how("")}}
	}
	all, open := value.renderAll()
	var names []natsRendered
	for _, n := range all {
		if !slices.ContainsFunc(names, func(m natsRendered) bool { return m.name == n.name }) {
			names = append(names, n)
		}
	}
	var reasons []string
	for _, o := range open {
		reasons = append(reasons, o.how)
	}
	reasons = natsUnique(reasons)
	if len(names) == 0 {
		return []natsRendered{{how: strings.Join(reasons, "; ")}}
	}
	if len(reasons) > 0 {
		names = append(names, natsRendered{how: "on other paths the value is not named: " + strings.Join(reasons, "; ")})
	}
	return names
}

type subjectPiece struct {
	text     string
	hole     bool
	token    bool
	label    string
	constant *types.Const
	cycle    bool
}

type subjectShape struct {
	pieces []subjectPiece
	facts  []string
	alts   []subjectShape
	open   string
	never  bool
}

type subjectAlt struct {
	b        binding
	fields   []int
	nonEmpty bool
}

type subjectSlot struct {
	value  ssa.Value
	fields []int
	store  *ssa.Store
}

type subjectEval struct {
	*evaluator
	decided         []string
	refine          func(binding) (subjectShape, bool)
	natsCallerHops  int
	natsReader      *ssa.UnOp
	natsFieldActive map[natsFieldKey]bool
	natsFieldWrites bool
	natsLoopValues  map[*frame]map[ssa.Value]subjectShape
}

const (
	natsCallerDepth = 4
	natsCallerLimit = 64
)

func (s *subjectEval) natsCallers(p *ssa.Parameter, fields []int) (subjectShape, bool) {
	if s.natsCallerHops >= natsCallerDepth {
		return subjectShape{}, false
	}
	args, why := s.w.natsCallerArgs(p)
	if why != "" || len(args) == 0 || len(args) > natsCallerLimit {
		return subjectShape{}, false
	}
	s.natsCallerHops++
	defer func() { s.natsCallerHops-- }()
	var sites []natsCallSite
	if len(fields) == 0 && subjectIsString(p.Type()) {
		sites = s.w.natsCallSites(p.Parent())
	}
	alts := make([]subjectAlt, len(args))
	for i, arg := range args {
		alts[i] = subjectAlt{b: arg, fields: fields}
		if len(sites) == len(args) && natsGuardedNonEmpty(arg.value, sites[i].site.Block()) {
			alts[i].nonEmpty = true
		}
	}
	value, ok := s.oneOf(alts, true)
	if !ok {
		return subjectShape{}, false
	}
	value.facts = append(slices.Clone(value.facts), fmt.Sprintf("parameter %s of %s takes what each of its %d calls passes (every caller is in the analyzed code)", p.Name(), p.Parent().String(), len(args)))
	return value, true
}

func subjectFixed(text string) subjectShape {
	return subjectShape{pieces: []subjectPiece{{text: text}}}
}

func subjectHole(label, fact string, token bool) subjectShape {
	return subjectShape{pieces: []subjectPiece{{hole: true, token: token, label: label}}, facts: []string{fact}}
}

func subjectFail(reason string) (subjectShape, bool) {
	return subjectShape{facts: []string{reason}}, false
}

func (s *subjectEval) shape(b binding, fields []int) (subjectShape, bool) {
	if b.value == nil {
		return subjectFail("SSA gives no value")
	}
	if p := peel(b.value); p != b.value {
		return s.shape(binding{p, b.frame}, fields)
	}
	if value, ok := s.natsLoopValues[b.frame][b.value]; ok {
		return value, true
	}
	if b.frame != nil {
		if bound, ok := b.frame.params[b.value]; ok {
			if proof := b.frame.natsToken[b.value]; proof != "" && len(fields) == 0 {
				return s.natsTokenBound(bound, b.value, proof)
			}
			if b.frame.nonEmpty[b.value] && len(fields) == 0 {
				return s.oneOf([]subjectAlt{{b: bound, nonEmpty: true}}, true)
			}
			return s.shape(bound, fields)
		}
	}
	if s.refine != nil && len(fields) == 0 && subjectIsString(b.value.Type()) {
		if resolved, ok := s.refine(b); ok {
			return resolved, true
		}
	}
	if s.budget <= 0 || s.active[b.value] {
		value := subjectHole("value", "a value that repeats or runs past the evaluation budget is taken as known only at run time", false)
		value.pieces[0].cycle = true
		return value, true
	}
	s.budget--
	s.active[b.value] = true
	defer delete(s.active, b.value)
	follow := func(v ssa.Value) (subjectShape, bool) { return s.shape(binding{v, b.frame}, fields) }
	switch v := b.value.(type) {
	case *ssa.Const:
		return s.constant(v, fields)
	case *ssa.BinOp:
		if len(fields) == 0 && v.Op == token.ADD && subjectIsString(v.Type()) {
			left, ok := follow(v.X)
			if !ok {
				return left, false
			}
			right, ok := follow(v.Y)
			if !ok {
				return right, false
			}
			return s.named(left, v, true).concat(s.named(right, v, false))
		}
	case *ssa.Phi:
		if edge := phiEdge(v, b.frame); edge != nil {
			return follow(edge)
		}
		if alts, ok := s.natsPhiByResult(v, b.frame, fields); ok {
			return s.oneOf(alts, true)
		}
		if value, ok := s.natsRangeUnrolled(v, b, fields); ok {
			return value, true
		}
		alts := make([]subjectAlt, len(v.Edges))
		for i, edge := range v.Edges {
			alts[i] = subjectAlt{b: binding{edge, b.frame}, fields: fields, nonEmpty: len(fields) == 0 && natsEdgeNonEmpty(v, i)}
		}
		return s.oneOf(alts, true)
	case *ssa.Convert:
		if subjectIsString(v.Type()) && subjectIsString(v.X.Type()) {
			return follow(v.X)
		}
	case *ssa.Field:
		return s.natsFieldRead(binding{v.X, b.frame}, v.Field, fields)
	case *ssa.FieldAddr:
		return s.natsFieldRead(binding{v.X, b.frame}, v.Field, fields)
	case *ssa.UnOp:
		if v.Op == token.MUL {
			reader := s.natsReader
			s.natsReader = v
			value, ok := follow(v.X)
			s.natsReader = reader
			return value, ok
		}
	case *ssa.IndexAddr:
		if items, at, ok := s.natsFixedItems(binding{v.X, b.frame}); ok {
			return s.natsItems(items, at, fields)
		}
		if value, ok := s.natsSplitElement(v.X, v.Index, fields); ok {
			return value, true
		}
	case *ssa.Index:
		if items, at, ok := s.natsFixedItems(binding{v.X, b.frame}); ok {
			return s.natsItems(items, at, fields)
		}
	case *ssa.Alloc:
		return s.memory(v, b.frame, fields)
	case *ssa.Global:
		if values, ok := s.w.stored(v, fields); ok {
			return s.shape(binding{value: values[0]}, nil)
		}
	case *ssa.Call:
		return s.call(v.Common(), 0, b.frame, fields, v.Block())
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return s.call(call.Common(), v.Index, b.frame, fields, call.Block())
		}
	case *ssa.Parameter:
		if value, ok := s.natsCallers(v, fields); ok {
			return value, true
		}
		if why := s.w.natsOutsideCaller(v.Parent()); why != "" {
			value := s.unknown(b.value, fields)
			value.facts = append(value.facts, "not every caller is in the analyzed code: "+why)
			return value, true
		}
	case *ssa.FreeVar:
		if bound := natsClosureBindings(v); len(bound) > 0 {
			alts := make([]subjectAlt, len(bound))
			for i, value := range bound {
				alts[i] = subjectAlt{b: binding{value: value}, fields: fields}
			}
			value, ok := s.oneOf(alts, true)
			value.facts = append(slices.Clone(value.facts), fmt.Sprintf("captured variable %s of %s is what each of its %d closures binds", v.Name(), v.Parent().String(), len(bound)))
			return value, ok
		}
	}
	return s.unknown(b.value, fields), true
}

func (s *subjectEval) constant(c *ssa.Const, fields []int) (subjectShape, bool) {
	if len(fields) == 0 {
		if c.Value != nil && c.Value.Kind() == constant.String {
			return subjectFixed(constant.StringVal(c.Value)), true
		}
		return subjectFail("the constant " + c.String() + " is not a string")
	}
	if _, pointer := c.Type().Underlying().(*types.Pointer); pointer && c.IsNil() {
		return subjectShape{facts: []string{"a path reads a field through the nil pointer " + c.String() + ", which panics"}, never: true}, false
	}
	if c.Value == nil {
		if t, ok := subjectFieldType(c.Type(), fields); ok && subjectIsString(t) {
			value := subjectFixed("")
			value.facts = []string{"the zero value leaves field " + strings.TrimPrefix(subjectFieldPath(c.Type(), fields), ".") + " empty"}
			return value, true
		}
	}
	return subjectFail("the constant " + c.String() + " has no string field there")
}

func (s *subjectEval) named(value subjectShape, op *ssa.BinOp, left bool) subjectShape {
	operand := op.Y
	if left {
		operand = op.X
	}
	if _, ok := operand.(*ssa.Const); !ok || len(value.pieces) != 1 || value.pieces[0].hole {
		return value
	}
	c := s.w.subjectConstant(op.Pos(), left)
	if c == nil || c.Pkg() == nil {
		return value
	}
	value.pieces = []subjectPiece{{text: value.pieces[0].text, constant: c}}
	value.facts = append(slices.Clone(value.facts), fmt.Sprintf("constant %s.%s (%s)", c.Pkg().Name(), c.Name(), s.w.subjectAt(c.Pos())))
	return value
}

func (s *subjectEval) memory(a *ssa.Alloc, f *frame, fields []int) (subjectShape, bool) {
	if copied := wholeCopy(a); copied != nil {
		return s.shape(binding{copied, f}, fields)
	}
	slots, ok := subjectWrites(a, fields)
	if !ok {
		return s.unknown(a, fields), true
	}
	reader := s.natsReader
	s.natsReader = nil
	if reached, ok := natsReaching(reader, a, slots); ok {
		alts := make([]subjectAlt, len(reached))
		for i, slot := range reached {
			alts[i] = subjectAlt{b: binding{slot.value, f}, fields: slot.fields}
		}
		value, ok := s.oneOf(alts, true)
		value.facts = append(slices.Clone(value.facts), fmt.Sprintf("the read at %s sees %d of the %d writes of the variable", s.w.subjectAt(reader.Pos()), len(reached), len(slots)))
		return value, ok
	}
	if len(slots) == 0 {
		if ptr, isPtr := a.Type().Underlying().(*types.Pointer); isPtr {
			if t, ok := subjectFieldType(ptr.Elem(), fields); ok && subjectIsString(t) {
				what := "the variable"
				if path := subjectFieldPath(ptr.Elem(), fields); path != "" {
					what = "field " + strings.TrimPrefix(path, ".")
				}
				value := subjectFixed("")
				value.facts = []string{fmt.Sprintf("nothing writes %s of the value made at %s, so it is empty", what, s.w.subjectAt(a.Pos()))}
				return value, true
			}
		}
		return s.unknown(a, fields), true
	}
	if last, ok := natsLastWrite(a, slots); ok {
		slots = []subjectSlot{last}
	}
	alts := make([]subjectAlt, len(slots))
	for i, slot := range slots {
		alts[i] = subjectAlt{b: binding{slot.value, f}, fields: slot.fields}
	}
	return s.oneOf(alts, false)
}

func natsLastWrite(a *ssa.Alloc, slots []subjectSlot) (subjectSlot, bool) {
	if len(slots) < 2 || slots[0].store == nil {
		return subjectSlot{}, false
	}
	block := slots[0].store.Block()
	last, lastAt := slots[0], -1
	for _, slot := range slots {
		if slot.store == nil || slot.store.Block() != block {
			return subjectSlot{}, false
		}
		if at := slices.Index(block.Instrs, ssa.Instruction(slot.store)); at > lastAt {
			last, lastAt = slot, at
		}
	}
	var reads func(v ssa.Value) bool
	reads = func(v ssa.Value) bool {
		for _, ref := range natsReferrers(v) {
			switch x := ref.(type) {
			case *ssa.Store, *ssa.DebugRef:
			case *ssa.FieldAddr:
				if !reads(x) {
					return false
				}
			default:
				in := ref.Block()
				if in == block && slices.Index(block.Instrs, ref) < lastAt || in != block && !block.Dominates(in) {
					return false
				}
			}
		}
		return true
	}
	if !reads(a) {
		return subjectSlot{}, false
	}
	return last, true
}

func natsReaching(read *ssa.UnOp, a *ssa.Alloc, slots []subjectSlot) ([]subjectSlot, bool) {
	if read == nil || len(slots) == 0 || read.Parent() != a.Parent() {
		return nil, false
	}
	base := read.X
	for {
		addr, ok := base.(*ssa.FieldAddr)
		if !ok {
			break
		}
		base = addr.X
	}
	if base != ssa.Value(a) {
		return nil, false
	}
	last := map[*ssa.BasicBlock]int{}
	for i, slot := range slots {
		if slot.store == nil || slot.store.Parent() != a.Parent() {
			return nil, false
		}
		block := slot.store.Block()
		at := slices.Index(block.Instrs, ssa.Instruction(slot.store))
		if j, ok := last[block]; !ok || at > slices.Index(block.Instrs, ssa.Instruction(slots[j].store)) {
			last[block] = i
		}
	}
	home := read.Block()
	readAt := slices.Index(home.Instrs, ssa.Instruction(read))
	before, beforeAt := -1, -1
	for i, slot := range slots {
		if slot.store.Block() != home {
			continue
		}
		if at := slices.Index(home.Instrs, ssa.Instruction(slot.store)); at < readAt && at > beforeAt {
			before, beforeAt = i, at
		}
	}
	if before >= 0 {
		return []subjectSlot{slots[before]}, true
	}
	var out []subjectSlot
	seen := map[*ssa.BasicBlock]bool{}
	queue := slices.Clone(home.Preds)
	if len(queue) == 0 {
		return nil, false
	}
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if seen[block] {
			continue
		}
		seen[block] = true
		if i, ok := last[block]; ok {
			out = append(out, slots[i])
			continue
		}
		if len(block.Preds) == 0 {
			return nil, false
		}
		queue = append(queue, block.Preds...)
	}
	slices.SortFunc(out, func(x, y subjectSlot) int { return cmp.Compare(x.store.Pos(), y.store.Pos()) })
	return out, true
}

func subjectWrites(addr ssa.Value, fields []int) ([]subjectSlot, bool) {
	refs := addr.Referrers()
	if refs == nil {
		return nil, false
	}
	var out []subjectSlot
	for _, ins := range *refs {
		switch x := ins.(type) {
		case *ssa.Store:
			if x.Addr != addr {
				return nil, false
			}
			out = append(out, subjectSlot{x.Val, fields, x})
		case *ssa.FieldAddr:
			if len(fields) == 0 {
				return nil, false
			}
			if x.Field != fields[0] {
				continue
			}
			more, ok := subjectWrites(x, fields[1:])
			if !ok {
				return nil, false
			}
			out = append(out, more...)
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return nil, false
			}
		case *ssa.DebugRef:
		case *ssa.MakeClosure:
			fn, _ := x.Fn.(*ssa.Function)
			for i, bound := range x.Bindings {
				if bound != addr {
					continue
				}
				if fn == nil || i >= len(fn.FreeVars) {
					return nil, false
				}
				more, ok := subjectWrites(fn.FreeVars[i], fields)
				if !ok {
					return nil, false
				}
				out = append(out, more...)
			}
		case ssa.CallInstruction:
			f, _ := callTarget(x.Common())
			if packagePath(f) == natsPkg || packagePath(f) == jetstreamPkg || natsSendsItsMessage(f) {
				continue
			}
			if natsCallWrites(x.Common(), addr, fields, 0) {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return out, true
}

func natsClosureBindings(v *ssa.FreeVar) []ssa.Value {
	fn := v.Parent()
	index := slices.Index(fn.FreeVars, v)
	if index < 0 {
		return nil
	}
	var out []ssa.Value
	for _, ref := range natsReferrers(fn) {
		made, ok := ref.(*ssa.MakeClosure)
		if !ok || made.Fn != ssa.Value(fn) || index >= len(made.Bindings) {
			return nil
		}
		out = append(out, made.Bindings[index])
	}
	return out
}

func natsCallWrites(c *ssa.CallCommon, ptr ssa.Value, fields []int, depth int) bool {
	callee := c.StaticCallee()
	if callee == nil || len(callee.Blocks) == 0 || depth >= 4 {
		return true
	}
	args := c.Args
	if len(args) != len(callee.Params) {
		return true
	}
	for i, arg := range args {
		if arg == ptr && natsPointerWrites(callee.Params[i], fields, depth+1) {
			return true
		}
	}
	return false
}

func natsPointerWrites(v ssa.Value, fields []int, depth int) bool {
	refs := v.Referrers()
	if refs == nil {
		return true
	}
	for _, ins := range *refs {
		switch x := ins.(type) {
		case *ssa.FieldAddr:
			if len(fields) == 0 {
				return true
			}
			if x.Field == fields[0] && natsPointerWrites(x, fields[1:], depth) {
				return true
			}
		case *ssa.UnOp:
			if x.Op != token.MUL {
				return true
			}
		case *ssa.DebugRef:
		case ssa.CallInstruction:
			if x.Common().IsInvoke() && x.Common().Value == v {
				return true
			}
			f, _ := callTarget(x.Common())
			if packagePath(f) == natsPkg || packagePath(f) == jetstreamPkg {
				continue
			}
			if natsCallWrites(x.Common(), v, fields, depth) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func (s *subjectEval) oneOf(alts []subjectAlt, union bool) (subjectShape, bool) {
	if len(alts) == 0 {
		return subjectFail("no path gives the value")
	}
	var values []subjectShape
	var failed, never subjectShape
	shaped, nevers := 0, 0
	for _, alt := range alts {
		value, ok := s.shape(alt.b, alt.fields)
		if ok && alt.nonEmpty {
			if value, ok = value.natsWithoutEmpty(); !ok {
				continue
			}
		}
		if !ok && value.never {
			never = value
			nevers++
			continue
		}
		if !ok {
			if !union {
				return value, false
			}
			failed = value
			value = subjectShape{open: strings.Join(natsUnique(value.facts), "; ")}
		} else {
			shaped++
		}
		values = append(values, value)
	}
	if len(values) == 0 && nevers > 0 {
		return never, false
	}
	if shaped == 0 {
		return failed, false
	}
	first := values[0]
	if nevers > 0 {
		values[0].facts = append(slices.Clone(first.facts), fmt.Sprintf("drops %d path(s) that read a field through a nil pointer, which panics", nevers))
		first = values[0]
	}
	for _, value := range values[1:] {
		if value.key() == first.key() {
			first.facts = append(slices.Clone(first.facts), value.facts...)
			continue
		}
		if !union {
			return subjectFail(fmt.Sprintf("the value is %s on one path and %s on another, and one name cannot hold both",
				strconv.Quote(first.display()), strconv.Quote(value.display())))
		}
		return natsUnion(values)
	}
	return first, true
}

func natsUnion(values []subjectShape) (subjectShape, bool) {
	var out subjectShape
	index := map[string]int{}
	for _, value := range values {
		for _, alt := range value.expand() {
			if len(value.alts) > 0 {
				alt.facts = append(slices.Clone(alt.facts), value.facts...)
			}
			if i, ok := index[alt.key()]; ok {
				out.alts[i].facts = append(slices.Clone(out.alts[i].facts), alt.facts...)
				continue
			}
			index[alt.key()] = len(out.alts)
			out.alts = append(out.alts, alt)
		}
	}
	if len(out.alts) > natsUnionLimit {
		return subjectFail(fmt.Sprintf("the value takes more than %d names on its paths, for example %s", natsUnionLimit, strconv.Quote(out.alts[0].display())))
	}
	if len(out.alts) == 1 {
		return out.alts[0], true
	}
	return out, true
}

func (s subjectShape) expand() []subjectShape {
	if len(s.alts) > 0 {
		return s.alts
	}
	return []subjectShape{s}
}

func (s *subjectEval) natsFixedItems(b binding) ([]binding, string, bool) {
	return s.natsFixedItemsAt(b, 0)
}

func (s *subjectEval) natsFixedItemsAt(b binding, depth int) ([]binding, string, bool) {
	if depth > 4 {
		return nil, "", false
	}
	for range 8 {
		if b.frame != nil {
			if bound, ok := b.frame.params[b.value]; ok {
				b = bound
				continue
			}
		}
		switch v := peel(b.value).(type) {
		case *ssa.UnOp:
			if v.Op != token.MUL {
				return nil, "", false
			}
			b = binding{v.X, b.frame}
		case *ssa.Global:
			values, ok := s.w.stored(v, nil)
			if !ok {
				return nil, "", false
			}
			b = binding{value: values[0]}
		case *ssa.Slice:
			items := natsLiteralSlice(v)
			alloc, _ := v.X.(*ssa.Alloc)
			if len(items) == 0 || alloc == nil {
				return nil, "", false
			}
			if t, ok := alloc.Type().Underlying().(*types.Pointer); ok {
				if array, ok := t.Elem().Underlying().(*types.Array); ok && array.Len() != int64(len(items)) {
					return nil, "", false
				}
			}
			out := make([]binding, len(items))
			for i, item := range items {
				out[i] = binding{item, b.frame}
			}
			return out, s.w.subjectAt(alloc.Pos()), true
		case *ssa.Phi:
			if edge := phiEdge(v, b.frame); edge != nil {
				b = binding{edge, b.frame}
				continue
			}
			parts := make([]binding, len(v.Edges))
			for i, edge := range v.Edges {
				parts[i] = binding{edge, b.frame}
			}
			return s.natsItemsOfEach(parts, depth, "a phi at "+s.w.subjectAt(v.Pos()))
		case *ssa.Call:
			return s.natsReturnedItems(v.Common(), 0, b.frame, depth)
		case *ssa.Extract:
			call, ok := v.Tuple.(*ssa.Call)
			if !ok {
				return nil, "", false
			}
			return s.natsReturnedItems(call.Common(), v.Index, b.frame, depth)
		default:
			return nil, "", false
		}
	}
	return nil, "", false
}

func (s *subjectEval) natsReturnedItems(c *ssa.CallCommon, index int, outer *frame, depth int) ([]binding, string, bool) {
	fn, local := s.callFrame(c, outer)
	if fn == nil || len(fn.Blocks) == 0 {
		return nil, "", false
	}
	local.predecessor = nil
	var parts []binding
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok {
			if index >= len(ret.Results) {
				return nil, "", false
			}
			parts = append(parts, binding{ret.Results[index], local})
		}
	}
	return s.natsItemsOfEach(parts, depth, fmt.Sprintf("returned by %s (%s)", fn, s.w.subjectAt(fn.Pos())))
}

func (s *subjectEval) natsItemsOfEach(parts []binding, depth int, how string) ([]binding, string, bool) {
	if len(parts) == 0 {
		return nil, "", false
	}
	var out []binding
	ats := []string{how}
	for _, part := range parts {
		items, at, ok := s.natsFixedItemsAt(part, depth+1)
		if !ok {
			return nil, "", false
		}
		out = append(out, items...)
		ats = append(ats, at)
	}
	return out, strings.Join(natsUnique(ats), ", "), true
}

func (s *subjectEval) natsItems(items []binding, at string, fields []int) (subjectShape, bool) {
	alts := make([]subjectAlt, len(items))
	for i, item := range items {
		alts[i] = subjectAlt{b: item, fields: fields}
	}
	value, ok := s.oneOf(alts, true)
	if ok {
		value.facts = append(slices.Clone(value.facts), fmt.Sprintf("an element of the fixed list at %s, %d items", at, len(items)))
	}
	return value, ok
}

func (s *subjectEval) call(c *ssa.CallCommon, index int, outer *frame, fields []int, at *ssa.BasicBlock) (subjectShape, bool) {
	f, args := callTarget(c)
	if f != nil && index == 0 && len(fields) == 0 && packagePath(f) == "strconv" && len(args) > 0 {
		label := "n"
		if p, ok := args[0].(*ssa.Parameter); ok {
			label = p.Name()
		}
		switch f.Name() {
		case "Itoa":
			if text, ok := formatInt(binding{args[0], outer}); ok {
				return subjectFixed(text), true
			}
			return subjectHole(label, "strconv.Itoa of an integer: decimal digits, one token", true), true
		case "FormatInt", "FormatUint":
			return subjectHole(label, "strconv."+f.Name()+" of an integer: digits and letters, one token", true), true
		}
	}
	if f != nil && index == 0 && len(fields) == 0 && packagePath(f) == "strings" && f.Name() == "TrimPrefix" && len(args) == 2 {
		if value, ok := s.natsTrimPrefix(c, args, outer); ok {
			return value, true
		}
	}
	fn, local := s.callFrame(c, outer)
	if fn == nil {
		label, what := "result", "an interface method or a function SSA has no body for"
		if f != nil {
			label, what = f.Name(), f.FullName()
		}
		return subjectHole(label, "result of "+what+": known only at run time", false), true
	}
	for i, p := range fn.Params {
		if !subjectIsString(p.Type()) || i >= len(c.Args) {
			continue
		}
		if natsGuardedNonEmpty(c.Args[i], at) {
			if local.nonEmpty == nil {
				local.nonEmpty = map[ssa.Value]bool{}
			}
			local.nonEmpty[p] = true
		}
		if proof, ok := s.w.natsGuardedToken(c.Args[i], at); ok {
			if local.natsToken == nil {
				local.natsToken = map[ssa.Value]string{}
			}
			local.natsToken[p] = proof
		}
	}
	return s.returned(fn, local, index, fields)
}

func (s *subjectEval) natsTrimPrefix(c *ssa.CallCommon, args []ssa.Value, outer *frame) (subjectShape, bool) {
	prefix, ok := s.shape(binding{args[1], outer}, nil)
	cut, whole := prefix.literal()
	if !ok || !whole || cut == "" {
		return subjectShape{}, false
	}
	text, ok := s.shape(binding{args[0], outer}, nil)
	if !ok {
		return subjectShape{}, false
	}
	at := s.w.subjectAt(c.Pos())
	var out []subjectShape
	for _, alt := range text.expand() {
		if alt.open != "" {
			out = append(out, alt)
			continue
		}
		trimmed, decided := alt.natsWithoutPrefix(cut)
		if !decided {
			hole := subjectHole("TrimPrefix", fmt.Sprintf("strings.TrimPrefix at %s: whether %s starts with %s is known only at run time", at, strconv.Quote(alt.display()), strconv.Quote(cut)), false)
			hole.facts = append(hole.facts, alt.facts...)
			trimmed = hole
		} else if trimmed.key() == alt.key() {
			trimmed.facts = append([]string{fmt.Sprintf("strings.TrimPrefix at %s leaves %s whole: it does not start with %s", at, strconv.Quote(alt.display()), strconv.Quote(cut))}, trimmed.facts...)
		}
		out = append(out, trimmed)
	}
	value, ok := natsUnion(out)
	if !ok {
		return subjectShape{}, false
	}
	value.facts = append([]string{fmt.Sprintf("strings.TrimPrefix at %s takes %s off %s", at, strconv.Quote(cut), strconv.Quote(text.display()))}, value.facts...)
	value.facts = append(value.facts, natsUnionFacts(text)...)
	return value, true
}

func (s subjectShape) natsWithoutPrefix(cut string) (subjectShape, bool) {
	rest := cut
	for i, p := range s.pieces {
		if rest == "" {
			out := s
			out.pieces = slices.Clone(s.pieces[i:])
			return out, true
		}
		if p.hole {
			return subjectShape{}, false
		}
		if strings.HasPrefix(p.text, rest) {
			out := s
			out.pieces = slices.Clone(s.pieces[i:])
			if left := p.text[len(rest):]; left != "" {
				out.pieces[0] = subjectPiece{text: left}
			} else {
				out.pieces = out.pieces[1:]
			}
			return out, true
		}
		if !strings.HasPrefix(rest, p.text) {
			return s, true
		}
		rest = rest[len(p.text):]
	}
	if rest == "" {
		out := s
		out.pieces = nil
		return out, true
	}
	return s, true
}

func (s *subjectEval) natsSplitElement(slice, index ssa.Value, fields []int) (subjectShape, bool) {
	call, isCall := peel(slice).(*ssa.Call)
	position, isConst := index.(*ssa.Const)
	if len(fields) > 0 || !isCall || !isConst || position.Value == nil || position.Value.Kind() != constant.Int {
		return subjectShape{}, false
	}
	f, args := callTarget(call.Common())
	if packagePath(f) != "strings" || (f.Name() != "Split" && f.Name() != "SplitN") || len(args) < 2 {
		return subjectShape{}, false
	}
	separator, ok := args[1].(*ssa.Const)
	if !ok || separator.Value == nil || separator.Value.Kind() != constant.String || constant.StringVal(separator.Value) != "." {
		return subjectShape{}, false
	}
	i, ok := constant.Int64Val(position.Value)
	if !ok {
		return subjectShape{}, false
	}
	at := s.w.subjectAt(call.Pos())
	label := fmt.Sprintf("%s[%d]", f.Name(), i)
	if f.Name() == "Split" {
		return subjectHole(label, fmt.Sprintf(`element %d of strings.Split(text, ".") at %s holds no dot: one token`, i, at), true), true
	}
	if len(args) != 3 {
		return subjectShape{}, false
	}
	limit, ok := args[2].(*ssa.Const)
	if !ok || limit.Value == nil || limit.Value.Kind() != constant.Int {
		return subjectShape{}, false
	}
	n, ok := constant.Int64Val(limit.Value)
	switch {
	case !ok || n == 0 || (n > 0 && i >= n):
		return subjectShape{}, false
	case n < 0 || i < n-1:
		return subjectHole(label, fmt.Sprintf(`element %d of strings.SplitN(text, ".", %d) at %s holds no dot: one token`, i, n, at), true), true
	}
	return subjectHole(label, fmt.Sprintf(`element %d, the last, of strings.SplitN(text, ".", %d) at %s is the rest of the text, which can hold dots`, i, n, at), false), true
}

func (s subjectShape) natsWithoutEmpty() (subjectShape, bool) {
	empty := func(alt subjectShape) bool {
		text, whole := alt.literal()
		return whole && text == "" && alt.open == ""
	}
	if len(s.alts) == 0 {
		return s, !empty(s)
	}
	var kept []subjectShape
	for _, alt := range s.alts {
		if !empty(alt) {
			kept = append(kept, alt)
		}
	}
	switch len(kept) {
	case 0:
		return subjectShape{}, false
	case 1:
		kept[0].facts = append(slices.Clone(kept[0].facts), s.facts...)
		return kept[0], true
	}
	out := s
	out.alts = kept
	return out, true
}

func natsEmptyTest(cond ssa.Value, v ssa.Value) (token.Token, bool) {
	test, ok := cond.(*ssa.BinOp)
	if !ok || test.Op != token.EQL && test.Op != token.NEQ {
		return 0, false
	}
	empty := func(x ssa.Value) bool {
		c, ok := x.(*ssa.Const)
		return ok && c.Value != nil && c.Value.Kind() == constant.String && constant.StringVal(c.Value) == ""
	}
	v = peel(v)
	if peel(test.X) == v && empty(test.Y) || peel(test.Y) == v && empty(test.X) {
		return test.Op, true
	}
	return 0, false
}

func natsNonEmptyBranch(from, to *ssa.BasicBlock, v ssa.Value) bool {
	if from == nil || len(from.Instrs) == 0 || len(from.Succs) != 2 || from.Succs[0] == from.Succs[1] {
		return false
	}
	branch, ok := from.Instrs[len(from.Instrs)-1].(*ssa.If)
	if !ok {
		return false
	}
	op, ok := natsEmptyTest(branch.Cond, v)
	return ok && (op == token.EQL && from.Succs[1] == to || op == token.NEQ && from.Succs[0] == to)
}

func natsEdgeNonEmpty(phi *ssa.Phi, i int) bool {
	preds := phi.Block().Preds
	return i < len(preds) && natsNonEmptyBranch(preds[i], phi.Block(), phi.Edges[i])
}

func natsGuardedNonEmpty(v ssa.Value, at *ssa.BasicBlock) bool {
	for b := at; b != nil; b = b.Idom() {
		if len(b.Preds) == 1 && natsNonEmptyBranch(b.Preds[0], b, v) {
			return true
		}
	}
	return false
}

func (s *subjectEval) returned(fn *ssa.Function, local *frame, index int, fields []int) (subjectShape, bool) {
	builder := fmt.Sprintf("returned by %s (%s)", fn, s.w.subjectAt(fn.Pos()))
	start := len(s.decided)
	result := s.fixedReturnWith(fn, local, index, s.natsCondition)
	decided := slices.Clone(s.decided[start:])
	s.decided = s.decided[:start]
	if result != nil {
		value, ok := s.shape(binding{result, local}, fields)
		value.facts = append(append(slices.Clone(value.facts), decided...), builder)
		return value, ok
	}
	if alts, ok := s.natsReturnedPerArgument(fn, local, index, fields); ok {
		tried := slices.Clone(s.decided[start:])
		s.decided = s.decided[:start]
		value, ok := s.oneOf(alts, true)
		value.facts = append(append(slices.Clone(value.facts), tried...), builder)
		return value, ok
	}
	s.decided = s.decided[:start]
	local.predecessor = nil
	var alts []subjectAlt
	skipped := 0
	for _, block := range fn.Blocks {
		ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !ok || index >= len(ret.Results) {
			continue
		}
		if subjectFailurePath(fn, ret, index) {
			skipped++
			continue
		}
		alts = append(alts, subjectAlt{b: binding{ret.Results[index], local}, fields: fields})
	}
	value, ok := s.oneOf(alts, true)
	value.facts = slices.Clone(value.facts)
	if skipped > 0 {
		value.facts = append(value.facts, fmt.Sprintf("skips %d return(s) of the empty string or a zero value beside a non-nil error", skipped))
	}
	value.facts = append(value.facts, builder)
	return value, ok
}

func (s *subjectEval) condition(b binding) (bool, bool) {
	if c, ok := b.value.(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.Bool {
		return constant.BoolVal(c.Value), true
	}
	test, ok := b.value.(*ssa.BinOp)
	if !ok || (test.Op != token.EQL && test.Op != token.NEQ) || !subjectIsString(test.X.Type()) {
		return false, false
	}
	left, lok := s.shape(binding{test.X, b.frame}, nil)
	right, rok := s.shape(binding{test.Y, b.frame}, nil)
	l, lwhole := left.literal()
	r, rwhole := right.literal()
	if !lok || !rok || !lwhole || !rwhole {
		return false, false
	}
	result := (l == r) == (test.Op == token.EQL)
	s.decided = append(s.decided, fmt.Sprintf("the test at %s compares %s with %s: %t",
		s.w.subjectAt(test.Pos()), strconv.Quote(l), strconv.Quote(r), result))
	return result, true
}

func subjectFailurePath(fn *ssa.Function, ret *ssa.Return, index int) bool {
	results := fn.Signature.Results()
	last := results.Len() - 1
	if last < 1 || index >= last || len(ret.Results) != results.Len() ||
		!types.Identical(results.At(last).Type(), types.Universe.Lookup("error").Type()) {
		return false
	}
	if !natsZeroResult(ret.Results[index]) {
		return false
	}
	return subjectNonNilError(ret.Results[last], ret.Block())
}

func natsZeroResult(v ssa.Value) bool {
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		a, ok := load.X.(*ssa.Alloc)
		if !ok {
			return false
		}
		var stored ssa.Value
		for _, ref := range natsReferrers(a) {
			switch r := ref.(type) {
			case *ssa.Store:
				if r.Addr != ssa.Value(a) || stored != nil {
					return false
				}
				stored = r.Val
			case *ssa.UnOp, *ssa.DebugRef:
			default:
				return false
			}
		}
		if stored == nil {
			return true
		}
		v = stored
	}
	c, ok := v.(*ssa.Const)
	if !ok {
		return false
	}
	if c.Value == nil {
		return true
	}
	return c.Value.Kind() == constant.String && constant.StringVal(c.Value) == ""
}

func subjectNonNilError(v ssa.Value, at *ssa.BasicBlock) bool {
	switch x := v.(type) {
	case *ssa.MakeInterface:
		return true
	case *ssa.Call:
		f, _ := callTarget(x.Common())
		if packagePath(f) == "errors" && f.Name() == "New" || packagePath(f) == "fmt" && f.Name() == "Errorf" {
			return true
		}
	}
	if len(at.Preds) != 1 {
		return false
	}
	pred := at.Preds[0]
	branch, ok := pred.Instrs[len(pred.Instrs)-1].(*ssa.If)
	if !ok {
		return false
	}
	test, ok := branch.Cond.(*ssa.BinOp)
	if !ok || (test.Op != token.NEQ && test.Op != token.EQL) {
		return false
	}
	other := test.Y
	if test.Y == v {
		other = test.X
	} else if test.X != v {
		return false
	}
	if c, ok := other.(*ssa.Const); !ok || !c.IsNil() {
		return false
	}
	taken := pred.Succs[0]
	if test.Op == token.EQL {
		taken = pred.Succs[1]
	}
	return taken == at
}

func (s *subjectEval) unknown(v ssa.Value, fields []int) subjectShape {
	path := subjectFieldPath(v.Type(), fields)
	label, what := "value"+path, "a value"+path
	switch x := v.(type) {
	case *ssa.Parameter:
		label = x.Name() + path
		what = fmt.Sprintf("parameter %s of %s", label, x.Parent())
	case *ssa.FreeVar:
		label = x.Name() + path
		what = fmt.Sprintf("captured variable %s of %s", label, x.Parent())
	case *ssa.Global:
		label = x.Name() + path
		what = "package variable " + label + ", not set once in init"
	case *ssa.Alloc:
		label, what = "local"+path, "memory SSA does not follow"+path
	case *ssa.Lookup:
		label, what = "entry"+path, "a map entry"+path
	case *ssa.Index, *ssa.IndexAddr:
		label, what = "item"+path, "a slice or array element"+path
	case *ssa.TypeAssert:
		label, what = "asserted"+path, "a type assertion"+path
	}
	return subjectHole(label, fmt.Sprintf("%s (%s): known only at run time", what, s.w.subjectAt(v.Pos())), false)
}

func (s subjectShape) then(t subjectShape) subjectShape {
	if s.open != "" || t.open != "" {
		return subjectShape{open: strings.Join(natsUnique([]string{s.open, t.open}), "; "), facts: append(slices.Clone(s.facts), t.facts...)}
	}
	return subjectShape{
		pieces: append(slices.Clone(s.pieces), t.pieces...),
		facts:  append(slices.Clone(s.facts), t.facts...),
	}
}

func (s subjectShape) concat(t subjectShape) (subjectShape, bool) {
	if len(s.alts) == 0 && len(t.alts) == 0 {
		return s.then(t), true
	}
	left, right := s.expand(), t.expand()
	if len(left)*len(right) > natsUnionLimit {
		return subjectFail(fmt.Sprintf("the value takes more than %d names on its paths, for example %s", natsUnionLimit, strconv.Quote(left[0].then(right[0]).display())))
	}
	var out []subjectShape
	for _, a := range left {
		for _, b := range right {
			out = append(out, a.then(b))
		}
	}
	value, ok := natsUnion(out)
	if ok {
		value.facts = append(append(slices.Clone(value.facts), natsUnionFacts(s)...), natsUnionFacts(t)...)
	}
	return value, ok
}

func natsUnionFacts(s subjectShape) []string {
	if len(s.alts) == 0 {
		return nil
	}
	return s.facts
}

func (s subjectShape) holes() bool {
	if len(s.alts) > 0 {
		return slices.ContainsFunc(s.alts, subjectShape.holes)
	}
	return s.open != "" || slices.ContainsFunc(s.pieces, func(p subjectPiece) bool { return p.hole })
}

func (s subjectShape) literal() (string, bool) {
	if len(s.alts) > 0 || s.open != "" {
		return "", false
	}
	var b strings.Builder
	for _, p := range s.pieces {
		if p.hole {
			return "", false
		}
		b.WriteString(p.text)
	}
	return b.String(), true
}

func (s subjectShape) key() string {
	if len(s.alts) > 0 {
		keys := make([]string, len(s.alts))
		for i, alt := range s.alts {
			keys[i] = alt.key()
		}
		slices.Sort(keys)
		return "\x01" + strings.Join(keys, "\x01|")
	}
	if s.open != "" {
		return "\x02" + s.open
	}
	var b strings.Builder
	for _, p := range s.pieces {
		switch {
		case !p.hole:
			b.WriteString(p.text)
		case p.cycle:
			b.WriteString("\x00~")
		case p.token:
			b.WriteString("\x00*")
		default:
			b.WriteString("\x00>")
		}
	}
	return b.String()
}

func (s subjectShape) display() string {
	if len(s.alts) > 0 {
		shown := make([]string, len(s.alts))
		for i, alt := range s.alts {
			shown[i] = alt.display()
		}
		return strings.Join(shown, " | ")
	}
	if s.open != "" {
		return "{unresolved}"
	}
	var b strings.Builder
	for _, p := range s.pieces {
		if p.hole {
			b.WriteString("{" + p.label + "}")
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

func (s subjectShape) renderAll() (names, open []natsRendered) {
	for _, alt := range s.expand() {
		if len(s.alts) > 0 {
			alt.facts = append(slices.Clone(alt.facts), s.facts...)
			alt.facts = append(alt.facts, fmt.Sprintf("the value is one of %d values on separate paths: %s", len(s.alts), s.display()))
		}
		if alt.open != "" {
			open = append(open, natsRendered{how: alt.how(alt.open)})
			continue
		}
		if text, whole := alt.literal(); whole {
			if text == "" {
				open = append(open, natsRendered{how: alt.how("the value is the empty string")})
				continue
			}
			if natsEmptyToken(text) {
				continue
			}
			names = append(names, natsRendered{text, alt.group(text), alt.how("")})
			continue
		}
		name, notes, ok := alt.render()
		alt.facts = append(slices.Clone(notes), alt.facts...)
		if !ok {
			open = append(open, natsRendered{how: alt.how("")})
			continue
		}
		if natsEmptyToken(name) {
			continue
		}
		names = append(names, natsRendered{name, alt.group(name), alt.how("")})
	}
	return names, open
}

func natsEmptyToken(name string) bool {
	return slices.Contains(strings.Split(name, "."), "")
}

func (s subjectShape) render() (string, []string, bool) {
	type part struct {
		text, shown string
		holes       []subjectPiece
	}
	var parts []part
	var current part
	for _, p := range s.pieces {
		if p.hole {
			current.holes = append(current.holes, p)
			current.shown += "{" + p.label + "}"
			continue
		}
		for i, segment := range strings.Split(p.text, ".") {
			if i > 0 {
				parts = append(parts, current)
				current = part{}
			}
			current.text += segment
			current.shown += segment
		}
	}
	parts = append(parts, current)
	var out, notes []string
	fixed := false
	for i, t := range parts {
		if len(t.holes) == 0 {
			if t.text == "" {
				return "", []string{"the fixed text leaves an empty token in " + strconv.Quote(s.display())}, false
			}
			out = append(out, t.text)
			fixed = fixed || (t.text != "*" && t.text != ">")
			continue
		}
		if cycle := slices.IndexFunc(t.holes, func(p subjectPiece) bool { return p.cycle }); cycle >= 0 {
			return "", []string{fmt.Sprintf("%s repeats or ran past the evaluation budget, so it can be any number of tokens", t.holes[cycle].label)}, false
		}
		loose := slices.IndexFunc(t.holes, func(p subjectPiece) bool { return !p.token })
		if loose < 0 {
			out = append(out, "*")
			continue
		}
		if !fixed {
			return "", []string{fmt.Sprintf("no fixed token comes before %s, which is not proved to be one token", t.holes[loose].label)}, false
		}
		if i == len(parts)-1 {
			out = append(out, ">")
			notes = append(notes, fmt.Sprintf("%s is not proved to hold no dot, so from the token %s on the subject is one or more tokens (>)", t.holes[loose].label, strconv.Quote(t.shown)))
			continue
		}
		out = append(out, "*")
		notes = append(notes, fmt.Sprintf("%s is taken as one token (*): the code puts it in the token %s, and does not prove that it holds no dot", t.holes[loose].label, strconv.Quote(t.shown)))
	}
	if !fixed {
		return "", []string{"every token of " + strconv.Quote(s.display()) + " is known only at run time"}, false
	}
	return strings.Join(out, "."), notes, true
}

func (s subjectShape) group(name string) string {
	if len(s.pieces) == 0 || s.pieces[0].hole || s.pieces[0].constant == nil {
		return ""
	}
	prefix := s.pieces[0].text
	rest, ok := strings.CutPrefix(name, prefix)
	if prefix == "" || !ok || rest == "" {
		return ""
	}
	if strings.HasSuffix(prefix, ".") || strings.HasPrefix(rest, ".") {
		return prefix
	}
	return ""
}

func (s subjectShape) how(lead string) string {
	var parts []string
	if lead != "" {
		parts = append(parts, lead)
	}
	if s.holes() {
		parts = append(parts, "shape "+strconv.Quote(s.display()))
	}
	for _, fact := range s.facts {
		if fact != "" && !slices.Contains(parts, fact) {
			parts = append(parts, fact)
		}
	}
	if len(parts) > 12 {
		parts = append(parts[:12], fmt.Sprintf("and %d more facts", len(parts)-12))
	}
	return strings.Join(parts, "; ")
}

func (w *world) subjectConstant(pos token.Pos, left bool) *types.Const {
	expr, ok := w.nodes[pos].(*ast.BinaryExpr)
	if !ok {
		return nil
	}
	file, ok := w.files[w.fset.File(pos)]
	if !ok || file.info == nil {
		return nil
	}
	operand := expr.Y
	if left {
		operand = expr.X
	}
	var id *ast.Ident
	switch x := ast.Unparen(operand).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	if id == nil {
		return nil
	}
	c, _ := file.info.Uses[id].(*types.Const)
	return c
}

func (w *world) subjectAt(pos token.Pos) string {
	if !pos.IsValid() {
		return "no position"
	}
	p := w.fset.PositionFor(pos, false)
	if f, ok := w.natsSourceFile(pos); ok {
		return f.name + ":" + strconv.Itoa(p.Line)
	}
	return filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
}

func subjectStruct(t types.Type) (*types.Struct, bool) {
	u := t.Underlying()
	if p, ok := u.(*types.Pointer); ok {
		u = p.Elem().Underlying()
	}
	st, ok := u.(*types.Struct)
	return st, ok
}

func subjectFieldIndex(t types.Type, name string) (int, bool) {
	if st, ok := subjectStruct(t); ok {
		for i := range st.NumFields() {
			if st.Field(i).Name() == name {
				return i, true
			}
		}
	}
	return 0, false
}

func subjectFieldType(t types.Type, fields []int) (types.Type, bool) {
	for _, i := range fields {
		st, ok := t.Underlying().(*types.Struct)
		if !ok || i >= st.NumFields() {
			return nil, false
		}
		t = st.Field(i).Type()
	}
	return t, true
}

func subjectFieldPath(t types.Type, fields []int) string {
	var b strings.Builder
	for _, i := range fields {
		st, ok := subjectStruct(t)
		if !ok || i >= st.NumFields() {
			break
		}
		b.WriteString("." + st.Field(i).Name())
		t = st.Field(i).Type()
	}
	return b.String()
}

func subjectIsString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}
