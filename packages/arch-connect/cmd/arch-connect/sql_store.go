package main

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

type sqlStores struct {
	w               *world
	functions       []*ssa.Function
	calls           []ssa.CallInstruction
	uses            map[ssa.Value][]ssa.Instruction
	fieldStores     map[*types.Var][]*ssa.Store
	invokes         map[string][]ssa.CallInstruction
	fieldCalls      map[*types.Var][]ssa.CallInstruction
	fieldLoads      map[*types.Var][]ssa.Value
	dynamic         map[*ssa.Function][]dynamicSite
	fieldTexts      map[*types.Var][][]sqlPiece
	statements      map[ssa.CallInstruction]statementVia
	sets            []*migrationSet
	anchors         map[*types.TypeName]*anchor
	handles         map[types.Type]bool
	memo            map[ssa.Value]origins
	memoDepth       map[ssa.Value]int
	onStack         map[ssa.Value]int
	low             int
	deep            bool
	sends           map[ssa.Value][]ssa.CallInstruction
	owners          map[string]map[string]string
	sequences       map[string]map[string]*sqlSequence
	fieldResolvable map[sqlFieldKey]bool
	codeCreated     map[string]bool
}

type anchor struct {
	store string
	set   *migrationSet
	how   string
}

type origins struct {
	found map[string]string
	open  string
	entry map[string]map[*ssa.Function]bool
	first map[string]map[ssa.CallInstruction]bool
}

func (o *origins) add(other origins) {
	if len(other.found) > 0 {
		o.entry = sqlJoinEntries(o.found, o.entry, other.found, other.entry)
		o.first = sqlJoinFirst(o.found, o.first, other.found, other.first)
	}
	for store, how := range other.found {
		if o.found == nil {
			o.found = map[string]string{}
		}
		if old, ok := o.found[store]; !ok || sqlShorterHow(how, old) {
			o.found[store] = how
		}
	}
	if o.open == "" || other.open != "" && other.open < o.open {
		o.open = other.open
	}
}

func sqlEntrySet(entry map[string]map[*ssa.Function]bool, store string) map[*ssa.Function]bool {
	if set, ok := entry[store]; ok {
		return set
	}
	return map[*ssa.Function]bool{nil: true}
}

func sqlJoinEntries(aFound map[string]string, a map[string]map[*ssa.Function]bool, bFound map[string]string, b map[string]map[*ssa.Function]bool) map[string]map[*ssa.Function]bool {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]map[*ssa.Function]bool, len(a)+len(b))
	for store, set := range a {
		out[store] = set
	}
	for store := range bFound {
		bSet := sqlEntrySet(b, store)
		if _, ok := aFound[store]; !ok {
			if _, has := b[store]; has {
				out[store] = bSet
			}
			continue
		}
		aSet := sqlEntrySet(a, store)
		merged := make(map[*ssa.Function]bool, len(aSet)+len(bSet))
		for fn := range aSet {
			merged[fn] = true
		}
		for fn := range bSet {
			merged[fn] = true
		}
		if len(merged) == 1 && merged[nil] {
			delete(out, store)
		} else {
			out[store] = merged
		}
	}
	return out
}

