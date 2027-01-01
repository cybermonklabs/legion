package main

import (
	"cmp"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
	"golang.org/x/tools/go/types/typeutil"
)

const legionCLI = "github.com/sjawhar/legion/daemon/cmd/legion"

type reachEnd struct {
	end
	Reach *[]string `json:"reach,omitempty"`
}

type reachRow struct {
	row
	From []reachEnd `json:"from"`
	To   any        `json:"to"`
}

type reachDocument struct {
	document
	Rows            []reachRow          `json:"rows"`
	Entries         []reachEntry        `json:"entries"`
	ReachByFunction map[string][]string `json:"reach_by_function"`
}

type entryStart struct {
	Row  *int   `json:"row"`
	File string `json:"file"`
	Line int    `json:"line"`
}

type reachEntry struct {
	Name   string       `json:"name"`
	File   string       `json:"file"`
	Line   int          `json:"line"`
	Starts []entryStart `json:"starts"`
}

type entryRoot struct {
	reachEntry
	roots    []*ssa.Function
	startup  []*ssa.Function
	runners  []*ssa.Function
	builtBy  []string
	command  bool
	children bool
	world    *world
}

type reachResult struct {
	doc       document
	worlds    []*world
	graph     *reachGraph
	entries   []entryRoot
	sets      map[string]map[*ssa.Function]bool
	startup   map[*ssa.Function]bool
	unsettled map[string]map[*ssa.Function]*reachWhy
	blocks    map[string]reachBlocks
	starts    map[string][]entryStart
	owners    map[end]string
	aliases   map[string]map[string]bool
	symbols   map[string][]string
}

func withReach(doc document, worlds ...*world) reachDocument {
	return reachCompute(doc, worlds...).document()
}

func (r *reachResult) remember(key, symbol string) {
	if key == symbol {
		return
	}
	if r.aliases[key] == nil {
		r.aliases[key] = map[string]bool{}
	}
	r.aliases[key][symbol] = true
}

func (r *reachResult) rememberFunction(fn *ssa.Function) string {
	key := functionKey(fn)
	r.remember(key, httpReachSymbol(fn))
	if obj, ok := fn.Object().(*types.Func); ok {
		r.remember(key, obj.FullName())
	}
	return key
}

func httpReachSymbol(fn *ssa.Function) string {
	name := fn.String()
	for _, t := range fn.TypeArgs() {
		if spelled, plain := types.TypeString(t, nil), types.TypeString(httpUnaliased(t), nil); spelled != plain {
			name = strings.ReplaceAll(name, spelled, plain)
		}
	}
	return name
}

func httpUnaliased(t types.Type) types.Type {
	switch t := types.Unalias(t).(type) {
	case *types.Pointer:
		return types.NewPointer(httpUnaliased(t.Elem()))
	case *types.Slice:
		return types.NewSlice(httpUnaliased(t.Elem()))
	case *types.Array:
		return types.NewArray(httpUnaliased(t.Elem()), t.Len())
	case *types.Map:
		return types.NewMap(httpUnaliased(t.Key()), httpUnaliased(t.Elem()))
	case *types.Chan:
		return types.NewChan(t.Dir(), httpUnaliased(t.Elem()))
	case *types.Named:
		args := t.TypeArgs()
		if args.Len() == 0 {
			return t
		}
		plain := make([]types.Type, args.Len())
		for i := range plain {
			plain[i] = httpUnaliased(args.At(i))
		}
		if inst, err := types.Instantiate(nil, t.Origin(), plain, false); err == nil {
			return inst
		}
		return t
	default:
		return t
	}
}

