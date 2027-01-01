package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
)

type natsLeaf struct {
	at    binding
	pos   token.Pos
	why   string
	guess string
}

type natsOrigin struct {
	chain []binding
	open  string
}

type natsHandle struct {
	f     *types.Func
	args  []ssa.Value
	recv  ssa.Value
	frame *frame
	pos   token.Pos
	open  string
	guess string
}

type natsName struct {
	name, group, how string
	pos              token.Pos
	open             string
	opened           token.Pos
}

type natsFieldKey struct {
	owner *types.TypeName
	field int
}

type natsIndex struct {
	repo           map[*ssa.Package]bool
	repoTypes      map[*types.Package]bool
	fields         map[natsFieldKey][]natsLeaf
	invokes        map[string][]ssa.CallInstruction
	methods        map[string][]*ssa.Function
	taken          map[*ssa.Function]bool
	takenObj       map[types.Object]bool
	outsideMethods map[string]bool
	fieldLater     map[natsFieldKey]bool
	natsLater      map[natsFieldKey][]natsLaterWrite
	natsBodies     []*ssa.Function
	natsFuncFields map[natsFieldKey][]natsLeaf
}

type natsLaterWrite struct {
	val, base ssa.Value
	pos       token.Pos
}

var (
	natsIndexMu sync.Mutex
	natsIndexes = map[*world]*natsIndex{}
)

func natsPackageOf(fn *ssa.Function) *ssa.Package {
	if fn.Pkg != nil {
		return fn.Pkg
	}
	if origin := fn.Origin(); origin != nil {
		return origin.Pkg
	}
	if parent := fn.Parent(); parent != nil {
		return natsPackageOf(parent)
	}
	if obj := fn.Object(); fn.Synthetic != "" && obj != nil && obj.Pkg() != nil {
		return fn.Prog.Package(obj.Pkg())
	}
	return nil
}

func (w *world) natsIndex() *natsIndex {
	natsIndexMu.Lock()
	defer natsIndexMu.Unlock()
	if ix := natsIndexes[w]; ix != nil {
		return ix
	}
	ix := &natsIndex{
		repo: map[*ssa.Package]bool{}, repoTypes: map[*types.Package]bool{}, fields: map[natsFieldKey][]natsLeaf{},
		invokes: map[string][]ssa.CallInstruction{}, methods: map[string][]*ssa.Function{}, taken: map[*ssa.Function]bool{},
		takenObj: map[types.Object]bool{}, outsideMethods: map[string]bool{}, fieldLater: map[natsFieldKey]bool{},
		natsLater: map[natsFieldKey][]natsLaterWrite{}, natsFuncFields: map[natsFieldKey][]natsLeaf{},
	}
	natsIndexes[w] = ix
	prog := natsOwnProgram(w)
	for _, fn := range w.functions {
		if _, ok := w.files[w.fset.File(fn.Pos())]; ok && fn.Pkg != nil {
			ix.repo[fn.Pkg] = true
			ix.repoTypes[fn.Pkg.Pkg] = true
		}
	}
	if prog == nil {
		return ix
	}
	for _, fn := range natsSortedFunctions(prog) {
		if !ix.repo[natsPackageOf(fn)] {
			continue
		}
		if fn.Syntax() != nil {
			ix.natsBodies = append(ix.natsBodies, fn)
		}
		if fn.Signature.Recv() != nil && fn.Synthetic == "" && len(fn.Blocks) > 0 {
			ix.methods[fn.Name()] = append(ix.methods[fn.Name()], fn)
		}
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				var callee *ssa.Value
				if call, ok := ins.(ssa.CallInstruction); ok {
					callee = &call.Common().Value
				}
				for _, op := range ins.Operands(nil) {
					if used, ok := (*op).(*ssa.Function); ok && op != callee {
						ix.taken[used] = true
						if used.Synthetic != "" && used.Object() != nil {
							ix.takenObj[used.Object()] = true
						}
					}
				}
				if made, ok := ins.(*ssa.MakeInterface); ok {
					ix.noteOutsideInterface(made.Type())
				}
				store, ok := ins.(*ssa.Store)
				if !ok {
					continue
				}
				addr, ok := store.Addr.(*ssa.FieldAddr)
				if !ok {
					continue
				}
				if key, ok := ix.fieldKey(addr.X.Type(), addr.Field); ok {
					ix.fields[key] = append(ix.fields[key], natsLeaf{at: binding{value: store.Val}, pos: store.Pos()})
					if _, made := addr.X.(*ssa.Alloc); !made {
						ix.fieldLater[key] = true
						ix.natsLater[key] = append(ix.natsLater[key], natsLaterWrite{val: store.Val, base: addr.X, pos: store.Pos()})
					}
				} else if key, ok := ix.natsFuncFieldKey(addr.X.Type(), addr.Field); ok {
					ix.natsFuncFields[key] = append(ix.natsFuncFields[key], natsLeaf{at: binding{value: store.Val}, pos: store.Pos()})
				}
			}
		}
	}
	for _, call := range w.calls {
		if c := call.Common(); c.IsInvoke() {
			ix.invokes[c.Method.Name()] = append(ix.invokes[c.Method.Name()], call)
		}
	}
	return ix
}

func (ix *natsIndex) fieldKey(t types.Type, field int) (natsFieldKey, bool) {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return natsFieldKey{}, false
	}
	named = named.Origin()
	st, ok := named.Underlying().(*types.Struct)
	if !ok || field < 0 || field >= st.NumFields() || st.Field(field).Exported() || !ix.repoTypes[named.Obj().Pkg()] {
		return natsFieldKey{}, false
	}
	return natsFieldKey{named.Obj(), field}, true
}

func (ix *natsIndex) natsFuncFieldKey(t types.Type, field int) (natsFieldKey, bool) {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return natsFieldKey{}, false
	}
	named = named.Origin()
	st, ok := named.Underlying().(*types.Struct)
	if !ok || field < 0 || field >= st.NumFields() || !st.Field(field).Exported() || !ix.repoTypes[named.Obj().Pkg()] {
		return natsFieldKey{}, false
	}
	if _, ok := st.Field(field).Type().Underlying().(*types.Signature); !ok {
		return natsFieldKey{}, false
	}
	pkg := named.Obj().Pkg()
	if pkg.Name() != "main" && !strings.Contains(pkg.Path()+"/", "/internal/") {
		return natsFieldKey{}, false
	}
	return natsFieldKey{named.Obj(), field}, true
}

func (ix *natsIndex) natsOnlyFuncWrite(read ssa.Value) (binding, bool) {
	var key natsFieldKey
	var ok bool
	switch r := read.(type) {
	case *ssa.UnOp:
		if addr, isAddr := r.X.(*ssa.FieldAddr); isAddr && r.Op == token.MUL {
			key, ok = ix.natsFuncFieldKey(addr.X.Type(), addr.Field)
		}
	case *ssa.Field:
		key, ok = ix.natsFuncFieldKey(r.X.Type(), r.Field)
	}
	if !ok || len(ix.natsFuncFields[key]) != 1 {
		return binding{}, false
	}
	return ix.natsFuncFields[key][0].at, true
}