func sqlJoinFirst(aFound map[string]string, a map[string]map[ssa.CallInstruction]bool, bFound map[string]string, b map[string]map[ssa.CallInstruction]bool) map[string]map[ssa.CallInstruction]bool {
	out := make(map[string]map[ssa.CallInstruction]bool, len(a)+len(b))
	for store, set := range a {
		out[store] = set
	}
	for store := range bFound {
		bSet, bHas := b[store]
		if _, ok := aFound[store]; !ok {
			if bHas {
				out[store] = bSet
			}
			continue
		}
		aSet, aHas := a[store]
		if !aHas || !bHas {
			delete(out, store)
			continue
		}
		merged := make(map[ssa.CallInstruction]bool, len(aSet)+len(bSet))
		for c := range aSet {
			merged[c] = true
		}
		for c := range bSet {
			merged[c] = true
		}
		out[store] = merged
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *sqlStores) crossed(result origins, step string, site ssa.CallInstruction) origins {
	out := s.wrap(result, step)
	if len(out.found) == 0 {
		return out
	}
	out.entry = make(map[string]map[*ssa.Function]bool, len(out.found))
	out.first = make(map[string]map[ssa.CallInstruction]bool, len(out.found))
	for store := range out.found {
		inner := sqlEntrySet(result.entry, store)
		set := make(map[*ssa.Function]bool, len(inner))
		for fn := range inner {
			if fn == nil {
				fn = site.Parent()
			}
			set[fn] = true
		}
		out.entry[store] = set
		out.first[store] = map[ssa.CallInstruction]bool{site: true}
	}
	return out
}

func sqlShorterHow(a, b string) bool {
	if la, lb := sqlLooseSteps(a), sqlLooseSteps(b); la != lb {
		return la < lb
	}
	if sa, sb := strings.Count(a, " <- "), strings.Count(b, " <- "); sa != sb {
		return sa < sb
	}
	return a < b
}

func sqlLooseSteps(how string) int {
	n, lost := 0, false
	for _, step := range strings.Split(how, " <- ") {
		switch {
		case strings.HasPrefix(step, "field ") && strings.Contains(step, " assigned at "):
			lost = true
		case lost && strings.HasPrefix(step, "parameter ") && strings.Contains(step, " passed at "):
			n++
		}
	}
	return n
}

func (w *world) stores() *sqlStores {
	s := &sqlStores{w: w, uses: map[ssa.Value][]ssa.Instruction{}, fieldStores: map[*types.Var][]*ssa.Store{},
		invokes: map[string][]ssa.CallInstruction{}, fieldCalls: map[*types.Var][]ssa.CallInstruction{}, fieldLoads: map[*types.Var][]ssa.Value{}, dynamic: map[*ssa.Function][]dynamicSite{}, fieldTexts: map[*types.Var][][]sqlPiece{}, statements: map[ssa.CallInstruction]statementVia{},
		anchors: map[*types.TypeName]*anchor{}, handles: map[types.Type]bool{}, memo: map[ssa.Value]origins{}, memoDepth: map[ssa.Value]int{},
		onStack: map[ssa.Value]int{}, low: math.MaxInt, sends: map[ssa.Value][]ssa.CallInstruction{}}
	var prog *ssa.Program
	for _, fn := range w.functions {
		prog = fn.Prog
		break
	}
	if prog == nil {
		return s
	}
	for fn := range ssautil.AllFunctions(prog) {
		s.functions = append(s.functions, fn)
	}
	slices.SortFunc(s.functions, func(a, b *ssa.Function) int {
		if c := s.cmpPos(a.Pos(), b.Pos(), "", ""); c != 0 {
			return c
		}
		return strings.Compare(a.String(), b.String())
	})
	s.calls = slices.Clone(w.calls)
	slices.SortFunc(s.calls, s.cmpCalls)
	for _, fn := range s.functions {
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				for _, op := range ins.Operands(nil) {
					if op == nil || *op == nil {
						continue
					}
					switch v := (*op).(type) {
					case *ssa.Global, *ssa.Function:
						s.uses[v] = append(s.uses[v], ins)
					}
				}
				if call, ok := ins.(ssa.CallInstruction); ok {
					c := call.Common()
					if c.IsInvoke() {
						s.invokes[c.Method.Name()] = append(s.invokes[c.Method.Name()], call)
					} else if c.StaticCallee() == nil {
						var field *types.Var
						switch v := peel(c.Value).(type) {
						case *ssa.UnOp:
							if fa, ok := v.X.(*ssa.FieldAddr); ok {
								field = fieldOf(fa.X.Type(), fa.Field)
							}
						case *ssa.Field:
							field = fieldOf(v.X.Type(), v.Field)
						}
						if field != nil {
							s.fieldCalls[field] = append(s.fieldCalls[field], call)
						}
					}
				}
				if v, ok := ins.(ssa.Value); ok {
					if _, fn := v.Type().Underlying().(*types.Signature); fn {
						if field := fieldLoad(v); field != nil {
							s.fieldLoads[field] = append(s.fieldLoads[field], v)
						}
					}
				}
				if st, ok := ins.(*ssa.Store); ok {
					if fa, ok := st.Addr.(*ssa.FieldAddr); ok {
						if field := fieldOf(fa.X.Type(), fa.Field); field != nil {
							s.fieldStores[field] = append(s.fieldStores[field], st)
						}
					}
				}
			}
		}
	}
	s.sets = s.migrationSets(prog)
	for _, set := range s.sets {
		for _, a := range set.anchors {
			old, ok := s.anchors[a.obj]
			if !ok || old.store != w.repoDir(a.obj) && set.store == w.repoDir(a.obj) {
				s.anchors[a.obj] = &anchor{store: set.store, set: set, how: a.how}
			}
		}
	}
	s.owners = map[string]map[string]string{}
	return s
}

func (s *sqlStores) cmpPos(a, b token.Pos, as, bs string) int {
	if a != b {
		pa, pb := s.w.fset.PositionFor(a, false), s.w.fset.PositionFor(b, false)
		if c := cmp.Or(strings.Compare(pa.Filename, pb.Filename), cmp.Compare(pa.Offset, pb.Offset)); c != 0 {
			return c
		}
	}
	return strings.Compare(as, bs)
}

func fieldOf(t types.Type, index int) *types.Var {
	t = types.Unalias(t)
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok || index >= st.NumFields() {
		return nil
	}
	return st.Field(index).Origin()
}