func reachCompute(doc document, worlds ...*world) *reachResult {
	r := &reachResult{
		doc: doc, worlds: worlds, sets: map[string]map[*ssa.Function]bool{}, owners: map[end]string{},
		aliases: map[string]map[string]bool{}, symbols: map[string][]string{}, unsettled: map[string]map[*ssa.Function]*reachWhy{},
	}
	bodies := map[string]*ssa.Function{}
	inits := map[string]*ssa.Function{}
	globals := map[ssa.Value][]*ssa.Store{}
	repo := map[string]bool{}
	for _, w := range worlds {
		for addr, stores := range w.globals {
			globals[addr] = reachStoreOrder(stores)
		}
		r.entries = append(r.entries, w.entryRoots()...)
		for site, key := range w.endFunctions {
			r.owners[site] = key
			r.remember(key, site.Symbol)
			r.symbols[site.Symbol] = nil
		}
		for _, call := range w.calls {
			fn := call.Parent()
			r.remember(functionKey(fn), httpReachSymbol(fn))
		}
		var program *ssa.Program
		for _, fn := range w.functions {
			program = fn.Prog
			if len(fn.Blocks) > 0 {
				bodies[functionKey(fn)] = fn
				if fn.Pkg != nil {
					repo[fn.Pkg.Pkg.Path()] = true
				}
			}
		}
		if program != nil {
			for _, pkg := range program.AllPackages() {
				if init := pkg.Func("init"); init != nil && len(init.Blocks) > 0 && inits[pkg.Pkg.Path()] == nil {
					inits[pkg.Pkg.Path()] = init
				}
			}
			for fn := range ssautil.AllFunctions(program) {
				r.symbols[httpReachSymbol(fn)] = nil
				if obj, ok := fn.Object().(*types.Func); ok {
					r.symbols[obj.FullName()] = nil
				}
			}
		}
	}
	slices.SortFunc(r.entries, func(a, b entryRoot) int { return cmp.Compare(a.Name, b.Name) })
	r.starts = findEntryStarts(doc.Rows, r.entries, worlds)
	r.graph = &reachGraph{bodies: bodies, inits: inits, globals: globals, repo: repo, implementations: map[reachMethod]*ssa.Function{}, parameterized: map[reachSignature]bool{},
		relevance: map[reachRelevance][]bool{}}
	r.startup, r.sets, _, _ = r.walkEntries(nil, nil)
	fields := map[string]*reachFieldSets{}
	shared := maps.Clone(r.startup)
	for _, entry := range r.entries {
		if entry.command && r.startup != nil {
			maps.Copy(shared, r.sets[entry.Name])
			own := maps.Clone(r.startup)
			maps.Copy(own, r.sets[entry.Name])
			fields[entry.Name] = r.graph.fieldSets(own)
			continue
		}
		fields[entry.Name] = r.graph.fieldSets(r.sets[entry.Name])
	}
	startup, sets, unsettled, blocks := r.walkEntries(fields, r.graph.fieldSets(shared))
	if !maps.Equal(startup, r.startup) || !maps.EqualFunc(sets, r.sets, func(a, b map[*ssa.Function]bool) bool { return maps.Equal(a, b) }) {
		panic("arch-connect: the walk with field values reaches other functions than the walk without them")
	}
	r.unsettled, r.blocks = unsettled, blocks
	return r
}

func reachStoreOrder(stores []*ssa.Store) []*ssa.Store {
	sorted := slices.Clone(stores)
	slices.SortFunc(sorted, func(a, b *ssa.Store) int {
		return cmp.Or(cmp.Compare(a.Parent().String(), b.Parent().String()), cmp.Compare(a.Block().Index, b.Block().Index),
			cmp.Compare(slices.Index(a.Block().Instrs, ssa.Instruction(a)), slices.Index(b.Block().Instrs, ssa.Instruction(b))))
	})
	return sorted
}