func natsLibraryType(t types.Type) bool {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	path := named.Obj().Pkg().Path()
	return path == natsPkg || strings.HasPrefix(path, natsPkg+"/")
}

type natsVisit struct {
	v     ssa.Value
	f     *frame
	kind  byte
	field int
}

const (
	natsVisitValue byte = iota
	natsVisitPointer
	natsVisitWrites
	natsVisitSlots
	natsVisitString
	natsVisitHandle
	natsVisitStored
)

const (
	natsTraceBudget = 60000
	natsTraceDepth  = 28
	natsBudgetSpent = "the trace stopped at its step budget"
)

type natsTracer struct {
	w           *world
	ix          *natsIndex
	budget      int
	active      map[natsVisit]bool
	depth       map[*frame]int
	natsObjects map[natsObjectVisit]bool
	natsServing map[*frame]natsObjectVisit
	natsParents map[*frame]*frame
	natsDropped []string
	natsGuessed bool
}

type natsObjectVisit struct {
	value ssa.Value
	frame *frame
	key   natsFieldKey
}

func (w *world) natsTracer() *natsTracer {
	return &natsTracer{w: w, ix: w.natsIndex(), budget: natsTraceBudget, active: map[natsVisit]bool{}, depth: map[*frame]int{},
		natsObjects: map[natsObjectVisit]bool{}, natsServing: map[*frame]natsObjectVisit{}, natsParents: map[*frame]*frame{}}
}

func (t *natsTracer) natsServes(f *frame, visit natsObjectVisit) bool {
	for ; f != nil; f = t.natsParents[f] {
		if served, ok := t.natsServing[f]; ok && served == visit {
			return true
		}
	}
	return false
}

func (t *natsTracer) enter(b binding, kind byte, field int) (bool, string) {
	key := natsVisit{b.value, b.frame, kind, field}
	if t.active[key] {
		return false, ""
	}
	if t.budget <= 0 {
		return false, natsBudgetSpent
	}
	t.budget--
	t.active[key] = true
	return true, ""
}

func (t *natsTracer) leave(b binding, kind byte, field int) {
	delete(t.active, natsVisit{b.value, b.frame, kind, field})
}

func natsResolve(b binding) binding {
	for b.value != nil {
		if b.frame != nil {
			if next, ok := b.frame.params[b.value]; ok {
				b = next
				continue
			}
		}
		switch v := b.value.(type) {
		case *ssa.MakeInterface:
			b.value = v.X
		case *ssa.ChangeInterface:
			b.value = v.X
		case *ssa.ChangeType:
			b.value = v.X
		case *ssa.TypeAssert:
			b.value = v.X
		default:
			return b
		}
	}
	return b
}

func natsReferrers(v ssa.Value) []ssa.Instruction {
	if refs := v.Referrers(); refs != nil {
		return *refs
	}
	return nil
}

func natsExtend(chain []binding, b binding) []binding {
	return append(slices.Clip(chain), b)
}

func natsReasons(why string) []string {
	if why == "" {
		return nil
	}
	return []string{why}
}