func typeNameOf(t types.Type) *types.TypeName {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

func (w *world) pos(p token.Pos) string {
	if !p.IsValid() {
		return "?"
	}
	at := w.fset.PositionFor(p, false)
	if f, ok := w.files[w.fset.File(p)]; ok {
		return f.name + ":" + strconv.Itoa(at.Line)
	}
	return path.Base(at.Filename) + ":" + strconv.Itoa(at.Line)
}

func (w *world) repoDir(obj types.Object) string {
	if f, ok := w.files[w.fset.File(obj.Pos())]; ok {
		return path.Dir(f.name)
	}
	return ""
}

var handleTypes = map[string]bool{
	pgxPkg + ".Tx": true, pgxPkg + ".Conn": true, pgxPkg + "/pgxpool.Pool": true, pgxPkg + "/pgxpool.Conn": true,
	pgxPkg + "/pgxpool.Tx": true, pgxPkg + "/pgconn.PgConn": true, "database/sql.DB": true, "database/sql.Tx": true, "database/sql.Conn": true,
}

func (s *sqlStores) isHandle(t types.Type) bool {
	return s.handle(t, 3)
}

func (s *sqlStores) handle(t types.Type, depth int) bool {
	t = types.Unalias(t)
	if known, ok := s.handles[t]; ok {
		return known
	}
	s.handles[t] = false
	result := false
	base := t
	if p, ok := base.Underlying().(*types.Pointer); ok {
		base = types.Unalias(p.Elem())
	}
	if n, ok := base.(*types.Named); ok && n.Obj().Pkg() != nil && handleTypes[n.Obj().Pkg().Path()+"."+n.Obj().Name()] {
		result = true
	} else if methodsQuery(t) {
		result = true
	} else if st, ok := base.Underlying().(*types.Struct); ok && depth > 0 {
		if n := typeNameOf(base); n != nil && n.Pkg() != nil && s.w.repoDir(n) != "" {
			for i := range st.NumFields() {
				if s.handle(st.Field(i).Type(), depth-1) {
					result = true
					break
				}
			}
		}
	}
	s.handles[t] = result
	return result
}

func methodsQuery(t types.Type) bool {
	set := types.NewMethodSet(t)
	if _, isPtr := t.Underlying().(*types.Pointer); !isPtr && !types.IsInterface(t) {
		set = types.NewMethodSet(types.NewPointer(t))
	}
	for i := range set.Len() {
		f, ok := set.At(i).Obj().(*types.Func)
		if !ok {
			continue
		}
		if queryArgument(f) >= 0 || sqlSendsBatch(f) {
			return true
		}
		if results := f.Type().(*types.Signature).Results(); results.Len() > 0 && knownHandle(results.At(0).Type()) {
			return true
		}
	}
	return false
}

func sqlSendsBatch(f *types.Func) bool {
	sig := f.Type().(*types.Signature)
	if f.Name() != "SendBatch" || sig.Recv() == nil {
		return false
	}
	for i := range sig.Params().Len() {
		if n := typeNameOf(sig.Params().At(i).Type()); n != nil && n.Name() == "Batch" && n.Pkg() != nil && n.Pkg().Path() == pgxPkg {
			return true
		}
	}
	return false
}

func knownHandle(t types.Type) bool {
	if n := typeNameOf(t); n != nil && n.Pkg() != nil {
		return handleTypes[n.Pkg().Path()+"."+n.Name()]
	}
	return false
}

func receiverOf(c *ssa.CallCommon) ssa.Value {
	if c.IsInvoke() {
		return c.Value
	}
	if fn := c.StaticCallee(); fn != nil && fn.Signature.Recv() != nil && len(c.Args) > 0 {
		return c.Args[0]
	}
	return nil
}

func (s *sqlStores) anchorOf(t types.Type) *anchor {
	if n := typeNameOf(t); n != nil {
		return s.anchors[n]
	}
	return nil
}

func (s *sqlStores) storedInAnchor(v ssa.Value) (origins, bool) {
	refs := v.Referrers()
	if refs == nil {
		return origins{}, false
	}
	var result origins
	for _, ref := range *refs {
		st, ok := ref.(*ssa.Store)
		if !ok || st.Val != v {
			continue
		}
		fa, ok := st.Addr.(*ssa.FieldAddr)
		if !ok {
			continue
		}
		if a := s.anchorOf(fa.X.Type()); a != nil {
			at := st.Pos()
			if !at.IsValid() {
				at = fa.X.Pos()
			}
			result.add(found(a.store, fmt.Sprintf("%s is also stored in field %s of %s at %s, %s", describe(v), fieldName(fa.X.Type(), fa.Field), typeName(fa.X.Type()), s.w.pos(at), a.how)))
		}
	}
	return result, len(result.found) > 0
}

const traceDepth = 48

func (s *sqlStores) storeOf(call ssa.CallInstruction) origins {
	c := call.Common()
	h := receiverOf(c)
	if h == nil {
		for _, a := range c.Args {
			if s.isHandle(a.Type()) {
				h = a
				break
			}
		}
	}
	if h == nil {
		return origins{open: "the call has no database handle operand"}
	}
	result := s.trace(binding{value: h}, traceDepth, map[ssa.Value]bool{})
	if len(result.found) == 0 && result.open == "" {
		result.open = fmt.Sprintf("every path the trace follows back from the handle %s at %s comes round to itself", describe(h), s.w.pos(call.Pos()))
	}
	return result
}

func (s *sqlStores) batchType(t types.Type) bool {
	isBatch := func(t types.Type) bool {
		n := typeNameOf(t)
		return n != nil && n.Name() == "Batch" && n.Pkg() != nil && n.Pkg().Path() == pgxPkg
	}
	if isBatch(t) {
		return true
	}
	if s.anchorOf(t) != nil {
		return false
	}
	base := types.Unalias(t)
	if p, ok := base.Underlying().(*types.Pointer); ok {
		base = p.Elem()
	}
	st, ok := base.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range st.NumFields() {
		if isBatch(st.Field(i).Type()) {
			return true
		}
	}
	return false
}

func (s *sqlStores) batchSends(alloc *ssa.Alloc, depth int, active map[ssa.Value]bool) origins {
	var result origins
	for _, sent := range s.valueSends(alloc, sqlBatchSendDepth, map[ssa.Value]bool{}) {
		c := sent.Common()
		operands := c.Args
		if c.IsInvoke() {
			operands = append([]ssa.Value{c.Value}, operands...)
		}
		for _, op := range operands {
			if s.batchType(op.Type()) || !s.isHandle(op.Type()) {
				continue
			}
			result.add(s.wrap(s.trace(binding{value: op}, depth, active), fmt.Sprintf("the batch made at %s is sent with %s at %s", s.w.pos(alloc.Pos()), calleeName(c), s.w.pos(sent.Pos()))))
		}
	}
	if len(result.found) == 0 && result.open == "" {
		result.open = fmt.Sprintf("no call in the analyzed code sends the batch made at %s through a traced handle", s.w.pos(alloc.Pos()))
	}
	return result
}

func (s *sqlStores) callsTaking(v ssa.Value, depth int, seen map[ssa.Value]bool) []ssa.CallInstruction {
	if depth == 0 || seen[v] || v.Referrers() == nil {
		return nil
	}
	seen[v] = true
	var out []ssa.CallInstruction
	for _, ref := range *v.Referrers() {
		switch r := ref.(type) {
		case ssa.CallInstruction:
			out = append(out, r)
		case *ssa.FieldAddr, *ssa.UnOp, *ssa.MakeInterface, *ssa.ChangeType:
			out = append(out, s.callsTaking(r.(ssa.Value), depth-1, seen)...)
		}
	}
	return out
}

func (s *sqlStores) staticSites(fn *ssa.Function) []ssa.CallInstruction {
	node := s.w.graph.Nodes[fn]
	if node == nil {
		return nil
	}
	var out []ssa.CallInstruction
	for _, e := range node.In {
		out = append(out, e.Site)
	}
	slices.SortFunc(out, s.cmpCalls)
	return slices.CompactFunc(out, func(a, b ssa.CallInstruction) bool { return a == b })
}

func describe(v ssa.Value) string {
	if v.Name() != "" && !strings.HasPrefix(v.Name(), "t") {
		return v.Name()
	}
	return strings.TrimPrefix(types.TypeString(v.Type(), func(p *types.Package) string { return p.Name() }), "")
}

func typeName(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

func found(store, how string) origins { return origins{found: map[string]string{store: how}} }

func openOrigin(format string, args ...any) origins {
	return origins{open: fmt.Sprintf(format, args...)}
}

func (s *sqlStores) trace(b binding, depth int, active map[ssa.Value]bool) origins {
	if b.value == nil {
		return openOrigin("no value")
	}
	if b.frame != nil {
		if bound, ok := b.frame.params[b.value]; ok {
			return s.trace(bound, depth, active)
		}
	}
	v := peel(b.value)
	if a := s.anchorOf(v.Type()); a != nil {
		return found(a.store, fmt.Sprintf("%s is %s, %s", describe(v), typeName(v.Type()), a.how))
	}
	if stored, ok := s.storedInAnchor(v); ok {
		return stored
	}
	if depth == 0 {
		s.deep = true
		return openOrigin("the handle's origin is deeper than %d SSA steps", traceDepth)
	}
	if at, ok := s.onStack[v]; ok {
		s.low = min(s.low, at)
		return origins{}
	}
	if b.frame == nil {
		if memo, ok := s.memo[v]; ok {
			if cut, short := s.memoDepth[v]; !short || depth <= cut {
				s.deep = s.deep || short
				return memo
			}
		}
	}
	level := len(s.onStack)
	s.onStack[v] = level
	low, deep := s.low, s.deep
	s.low, s.deep = math.MaxInt, false
	result := s.traceStep(v, b.frame, depth-1, active)
	delete(s.onStack, v)
	complete := s.low >= level
	if b.frame == nil && complete {
		s.memo[v] = result
		if s.deep {
			s.memoDepth[v] = depth
		} else {
			delete(s.memoDepth, v)
		}
	}
	if complete {
		s.low = low
	} else {
		s.low = min(low, s.low)
	}
	s.deep = deep || s.deep
	return result
}

func (s *sqlStores) wrap(result origins, step string) origins {
	if len(result.found) == 0 {
		return result
	}
	found := make(map[string]string, len(result.found))
	for store, how := range result.found {
		found[store] = step + " <- " + how
	}
	return origins{found: found, open: result.open, entry: result.entry, first: result.first}
}

func (s *sqlStores) traceStep(v ssa.Value, f *frame, depth int, active map[ssa.Value]bool) origins {
	follow := func(x ssa.Value) origins { return s.trace(binding{x, f}, depth, active) }
	switch x := v.(type) {
	case *ssa.Parameter:
		return s.traceParameter(x, depth, active)
	case *ssa.FreeVar:
		return s.traceFreeVar(x, depth, active)
	case *ssa.UnOp:
		if x.Op == token.MUL {
			return s.traceAddress(x.X, f, depth, active)
		}
	case *ssa.Field:
		if a := s.anchorOf(x.X.Type()); a != nil {
			return found(a.store, fmt.Sprintf("field %s of %s, %s", fieldName(x.X.Type(), x.Field), typeName(x.X.Type()), a.how))
		}
		what := "field " + fieldName(x.X.Type(), x.Field)
		stored, ok := s.objectField(binding{x.X, f}, x.Field, what, depth, active)
		if ok && len(stored.found) > 0 {
			return stored
		}
		if inner := follow(x.X); len(inner.found) > 0 {
			return inner
		}
		if ok {
			return stored
		}
		return s.traceField(x.X.Type(), x.Field, depth, active)
	case *ssa.Phi:
		var result origins
		for _, e := range x.Edges {
			result.add(follow(e))
		}
		return result
	case *ssa.TypeAssert:
		return follow(x.X)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return s.traceCall(call, x.Index, f, depth, active)
		}
	case *ssa.Call:
		return s.traceCall(x, 0, f, depth, active)
	case *ssa.Alloc:
		if s.batchType(x.Type()) {
			return s.batchSends(x, depth, active)
		}
		var result origins
		if x.Referrers() != nil {
			for _, ref := range *x.Referrers() {
				fa, ok := ref.(*ssa.FieldAddr)
				if !ok || fa.Referrers() == nil {
					continue
				}
				for _, use := range *fa.Referrers() {
					if st, ok := use.(*ssa.Store); ok && st.Addr == fa && s.isHandle(st.Val.Type()) {
						result.add(s.wrap(follow(st.Val), fmt.Sprintf("field %s of %s made at %s", fieldName(x.Type(), fa.Field), typeName(x.Type()), s.w.pos(x.Pos()))))
					}
				}
			}
		}
		if len(result.found) == 0 && result.open == "" {
			result.open = fmt.Sprintf("%s made at %s holds no traced handle", typeName(x.Type()), s.w.pos(x.Pos()))
		}
		return result
	case *ssa.Const:
		return origins{}
	case *ssa.Global:
		return s.traceStored(s.globalStores(x), nil, fmt.Sprintf("global %s", x.Name()), depth, active)
	}
	return openOrigin("the handle is %s at %s, which the trace does not follow", strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa."), s.w.pos(v.Pos()))
}

func fieldName(t types.Type, i int) string {
	if v := fieldOf(t, i); v != nil {
		return v.Name()
	}
	return fmt.Sprint(i)
}

func cellStores(a *ssa.Alloc) []*ssa.Store {
	var stores []*ssa.Store
	if a.Referrers() == nil {
		return nil
	}
	for _, ref := range *a.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr == a {
				stores = append(stores, r)
			}
		case *ssa.MakeClosure:
			fn, ok := r.Fn.(*ssa.Function)
			if !ok {
				continue
			}
			for i, b := range r.Bindings {
				if b != a || i >= len(fn.FreeVars) || fn.FreeVars[i].Referrers() == nil {
					continue
				}
				for _, use := range *fn.FreeVars[i].Referrers() {
					if st, ok := use.(*ssa.Store); ok && st.Addr == fn.FreeVars[i] {
						stores = append(stores, st)
					}
				}
			}
		}
	}
	return stores
}