func (r *reachResult) walkEntries(fields map[string]*reachFieldSets, commands *reachFieldSets) (map[*ssa.Function]bool, map[string]map[*ssa.Function]bool, map[string]map[*ssa.Function]*reachWhy, map[string]reachBlocks) {
	sets := map[string]map[*ssa.Function]bool{}
	unsettled := map[string]map[*ssa.Function]*reachWhy{}
	blocks := map[string]reachBlocks{}
	var startupSet map[*ssa.Function]bool
	var startup *reachWalk
	for _, entry := range r.entries {
		if len(entry.startup) > 0 {
			startup = r.graph.walk(true)
			startup.fields = commands
			for _, other := range r.entries {
				if other.command {
					for _, fn := range other.roots {
						startup.exclude(fn)
					}
				}
			}
			for _, fn := range entry.startup {
				startup.add(fn)
			}
			startup.run()
			full := startup.clone()
			full.settle()
			startupSet = full.seen
		}
	}
	for _, entry := range r.entries {
		if !entry.command || startup == nil {
			sets[entry.Name], unsettled[entry.Name], blocks[entry.Name] = r.graph.reached(entry.roots, entry.command, fields[entry.Name])
			continue
		}
		walk := startup.clone()
		if own := fields[entry.Name]; own != nil {
			walk.fields = own
		}
		for _, fn := range entry.roots {
			walk.add(fn)
		}
		walk.run()
		walk.settle()
		unsettled[entry.Name], blocks[entry.Name] = walk.unsettled, walk.blocks
		own := map[*ssa.Function]bool{}
		for fn := range walk.seen {
			if !startupSet[fn] {
				own[fn] = true
			}
		}
		sets[entry.Name] = own
	}
	return startupSet, sets, unsettled, blocks
}

func (r *reachResult) document() reachDocument {
	result := reachDocument{
		document:        r.doc,
		Rows:            make([]reachRow, 0, len(r.doc.Rows)),
		Entries:         make([]reachEntry, 0, len(r.entries)),
		ReachByFunction: r.symbols,
	}
	labels := map[string][]string{}
	startupOwners := map[string]bool{}
	startupSymbols := map[string]bool{}
	for fn := range r.startup {
		key := functionKey(fn)
		startupOwners[key] = true
		startupSymbols[key] = true
		startupSymbols[httpReachSymbol(fn)] = true
		if obj, ok := fn.Object().(*types.Func); ok {
			startupSymbols[obj.FullName()] = true
		}
		for symbol := range r.aliases[key] {
			startupSymbols[symbol] = true
		}
	}
	for _, entry := range r.entries {
		entry.Starts = r.starts[entry.Name]
		result.Entries = append(result.Entries, entry.reachEntry)
		found := map[string]bool{}
		for fn := range r.sets[entry.Name] {
			key := r.rememberFunction(fn)
			if !found[key] {
				labels[key] = append(labels[key], entry.Name)
				found[key] = true
			}
		}
	}
	for key, names := range labels {
		result.ReachByFunction[key] = append(result.ReachByFunction[key], names...)
		for symbol := range r.aliases[key] {
			result.ReachByFunction[symbol] = append(result.ReachByFunction[symbol], names...)
		}
	}
	for symbol := range startupSymbols {
		result.ReachByFunction[symbol] = append(result.ReachByFunction[symbol], "legion")
	}
	for symbol, names := range result.ReachByFunction {
		if names == nil {
			names = []string{}
		}
		slices.Sort(names)
		result.ReachByFunction[symbol] = slices.Compact(names)
	}
	annotate := func(ends []end) []reachEnd {
		if ends == nil {
			return nil
		}
		result := make([]reachEnd, len(ends))
		for i, site := range ends {
			result[i].end = site
			if !strings.HasSuffix(site.File, ".go") {
				continue
			}
			site.callerFields = nil
			owner := r.owners[site]
			labels := labels[owner]
			if startupOwners[owner] && !slices.Contains(labels, "legion") {
				labels = append(slices.Clone(labels), "legion")
				slices.Sort(labels)
			}
			if labels == nil {
				labels = []string{}
			}
			result[i].Reach = &labels
		}
		return result
	}
	for _, row := range r.doc.Rows {
		to := row.To
		if ends, ok := to.([]end); ok {
			to = annotate(ends)
		}
		result.Rows = append(result.Rows, reachRow{row: row, From: annotate(row.From), To: to})
	}
	return result
}