func natsUnique(items []string) []string {
	var out []string
	for _, item := range items {
		if item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

func natsUniqueSorted(items []string) []string {
	out := natsUnique(items)
	slices.Sort(out)
	return out
}

func natsFirst(items []string) string {
	if sorted := natsUniqueSorted(items); len(sorted) > 0 {
		return sorted[0]
	}
	return ""
}

func natsUnknown(v ssa.Value) string {
	if v == nil {
		return "the value is missing"
	}
	return fmt.Sprintf("the value comes from an SSA %s, which the trace does not follow", strings.TrimPrefix(fmt.Sprintf("%T", v), "*ssa."))
}

func natsFieldName(t types.Type, field int) string {
	t = types.Unalias(t)
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if st, ok := t.Underlying().(*types.Struct); ok && field >= 0 && field < st.NumFields() {
		return st.Field(field).Name()
	}
	return fmt.Sprintf("#%d", field)
}

func natsFieldIndex(t types.Type, name string) int {
	t = types.Unalias(t)
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if st, ok := t.Underlying().(*types.Struct); ok {
		for i := range st.NumFields() {
			if st.Field(i).Name() == name {
				return i
			}
		}
	}
	return -1
}

func natsTypeName(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

func (w *world) natsPlace(pos token.Pos) string {
	if !pos.IsValid() {
		return ""
	}
	f, ok := w.natsSourceFile(pos)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d", f.name, w.fset.PositionFor(pos, false).Line)
}

func (w *world) natsAt(pos token.Pos) string {
	if place := w.natsPlace(pos); place != "" {
		return " at " + place
	}
	return ""
}

func (t *natsTracer) upstream(v ssa.Value) ([]binding, string) {
	switch p := v.(type) {
	case *ssa.FreeVar:
		fn := p.Parent()
		index := slices.Index(fn.FreeVars, p)
		var out []binding
		for _, ref := range natsReferrers(fn) {
			if made, ok := ref.(*ssa.MakeClosure); ok && made.Fn == ssa.Value(fn) && index >= 0 && index < len(made.Bindings) {
				out = append(out, binding{value: made.Bindings[index]})
			}
		}
		if len(out) == 0 {
			return nil, fmt.Sprintf("captured variable %s of %s is bound where SSA does not show it", p.Name(), fn.String())
		}
		return out, ""
	case *ssa.Parameter:
		return t.callerArgs(p)
	}
	return nil, natsUnknown(v)
}

func (t *natsTracer) callerArgs(p *ssa.Parameter) ([]binding, string) {
	return t.w.natsCallerArgs(p)
}

func (ix *natsIndex) noteOutsideInterface(t types.Type) {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || ix.repoTypes[named.Obj().Pkg()] {
		return
	}
	iface, ok := named.Underlying().(*types.Interface)
	if !ok {
		return
	}
	for i := range iface.NumMethods() {
		ix.outsideMethods[iface.Method(i).Name()] = true
	}
}

func (w *world) natsCallersHidden(fn *ssa.Function) string {
	ix := w.natsIndex()
	obj, _ := fn.Object().(*types.Func)
	switch {
	case obj == nil:
		if _, ok := w.natsFieldCalls(fn); ok {
			return ""
		}
		return fmt.Sprintf("%s is a function literal, called through its value", fn.String())
	case obj.Pkg() == nil || !ix.repo[natsPackageOf(fn)]:
		return fmt.Sprintf("%s is outside the analyzed code", obj.FullName())
	case ix.taken[fn] || ix.takenObj[obj]:
		return fmt.Sprintf("%s is used as a value, so some calls go through the value", obj.FullName())
	}
	path := obj.Pkg().Path()
	if obj.Exported() && obj.Pkg().Name() != "main" && !strings.Contains(path+"/", "/internal/") {
		return fmt.Sprintf("%s is exported from a package that code outside the module can import", obj.FullName())
	}
	if why := w.natsOutsideCaller(fn); why != "" {
		return why
	}
	if fn.Signature.Recv() == nil {
		return ""
	}
	if b := w.natsBoxing(); b != nil {
		if b.callable[obj.Origin().FullName()] {
			return fmt.Sprintf("the code puts a receiver of %s into an interface value, and its type implements an interface from outside the analyzed code that holds the method, so that code may call it", obj.FullName())
		}
		return ""
	}
	if ix.outsideMethods[obj.Name()] {
		return fmt.Sprintf("%s has the name of a method of an interface from outside the analyzed code, which that code may call", obj.FullName())
	}
	return ""
}

type natsCallSite struct {
	site ssa.CallInstruction
	args []ssa.Value
}

func (w *world) natsCallSites(fn *ssa.Function) []natsCallSite {
	var out []natsCallSite
	if node := w.graph.Nodes[fn]; node != nil {
		for _, edge := range node.In {
			if p := edge.Site.Parent(); p != nil && p.Synthetic != "" && !w.natsIndex().taken[p] {
				if in := w.graph.Nodes[p]; in == nil || len(in.In) == 0 {
					continue
				}
			}
			if args := edge.Site.Common().Args; len(args) == len(fn.Params) {
				out = append(out, natsCallSite{edge.Site, args})
			}
		}
	}
	if fieldCalls, ok := w.natsFieldCalls(fn); ok {
		out = append(out, fieldCalls...)
	}
	if recv := fn.Signature.Recv(); recv != nil {
		for _, call := range w.natsIndex().invokes[fn.Name()] {
			c := call.Common()
			iface, ok := c.Value.Type().Underlying().(*types.Interface)
			if !ok || natsLibraryType(c.Value.Type()) || !types.Implements(recv.Type(), iface) || len(c.Args)+1 != len(fn.Params) {
				continue
			}
			out = append(out, natsCallSite{call, append([]ssa.Value{c.Value}, c.Args...)})
		}
	}
	return out
}

func (w *world) natsCallerArgs(p *ssa.Parameter) ([]binding, string) {
	fn := p.Parent()
	index := slices.Index(fn.Params, p)
	if index < 0 {
		return nil, fmt.Sprintf("parameter %s is not a parameter of %s", p.Name(), fn.String())
	}
	if why := w.natsCallersHidden(fn); why != "" {
		return nil, fmt.Sprintf("parameter %s is given by each caller, and not every caller is known: %s", p.Name(), why)
	}
	var out []binding
	for _, call := range w.natsCallSites(fn) {
		out = append(out, binding{value: call.args[index]})
	}
	if len(out) == 0 {
		return nil, fmt.Sprintf("parameter %s of %s has no caller in the analyzed code", p.Name(), fn.String())
	}
	return out, ""
}

const natsSplitDepth = 3

func (t *natsTracer) natsByCaller(fn *ssa.Function, at ssa.Instruction, build func(*frame) []via, depth int) []via {
	guarded := fn != nil && t.natsGuarded(at)
	if guarded {
		inner := build
		build = func(f *frame) []via {
			if why := t.natsDeadAt(fn, at, f); why != "" {
				t.natsDropped = append(t.natsDropped, why)
				return nil
			}
			return inner(f)
		}
	}
	t.budget, t.active = natsTraceBudget, map[natsVisit]bool{}
	t.natsGuessed = false
	whole := build(nil)
	mixed := natsMixed(whole) || t.natsGuessed
	if fn == nil || !mixed && !guarded {
		return whole
	}
	open := func(why string) []via {
		if mixed {
			return natsUnpaired(whole, why)
		}
		return whole
	}
	if made := natsClosureSites(fn); len(made) > 0 {
		var out []via
		for _, mc := range made {
			out = append(out, t.natsByCaller(mc.Parent(), mc, func(outer *frame) []via {
				f := t.frameFrom(outer)
				f.natsSite = mc.Pos()
				for i, value := range mc.Bindings {
					f.params[fn.FreeVars[i]] = binding{value, outer}
				}
				return build(f)
			}, depth)...)
		}
		return out
	}
	if depth >= natsSplitDepth {
		return open(fmt.Sprintf("the stores and the names come from callers more than %d calls above the call", natsSplitDepth))
	}
	if why := t.w.natsCallersHidden(fn); why != "" {
		return open(why)
	}
	sites := t.w.natsCallSites(fn)
	if len(sites) == 0 || len(sites) > natsCallerLimit {
		return open(fmt.Sprintf("%s has %d calls in the analyzed code", fn.String(), len(sites)))
	}
	var out []via
	for _, call := range sites {
		place := t.w.natsPlace(call.site.Pos())
		vias := t.natsByCaller(call.site.Parent(), call.site, func(outer *frame) []via {
			f := t.frameFrom(outer)
			f.natsSite = call.site.Pos()
			for i, arg := range call.args {
				f.params[fn.Params[i]] = binding{arg, outer}
			}
			return build(f)
		}, depth+1)
		for _, v := range vias {
			if place != "" {
				v.How += ", for the call of " + fn.Name() + " at " + place
			}
			out = append(out, v)
		}
	}
	return out
}

func natsClosureSites(fn *ssa.Function) []*ssa.MakeClosure {
	if fn.Parent() == nil || len(fn.FreeVars) == 0 {
		return nil
	}
	var out []*ssa.MakeClosure
	for _, ref := range natsReferrers(fn) {
		if mc, ok := ref.(*ssa.MakeClosure); ok && mc.Fn == ssa.Value(fn) && len(mc.Bindings) == len(fn.FreeVars) {
			out = append(out, mc)
		}
	}
	return out
}

func natsMixed(vias []via) bool {
	stores := map[string]bool{}
	named := false
	for _, v := range vias {
		stores[v.Store] = true
		named = named || v.Name != ""
	}
	return len(stores) > 1 && named
}

func natsUnpaired(vias []via, why string) []via {
	var names []string
	for _, v := range vias {
		if v.Name != "" {
			names = append(names, v.Name)
		}
	}
	names = natsUniqueSorted(names)
	open := "the trace cannot tell which names go with this store, so it pairs none: " + why
	if len(names) > 0 {
		open += "; the names the callers give are " + strings.Join(names, ", ")
	}
	var out []via
	type key struct {
		store  string
		opened natsOpener
	}
	seen := map[key]bool{}
	for _, v := range vias {
		k := key{store: v.Store}
		if v.Opened != nil {
			k.opened = *v.Opened
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, via{Medium: v.Medium, Store: v.Store, Role: v.Role, How: v.How, Open: open, Opened: v.Opened})
	}
	return out
}

type natsCallee struct {
	fn    *ssa.Function
	frame *frame
}

func (t *natsTracer) frameFrom(outer *frame) *frame {
	f := &frame{params: map[ssa.Value]binding{}, predecessor: map[*ssa.BasicBlock]*ssa.BasicBlock{}}
	t.depth[f] = t.depth[outer] + 1
	t.natsParents[f] = outer
	return f
}

func natsImplements(recv types.Type, iface *types.Interface) bool {
	if types.Implements(recv, iface) {
		return true
	}
	if _, ok := recv.(*types.Pointer); !ok {
		return types.Implements(types.NewPointer(recv), iface)
	}
	return false
}

func (t *natsTracer) callees(c *ssa.CallCommon, outer *frame) ([]natsCallee, string) {
	if t.depth[outer] >= natsTraceDepth {
		return nil, "the call chain is deeper than the trace follows"
	}
	if c.IsInvoke() {
		if natsLibraryType(c.Value.Type()) {
			return nil, fmt.Sprintf("the value comes from %s, a NATS client call", c.Method.FullName())
		}
		iface, ok := c.Value.Type().Underlying().(*types.Interface)
		if !ok {
			return nil, natsUnknown(c.Value)
		}
		var out []natsCallee
		for _, fn := range t.ix.methods[c.Method.Name()] {
			if len(fn.Params) != len(c.Args)+1 || !natsImplements(fn.Signature.Recv().Type(), iface) {
				continue
			}
			f := t.frameFrom(outer)
			f.natsSite = c.Pos()
			f.params[fn.Params[0]] = binding{c.Value, outer}
			for i, arg := range c.Args {
				f.params[fn.Params[i+1]] = binding{arg, outer}
			}
			out = append(out, natsCallee{fn, f})
		}
		if len(out) == 0 {
			return nil, fmt.Sprintf("no analyzed method implements %s", c.Method.FullName())
		}
		return out, ""
	}
	callee := natsResolve(binding{c.Value, outer})
	if load, ok := callee.value.(*ssa.UnOp); ok && load.Op == token.MUL {
		leaves, reasons := t.stored(binding{load.X, callee.frame})
		if len(leaves) == 1 && len(reasons) == 0 {
			callee = natsResolve(leaves[0].at)
		}
	}
	if only, ok := t.ix.natsOnlyFuncWrite(callee.value); ok {
		callee = natsResolve(only)
	}
	var fn *ssa.Function
	var captured []ssa.Value
	switch v := callee.value.(type) {
	case *ssa.Function:
		fn = v
	case *ssa.MakeClosure:
		fn, _ = v.Fn.(*ssa.Function)
		captured = v.Bindings
	case *ssa.Builtin:
		return nil, "the value comes from builtin " + v.Name()
	}
	switch {
	case fn == nil:
		return nil, "the called function is a value SSA could not resolve"
	case !t.ix.repo[natsPackageOf(fn)]:
		return nil, fmt.Sprintf("the value comes from %s, outside the analyzed code", fn.String())
	case len(fn.Blocks) == 0 || len(fn.Params) != len(c.Args) || len(fn.FreeVars) != len(captured):
		return nil, fmt.Sprintf("SSA has no matching body for %s", fn.String())
	}
	f := t.frameFrom(outer)
	f.natsSite = c.Pos()
	for i, arg := range c.Args {
		f.params[fn.Params[i]] = binding{arg, outer}
	}
	for i, value := range captured {
		f.params[fn.FreeVars[i]] = binding{value, callee.frame}
	}
	return []natsCallee{{fn, f}}, ""
}

func natsReturns(fn *ssa.Function, f *frame, index int) []binding {
	var out []binding
	for _, block := range fn.Blocks {
		if len(block.Instrs) == 0 {
			continue
		}
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			out = append(out, binding{ret.Results[index], f})
		}
	}
	return out
}

func natsOpenOrigins(chain []binding, reasons []string) []natsOrigin {
	var out []natsOrigin
	for _, why := range natsUnique(reasons) {
		out = append(out, natsOrigin{chain: chain, open: why})
	}
	return out
}

func (t *natsTracer) valueOrigins(b binding, chain []binding) []natsOrigin {
	b = natsResolve(b)
	if b.value == nil {
		return []natsOrigin{{chain: chain, open: "the config value is missing"}}
	}
	ok, why := t.enter(b, natsVisitValue, 0)
	if !ok {
		return natsOpenOrigins(chain, natsReasons(why))
	}
	defer t.leave(b, natsVisitValue, 0)
	switch v := b.value.(type) {
	case *ssa.Const:
		return []natsOrigin{{chain: chain}}
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return t.ptrOrigins(binding{v.X, b.frame}, chain)
		}
	case *ssa.Phi:
		var out []natsOrigin
		for _, edge := range v.Edges {
			out = append(out, t.valueOrigins(binding{edge, b.frame}, chain)...)
		}
		return out
	case *ssa.Call:
		return t.returnedOrigins(v.Common(), 0, b.frame, chain, false)
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return t.returnedOrigins(call.Common(), v.Index, b.frame, chain, false)
		}
	case *ssa.Parameter, *ssa.FreeVar:
		ups, why := t.upstream(b.value)
		if why != "" {
			return []natsOrigin{{chain: chain, open: why}}
		}
		var out []natsOrigin
		for _, up := range ups {
			out = append(out, t.valueOrigins(up, chain)...)
		}
		return out
	case *ssa.Field:
		if key, ok := t.ix.fieldKey(v.X.Type(), v.Field); ok {
			if own, ok := t.natsObjectField(binding{v.X, b.frame}, key, v.Field, false); ok {
				return t.natsLeafOrigins(own, chain)
			}
			return t.storedOrigins(key, chain, false)
		}
		return []natsOrigin{{chain: chain, open: fmt.Sprintf("the config is field %s of %s, which the trace does not follow", natsFieldName(v.X.Type(), v.Field), natsTypeName(v.X.Type()))}}
	}
	return []natsOrigin{{chain: chain, open: natsUnknown(b.value)}}
}