func (s *sqlStores) globalStores(g *ssa.Global) []*ssa.Store {
	var out []*ssa.Store
	for _, ins := range s.uses[g] {
		if st, ok := ins.(*ssa.Store); ok && st.Addr == g {
			out = append(out, st)
		}
	}
	return out
}

func (s *sqlStores) traceStored(stores []*ssa.Store, f *frame, what string, depth int, active map[ssa.Value]bool) origins {
	if len(stores) == 0 {
		return openOrigin("%s is assigned nowhere in the analyzed code", what)
	}
	var result origins
	for _, st := range stores {
		traced := s.trace(binding{st.Val, f}, depth, active)
		if _, spilled := st.Val.(*ssa.Parameter); spilled && !st.Pos().IsValid() {
			result.add(traced)
			continue
		}
		result.add(s.wrap(traced, fmt.Sprintf("%s assigned at %s", what, s.w.pos(st.Pos()))))
	}
	return result
}

func (s *sqlStores) traceField(t types.Type, index int, depth int, active map[ssa.Value]bool) origins {
	field := fieldOf(t, index)
	if field == nil {
		return openOrigin("field %d of %s", index, typeName(t))
	}
	return s.traceStored(s.fieldStores[field], nil, fmt.Sprintf("field %s of %s", field.Name(), typeName(t)), depth, active)
}