func (w *world) entryRoots() []entryRoot {
	var entries []entryRoot
	for obj, fn := range w.functions {
		if obj.Name() != "main" || fn.Signature.Recv() != nil || fn.Pkg == nil || fn.Pkg.Pkg.Name() != "main" {
			continue
		}
		path := fn.Pkg.Pkg.Path()
		if path == legionCLI {
			commands := w.cobraEntries(fn.Pkg)
			root := slices.IndexFunc(commands, func(command entryRoot) bool { return command.Name == "legion" })
			if root < 0 {
				root = len(commands)
				entry := w.newEntry("legion", []*ssa.Function{fn})
				entry.roots = nil
				entry.command = true
				commands = append(commands, entry)
			}
			commands[root].startup = []*ssa.Function{fn, fn.Pkg.Func("init")}
			entries = append(entries, commands...)
			continue
		}
		entries = append(entries, w.newEntry(path, []*ssa.Function{fn, fn.Pkg.Func("init")}))
	}
	return entries
}

func (w *world) newEntry(name string, roots []*ssa.Function) entryRoot {
	pos := roots[0].Pos()
	at := w.fset.PositionFor(pos, false)
	return entryRoot{reachEntry: reachEntry{Name: name, File: w.files[w.fset.File(pos)].name, Line: at.Line}, roots: roots, world: w}
}

type reachMethod struct {
	program  *ssa.Program
	receiver types.Type
	iface    *types.Interface
	method   *types.Func
}

type reachGraph struct {
	bodies          map[string]*ssa.Function
	inits           map[string]*ssa.Function
	globals         map[ssa.Value][]*ssa.Store
	repo            map[string]bool
	canonicalTypes  typeutil.Map
	implementations map[reachMethod]*ssa.Function
	parameterized   map[reachSignature]bool
	relevance       map[reachRelevance][]bool
}

func (g *reachGraph) canonical(typ types.Type) types.Type {
	if key := g.canonicalTypes.At(typ); key != nil {
		return key.(types.Type)
	}
	g.canonicalTypes.Set(typ, typ)
	return typ
}

func (g *reachGraph) globalCallees(value ssa.Value) ([]*ssa.Function, bool) {
	load, ok := value.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return nil, false
	}
	stores := g.globals[load.X]
	if len(stores) == 0 {
		return nil, false
	}
	var callees []*ssa.Function
	exact := true
	for _, store := range stores {
		if fn := function(store.Val); fn != nil {
			callees = append(callees, fn)
		} else if constant, ok := store.Val.(*ssa.Const); !ok || !constant.IsNil() {
			exact = false
		}
	}
	return callees, exact
}

func (g *reachGraph) outside(fn *ssa.Function) bool {
	return len(fn.Blocks) == 0 && (fn.Object() == nil || g.bodies[functionKey(fn)] == nil)
}

func (g *reachGraph) outsideNamed(t types.Type) (*types.Named, bool) {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil, false
	}
	pkg := named.Obj().Pkg()
	return named, pkg == nil || !g.repo[pkg.Path()]
}

func (g *reachGraph) repoFunction(fn *ssa.Function) bool {
	return fn.Pkg != nil && g.repo[fn.Pkg.Pkg.Path()] && len(fn.Blocks) > 0
}

func (g *reachGraph) reached(roots []*ssa.Function, commands bool, fields *reachFieldSets) (map[*ssa.Function]bool, map[*ssa.Function]*reachWhy, reachBlocks) {
	walk := g.walk(commands)
	walk.fields = fields
	for _, root := range roots {
		walk.add(root)
	}
	walk.run()
	walk.settle()
	return walk.seen, walk.unsettled, walk.blocks
}

type reachSignature struct {
	program *ssa.Program
	typ     types.Type
}

type reachInvocation struct {
	method *types.Func
	iface  *types.Interface
}

type reachConcrete struct {
	program *ssa.Program
	typ     types.Type
}

type reachProgress struct{ calls, patterns int }

type reachWalk struct {
	g              *reachGraph
	commands       bool
	seen           map[*ssa.Function]bool
	visited        map[reachVisit]bool
	bounded        map[*ssa.Function]int
	pending        []reachTask
	candidates     map[reachSignature]*reachCandidates
	candidateOrder []reachSignature
	called         map[reachSignature]bool
	calls          map[*ssa.Program][]types.Type
	patterns       map[*ssa.Program][]types.Type
	compared       map[reachSignature]reachProgress
	typesSeen      map[reachConcrete]bool
	typeOrder      []reachConcrete
	invokes        map[*ssa.Program]map[reachInvocation]bool
	invokeOrder    map[*ssa.Program][]reachInvocation
	excluded       map[*ssa.Function]bool
	closed         []reachTask
	settling       bool
	why            *reachWhy
	unsettled      map[*ssa.Function]*reachWhy
	blocks         reachBlocks
	fields         *reachFieldSets
}