func (t *natsTracer) ptrOrigins(b binding, chain []binding) []natsOrigin {
	b = natsResolve(b)
	if b.value == nil {
		return []natsOrigin{{chain: chain, open: "the config value is missing"}}
	}
	ok, why := t.enter(b, natsVisitPointer, 0)
	if !ok {
		return natsOpenOrigins(chain, natsReasons(why))
	}
	defer t.leave(b, natsVisitPointer, 0)
	switch v := b.value.(type) {
	case *ssa.Alloc:
		return t.slotOrigins(b, chain)
	case *ssa.IndexAddr:
		if _, ok := natsArrayAlloc(v.X); ok {
			if _, isConst := v.Index.(*ssa.Const); isConst {
				return t.slotOrigins(b, chain)
			}
		}
		slots, reasons := t.slots(binding{v.X, b.frame})
		out := natsOpenOrigins(chain, reasons)
		for _, slot := range slots {
			out = append(out, t.slotOrigins(slot, chain)...)
		}
		return out
	case *ssa.Global:
		next := natsExtend(chain, b)
		stores := t.w.globals[v]
		if len(stores) == 0 {
			return []natsOrigin{{chain: next}}
		}
		var out []natsOrigin
		for _, store := range stores {
			out = append(out, t.valueOrigins(binding{value: store.Val}, next)...)
		}
		return out
	case *ssa.Parameter, *ssa.FreeVar:
		next := natsExtend(chain, b)
		ups, why := t.upstream(b.value)
		if why != "" {
			return []natsOrigin{{chain: next, open: why}}
		}
		var out []natsOrigin
		for _, up := range ups {
			out = append(out, t.ptrOrigins(up, next)...)
		}
		return out
	case *ssa.UnOp:
		if v.Op == token.MUL {
			leaves, reasons := t.stored(binding{v.X, b.frame})
			out := natsOpenOrigins(chain, reasons)
			for _, leaf := range leaves {
				out = append(out, t.ptrOrigins(leaf.at, chain)...)
			}
			return out
		}
	case *ssa.Phi:
		var out []natsOrigin
		for _, edge := range v.Edges {
			out = append(out, t.ptrOrigins(binding{edge, b.frame}, chain)...)
		}
		return out
	case *ssa.Call:
		return t.returnedOrigins(v.Common(), 0, b.frame, chain, true)
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return t.returnedOrigins(call.Common(), v.Index, b.frame, chain, true)
		}
	case *ssa.FieldAddr:
		next := natsExtend(chain, b)
		if key, ok := t.ix.fieldKey(v.X.Type(), v.Field); ok {
			if own, ok := t.natsObjectField(binding{v.X, b.frame}, key, v.Field, true); ok {
				return t.natsLeafOrigins(own, next)
			}
			return t.storedOrigins(key, next, false)
		}
		return []natsOrigin{{chain: next, open: fmt.Sprintf("the config is field %s of %s, which the trace does not follow", natsFieldName(v.X.Type(), v.Field), natsTypeName(v.X.Type()))}}
	case *ssa.Const:
		return []natsOrigin{{chain: chain, open: natsNilConfig}}
	}
	return []natsOrigin{{chain: chain, open: natsUnknown(b.value)}}
}