func (s *sqlStores) traceAddress(addr ssa.Value, f *frame, depth int, active map[ssa.Value]bool) origins {
	switch a := addr.(type) {
	case *ssa.FieldAddr:
		if an := s.anchorOf(a.X.Type()); an != nil {
			return found(an.store, fmt.Sprintf("field %s of %s, %s", fieldName(a.X.Type(), a.Field), typeName(a.X.Type()), an.how))
		}
		what := "field " + fieldName(a.X.Type(), a.Field) + " of " + typeName(a.X.Type())
		stored, ok := s.objectField(binding{a.X, f}, a.Field, what, depth, active)
		if ok && len(stored.found) > 0 {
			return stored
		}
		if inner := s.trace(binding{a.X, f}, depth, active); len(inner.found) > 0 {
			return s.wrap(inner, what)
		}
		if ok {
			return stored
		}
		return s.traceField(a.X.Type(), a.Field, depth, active)
	case *ssa.Alloc:
		return s.traceStored(cellStores(a), f, fmt.Sprintf("local %s", a.Comment), depth, active)
	case *ssa.Global:
		return s.traceStored(s.globalStores(a), nil, fmt.Sprintf("global %s", a.Name()), depth, active)
	case *ssa.FreeVar:
		fn := a.Parent()
		index := slices.Index(fn.FreeVars, a)
		var result origins
		for _, ins := range s.uses[fn] {
			if mc, ok := ins.(*ssa.MakeClosure); ok && mc.Fn == fn && index >= 0 && index < len(mc.Bindings) {
				result.add(s.traceAddress(mc.Bindings[index], nil, depth, active))
			}
		}
		if len(result.found) == 0 && result.open == "" {
			result.open = fmt.Sprintf("the handle is captured variable %s of %s, which no closure binds to a traced handle", a.Name(), fn.String())
		}
		return result
	case *ssa.Parameter:
		return s.trace(binding{addr, f}, depth, active)
	}
	return openOrigin("the handle is loaded from %s at %s, which the trace does not follow", strings.TrimPrefix(fmt.Sprintf("%T", addr), "*ssa."), s.w.pos(addr.Pos()))
}