type reachCandidates struct {
	order  []reachVisit
	bounds map[reachVisit]reachConstants
}

func (g *reachGraph) walk(commands bool) *reachWalk {
	return &reachWalk{
		g: g, commands: commands, seen: map[*ssa.Function]bool{}, visited: map[reachVisit]bool{}, bounded: map[*ssa.Function]int{},
		candidates: map[reachSignature]*reachCandidates{}, called: map[reachSignature]bool{},
		calls: map[*ssa.Program][]types.Type{}, patterns: map[*ssa.Program][]types.Type{},
		compared: map[reachSignature]reachProgress{}, typesSeen: map[reachConcrete]bool{},
		invokes: map[*ssa.Program]map[reachInvocation]bool{}, invokeOrder: map[*ssa.Program][]reachInvocation{},
		excluded: map[*ssa.Function]bool{}, unsettled: map[*ssa.Function]*reachWhy{},
		blocks: reachBlocks{live: map[*ssa.Function][]bool{}, why: map[*ssa.Function]map[int][]*reachWhy{}},
	}
}

func (w *reachWalk) clone() *reachWalk {
	c := &reachWalk{
		g: w.g, commands: w.commands, seen: maps.Clone(w.seen), visited: maps.Clone(w.visited), bounded: maps.Clone(w.bounded),
		candidates: map[reachSignature]*reachCandidates{}, candidateOrder: slices.Clone(w.candidateOrder),
		called: maps.Clone(w.called), calls: map[*ssa.Program][]types.Type{}, patterns: map[*ssa.Program][]types.Type{},
		compared: maps.Clone(w.compared), typesSeen: maps.Clone(w.typesSeen), typeOrder: slices.Clone(w.typeOrder),
		invokes: map[*ssa.Program]map[reachInvocation]bool{}, invokeOrder: map[*ssa.Program][]reachInvocation{},
		excluded: maps.Clone(w.excluded), closed: slices.Clone(w.closed), unsettled: maps.Clone(w.unsettled), fields: w.fields,
		blocks: w.blocks.clone(),
	}
	for key, set := range w.candidates {
		c.candidates[key] = &reachCandidates{order: slices.Clone(set.order), bounds: maps.Clone(set.bounds)}
	}
	for program, list := range w.calls {
		c.calls[program] = slices.Clone(list)
	}
	for program, list := range w.patterns {
		c.patterns[program] = slices.Clone(list)
	}
	for program, set := range w.invokes {
		c.invokes[program] = maps.Clone(set)
		c.invokeOrder[program] = slices.Clone(w.invokeOrder[program])
	}
	return c
}

func (w *reachWalk) exclude(fn *ssa.Function) {
	w.excluded[fn] = true
}

func (w *reachWalk) add(fn *ssa.Function) {
	w.addBound(fn, nil)
}

func (w *reachWalk) addBound(fn *ssa.Function, bound reachConstants) {
	if fn == nil {
		return
	}
	if w.settling {
		bound = nil
	}
	key := bound.key()
	if key != "" && !w.visited[reachVisit{fn, key}] && w.bounded[fn] >= reachBoundLimit {
		bound, key = nil, ""
	}
	if w.visited[reachVisit{fn, key}] {
		return
	}
	w.visited[reachVisit{fn, key}] = true
	if key != "" {
		w.bounded[fn]++
	}
	if w.settling && !w.seen[fn] {
		w.unsettled[fn] = w.why
	}
	w.seen[fn] = true
	w.pending = append(w.pending, reachTask{fn, bound})
}

func (w *reachWalk) parameterized(key reachSignature) bool {
	value, known := w.g.parameterized[key]
	if !known {
		value = reachParameterized(key.typ)
		w.g.parameterized[key] = value
	}
	return value
}