func (t *natsTracer) slotOrigins(b binding, chain []binding) []natsOrigin {
	next := natsExtend(chain, b)
	var out []natsOrigin
	whole := false
	for _, ref := range natsReferrers(b.value) {
		if store, ok := ref.(*ssa.Store); ok && store.Addr == b.value {
			whole = true
			out = append(out, t.valueOrigins(binding{store.Val, b.frame}, next)...)
		}
	}
	if !whole {
		return []natsOrigin{{chain: next}}
	}
	return out
}

func (t *natsTracer) storedOrigins(key natsFieldKey, chain []binding, pointer bool) []natsOrigin {
	leaves := t.ix.fields[key]
	if len(leaves) == 0 {
		return []natsOrigin{{chain: chain, open: fmt.Sprintf("field %s of %s is never assigned in the analyzed code", natsFieldName(key.owner.Type(), key.field), key.owner.Name())}}
	}
	var out []natsOrigin
	for _, leaf := range leaves {
		if pointer {
			out = append(out, t.ptrOrigins(leaf.at, chain)...)
		} else {
			out = append(out, t.valueOrigins(leaf.at, chain)...)
		}
	}
	return out
}

func (t *natsTracer) returnedOrigins(c *ssa.CallCommon, index int, outer *frame, chain []binding, pointer bool) []natsOrigin {
	targets, why := t.callees(c, outer)
	if why != "" {
		return []natsOrigin{{chain: chain, open: why}}
	}
	var out []natsOrigin
	for _, target := range targets {
		for _, result := range natsReturns(target.fn, target.frame, index) {
			if pointer {
				out = append(out, t.ptrOrigins(result, chain)...)
			} else {
				out = append(out, t.valueOrigins(result, chain)...)
			}
		}
	}
	return out
}

func (t *natsTracer) fieldLeaves(o natsOrigin, field int) ([]natsLeaf, []string) {
	var leaves []natsLeaf
	reasons := natsReasons(o.open)
	chain := o.chain
	if k := natsOverwrittenAt(chain, field); k >= 0 {
		chain, reasons = chain[:k+1], nil
	}
	for _, at := range chain {
		l, r := t.writes(at, field)
		leaves = append(leaves, l...)
		reasons = append(reasons, r...)
	}
	return leaves, reasons
}

func (t *natsTracer) writes(at binding, field int) ([]natsLeaf, []string) {
	ok, why := t.enter(at, natsVisitWrites, field)
	if !ok {
		return nil, natsReasons(why)
	}
	defer t.leave(at, natsVisitWrites, field)
	if global, ok := at.value.(*ssa.Global); ok {
		return natsGlobalFieldWrites(global, field), nil
	}
	_, param := at.value.(*ssa.Parameter)
	_, captured := at.value.(*ssa.FreeVar)
	var leaves []natsLeaf
	var reasons []string
	for _, ref := range natsReferrers(at.value) {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			if r.X != at.value || r.Field != field {
				continue
			}
			for _, use := range natsReferrers(r) {
				if store, ok := use.(*ssa.Store); ok && store.Addr == ssa.Value(r) {
					leaves = append(leaves, natsLeaf{at: binding{store.Val, at.frame}, pos: store.Pos()})
				}
			}
		case *ssa.Store:
			if (param || captured) && r.Addr == at.value {
				for _, origin := range t.valueOrigins(binding{r.Val, at.frame}, nil) {
					l, more := t.fieldLeaves(origin, field)
					leaves = append(leaves, l...)
					reasons = append(reasons, more...)
				}
			}
		case *ssa.MakeClosure:
			fn, _ := r.Fn.(*ssa.Function)
			for i, value := range r.Bindings {
				if value == at.value && fn != nil && i < len(fn.FreeVars) {
					l, more := t.writes(binding{value: fn.FreeVars[i]}, field)
					leaves = append(leaves, l...)
					reasons = append(reasons, more...)
				}
			}
		case *ssa.MakeInterface:
			if r.X == at.value {
				l, more := t.natsJSONCopyWrites(at, r, field)
				leaves = append(leaves, l...)
				reasons = append(reasons, more...)
			}
		case ssa.CallInstruction:
			c := r.Common()
			fn := c.StaticCallee()
			if c.IsInvoke() || fn == nil || !t.ix.repo[natsPackageOf(fn)] || len(fn.Blocks) == 0 || len(fn.FreeVars) != 0 ||
				len(fn.Params) != len(c.Args) || t.depth[at.frame] >= natsTraceDepth {
				continue
			}
			for i, arg := range c.Args {
				if arg != at.value {
					continue
				}
				f := t.frameFrom(at.frame)
				for j, a := range c.Args {
					f.params[fn.Params[j]] = binding{a, at.frame}
				}
				l, more := t.writes(binding{fn.Params[i], f}, field)
				leaves = append(leaves, l...)
				reasons = append(reasons, more...)
			}
		}
	}
	return leaves, reasons
}

func natsGlobalFieldWrites(g *ssa.Global, field int) []natsLeaf {
	if g.Pkg == nil {
		return nil
	}
	init := g.Pkg.Func("init")
	if init == nil {
		return nil
	}
	var out []natsLeaf
	for _, block := range init.Blocks {
		for _, ins := range block.Instrs {
			addr, ok := ins.(*ssa.FieldAddr)
			if !ok || addr.X != ssa.Value(g) || addr.Field != field {
				continue
			}
			for _, use := range natsReferrers(addr) {
				if store, ok := use.(*ssa.Store); ok && store.Addr == ssa.Value(addr) {
					out = append(out, natsLeaf{at: binding{value: store.Val}, pos: store.Pos()})
				}
			}
		}
	}
	return out
}

