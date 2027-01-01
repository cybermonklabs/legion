package main

import (
	"cmp"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type hole struct {
	what      string
	self      bool
	selfIn    *ssa.Function
	param     *ssa.Parameter
	entry     string
	entryWord int
	frame     *types.Var
	from      string
}

func (h *hole) agentFrom() bool { return h.entry != "" || h.frame != nil }

type piece struct {
	text string
	hole *hole
}

type phrase []piece

func textPhrase(s string) phrase { return phrase{{text: s}} }

func holePhrase(format string, args ...any) phrase {
	return phrase{{hole: &hole{what: fmt.Sprintf(format, args...)}}}
}

func (p phrase) constant() (string, bool) {
	var b strings.Builder
	for _, x := range p {
		if x.hole != nil {
			return "", false
		}
		b.WriteString(x.text)
	}
	return b.String(), true
}

func (p phrase) holes() []*hole {
	var out []*hole
	for _, x := range p {
		if x.hole != nil {
			out = append(out, x.hole)
		}
	}
	return out
}

func (p phrase) key() string {
	var b strings.Builder
	for _, x := range p {
		if x.hole != nil {
			b.WriteString(x.hole.key())
		} else {
			b.WriteString(x.text)
		}
	}
	return b.String()
}

func (h *hole) key() string {
	switch {
	case h.param != nil:
		return fmt.Sprintf("\x00%p\x00", h.param)
	case h.self:
		return fmt.Sprintf("\x00self %p\x00", h.selfIn)
	case h.entry != "":
		return fmt.Sprintf("\x00%s\x00%d\x00", h.entry, h.entryWord)
	case h.frame != nil:
		return fmt.Sprintf("\x00frame %p\x00%d\x00", h.frame, h.entryWord)
	}
	return "\x00*\x00"
}

func joinPhrases(a, b phrase) phrase {
	out := slices.Clone(a)
	for _, x := range b {
		if x.hole == nil && x.text == "" {
			continue
		}
		if n := len(out); n > 0 && x.hole == nil && out[n-1].hole == nil {
			out[n-1].text += x.text
			continue
		}
		out = append(out, x)
	}
	if out == nil {
		out = phrase{}
	}
	return out
}

type entry struct {
	word   phrase
	spread *hole
}

type words []entry

func (ws words) key() string {
	var b strings.Builder
	for _, e := range ws {
		if e.spread != nil {
			b.WriteString("\x01" + e.spread.key() + "\x01")
		} else {
			b.WriteString(e.word.key())
		}
		b.WriteByte('\x02')
	}
	return b.String()
}

const (
	alternativeLimit = 256
	productRightKeep = 8
	unionFronts      = 16
	callerLimitRead  = 12
	fieldStoreLimit  = 16
	readBudget       = 200000
)

type vb struct {
	v ssa.Value
	e *env
}

type env struct {
	bind map[ssa.Value]vb
}

func (e *env) lookup(v ssa.Value) (vb, bool) {
	if e == nil {
		return vb{}, false
	}
	x, ok := e.bind[v]
	return x, ok
}

type reader struct {
	w         *world
	ix        *agentIndex
	budget    int
	active    map[vb]bool
	root      *ssa.Function
	elided    int
	notes     map[string]bool
	texts     map[vb]agentMemo[[]phrase]
	lists     map[vb]agentMemo[[]words]
	binds     map[bindKey]*env
	resolving int
	noteLog   []string
	touched   []string
}

type agentMemo[T any] struct {
	out   T
	notes []string
}

func (r *reader) agentMark() int { return len(r.noteLog) }

func (r *reader) agentUndo(mark int) {
	for _, n := range r.noteLog[mark:] {
		delete(r.notes, n)
	}
	r.noteLog = r.noteLog[:mark]
}

func (r *reader) agentMemoNotes(start int) []string {
	notes := slices.Clone(r.touched[start:])
	slices.Sort(notes)
	return slices.Compact(notes)
}

func (r *reader) agentRenote(notes []string) {
	for _, n := range notes {
		r.note("%s", n)
	}
}

type bindKey struct {
	call   *ssa.CallCommon
	caller *env
	target vb
}

func (w *world) reader(root *ssa.Function) *reader {
	return &reader{w: w, ix: w.agentIndex(), budget: readBudget, active: map[vb]bool{}, root: root, notes: map[string]bool{},
		texts: map[vb]agentMemo[[]phrase]{}, lists: map[vb]agentMemo[[]words]{}, binds: map[bindKey]*env{}}
}

func (r *reader) note(format string, args ...any) {
	n := fmt.Sprintf(format, args...)
	r.touched = append(r.touched, n)
	if !r.notes[n] {
		r.notes[n] = true
		r.noteLog = append(r.noteLog, n)
	}
}

func (r *reader) noteList() []string {
	out := make([]string, 0, len(r.notes))
	for n := range r.notes {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func dedupe(in []phrase) []phrase {
	seen := map[string]bool{}
	var out []phrase
	for _, p := range in {
		k := p.key()
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

func (r *reader) product(a, b []phrase) []phrase {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	if len(a)*len(b) > alternativeLimit {
		kb := min(len(b), max(productRightKeep, alternativeLimit/len(a)))
		ka := max(1, min(len(a), alternativeLimit/kb))
		r.elided += len(a)*len(b) - ka*kb
		a, b = spread(a, ka), spread(b, kb)
	}
	out := make([]phrase, 0, len(a)*len(b))
	for _, x := range a {
		for _, y := range b {
			out = append(out, joinPhrases(x, y))
		}
	}
	return dedupe(out)
}

func spread[T any](in []T, n int) []T {
	if n >= len(in) {
		return in
	}
	index := make([]int, len(in))
	for i := range index {
		index[i] = i
	}
	slices.SortFunc(index, func(x, y int) int { return cmp.Compare(uint32(x)*0x9E3779B1, uint32(y)*0x9E3779B1) })
	index = index[:n]
	slices.Sort(index)
	out := make([]T, n)
	for i, at := range index {
		out[i] = in[at]
	}
	return out
}

func (r *reader) union(parts ...[]phrase) []phrase {
	var out []phrase
	for _, p := range parts {
		out = append(out, p...)
	}
	out = dedupe(out)
	if len(out) > alternativeLimit {
		r.elided += len(out) - alternativeLimit
		out = out[:alternativeLimit]
	}
	return out
}

func (r *reader) enter(b vb) (func(), bool) {
	if r.budget <= 0 || r.active[b] {
		return nil, false
	}
	r.budget--
	r.active[b] = true
	return func() { delete(r.active, b) }, true
}

func typeWords(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func shortFunc(fn *ssa.Function) string {
	s := fn.String()
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimLeft(s, "(*")
}

func (r *reader) flow(b vb) (from []vb, why string, ok bool) {
	switch v := b.v.(type) {
	case *ssa.Phi:
		for _, edge := range v.Edges {
			from = append(from, vb{edge, b.e})
		}
		return from, "", true
	case *ssa.Parameter:
		fn := v.Parent()
		sites := r.ix.callers(fn)
		i := slices.Index(fn.Params, v)
		if len(sites) == 0 {
			return nil, fmt.Sprintf("parameter %s of %s, which no call in the loaded code binds", v.Name(), shortFunc(fn)), true
		}
		if len(sites) > callerLimitRead {
			return nil, fmt.Sprintf("parameter %s of %s, from %d callers", v.Name(), shortFunc(fn), len(sites)), true
		}
		for _, site := range sites {
			if args := site.Common().Args; i >= 0 && i < len(args) {
				from = append(from, vb{args[i], nil})
			}
		}
		r.note("%s's parameter %s read at its %d callers", shortFunc(fn), v.Name(), len(sites))
		return from, "", true
	case *ssa.FreeVar:
		for _, mc := range r.ix.closures[v.Parent()] {
			if i := slices.Index(v.Parent().FreeVars, v); i >= 0 && i < len(mc.Bindings) {
				from = append(from, vb{mc.Bindings[i], nil})
			}
		}
		if len(from) == 0 {
			return nil, "a captured variable of a closure that no code in the loaded packages makes", true
		}
		return from, "", true
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return r.loadSources(vb{v.X, b.e})
		}
	case *ssa.Field:
		return r.fieldSources(vb{v.X, b.e}, v.Field, false)
	case *ssa.Call:
		return r.callSources(v.Common(), 0, b.e)
	case *ssa.Extract:
		if call, isCall := v.Tuple.(*ssa.Call); isCall {
			return r.callSources(call.Common(), v.Index, b.e)
		}
	case *ssa.TypeAssert:
		if !v.CommaOk {
			return []vb{{v.X, b.e}}, "", true
		}
	case *ssa.ChangeType:
		return []vb{{v.X, b.e}}, "", true
	}
	return nil, "", false
}

func (r *reader) loadSources(addr vb) ([]vb, string, bool) {
	a := peel(addr.v)
	if x, ok := addr.e.lookup(a); ok {
		return r.loadSources(x)
	}
	switch a := a.(type) {
	case *ssa.Alloc:
		var from []vb
		for _, ref := range referrers(a) {
			if st, ok := ref.(*ssa.Store); ok && st.Addr == a {
				from = append(from, vb{st.Val, addr.e})
			}
		}
		if len(from) == 0 {
			return nil, "a local variable that holds its zero value or is set through a pointer", true
		}
		return from, "", true
	case *ssa.Global:
		var from []vb
		for _, st := range r.w.globals[a] {
			from = append(from, vb{st.Val, nil})
		}
		if len(from) == 0 {
			return nil, "package variable " + a.Name() + ", which no code sets", true
		}
		return from, "", true
	case *ssa.FieldAddr:
		return r.fieldSources(vb{a.X, addr.e}, a.Field, true)
	case *ssa.FreeVar:
		from, why, ok := r.flow(vb{a, addr.e})
		if !ok || len(from) == 0 {
			return from, why, ok
		}
		var out []vb
		for _, f := range from {
			more, _, _ := r.loadSources(f)
			out = append(out, more...)
		}
		if len(out) == 0 {
			return nil, "a captured variable that holds its zero value", true
		}
		return out, "", true
	case *ssa.IndexAddr:
		return nil, "an element of a slice or array", true
	}
	return nil, fmt.Sprintf("a value read through a %s pointer", typeWords(addr.v.Type())), true
}

func (r *reader) fieldSources(x vb, index int, address bool) ([]vb, string, bool) {
	base := peel(x.v)
	if b, ok := x.e.lookup(base); ok {
		return r.fieldSources(b, index, address)
	}
	st, field := structField(base.Type(), index, address)
	if st == nil {
		return nil, "a field of an unknown struct", true
	}
	if address {
		switch a := base.(type) {
		case *ssa.Global:
			var from []vb
			for _, st := range r.ix.globalField[a][index] {
				from = append(from, vb{st, nil})
			}
			for _, st := range r.w.globals[a] {
				if load, ok := peel(st.Val).(*ssa.UnOp); ok && load.Op == token.MUL {
					if local, ok := load.X.(*ssa.Alloc); ok {
						more, _, _ := r.fieldSources(vb{local, nil}, index, true)
						from = append(from, more...)
					}
				}
			}
			if len(from) > 0 {
				return from, "", true
			}
		case *ssa.Alloc:
			var from []vb
			for _, ref := range referrers(a) {
				fa, ok := ref.(*ssa.FieldAddr)
				if !ok || fa.Field != index {
					continue
				}
				for _, use := range referrers(fa) {
					if s, ok := use.(*ssa.Store); ok && s.Addr == fa {
						from = append(from, vb{s.Val, x.e})
					}
				}
			}
			if len(from) > 0 {
				return from, "", true
			}
		}
	} else {
		switch v := base.(type) {
		case *ssa.UnOp:
			if v.Op == token.MUL {
				return r.fieldSources(vb{v.X, x.e}, index, true)
			}
		case *ssa.Const:
			return []vb{{ssa.NewConst(nil, st.Field(index).Type()), nil}}, "", true
		default:
			if from, _, ok := r.flow(vb{base, x.e}); ok && len(from) > 0 && len(from) <= callerLimitRead {
				var out []vb
				for _, f := range from {
					more, _, _ := r.fieldSources(f, index, false)
					out = append(out, more...)
				}
				if len(out) > 0 {
					return out, "", true
				}
			}
		}
	}
	if agentIsFrame(base.Type()) {
		frame := base.Type()
		if p, ok := frame.Underlying().(*types.Pointer); ok {
			frame = p.Elem()
		}
		return nil, fmt.Sprintf("field %s of a %s frame, which the program receives from another process", field.Name(), typeWords(frame)), true
	}
	stores := r.ix.fieldStores[field]
	if len(stores) == 0 {
		if from, why, ok := r.agentPointerSets(field, structName(base.Type(), address)); ok {
			return from, why, true
		}
		return nil, fmt.Sprintf("field %s.%s, which no code in the loaded packages sets", structName(base.Type(), address), field.Name()), true
	}
	if len(stores) > fieldStoreLimit {
		return nil, fmt.Sprintf("field %s.%s, set at %d places", structName(base.Type(), address), field.Name(), len(stores)), true
	}
	if _, loaded := r.w.files[r.w.fset.File(field.Pos())]; loaded {
		r.note("field %s.%s read at its %d stores", structName(base.Type(), address), field.Name(), len(stores))
	} else {
		r.note("field %s.%s of %s read at the %d stores this repository's code makes (the package's own code can also set it)", structName(base.Type(), address), field.Name(), field.Pkg().Path(), len(stores))
	}
	var from []vb
	for _, s := range stores {
		from = append(from, vb{s, nil})
	}
	return from, "", true
}

func structField(t types.Type, index int, address bool) (*types.Struct, *types.Var) {
	if address {
		p, ok := t.Underlying().(*types.Pointer)
		if !ok {
			return nil, nil
		}
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok || index >= st.NumFields() {
		return nil, nil
	}
	return st, st.Field(index).Origin()
}

func structName(t types.Type, address bool) string {
	if address {
		if p, ok := t.Underlying().(*types.Pointer); ok {
			t = p.Elem()
		}
	}
	if n := namedType(t); n != "" {
		return n
	}
	return "struct"
}

func referrers(v ssa.Value) []ssa.Instruction {
	if refs := v.Referrers(); refs != nil {
		return *refs
	}
	return nil
}

func (r *reader) callSources(c *ssa.CallCommon, index int, e *env) ([]vb, string, bool) {
	var from []vb
	var why string
	for _, callee := range r.callees(c, e) {
		fn, local := callee.fn, callee.env
		if len(fn.Blocks) == 0 {
			why = "the result of " + shortFunc(fn) + ", whose code is not loaded"
			continue
		}
		for _, ret := range r.returns(fn, local) {
			if index < len(ret.Results) {
				from = append(from, vb{ret.Results[index], local})
			}
		}
	}
	if len(from) == 0 {
		if why == "" {
			why = "the result of a call the reading cannot follow"
		}
		return nil, why, true
	}
	return from, "", true
}

type callee struct {
	fn  *ssa.Function
	env *env
}

func (r *reader) callees(c *ssa.CallCommon, e *env) []callee {
	if c.IsInvoke() {
		return r.agentInvokeCallees(c, e)
	}
	var targets []vb
	if fn := c.StaticCallee(); fn != nil {
		targets = []vb{{c.Value, e}}
	} else {
		targets = r.funcValues(vb{c.Value, e}, 4)
	}
	var out []callee
	for _, t := range targets {
		key := bindKey{c, e, t}
		if local, ok := r.binds[key]; ok {
			var fn *ssa.Function
			switch v := peel(t.v).(type) {
			case *ssa.Function:
				fn = v
			case *ssa.MakeClosure:
				fn, _ = v.Fn.(*ssa.Function)
			}
			if fn != nil {
				out = append(out, callee{fn, local})
			}
			continue
		}
		local := &env{bind: map[ssa.Value]vb{}}
		r.binds[key] = local
		var fn *ssa.Function
		switch v := peel(t.v).(type) {
		case *ssa.Function:
			fn = v
		case *ssa.MakeClosure:
			fn, _ = v.Fn.(*ssa.Function)
			if fn != nil {
				for i, fv := range fn.FreeVars {
					if i < len(v.Bindings) {
						local.bind[fv] = vb{v.Bindings[i], t.e}
					}
				}
			}
		}
		if fn == nil {
			continue
		}
		if len(fn.Params) == len(c.Args) {
			for i, p := range fn.Params {
				local.bind[p] = vb{c.Args[i], e}
			}
		}
		out = append(out, callee{fn, local})
	}
	return out
}

func (r *reader) funcValues(b vb, depth int) []vb {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.funcValues(x, depth)
	}
	switch v := v.(type) {
	case *ssa.Function, *ssa.MakeClosure:
		return []vb{{v, b.e}}
	}
	if depth == 0 {
		return nil
	}
	from, _, ok := r.flow(vb{v, b.e})
	if !ok {
		return nil
	}
	var out []vb
	for _, f := range from {
		out = append(out, r.funcValues(f, depth-1)...)
	}
	return out
}

func (r *reader) returns(fn *ssa.Function, e *env) []*ssa.Return {
	seen := map[*ssa.BasicBlock]bool{}
	var out []*ssa.Return
	results := fn.Signature.Results()
	errorLast := results.Len() > 0 && types.Identical(results.At(results.Len()-1).Type(), types.Universe.Lookup("error").Type())
	okLast := results.Len() > 1 && types.Identical(results.At(results.Len()-1).Type(), types.Typ[types.Bool])
	var walk func(b *ssa.BasicBlock)
	walk = func(b *ssa.BasicBlock) {
		if b == nil || seen[b] || len(b.Instrs) == 0 {
			return
		}
		seen[b] = true
		switch last := b.Instrs[len(b.Instrs)-1].(type) {
		case *ssa.Return:
			if errorLast && len(last.Results) == results.Len() {
				if c, ok := last.Results[len(last.Results)-1].(*ssa.Const); (!ok || !c.IsNil()) && allZero(last.Results[:len(last.Results)-1]) {
					return
				}
			}
			if okLast && len(last.Results) == results.Len() {
				if c, ok := last.Results[len(last.Results)-1].(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.Bool && !constant.BoolVal(c.Value) {
					return
				}
			}
			out = append(out, last)
		case *ssa.If:
			mark := r.agentMark()
			if taken, ok := r.cond(vb{last.Cond, e}); ok {
				if taken {
					walk(b.Succs[0])
				} else {
					walk(b.Succs[1])
				}
				return
			}
			r.agentUndo(mark)
			walk(b.Succs[0])
			walk(b.Succs[1])
		default:
			for _, s := range b.Succs {
				walk(s)
			}
		}
	}
	if len(fn.Blocks) > 0 {
		walk(fn.Blocks[0])
	}
	return out
}

func allZero(values []ssa.Value) bool {
	for _, v := range values {
		c, ok := v.(*ssa.Const)
		if !ok {
			return false
		}
		if c.Value != nil {
			switch c.Value.Kind() {
			case constant.String:
				if constant.StringVal(c.Value) != "" {
					return false
				}
			case constant.Bool:
				if constant.BoolVal(c.Value) {
					return false
				}
			case constant.Int, constant.Float:
				if constant.Sign(c.Value) != 0 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

func (r *reader) cond(b vb) (bool, bool) {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.cond(x)
	}
	switch v := v.(type) {
	case *ssa.Const:
		if v.Value != nil && v.Value.Kind() == constant.Bool {
			return constant.BoolVal(v.Value), true
		}
	case *ssa.UnOp:
		if v.Op == token.NOT {
			t, ok := r.cond(vb{v.X, b.e})
			return !t, ok
		}
	case *ssa.BinOp:
		if (v.Op == token.EQL || v.Op == token.NEQ) && isString(v.X.Type()) {
			a, aok := r.single(vb{v.X, b.e})
			c, cok := r.single(vb{v.Y, b.e})
			if !aok || !cok {
				return false, false
			}
			as, aconst := a.constant()
			cs, cconst := c.constant()
			switch {
			case aconst && cconst:
				return (as == cs) == (v.Op == token.EQL), true
			case aconst && as == "" && nonEmpty(c), cconst && cs == "" && nonEmpty(a):
				return v.Op == token.NEQ, true
			}
		}
	case *ssa.Call:
		f, args := callTarget(v.Common())
		switch {
		case packagePath(f) == "strings" && (f.Name() == "HasSuffix" || f.Name() == "HasPrefix" || f.Name() == "Contains") && len(args) == 2:
			s, sok := r.single(vb{args[0], b.e})
			affix, aok := r.single(vb{args[1], b.e})
			text, tok := affix.constant()
			if !sok || !aok || !tok {
				return false, false
			}
			if whole, ok := s.constant(); ok {
				switch f.Name() {
				case "HasSuffix":
					return strings.HasSuffix(whole, text), true
				case "HasPrefix":
					return strings.HasPrefix(whole, text), true
				default:
					return strings.Contains(whole, text), true
				}
			}
			if f.Name() == "HasSuffix" && len(s) > 0 && s[len(s)-1].hole == nil && len(s[len(s)-1].text) >= len(text) {
				return strings.HasSuffix(s[len(s)-1].text, text), true
			}
			if f.Name() == "HasPrefix" && len(s) > 0 && s[0].hole == nil && len(s[0].text) >= len(text) {
				return strings.HasPrefix(s[0].text, text), true
			}
		case packagePath(f) == "regexp" && receiver(f) == "Regexp" && (f.Name() == "MatchString") && len(args) == 1:
			re := r.globalRegexp(vb{v.Common().Args[0], b.e})
			s, ok := r.single(vb{args[0], b.e})
			whole, wok := s.constant()
			if re != nil && ok && wok {
				return re.MatchString(whole), true
			}
		}
	}
	return false, false
}

func nonEmpty(p phrase) bool {
	for _, x := range p {
		if x.hole == nil && x.text != "" {
			return true
		}
	}
	return false
}

func (r *reader) single(b vb) (phrase, bool) {
	alts := r.str(b)
	if len(alts) != 1 {
		return nil, false
	}
	return alts[0], true
}

func (r *reader) globalRegexp(b vb) *regexp.Regexp {
	load, ok := peel(b.v).(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil
	}
	g, ok := load.X.(*ssa.Global)
	if !ok || len(r.w.globals[g]) != 1 {
		return nil
	}
	call, ok := r.w.globals[g][0].Val.(*ssa.Call)
	if !ok {
		return nil
	}
	f, args := callTarget(call.Common())
	if packagePath(f) != "regexp" || f.Name() != "MustCompile" || len(args) != 1 {
		return nil
	}
	expr, ok := r.single(vb{args[0], nil})
	text, tok := expr.constant()
	if !ok || !tok {
		return nil
	}
	re, err := regexp.Compile(text)
	if err != nil {
		return nil
	}
	return re
}

func (r *reader) str(b vb) []phrase {
	if b.v == nil {
		return []phrase{holePhrase("no value")}
	}
	if m, ok := r.texts[b]; ok {
		r.agentRenote(m.notes)
		return m.out
	}
	start := len(r.touched)
	out := r.readText(b)
	r.texts[b] = agentMemo[[]phrase]{out, r.agentMemoNotes(start)}
	return out
}

func (r *reader) readText(b vb) []phrase {
	if b.v == nil {
		return []phrase{holePhrase("no value")}
	}
	b.v = peel(b.v)
	if x, ok := b.e.lookup(b.v); ok {
		return r.str(x)
	}
	if p, ok := b.v.(*ssa.Parameter); ok && p.Parent() == r.root {
		return []phrase{{{hole: &hole{what: "parameter " + p.Name() + " of " + shortFunc(p.Parent()), param: p}}}}
	}
	leave, ok := r.enter(b)
	if !ok {
		return []phrase{holePhrase("a value that depends on itself, or past the reading budget")}
	}
	defer leave()
	switch v := b.v.(type) {
	case *ssa.Const:
		if v.Value == nil {
			if isString(v.Type()) {
				return []phrase{textPhrase("")}
			}
			return []phrase{holePhrase("nil")}
		}
		switch v.Value.Kind() {
		case constant.String:
			return []phrase{textPhrase(constant.StringVal(v.Value))}
		case constant.Int:
			return []phrase{textPhrase(v.Value.ExactString())}
		}
		return []phrase{holePhrase("constant %s", v.Value.ExactString())}
	case *ssa.BinOp:
		if v.Op == token.ADD && isString(v.Type()) {
			var x, y []phrase
			r.piece(func() { x = r.str(vb{v.X, b.e}) }, v.X)
			r.piece(func() { y = r.str(vb{v.Y, b.e}) }, v.Y)
			return r.product(x, y)
		}
		return []phrase{holePhrase("a computed %s", typeWords(v.Type()))}
	case *ssa.Convert:
		if isString(v.X.Type()) {
			return r.str(vb{v.X, b.e})
		}
		return []phrase{holePhrase("a %s converted to text", typeWords(v.X.Type()))}
	case *ssa.Call:
		if out, ok := r.callText(v.Common(), 0, b.e, v.Parent()); ok {
			return out
		}
	case *ssa.Extract:
		if call, isCall := v.Tuple.(*ssa.Call); isCall {
			if out, ok := r.callText(call.Common(), v.Index, b.e, call.Parent()); ok {
				return out
			}
		}
	case *ssa.Lookup:
		return []phrase{holePhrase("a value read from a map at run time")}
	case *ssa.UnOp:
		if ia, isIndex := v.X.(*ssa.IndexAddr); isIndex && v.Op == token.MUL {
			if c, isConst := ia.Index.(*ssa.Const); isConst && c.Value != nil {
				n, _ := constant.Int64Val(c.Value)
				var lists []words
				if a, isAlloc := ia.X.(*ssa.Alloc); isAlloc {
					lists = r.arrayWords(a, b.e)
				} else if _, isSlice := ia.X.Type().Underlying().(*types.Slice); isSlice {
					lists = r.list(vb{ia.X, b.e})
				}
				if lists != nil {
					return elementOf(lists, int(n))
				}
			}
		}
	}
	from, why, ok := r.flow(b)
	if !ok {
		return []phrase{holePhrase("a run-time %s (%s)", typeWords(b.v.Type()), strings.TrimPrefix(fmt.Sprintf("%T", b.v), "*ssa."))}
	}
	if len(from) == 0 {
		return []phrase{holePhrase("%s", why)}
	}
	var parts [][]phrase
	for _, f := range from {
		parts = append(parts, r.str(f))
	}
	return r.union(parts...)
}

const pieceBudget = 6000

func (r *reader) piece(read func(), v ssa.Value) {
	switch x := peel(v).(type) {
	case *ssa.BinOp:
		if x.Op == token.ADD {
			read()
			return
		}
	}
	save := r.budget
	if save > pieceBudget {
		r.budget = pieceBudget
	}
	start := r.budget
	read()
	r.budget = save - (start - r.budget)
}

func elementOf(lists []words, n int) []phrase {
	var out []phrase
	shorter := false
	for _, ws := range lists {
		found := false
		for i, e := range ws {
			if e.spread != nil {
				h := &hole{what: fmt.Sprintf("word %d of a list built at run time (%s)", n, e.spread.what), param: e.spread.param}
				if e.spread.agentFrom() {
					h.entry, h.frame, h.from, h.entryWord = e.spread.entry, e.spread.frame, e.spread.from, e.spread.entryWord+n-i
				}
				out = append(out, phrase{{hole: h}})
				found = true
				break
			}
			if i == n {
				out = append(out, e.word)
				found = true
				break
			}
		}
		shorter = shorter || !found
	}
	if len(out) == 0 && shorter {
		out = append(out, holePhrase("word %d of a list that is shorter", n))
	}
	return dedupe(out)
}

func (r *reader) agentOneFunction(b vb) *types.Func {
	var one *ssa.Function
	for _, f := range r.funcValues(b, 4) {
		fn, _ := f.v.(*ssa.Function)
		if fn == nil || (one != nil && fn != one) {
			return nil
		}
		one = fn
	}
	if one == nil {
		return nil
	}
	obj, _ := one.Object().(*types.Func)
	return obj
}

func (r *reader) callText(c *ssa.CallCommon, index int, e *env, in *ssa.Function) ([]phrase, bool) {
	f, args := callTarget(c)
	if f == nil {
		f, args = r.agentOneFunction(vb{c.Value, e}), c.Args
	}
	if f == nil {
		return nil, false
	}
	arg := func(i int) []phrase { return r.str(vb{args[i], e}) }
	pkg, name := packagePath(f), f.Name()
	switch {
	case pkg == "os" && name == "Executable" && index == 0:
		r.note("os.Executable is the path of the binary that runs the call")
		return []phrase{{{hole: &hole{what: "the path of this executable", self: true, selfIn: in}}}}, true
	case pkg == "os" && (name == "Getenv" || name == "LookupEnv") && index == 0 && len(args) == 1:
		if key, ok := r.single(vb{args[0], e}); ok {
			if k, ok := key.constant(); ok {
				return r.agentEnvValues(k), true
			}
		}
		return []phrase{holePhrase("an environment variable")}, true
	case pkg == "strings" && name == "CutPrefix" && index == 0 && len(args) == 2:
		affixes := arg(1)
		affix, ok := "", len(affixes) == 1
		if ok {
			affix, ok = affixes[0].constant()
		}
		if !ok {
			return []phrase{holePhrase("text trimmed by a run-time affix")}, true
		}
		if variable, isEnv := agentEnvName(affix); isEnv {
			return r.agentEnvValues(variable), true
		}
		var out []phrase
		for _, p := range arg(0) {
			out = append(out, trimPhrase(p, affix, true))
		}
		return dedupe(out), true
	case pkg == "os/exec" && name == "LookPath" && index == 0 && len(args) == 1:
		r.note("exec.LookPath finds the program by name on PATH")
		return arg(0), true
	case (pkg == "path/filepath" || pkg == "path") && name == "Join":
		return r.joinPath(vb{args[0], e}), true
	case (pkg == "path/filepath" || pkg == "path") && (name == "Clean" || name == "Abs" || name == "FromSlash" || name == "ToSlash") && index == 0:
		return arg(0), true
	case (pkg == "path/filepath" || pkg == "path") && name == "Base":
		var out []phrase
		for _, p := range arg(0) {
			out = append(out, basePhrase(p))
		}
		return dedupe(out), true
	case (pkg == "path/filepath" || pkg == "path") && name == "Dir":
		var out []phrase
		for _, p := range arg(0) {
			if s, ok := p.constant(); ok {
				out = append(out, textPhrase(path.Dir(s)))
			} else {
				out = append(out, holePhrase("a directory computed at run time"))
			}
		}
		return dedupe(out), true
	case pkg == "strings" && (name == "TrimPrefix" || name == "TrimSuffix") && len(args) == 2:
		affixes := arg(1)
		if len(affixes) != 1 {
			return []phrase{holePhrase("text trimmed by a run-time affix")}, true
		}
		affix, ok := affixes[0].constant()
		if !ok {
			return []phrase{holePhrase("text trimmed by a run-time affix")}, true
		}
		var out []phrase
		for _, p := range arg(0) {
			out = append(out, trimPhrase(p, affix, name == "TrimPrefix"))
		}
		return dedupe(out), true
	case pkg == "strings" && (name == "TrimSpace" || name == "ToLower" || name == "ToUpper" || name == "ReplaceAll" || name == "Replace"):
		var out []phrase
		for _, p := range arg(0) {
			if s, ok := p.constant(); ok && (name == "TrimSpace" || name == "ToLower" || name == "ToUpper") {
				switch name {
				case "TrimSpace":
					s = strings.TrimSpace(s)
				case "ToLower":
					s = strings.ToLower(s)
				default:
					s = strings.ToUpper(s)
				}
				out = append(out, textPhrase(s))
				continue
			}
			if s, ok := p.constant(); ok && len(args) >= 3 {
				olds, news := arg(1), arg(2)
				if len(olds) == 1 && len(news) == 1 {
					o, ook := olds[0].constant()
					n, nok := news[0].constant()
					if ook && nok {
						out = append(out, textPhrase(strings.ReplaceAll(s, o, n)))
						continue
					}
				}
			}
			if len(p) == 1 && p[0].hole != nil {
				out = append(out, p)
				continue
			}
			out = append(out, holePhrase("text rewritten by strings.%s at run time", name))
		}
		return dedupe(out), true
	case pkg == "strings" && name == "Join" && len(args) == 2:
		seps := arg(1)
		if len(seps) != 1 {
			return []phrase{holePhrase("text joined by a run-time separator")}, true
		}
		var out []phrase
		for _, ws := range r.list(vb{args[0], e}) {
			p := phrase{}
			whole := true
			for i, w := range ws {
				if w.spread != nil {
					whole = false
					break
				}
				if i > 0 {
					p = joinPhrases(p, seps[0])
				}
				p = joinPhrases(p, w.word)
			}
			if !whole {
				p = holePhrase("text joined from a run-time list")
			}
			out = append(out, p)
		}
		return dedupe(out), true
	case pkg == "fmt" && name == "Sprintf" && len(args) == 2:
		return r.sprintf(vb{args[0], e}, vb{args[1], e}), true
	case pkg == "strconv" && (name == "Itoa" || name == "FormatInt" || name == "FormatUint" || name == "Quote"):
		if c, ok := peel(args[0]).(*ssa.Const); ok && c.Value != nil {
			if name == "Quote" && c.Value.Kind() == constant.String {
				return []phrase{textPhrase(strconv.Quote(constant.StringVal(c.Value)))}, true
			}
			if c.Value.Kind() == constant.Int {
				return []phrase{textPhrase(c.Value.ExactString())}, true
			}
		}
		return []phrase{holePhrase("a number formatted at run time")}, true
	case receiver(f) == "Duration" && name == "String":
		return []phrase{holePhrase("a duration formatted at run time")}, true
	}
	if c.IsInvoke() {
		if len(r.agentInvokeCallees(c, e)) > 0 {
			return nil, false
		}
		if p := r.agentRootReceiver(c, e); p != nil {
			return []phrase{{{hole: &hole{what: fmt.Sprintf("the result of method %s of parameter %s of %s", name, p.Name(), shortFunc(p.Parent())), param: p}}}}, true
		}
		return []phrase{holePhrase("the result of method %s of a %s interface value", name, typeWords(c.Value.Type()))}, true
	}
	if c.StaticCallee() != nil && len(c.StaticCallee().Blocks) == 0 {
		return []phrase{holePhrase("the result of %s", strings.TrimPrefix(f.FullName(), "("))}, true
	}
	return nil, false
}

func basePhrase(p phrase) phrase {
	if s, ok := p.constant(); ok {
		return textPhrase(path.Base(s))
	}
	if n := len(p); n > 0 && p[n-1].hole == nil {
		if i := strings.LastIndex(strings.TrimRight(p[n-1].text, "/"), "/"); i >= 0 {
			return textPhrase(strings.TrimRight(p[n-1].text, "/")[i+1:])
		}
	}
	if n := len(p); n > 0 && p[n-1].hole != nil {
		return phrase{p[n-1]}
	}
	return holePhrase("the base name of a run-time path")
}

func trimPhrase(p phrase, affix string, prefix bool) phrase {
	if s, ok := p.constant(); ok {
		if prefix {
			return textPhrase(strings.TrimPrefix(s, affix))
		}
		return textPhrase(strings.TrimSuffix(s, affix))
	}
	out := slices.Clone(p)
	if prefix && len(out) > 0 && out[0].hole == nil && strings.HasPrefix(out[0].text, affix) {
		out[0].text = strings.TrimPrefix(out[0].text, affix)
		return out
	}
	if !prefix && len(out) > 0 && out[len(out)-1].hole == nil && strings.HasSuffix(out[len(out)-1].text, affix) {
		out[len(out)-1].text = strings.TrimSuffix(out[len(out)-1].text, affix)
		return out
	}
	return holePhrase("text trimmed at run time")
}

func (r *reader) joinPath(list vb) []phrase {
	var out []phrase
	for _, ws := range r.list(list) {
		p := phrase{}
		for i, w := range ws {
			if w.spread != nil {
				p = joinPhrases(p, phrase{{hole: w.spread}})
				continue
			}
			if s, ok := w.word.constant(); ok && s == "" {
				continue
			}
			if i > 0 && len(p) > 0 {
				p = joinPhrases(p, textPhrase("/"))
			}
			p = joinPhrases(p, w.word)
		}
		if s, ok := p.constant(); ok {
			p = textPhrase(path.Clean(s))
		}
		out = append(out, p)
	}
	return dedupe(out)
}

func (r *reader) sprintf(format, list vb) []phrase {
	formats := r.str(format)
	lists := r.list(list)
	var out []phrase
	for _, f := range formats {
		text, ok := f.constant()
		if !ok {
			out = append(out, holePhrase("text formatted from a run-time format"))
			continue
		}
		for _, ws := range lists {
			out = append(out, formatPhrase(text, ws))
		}
	}
	return dedupe(out)
}

func formatPhrase(format string, ws words) phrase {
	p := phrase{}
	next := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			p = joinPhrases(p, textPhrase(format[i:i+1]))
			continue
		}
		if i+1 < len(format) && format[i+1] == '%' {
			p = joinPhrases(p, textPhrase("%"))
			i++
			continue
		}
		if i+1 >= len(format) || next >= len(ws) || ws[next].spread != nil {
			return holePhrase("text formatted at run time")
		}
		verb := format[i+1]
		w := ws[next].word
		next++
		i++
		switch verb {
		case 's', 'v', 'd':
			p = joinPhrases(p, w)
		case 'q':
			if s, ok := w.constant(); ok {
				p = joinPhrases(p, textPhrase(strconv.Quote(s)))
			} else {
				p = joinPhrases(p, holePhrase("a quoted run-time value"))
			}
		default:
			return holePhrase("text formatted at run time")
		}
	}
	return p
}

func (r *reader) list(b vb) []words {
	if b.v == nil {
		return []words{{{spread: &hole{what: "no value"}}}}
	}
	if m, ok := r.lists[b]; ok {
		r.agentRenote(m.notes)
		return m.out
	}
	start := len(r.touched)
	out := r.readList(b)
	r.lists[b] = agentMemo[[]words]{out, r.agentMemoNotes(start)}
	return out
}

func (r *reader) readList(b vb) []words {
	if b.v == nil {
		return []words{{{spread: &hole{what: "no value"}}}}
	}
	b.v = peel(b.v)
	if x, ok := b.e.lookup(b.v); ok {
		return r.list(x)
	}
	if p, ok := b.v.(*ssa.Parameter); ok {
		if prog := r.ix.entryArgs[p]; prog != "" {
			from := fmt.Sprintf("the arguments of the command %s, which the starts of %s give after --", prog, prog)
			return []words{{{spread: &hole{what: fmt.Sprintf("the arguments of the command %s (parameter %s of %s)", prog, p.Name(), shortFunc(p.Parent())), entry: prog, from: from}}}}
		}
		if p.Parent() == r.root {
			return []words{{{spread: &hole{what: "parameter " + p.Name() + " of " + shortFunc(p.Parent()), param: p}}}}
		}
	}
	if field := agentFrameField(b.v); field != nil {
		from := fmt.Sprintf("field %s of the %s frame, which the sending program builds", field.Name(), agentFieldOwner(b.v))
		return []words{{{spread: &hole{what: from, frame: field, from: from}}}}
	}
	spread := func(format string, args ...any) []words {
		return []words{{{spread: &hole{what: fmt.Sprintf(format, args...)}}}}
	}
	leave, ok := r.enter(b)
	if !ok {
		return spread("a list that depends on itself, or past the reading budget")
	}
	defer leave()
	switch v := b.v.(type) {
	case *ssa.Const:
		if v.IsNil() {
			return []words{{}}
		}
	case *ssa.Slice:
		if a, isAlloc := v.X.(*ssa.Alloc); isAlloc && v.Low == nil && v.High == nil {
			return r.arrayWords(a, b.e)
		}
		low := 0
		if v.Low != nil {
			c, isConst := v.Low.(*ssa.Const)
			if !isConst || c.Value == nil {
				return spread("a run-time part of a list")
			}
			n, _ := constant.Int64Val(c.Value)
			low = int(n)
		}
		high := -1
		if v.High != nil {
			c, isConst := v.High.(*ssa.Const)
			if !isConst || c.Value == nil {
				return spread("a run-time part of a list")
			}
			n, _ := constant.Int64Val(c.Value)
			high = int(n)
		}
		var out []words
		for _, ws := range r.list(vb{v.X, b.e}) {
			if high >= 0 {
				head, ok := agentFirstWords(ws, high)
				if !ok {
					if j := agentFromAt(ws); j >= 0 && j < high {
						out = append(out, slices.Clone(ws[:j+1]))
						continue
					}
					out = append(out, words{{spread: cutHole(ws, "a list cut at run time")}})
					continue
				}
				ws = head
			}
			cut, ok := dropWords(ws, low)
			if !ok {
				if j := agentFromAt(ws); j >= 0 && j <= low {
					h := *ws[j].spread
					h.entryWord += low - j
					cut = words{{spread: &h}}
				} else {
					cut = words{{spread: cutHole(ws, "a list with its first words cut at run time")}}
				}
			}
			out = append(out, cut)
		}
		return r.unionWords(out)
	case *ssa.MakeSlice:
		if c, isConst := v.Len.(*ssa.Const); isConst && c.Value != nil && c.Value.ExactString() == "0" {
			return []words{{}}
		}
		return spread("a list filled at run time")
	case *ssa.Call:
		if builtin, isBuiltin := v.Common().Value.(*ssa.Builtin); isBuiltin && builtin.Name() == "append" && len(v.Common().Args) == 2 {
			return r.concatWords(r.list(vb{v.Common().Args[0], b.e}), r.list(vb{v.Common().Args[1], b.e}))
		}
		f, args := callTarget(v.Common())
		if packagePath(f) == "slices" && (f.Name() == "Concat" || f.Name() == "Clone" || f.Name() == "Clip") && len(args) == 1 {
			if f.Name() != "Concat" {
				return r.list(vb{args[0], b.e})
			}
			out := []words{{}}
			for _, part := range r.sliceOfSlices(vb{args[0], b.e}) {
				out = r.concatWords(out, part)
			}
			return out
		}
		if packagePath(f) == "strings" && (f.Name() == "Fields" || f.Name() == "Split") {
			return spread("words split from text at run time")
		}
		if c := v.Common(); (c.IsInvoke() && len(r.agentInvokeCallees(c, b.e)) == 0) || (c.StaticCallee() != nil && len(c.StaticCallee().Blocks) == 0) {
			if c.IsInvoke() {
				if p := r.agentRootReceiver(c, b.e); p != nil {
					return []words{{{spread: &hole{what: fmt.Sprintf("the result of method %s of parameter %s of %s", c.Method.Name(), p.Name(), shortFunc(p.Parent())), param: p}}}}
				}
			}
			return spread("the result of %s", strings.TrimPrefix(f.FullName(), "("))
		}
	}
	from, why, ok := r.flow(b)
	if !ok {
		return spread("a run-time list (%s)", strings.TrimPrefix(fmt.Sprintf("%T", b.v), "*ssa."))
	}
	if len(from) == 0 {
		return spread("%s", why)
	}
	var out []words
	for _, f := range from {
		out = append(out, r.list(f)...)
	}
	return r.unionWords(out)
}

func cutHole(ws words, what string) *hole {
	for _, w := range ws {
		if w.spread != nil {
			return &hole{what: what, param: w.spread.param, self: false}
		}
	}
	return &hole{what: what}
}

func dropWords(ws words, n int) (words, bool) {
	if n > len(ws) {
		return nil, false
	}
	for _, w := range ws[:n] {
		if w.spread != nil {
			return nil, false
		}
	}
	return slices.Clone(ws[n:]), true
}

func agentFirstWords(ws words, k int) (words, bool) {
	for i, w := range ws {
		if i == k {
			return slices.Clone(ws[:k]), true
		}
		if w.spread != nil {
			return nil, false
		}
	}
	return slices.Clone(ws), true
}

func (r *reader) arrayWords(a *ssa.Alloc, e *env) []words {
	ptr, ok := a.Type().Underlying().(*types.Pointer)
	if !ok {
		return []words{{{spread: &hole{what: "a run-time list"}}}}
	}
	array, ok := ptr.Elem().Underlying().(*types.Array)
	if !ok || array.Len() > 256 {
		return []words{{{spread: &hole{what: "a run-time list"}}}}
	}
	items := make([]ssa.Value, array.Len())
	at := make([]*ssa.BasicBlock, array.Len())
	for _, ref := range referrers(a) {
		addr, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		index, ok := addr.Index.(*ssa.Const)
		if !ok || index.Value == nil {
			return []words{{{spread: &hole{what: "a list written at run-time positions"}}}}
		}
		i, _ := constant.Int64Val(index.Value)
		for _, use := range referrers(addr) {
			if st, ok := use.(*ssa.Store); ok && st.Addr == addr && i >= 0 && i < array.Len() {
				items[i], at[i] = st.Val, st.Block()
			}
		}
	}
	out := []words{{}}
	for i, item := range items {
		var alts []phrase
		if item == nil {
			alts = []phrase{textPhrase("")}
		} else {
			r.piece(func() { alts = r.str(vb{item, e}) }, item)
			if agentTestedNonEmpty(at[i], item) {
				alts = agentNonEmpty(alts)
			}
		}
		var next []words
		for _, ws := range out {
			for _, p := range alts {
				next = append(next, append(slices.Clone(ws), entry{word: p}))
			}
		}
		out = r.unionWords(next)
	}
	return out
}

func (r *reader) sliceOfSlices(b vb) [][]words {
	s, ok := peel(b.v).(*ssa.Slice)
	if !ok {
		return [][]words{{{{spread: &hole{what: "a run-time list of lists"}}}}}
	}
	a, ok := s.X.(*ssa.Alloc)
	if !ok {
		return [][]words{{{{spread: &hole{what: "a run-time list of lists"}}}}}
	}
	array, ok := a.Type().Underlying().(*types.Pointer).Elem().Underlying().(*types.Array)
	if !ok {
		return nil
	}
	parts := make([][]words, array.Len())
	for _, ref := range referrers(a) {
		addr, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		index, ok := addr.Index.(*ssa.Const)
		if !ok || index.Value == nil {
			return [][]words{{{{spread: &hole{what: "a run-time list of lists"}}}}}
		}
		i, _ := constant.Int64Val(index.Value)
		for _, use := range referrers(addr) {
			if st, ok := use.(*ssa.Store); ok && st.Addr == addr && i >= 0 && i < array.Len() {
				parts[i] = r.list(vb{st.Val, b.e})
			}
		}
	}
	return parts
}

func (r *reader) concatWords(a, b []words) []words {
	if len(a)*len(b) > alternativeLimit && agentAllAfterDash(b) {
		if fronts := agentOnePerFront(a, 2); len(fronts) < len(a) {
			r.elided += (len(a) - len(fronts)) * len(b)
			a = fronts
		}
	}
	if len(a)*len(b) > alternativeLimit {
		kb := min(len(b), max(productRightKeep, alternativeLimit/max(1, len(a))))
		ka := max(1, min(len(a), alternativeLimit/kb))
		r.elided += len(a)*len(b) - ka*kb
		a, b = spread(a, ka), spread(b, kb)
	}
	var out []words
	for _, x := range a {
		for _, y := range b {
			out = append(out, append(slices.Clone(x), y...))
		}
	}
	return r.unionWords(out)
}

func agentAllAfterDash(b []words) bool {
	for _, ws := range b {
		if len(ws) == 0 || ws[0].spread != nil {
			return false
		}
		if s, ok := ws[0].word.constant(); !ok || s != "--" {
			return false
		}
	}
	return len(b) > 0
}

func agentOnePerFront(in []words, n int) []words {
	seen := map[string]bool{}
	var out []words
	for _, ws := range in {
		front := ws[:min(n, len(ws))]
		if i := slices.IndexFunc(front, func(e entry) bool { return e.spread != nil }); i >= 0 {
			front = front[:i]
		}
		if k := front.key(); !seen[k] {
			seen[k] = true
			out = append(out, ws)
		}
	}
	return out
}

func (r *reader) unionWords(in []words) []words {
	seen := map[string]bool{}
	var out []words
	for _, ws := range in {
		k := ws.key()
		if !seen[k] {
			seen[k] = true
			out = append(out, ws)
		}
	}
	if len(out) <= alternativeLimit {
		return out
	}
	longest := 0
	for _, ws := range out {
		longest = max(longest, len(ws))
	}
	frontOf := func(ws words, n int) string {
		front := ws[:min(n, len(ws))]
		if i := slices.IndexFunc(front, func(e entry) bool { return e.spread != nil }); i >= 0 {
			front = front[:i]
		}
		return front.key()
	}
	length := 0
	for n := 0; n <= longest; n++ {
		fronts := map[string]bool{}
		for _, ws := range out {
			fronts[frontOf(ws, n)] = true
		}
		if len(fronts) > unionFronts {
			break
		}
		length = n
	}
	keep := map[int]bool{}
	fronts := map[string]bool{}
	for i, ws := range out {
		if k := frontOf(ws, length); !fronts[k] {
			fronts[k] = true
			keep[i] = true
		}
	}
	index := make([]int, len(out))
	for i := range index {
		index[i] = i
	}
	for _, i := range spread(index, alternativeLimit) {
		if len(keep) >= alternativeLimit {
			break
		}
		keep[i] = true
	}
	kept := make([]words, 0, len(keep))
	for i, ws := range out {
		if keep[i] {
			kept = append(kept, ws)
		}
	}
	r.elided += len(out) - len(kept)
	return kept
}