func (w *reachWalk) unifiesWithCall(key reachSignature) bool {
	done := w.compared[key]
	list, at := w.patterns[key.program], &done.patterns
	if w.parameterized(key) {
		list, at = w.calls[key.program], &done.calls
	}
	for ; *at < len(list); *at++ {
		if reachUnifies(list[*at], key.typ) {
			return true
		}
	}
	w.compared[key] = done
	return false
}

func (w *reachWalk) reference(fn *ssa.Function, bound reachConstants) {
	if w.settling {
		bound = nil
	}
	if fn == nil || w.visited[reachVisit{fn, ""}] || w.visited[reachVisit{fn, bound.key()}] || w.excluded[fn] {
		return
	}
	key := reachSignature{fn.Prog, w.g.canonical(fn.Signature)}
	if w.called[key] || w.unifiesWithCall(key) {
		w.addBound(fn, bound)
		return
	}
	set := w.candidates[key]
	if set == nil {
		set = &reachCandidates{bounds: map[reachVisit]reachConstants{}}
		w.candidates[key] = set
		w.candidateOrder = append(w.candidateOrder, key)
	}
	visit := reachVisit{fn, bound.key()}
	if _, ok := set.bounds[visit]; !ok {
		set.order = append(set.order, visit)
	}
	set.bounds[visit] = bound
}

func (w *reachWalk) take(key reachSignature) {
	if set := w.candidates[key]; set != nil {
		for _, visit := range set.order {
			w.addBound(visit.fn, set.bounds[visit])
		}
	}
	delete(w.candidates, key)
}

func (w *reachWalk) call(program *ssa.Program, sig *types.Signature) {
	key := reachSignature{program, w.g.canonical(sig)}
	if w.called[key] {
		return
	}
	w.called[key] = true
	w.take(key)
	w.calls[program] = append(w.calls[program], key.typ)
	generic := w.parameterized(key)
	if generic {
		w.patterns[program] = append(w.patterns[program], key.typ)
	}
	for _, other := range w.candidateOrder {
		if w.candidates[other] != nil && other.program == program && (generic || w.parameterized(other)) && w.unifiesWithCall(other) {
			w.take(other)
		}
	}
	w.candidateOrder = slices.DeleteFunc(w.candidateOrder, func(other reachSignature) bool { return w.candidates[other] == nil })
}

func (w *reachWalk) escape(fn *ssa.Function, bound reachConstants, value ssa.Value) {
	switch v := value.(type) {
	case *ssa.Function:
		w.add(v)
		return
	case *ssa.MakeClosure:
		closure, _ := v.Fn.(*ssa.Function)
		w.addBound(closure, w.g.closureBindings(fn, bound, v))
		return
	case *ssa.ChangeType:
		w.escape(fn, bound, v.X)
		return
	case *ssa.Convert:
		w.escape(fn, bound, v.X)
		return
	case *ssa.MakeInterface:
		w.escape(fn, bound, v.X)
		return
	case *ssa.ChangeInterface:
		w.escape(fn, bound, v.X)
		return
	}
	if sig, ok := value.Type().Underlying().(*types.Signature); ok {
		w.call(fn.Prog, sig)
	}
}

func (w *reachWalk) resolve(r reachConcrete, call reachInvocation) {
	g := w.g
	query := reachMethod{r.program, r.typ, call.iface, call.method}
	callee, known := g.implementations[query]
	if !known {
		if reachImplements(r.program, r.typ, call.iface) {
			selection := r.program.MethodSets.MethodSet(r.typ).Lookup(call.method.Pkg(), call.method.Name())
			if selection != nil {
				callee = r.program.MethodValue(selection)
				if callee == nil {
					method := selection.Obj().(*types.Func)
					callee = r.program.FuncValue(method.Origin())
				}
			}
		}
		g.implementations[query] = callee
	}
	w.add(callee)
}

func (w *reachWalk) registerType(program *ssa.Program, typ types.Type) {
	if types.IsInterface(typ) {
		return
	}
	receiver := reachConcrete{program, w.g.canonical(typ)}
	if w.typesSeen[receiver] {
		return
	}
	w.typesSeen[receiver] = true
	w.typeOrder = append(w.typeOrder, receiver)
	for _, call := range w.invokeOrder[program] {
		w.resolve(receiver, call)
	}
}