func (t *natsTracer) fieldValues(x binding, field int, pointer bool) ([]natsLeaf, []string) {
	if key, ok := t.ix.fieldKey(x.value.Type(), field); ok {
		if own, ok := t.natsObjectField(x, key, field, pointer); ok {
			return own, nil
		}
		leaves := t.ix.fields[key]
		if len(leaves) == 0 {
			return nil, []string{fmt.Sprintf("field %s of %s is never assigned in the analyzed code", natsFieldName(x.value.Type(), field), key.owner.Name())}
		}
		guess := fmt.Sprintf("the value is read from field %s of %s, and the trace cannot follow it to where it is made, so it may hold what any write of the field holds",
			natsFieldName(x.value.Type(), field), key.owner.Name())
		return natsGuessLeaves(leaves, guess), nil
	}
	var origins []natsOrigin
	if pointer {
		origins = t.ptrOrigins(x, nil)
	} else {
		origins = t.valueOrigins(x, nil)
	}
	var leaves []natsLeaf
	var reasons []string
	for _, o := range origins {
		l, r := t.fieldLeaves(o, field)
		leaves = append(leaves, l...)
		reasons = append(reasons, r...)
	}
	return leaves, reasons
}

func natsGuessLeaves(leaves []natsLeaf, why string) []natsLeaf {
	out := make([]natsLeaf, len(leaves))
	for i, leaf := range leaves {
		leaf.guess = why
		out[i] = leaf
	}
	return out
}

func (t *natsTracer) natsObjectField(x binding, key natsFieldKey, field int, pointer bool) ([]natsLeaf, bool) {
	later := t.ix.fieldLater[key]
	if x.frame == nil || later && !pointer {
		return nil, false
	}
	object := natsResolve(x)
	visit := natsObjectVisit{object.value, object.frame, key}
	if t.natsObjects[visit] || t.natsServes(x.frame, visit) {
		return nil, true
	}
	t.natsObjects[visit] = true
	defer delete(t.natsObjects, visit)
	var origins []natsOrigin
	if pointer {
		origins = t.ptrOrigins(x, nil)
	} else {
		origins = t.valueOrigins(x, nil)
	}
	var leaves []natsLeaf
	for _, o := range origins {
		if o.open == natsNilConfig && len(o.chain) == 0 {
			continue
		}
		l, r := t.fieldLeaves(o, field)
		if len(r) > 0 || len(o.chain) == 0 {
			return nil, false
		}
		leaves = append(leaves, l...)
	}
	if later {
		leaves = append(leaves, t.natsLaterWrites(x, visit)...)
	}
	return leaves, len(leaves) > 0
}

func (t *natsTracer) natsLaterWrites(x binding, visit natsObjectVisit) []natsLeaf {
	key := visit.key
	serve := func(outer *frame) *frame {
		f := t.frameFrom(outer)
		t.natsServing[f] = visit
		return f
	}
	var leaves []natsLeaf
	for _, write := range t.ix.natsLater[key] {
		base := natsResolve(binding{value: write.base}).value
		var fn *ssa.Function
		param := -1
		switch b := base.(type) {
		case *ssa.Parameter:
			fn = b.Parent()
			param = slices.Index(fn.Params, b)
		case *ssa.FreeVar:
			fn = b.Parent()
		}
		if fn == nil {
			leaves = append(leaves, natsLeaf{at: binding{value: write.val}, pos: write.pos})
			continue
		}
		hidden := t.w.natsCallersHidden(fn)
		if param >= 0 && hidden != "" {
			leaves = append(leaves, natsLeaf{pos: write.pos, why: fmt.Sprintf("%s writes the field%s and %s, so the write may or may not be on this value",
				fn.String(), t.w.natsAt(write.pos), hidden)})
			continue
		}
		if param < 0 {
			f := serve(x.frame)
			f.params[base] = x
			leaves = append(leaves, natsLeaf{at: binding{write.val, f}, pos: write.pos})
			continue
		}
		for _, call := range t.w.natsCallSites(fn) {
			outer := serve(x.frame)
			switch passed := natsResolve(binding{value: call.args[param]}).value.(type) {
			case *ssa.Parameter:
				if passed.Parent() == call.site.Parent() {
					outer.params[passed] = x
				}
			case *ssa.FreeVar:
				if passed.Parent() == call.site.Parent() {
					outer.params[passed] = x
				}
			case *ssa.UnOp:
				for _, load := range natsCapturedReads(passed, call.site.Parent()) {
					outer.params[load] = x
				}
			}
			f := serve(outer)
			for i, arg := range call.args {
				f.params[fn.Params[i]] = binding{arg, outer}
			}
			leaves = append(leaves, natsLeaf{at: binding{write.val, f}, pos: write.pos})
		}
	}
	return leaves
}

func natsCapturedReads(read *ssa.UnOp, fn *ssa.Function) []ssa.Value {
	captured, ok := read.X.(*ssa.FreeVar)
	if read.Op != token.MUL || !ok || captured.Parent() != fn {
		return nil
	}
	var reads []ssa.Value
	for _, ref := range natsReferrers(captured) {
		load, ok := ref.(*ssa.UnOp)
		if !ok || load.Op != token.MUL || load.X != ssa.Value(captured) {
			return nil
		}
		reads = append(reads, load)
	}
	return reads
}

const natsNilConfig = "the config is nil"

func (t *natsTracer) natsLeafOrigins(leaves []natsLeaf, chain []binding) []natsOrigin {
	var out []natsOrigin
	for _, leaf := range leaves {
		if leaf.at.value == nil && leaf.why != "" {
			out = append(out, natsOrigin{chain: chain, open: leaf.why})
			continue
		}
		out = append(out, t.valueOrigins(leaf.at, chain)...)
	}
	return out
}