func (s *sqlStores) traceCall(call *ssa.Call, index int, f *frame, depth int, active map[ssa.Value]bool) origins {
	c := call.Common()
	callee := c.StaticCallee()
	if callee == nil && !c.IsInvoke() {
		callee = s.boundFunction(binding{c.Value, f})
	}
	if callee != nil && len(callee.Blocks) > 0 && len(callee.Params) == len(c.Args) {
		local := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
		for i, p := range callee.Params {
			local.params[p] = binding{c.Args[i], f}
		}
		var result origins
		for _, block := range callee.Blocks {
			if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
				result.add(s.trace(binding{ret.Results[index], local}, depth, active))
			}
		}
		if len(result.found) > 0 {
			return s.wrap(result, fmt.Sprintf("returned by %s at %s", callee.Name(), s.w.pos(call.Pos())))
		}
		return result
	}
	var result origins
	operands := c.Args
	if c.IsInvoke() {
		operands = append([]ssa.Value{c.Value}, operands...)
	}
	handles := false
	for _, op := range operands {
		if s.isHandle(op.Type()) {
			handles = true
			result.add(s.trace(binding{op, f}, depth, active))
		}
	}
	if len(result.found) == 0 {
		var made origins
		for _, op := range operands {
			if !s.isHandle(op.Type()) && carrier(op.Type()) && !isConst(op) {
				made.add(s.trace(binding{op, f}, depth, active))
			}
		}
		if len(made.found) > 0 {
			result = made
		}
	}
	name := calleeName(c)
	if len(result.found) > 0 {
		return s.wrap(result, fmt.Sprintf("result of %s at %s", name, s.w.pos(call.Pos())))
	}
	if !handles {
		result.open = fmt.Sprintf("the handle is opened by %s at %s from values known only at run time, and no migration set the code applies reaches it", name, s.w.pos(call.Pos()))
	}
	return result
}