func (w *reachWalk) run() {
	g := w.g
	var operands []*ssa.Value
	for len(w.pending) > 0 {
		task := w.pending[len(w.pending)-1]
		w.pending = w.pending[:len(w.pending)-1]
		fn := task.fn
		if len(fn.Blocks) == 0 && fn.Object() != nil {
			w.addBound(g.bodies[functionKey(fn)], task.bound)
		}
		for _, typ := range fn.TypeArgs() {
			w.registerType(fn.Prog, typ)
		}
		live := reachLive(fn, task.bound, w.fields)
		if !w.settling {
			w.noteLive(fn, live)
		}
		closed := false
		for _, block := range fn.Blocks {
			if !live[block.Index] && !w.settling {
				closed = true
				continue
			}
			operands = w.read(fn, task.bound, block, operands)
		}
		if closed {
			w.closed = append(w.closed, task)
		}
	}
}

func (w *reachWalk) read(fn *ssa.Function, bound reachConstants, block *ssa.BasicBlock, operands []*ssa.Value) []*ssa.Value {
	g := w.g
	task := reachTask{fn, bound}
	for _, ins := range block.Instrs {
		operands = ins.Operands(operands[:0])
		made, _ := ins.(*ssa.MakeClosure)
		for _, operand := range operands {
			if operand != nil {
				callee, _ := (*operand).(*ssa.Function)
				if made != nil && operand == &made.Fn {
					w.reference(callee, g.closureBindings(fn, task.bound, made))
					continue
				}
				w.reference(callee, nil)
			}
		}
		switch ins := ins.(type) {
		case *ssa.MakeInterface:
			w.registerType(fn.Prog, ins.X.Type())
			if _, ok := ins.X.Type().Underlying().(*types.Signature); ok {
				w.escape(fn, task.bound, ins.X)
			} else if iface, ok := ins.Type().Underlying().(*types.Interface); ok && iface.NumMethods() > 0 && !types.IsInterface(ins.X.Type()) {
				if _, out := g.outsideNamed(ins.Type()); out {
					receiver := reachConcrete{fn.Prog, g.canonical(ins.X.Type())}
					for i := range iface.NumMethods() {
						w.resolve(receiver, reachInvocation{iface.Method(i), iface})
					}
				}
			}
		case *ssa.Store:
			if field, ok := ins.Addr.(*ssa.FieldAddr); ok {
				if named, out := g.outsideNamed(field.X.Type()); out && !(w.commands && commandType(named)) {
					if _, ok := ins.Val.Type().Underlying().(*types.Signature); ok {
						w.escape(fn, task.bound, ins.Val)
					}
				}
			}
		case ssa.CallInstruction:
			common := ins.Common()
			if !common.IsInvoke() {
				if callee := common.StaticCallee(); callee != nil {
					bound := g.bindings(fn, task.bound, callee, common.Args, ins.Pos())
					if made, ok := common.Value.(*ssa.MakeClosure); ok {
						for i, value := range g.closureBindings(fn, task.bound, made) {
							if bound == nil {
								bound = reachConstants{}
							}
							bound[i] = value
						}
					}
					w.addBound(callee, bound)
					if g.outside(callee) {
						for _, arg := range common.Args {
							w.escape(fn, task.bound, arg)
						}
					}
					continue
				}
				if _, builtin := common.Value.(*ssa.Builtin); builtin {
					continue
				}
				callees, exact := g.globalCallees(common.Value)
				for _, callee := range callees {
					w.add(callee)
				}
				if !exact {
					w.call(fn.Prog, common.Signature())
				}
				continue
			}
			iface, ok := common.Value.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			invoke := reachInvocation{common.Method, iface}
			if w.invokes[fn.Prog] == nil {
				w.invokes[fn.Prog] = map[reachInvocation]bool{}
			}
			if !w.invokes[fn.Prog][invoke] {
				w.invokes[fn.Prog][invoke] = true
				w.invokeOrder[fn.Prog] = append(w.invokeOrder[fn.Prog], invoke)
				for _, receiver := range w.typeOrder {
					if receiver.program == fn.Prog {
						w.resolve(receiver, invoke)
					}
				}
			}
		}
	}
	return operands
}