func (t *natsTracer) stored(b binding) ([]natsLeaf, []string) {
	b = natsResolve(b)
	if b.value == nil {
		return nil, []string{"the variable is missing"}
	}
	ok, why := t.enter(b, natsVisitStored, 0)
	if !ok {
		return nil, natsReasons(why)
	}
	defer t.leave(b, natsVisitStored, 0)
	var leaves []natsLeaf
	var reasons []string
	direct := func(addr ssa.Value, f *frame) {
		for _, ref := range natsReferrers(addr) {
			switch r := ref.(type) {
			case *ssa.Store:
				if r.Addr == addr {
					leaves = append(leaves, natsLeaf{at: binding{r.Val, f}, pos: r.Pos()})
				}
			case *ssa.MakeClosure:
				fn, _ := r.Fn.(*ssa.Function)
				for i, value := range r.Bindings {
					if value != addr || fn == nil || i >= len(fn.FreeVars) {
						continue
					}
					for _, use := range natsReferrers(fn.FreeVars[i]) {
						if store, ok := use.(*ssa.Store); ok && store.Addr == ssa.Value(fn.FreeVars[i]) {
							leaves = append(leaves, natsLeaf{at: binding{value: store.Val}, pos: store.Pos()})
						}
					}
				}
			}
		}
	}
	switch v := b.value.(type) {
	case *ssa.Alloc:
		direct(v, b.frame)
		if len(leaves) == 0 {
			reasons = append(reasons, "the variable keeps its zero value")
		}
	case *ssa.IndexAddr:
		if _, ok := natsArrayAlloc(v.X); ok {
			if _, isConst := v.Index.(*ssa.Const); isConst {
				direct(v, b.frame)
				break
			}
		}
		slots, more := t.slots(binding{v.X, b.frame})
		reasons = append(reasons, more...)
		for _, slot := range slots {
			l, r := t.stored(slot)
			leaves = append(leaves, l...)
			reasons = append(reasons, r...)
		}
	case *ssa.Global:
		for _, store := range t.w.globals[v] {
			leaves = append(leaves, natsLeaf{at: binding{value: store.Val}, pos: store.Pos()})
		}
		if len(leaves) == 0 {
			reasons = append(reasons, fmt.Sprintf("package variable %s is not assigned in the analyzed code", v.Name()))
		}
	case *ssa.FieldAddr:
		leaves, reasons = t.fieldValues(binding{v.X, b.frame}, v.Field, true)
	case *ssa.Parameter, *ssa.FreeVar:
		direct(v, b.frame)
		ups, why := t.upstream(v)
		if why != "" {
			reasons = append(reasons, why)
		}
		for _, up := range ups {
			l, r := t.stored(up)
			leaves = append(leaves, l...)
			reasons = append(reasons, r...)
		}
	default:
		reasons = append(reasons, natsUnknown(v))
	}
	return leaves, reasons
}

func natsArrayAlloc(v ssa.Value) (*ssa.Alloc, bool) {
	a, ok := v.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	ptr, ok := a.Type().Underlying().(*types.Pointer)
	if !ok {
		return nil, false
	}
	_, ok = ptr.Elem().Underlying().(*types.Array)
	return a, ok
}

func natsLiteralSlots(a *ssa.Alloc, f *frame) []binding {
	var out []binding
	for _, ref := range natsReferrers(a) {
		if addr, ok := ref.(*ssa.IndexAddr); ok && addr.X == ssa.Value(a) {
			if _, isConst := addr.Index.(*ssa.Const); isConst {
				out = append(out, binding{addr, f})
			}
		}
	}
	return out
}

func (t *natsTracer) slots(b binding) ([]binding, []string) {
	b = natsResolve(b)
	if b.value == nil {
		return nil, nil
	}
	ok, why := t.enter(b, natsVisitSlots, 0)
	if !ok {
		return nil, natsReasons(why)
	}
	defer t.leave(b, natsVisitSlots, 0)
	var next []binding
	var reasons []string
	switch v := b.value.(type) {
	case *ssa.Const:
		return nil, nil
	case *ssa.Alloc:
		if array, ok := natsArrayAlloc(v); ok {
			return natsLiteralSlots(array, b.frame), nil
		}
		reasons = append(reasons, natsUnknown(v))
	case *ssa.Slice:
		if array, ok := natsArrayAlloc(v.X); ok {
			return natsLiteralSlots(array, b.frame), nil
		}
		next = append(next, binding{v.X, b.frame})
	case *ssa.Phi:
		for _, edge := range v.Edges {
			next = append(next, binding{edge, b.frame})
		}
	case *ssa.Call:
		return t.callSlots(v.Common(), 0, b.frame)
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return t.callSlots(call.Common(), v.Index, b.frame)
		}
		reasons = append(reasons, natsUnknown(v.Tuple))
	case *ssa.UnOp:
		if v.Op != token.MUL {
			reasons = append(reasons, natsUnknown(v))
			break
		}
		leaves, more := t.stored(binding{v.X, b.frame})
		reasons = append(reasons, more...)
		for _, leaf := range leaves {
			next = append(next, leaf.at)
		}
	case *ssa.Field:
		leaves, more := t.fieldValues(binding{v.X, b.frame}, v.Field, false)
		reasons = append(reasons, more...)
		for _, leaf := range leaves {
			next = append(next, leaf.at)
		}
	case *ssa.Parameter, *ssa.FreeVar:
		ups, why := t.upstream(v)
		if why != "" {
			reasons = append(reasons, why)
		}
		next = append(next, ups...)
	default:
		reasons = append(reasons, natsUnknown(v))
	}
	var out []binding
	for _, n := range next {
		s, r := t.slots(n)
		out = append(out, s...)
		reasons = append(reasons, r...)
	}
	return out, reasons
}

func (t *natsTracer) callSlots(c *ssa.CallCommon, index int, outer *frame) ([]binding, []string) {
	var parts []binding
	if index == 0 {
		if builtin, ok := c.Value.(*ssa.Builtin); ok && builtin.Name() == "append" && len(c.Args) == 2 {
			parts = []binding{{c.Args[0], outer}, {c.Args[1], outer}}
		} else if f, args := callTarget(c); packagePath(f) == "slices" && len(args) > 0 {
			switch f.Name() {
			case "Clone", "Clip", "Compact", "CompactFunc", "Grow", "Delete", "DeleteFunc":
				parts = []binding{{args[0], outer}}
			case "Insert":
				if len(args) == 3 {
					parts = []binding{{args[0], outer}, {args[2], outer}}
				}
			case "Concat":
				outerSlots, reasons := t.slots(binding{args[0], outer})
				var out []binding
				for _, slot := range outerSlots {
					leaves, more := t.stored(slot)
					reasons = append(reasons, more...)
					for _, leaf := range leaves {
						s, r := t.slots(leaf.at)
						out = append(out, s...)
						reasons = append(reasons, r...)
					}
				}
				return out, reasons
			}
		}
	}
	if parts == nil {
		targets, why := t.callees(c, outer)
		if why != "" {
			return nil, []string{why}
		}
		for _, target := range targets {
			parts = append(parts, natsReturns(target.fn, target.frame, index)...)
		}
	}
	var out []binding
	var reasons []string
	for _, part := range parts {
		s, r := t.slots(part)
		out = append(out, s...)
		reasons = append(reasons, r...)
	}
	return out, reasons
}

func (t *natsTracer) stringsIn(l natsLeaf) ([]natsLeaf, []string) {
	slots, reasons := t.slots(l.at)
	var out []natsLeaf
	for _, slot := range slots {
		leaves, more := t.stored(slot)
		out = append(out, leaves...)
		reasons = append(reasons, more...)
	}
	return out, reasons
}