func isConst(v ssa.Value) bool {
	_, ok := peel(v).(*ssa.Const)
	return ok
}

func (s *sqlStores) boundFunction(b binding) *ssa.Function {
	for range 8 {
		if b.frame != nil {
			if bound, ok := b.frame.params[b.value]; ok {
				b = bound
				continue
			}
		}
		switch x := peel(b.value).(type) {
		case *ssa.Function:
			return x
		case *ssa.MakeClosure:
			fn, _ := x.Fn.(*ssa.Function)
			return fn
		}
		return nil
	}
	return nil
}

func calleeName(c *ssa.CallCommon) string {
	if c.IsInvoke() {
		return c.Method.FullName()
	}
	if fn := c.StaticCallee(); fn != nil {
		if obj, ok := fn.Object().(*types.Func); ok {
			return strings.TrimPrefix(obj.FullName(), "")
		}
		return fn.String()
	}
	return "a function value"
}

func (s *sqlStores) traceParameter(p *ssa.Parameter, depth int, active map[ssa.Value]bool) origins {
	fn := p.Parent()
	index := slices.Index(fn.Params, p)
	var result origins
	sites := s.staticSites(fn)
	for _, site := range sites {
		args := site.Common().Args
		if index >= 0 && index < len(args) {
			result.add(s.crossed(s.trace(binding{value: args[index]}, depth, active), fmt.Sprintf("parameter %s of %s passed at %s", p.Name(), fn.Name(), s.w.pos(site.Pos())), site))
		}
	}
	dynamic := s.dynamicSites(fn)
	for _, site := range dynamic {
		args := site.call.Common().Args
		at := index - site.skip
		if at >= 0 && at < len(args) {
			result.add(s.crossed(s.trace(binding{args[at], s.sqlPassFrame(site)}, depth, active), fmt.Sprintf("parameter %s of %s passed at %s (%s)", p.Name(), fn.Name(), s.w.pos(site.call.Pos()), site.how), site.call))
		}
	}
	values := s.functionValues(fn)
	for _, use := range values {
		result.add(s.traceCallback(p, index, use, depth, active))
	}
	if len(result.found) == 0 && result.open == "" {
		if len(sites) == 0 && len(values) == 0 && len(dynamic) == 0 {
			result.open = fmt.Sprintf("the handle is parameter %s of %s, which has no static caller in the analyzed code", p.Name(), fn.String())
		} else {
			result.open = fmt.Sprintf("no caller of %s passes a traced handle as %s", fn.String(), p.Name())
		}
	}
	return result
}

func (s *sqlStores) sqlPassFrame(site dynamicSite) *frame {
	var outer *frame
	var entered *ssa.Function
	for i, pass := range site.chain {
		c := pass.Common()
		callee := c.StaticCallee()
		if callee == nil || len(callee.Params) != len(c.Args) || i > 0 && pass.Parent() != entered {
			return nil
		}
		local := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
		for j, p := range callee.Params {
			local.params[p] = binding{c.Args[j], outer}
		}
		outer, entered = local, callee
	}
	if entered == nil || entered != site.call.Parent() {
		return nil
	}
	return outer
}

type dynamicSite struct {
	call  ssa.CallInstruction
	skip  int
	how   string
	pass  ssa.CallInstruction
	chain sqlPasses
}

func (s *sqlStores) dynamicSites(fn *ssa.Function) []dynamicSite {
	if sites, ok := s.dynamic[fn]; ok {
		return sites
	}
	sites := s.findDynamicSites(fn)
	s.dynamic[fn] = sites
	return sites
}

func (s *sqlStores) findDynamicSites(fn *ssa.Function) []dynamicSite {
	var out []dynamicSite
	if recv := fn.Signature.Recv(); recv != nil && fn.Parent() == nil {
		name := fn.Name()
		if obj, ok := fn.Object().(*types.Func); ok {
			name = obj.Name()
		}
		for _, call := range s.invokes[name] {
			iface, ok := call.Common().Value.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			t := recv.Type()
			var ptr types.Type = types.NewPointer(t)
			if _, isPtr := t.(*types.Pointer); isPtr {
				ptr = t
			}
			if types.Implements(t, iface) || types.Implements(ptr, iface) {
				out = append(out, dynamicSite{call: call, skip: 1, how: fmt.Sprintf("a call of interface method %s, which %s implements", call.Common().Method.FullName(), typeName(t))})
			}
		}
	}
	return append(out, s.valueCalls(fn)...)
}