func reachParameterized(t types.Type) bool {
	switch t := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Pointer:
		return reachParameterized(t.Elem())
	case *types.Slice:
		return reachParameterized(t.Elem())
	case *types.Array:
		return reachParameterized(t.Elem())
	case *types.Chan:
		return reachParameterized(t.Elem())
	case *types.Map:
		return reachParameterized(t.Key()) || reachParameterized(t.Elem())
	case *types.Tuple:
		for i := range t.Len() {
			if reachParameterized(t.At(i).Type()) {
				return true
			}
		}
	case *types.Signature:
		return reachParameterized(t.Params()) || reachParameterized(t.Results())
	case *types.Struct:
		for i := range t.NumFields() {
			if reachParameterized(t.Field(i).Type()) {
				return true
			}
		}
	case *types.Interface:
		for i := range t.NumMethods() {
			if reachParameterized(t.Method(i).Type()) {
				return true
			}
		}
	case *types.Named:
		for i := range t.TypeArgs().Len() {
			if reachParameterized(t.TypeArgs().At(i)) {
				return true
			}
		}
	}
	return false
}

func reachUnifies(a, b types.Type) bool {
	a, b = types.Unalias(a), types.Unalias(b)
	if _, ok := a.(*types.TypeParam); ok {
		return true
	}
	if _, ok := b.(*types.TypeParam); ok {
		return true
	}
	switch x := a.(type) {
	case *types.Pointer:
		y, ok := b.(*types.Pointer)
		return ok && reachUnifies(x.Elem(), y.Elem())
	case *types.Slice:
		y, ok := b.(*types.Slice)
		return ok && reachUnifies(x.Elem(), y.Elem())
	case *types.Array:
		y, ok := b.(*types.Array)
		return ok && x.Len() == y.Len() && reachUnifies(x.Elem(), y.Elem())
	case *types.Chan:
		y, ok := b.(*types.Chan)
		return ok && x.Dir() == y.Dir() && reachUnifies(x.Elem(), y.Elem())
	case *types.Map:
		y, ok := b.(*types.Map)
		return ok && reachUnifies(x.Key(), y.Key()) && reachUnifies(x.Elem(), y.Elem())
	case *types.Tuple:
		y, ok := b.(*types.Tuple)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for i := range x.Len() {
			if !reachUnifies(x.At(i).Type(), y.At(i).Type()) {
				return false
			}
		}
		return true
	case *types.Signature:
		y, ok := b.(*types.Signature)
		return ok && x.Variadic() == y.Variadic() && reachUnifies(x.Params(), y.Params()) && reachUnifies(x.Results(), y.Results())
	case *types.Struct:
		y, ok := b.(*types.Struct)
		if !ok || x.NumFields() != y.NumFields() {
			return false
		}
		for i := range x.NumFields() {
			f, g := x.Field(i), y.Field(i)
			if f.Name() != g.Name() || f.Embedded() != g.Embedded() || !reachUnifies(f.Type(), g.Type()) {
				return false
			}
		}
		return true
	case *types.Named:
		y, ok := b.(*types.Named)
		if !ok || x.Origin().Obj() != y.Origin().Obj() || x.TypeArgs().Len() != y.TypeArgs().Len() {
			return false
		}
		for i := range x.TypeArgs().Len() {
			if !reachUnifies(x.TypeArgs().At(i), y.TypeArgs().At(i)) {
				return false
			}
		}
		return true
	}
	return types.Identical(a, b)
}

func reachImplements(program *ssa.Program, typ types.Type, iface *types.Interface) bool {
	if !reachParameterized(iface) {
		return types.Implements(typ, iface)
	}
	set := program.MethodSets.MethodSet(typ)
	for i := range iface.NumMethods() {
		method := iface.Method(i)
		selection := set.Lookup(method.Pkg(), method.Name())
		if selection == nil || !reachUnifies(method.Type(), selection.Obj().Type()) {
			return false
		}
	}
	return true
}