func (t *natsTracer) stringLeaves(l natsLeaf) []natsLeaf {
	b := natsResolve(l.at)
	if b.value == nil {
		return nil
	}
	ok, why := t.enter(b, natsVisitString, 0)
	if !ok {
		if why != "" {
			return []natsLeaf{{at: b, pos: l.pos, why: why}}
		}
		return nil
	}
	defer t.leave(b, natsVisitString, 0)
	var next []natsLeaf
	var reasons []string
	switch v := b.value.(type) {
	case *ssa.Phi:
		for _, edge := range v.Edges {
			next = append(next, natsLeaf{at: binding{edge, b.frame}, pos: l.pos})
		}
	case *ssa.Parameter, *ssa.FreeVar:
		ups, why := t.upstream(v)
		if why != "" {
			return []natsLeaf{{at: b, pos: l.pos, why: why}}
		}
		for _, up := range ups {
			next = append(next, natsLeaf{at: up, pos: l.pos})
		}
	case *ssa.UnOp:
		if v.Op != token.MUL {
			return []natsLeaf{{at: b, pos: l.pos, why: l.why}}
		}
		next, reasons = t.stored(binding{v.X, b.frame})
	case *ssa.Field:
		next, reasons = t.fieldValues(binding{v.X, b.frame}, v.Field, false)
	default:
		return []natsLeaf{{at: b, pos: l.pos, why: l.why}}
	}
	if len(next) == 0 {
		return []natsLeaf{{at: b, pos: l.pos, why: natsFirst(reasons)}}
	}
	var out []natsLeaf
	for _, n := range next {
		if !n.pos.IsValid() {
			n.pos = l.pos
		}
		out = append(out, t.stringLeaves(n)...)
	}
	return out
}

func natsPattern(name string) bool {
	for _, token := range strings.Split(name, ".") {
		if token == "*" || token == ">" {
			return true
		}
	}
	return false
}

func natsOnlyWildcards(name string) bool {
	for _, token := range strings.Split(name, ".") {
		if token != "*" && token != ">" {
			return false
		}
	}
	return true
}

func (t *natsTracer) resolve(l natsLeaf) ([]natsName, bool) {
	base := natsName{pos: l.pos}
	if !base.pos.IsValid() && l.at.value != nil {
		base.pos = l.at.value.Pos()
	}
	var outs []natsName
	if text, ok := t.w.evaluator().text(l.at, nil); ok {
		if text == "" {
			return nil, false
		}
		out := base
		out.name, out.how = text, "constant"
		outs = append(outs, out)
	} else if l.at.value != nil {
		for _, n := range t.w.natsValues(l.at, "") {
			out := base
			out.name, out.group, out.how = n.name, n.group, n.how
			outs = append(outs, out)
		}
	}
	if len(outs) == 0 {
		outs = []natsName{base}
	}
	var named []natsName
	var open []string
	for _, out := range outs {
		if out.name == "" || natsOnlyWildcards(out.name) {
			why := l.why
			if why == "" && out.how != "" && out.name == "" {
				why = out.how + t.w.natsAt(out.pos)
			}
			if why == "" {
				why = "the value is decided at run time" + t.w.natsAt(out.pos)
			}
			if out.name != "" {
				why = fmt.Sprintf("%s has no fixed piece: %s", out.name, why)
			}
			open = append(open, why)
			continue
		}
		named = append(named, out)
	}
	if len(open) > 0 {
		named = append(named, natsName{pos: base.pos, open: strings.Join(natsUnique(open), "; ")})
	}
	return named, true
}

func (t *natsTracer) resolveAll(leaves []natsLeaf) ([]natsName, []string) {
	var names []natsName
	var reasons []string
	for _, leaf := range leaves {
		if leaf.at.value == nil && leaf.why != "" {
			reasons = append(reasons, leaf.why)
			continue
		}
		for _, l := range t.stringLeaves(leaf) {
			ns, ok := t.resolve(l)
			if !ok {
				continue
			}
			for _, n := range ns {
				if n.open != "" {
					reasons = append(reasons, n.open)
				} else {
					names = append(names, n)
				}
			}
		}
	}
	return names, reasons
}

func (t *natsTracer) strings(l natsLeaf) ([]natsName, []string) {
	return t.resolveAll([]natsLeaf{l})
}

func (t *natsTracer) handles(b binding) []natsHandle {
	b = natsResolve(b)
	if b.value == nil {
		return []natsHandle{{open: "the handle is missing"}}
	}
	ok, why := t.enter(b, natsVisitHandle, 0)
	if !ok {
		if why != "" {
			return []natsHandle{{open: why}}
		}
		return nil
	}
	defer t.leave(b, natsVisitHandle, 0)
	var next []natsLeaf
	var reasons []string
	switch v := b.value.(type) {
	case *ssa.Call:
		return t.callHandles(v, 0, b.frame)
	case *ssa.Extract:
		if call, ok := v.Tuple.(*ssa.Call); ok {
			return t.callHandles(call, v.Index, b.frame)
		}
		reasons = append(reasons, natsUnknown(v.Tuple))
	case *ssa.Phi:
		for _, edge := range v.Edges {
			next = append(next, natsLeaf{at: binding{edge, b.frame}})
		}
	case *ssa.Parameter, *ssa.FreeVar:
		ups, why := t.upstream(v)
		if why != "" {
			reasons = append(reasons, why)
		}
		for _, up := range ups {
			next = append(next, natsLeaf{at: up})
		}
	case *ssa.UnOp:
		if v.Op != token.MUL {
			reasons = append(reasons, natsUnknown(v))
			break
		}
		leaves, more := t.stored(binding{v.X, b.frame})
		reasons = append(reasons, more...)
		next = leaves
	case *ssa.Field:
		leaves, more := t.fieldValues(binding{v.X, b.frame}, v.Field, false)
		reasons = append(reasons, more...)
		next = leaves
	case *ssa.Const:
	default:
		reasons = append(reasons, natsUnknown(v))
	}
	var out []natsHandle
	for _, why := range natsUnique(reasons) {
		out = append(out, natsHandle{open: why})
	}
	for _, n := range next {
		for _, h := range t.handles(n.at) {
			if h.guess == "" {
				h.guess = n.guess
			}
			out = append(out, h)
		}
	}
	return out
}

func natsReceiverValue(c *ssa.CallCommon) ssa.Value {
	if c.IsInvoke() {
		return c.Value
	}
	if fn := c.StaticCallee(); fn != nil && fn.Signature.Recv() != nil && len(c.Args) > 0 {
		return c.Args[0]
	}
	return nil
}

func (t *natsTracer) callHandles(call *ssa.Call, index int, outer *frame) []natsHandle {
	c := call.Common()
	f, args := callTarget(c)
	if index == 0 {
		if natsMakesHandle(f) {
			return []natsHandle{{f: f, args: args, recv: natsReceiverValue(c), frame: outer, pos: call.Pos()}}
		}
		if from := natsForwardsHandle(f, args, c); from != nil {
			return t.handles(binding{from, outer})
		}
	}
	targets, why := t.callees(c, outer)
	if why != "" {
		return []natsHandle{{open: why}}
	}
	var out []natsHandle
	for _, target := range targets {
		for _, result := range natsReturns(target.fn, target.frame, index) {
			out = append(out, t.handles(result)...)
		}
	}
	return out
}