func (s *sqlStores) functionValues(fn *ssa.Function) []callbackUse {
	var out []callbackUse
	for _, ins := range s.uses[fn] {
		switch x := ins.(type) {
		case *ssa.MakeClosure:
			if x.Fn == fn && x.Referrers() != nil {
				for _, ref := range *x.Referrers() {
					if call, ok := ref.(ssa.CallInstruction); ok && call.Common().Value != x {
						out = append(out, callbackUse{call, x})
					}
				}
			}
		case ssa.CallInstruction:
			if x.Common().Value != fn || x.Common().IsInvoke() {
				out = append(out, callbackUse{x, fn})
			}
		}
	}
	return out
}

type callbackUse struct {
	call  ssa.CallInstruction
	value ssa.Value
}

func (s *sqlStores) traceCallback(p *ssa.Parameter, index int, use callbackUse, depth int, active map[ssa.Value]bool) origins {
	c := use.call.Common()
	at := s.w.pos(use.call.Pos())
	callee := c.StaticCallee()
	argIndex := slices.Index(c.Args, use.value)
	var result origins
	if callee != nil && len(callee.Blocks) > 0 && argIndex >= 0 && argIndex < len(callee.Params) && len(callee.Params) == len(c.Args) {
		local := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
		for i, param := range callee.Params {
			local.params[param] = binding{c.Args[i], nil}
		}
		for _, inner := range s.invocations(callee.Params[argIndex], local, 4, map[ssa.Value]bool{}) {
			args := inner.call.Common().Args
			if index >= 0 && index < len(args) {
				result.add(s.trace(binding{args[index], inner.frame}, depth, active))
			}
		}
		if len(result.found) > 0 {
			return s.crossed(result, fmt.Sprintf("parameter %s of the function passed to %s at %s", p.Name(), callee.Name(), at), use.call)
		}
	}
	operands := c.Args
	if recv := receiverOf(c); recv != nil && c.IsInvoke() {
		operands = append([]ssa.Value{recv}, operands...)
	}
	var other origins
	for _, op := range operands {
		if op != use.value && s.isHandle(op.Type()) {
			other.add(s.trace(binding{value: op}, depth, active))
		}
	}
	if len(other.found) > 0 {
		return s.crossed(other, fmt.Sprintf("parameter %s of the function passed with handle %s to %s at %s", p.Name(), describeHandles(operands, use.value, s), calleeName(c), at), use.call)
	}
	result.add(other)
	return result
}

func describeHandles(ops []ssa.Value, skip ssa.Value, s *sqlStores) string {
	var names []string
	for _, op := range ops {
		if op != skip && s.isHandle(op.Type()) {
			names = append(names, typeName(op.Type()))
		}
	}
	return strings.Join(names, ", ")
}

type sqlInvocation struct {
	call  ssa.CallInstruction
	frame *frame
}

func (s *sqlStores) invocations(param ssa.Value, f *frame, depth int, seen map[ssa.Value]bool) []sqlInvocation {
	if depth == 0 || seen[param] || param.Referrers() == nil {
		return nil
	}
	seen[param] = true
	var out []sqlInvocation
	for _, ref := range *param.Referrers() {
		call, ok := ref.(ssa.CallInstruction)
		if !ok {
			continue
		}
		c := call.Common()
		if c.Value == param && !c.IsInvoke() {
			out = append(out, sqlInvocation{call, f})
			continue
		}
		if callee := c.StaticCallee(); callee != nil && len(callee.Params) == len(c.Args) {
			if i := slices.Index(c.Args, param); i >= 0 {
				inner := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
				for j, p := range callee.Params {
					inner.params[p] = binding{c.Args[j], f}
				}
				out = append(out, s.invocations(callee.Params[i], inner, depth-1, seen)...)
			}
		}
	}
	return out
}

func (s *sqlStores) traceFreeVar(fv *ssa.FreeVar, depth int, active map[ssa.Value]bool) origins {
	fn := fv.Parent()
	index := slices.Index(fn.FreeVars, fv)
	var result origins
	for _, ins := range s.uses[fn] {
		mc, ok := ins.(*ssa.MakeClosure)
		if !ok || mc.Fn != fn || index < 0 || index >= len(mc.Bindings) {
			continue
		}
		result.add(s.trace(binding{value: mc.Bindings[index]}, depth, active))
	}
	if len(result.found) == 0 && result.open == "" {
		result.open = fmt.Sprintf("the handle is captured variable %s of %s, which no closure binds to a traced handle", fv.Name(), fn.String())
	}
	return result
}
