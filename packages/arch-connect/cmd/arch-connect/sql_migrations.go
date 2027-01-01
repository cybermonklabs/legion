package main

import (
	"cmp"
	"fmt"
	"go/build"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

type migrationSet struct {
	global    *ssa.Global
	symbol    string
	directive string
	patterns  []string
	files     []string
	abs       map[string]string
	sinks     map[ssa.CallInstruction]bool
	anchors   []anchorType
	store     string
	how       string
	appliers  []*ssa.Function
}

type anchorType struct {
	obj *types.TypeName
	how string
}

func (s *sqlStores) migrationSets(prog *ssa.Program) []*migrationSet {
	var sets []*migrationSet
	byDir := map[string][]*ssa.Global{}
	for _, pkg := range prog.AllPackages() {
		for _, member := range pkg.Members {
			g, ok := member.(*ssa.Global)
			if !ok {
				continue
			}
			if _, ok := s.w.files[s.w.fset.File(g.Pos())]; !ok {
				continue
			}
			dir := filepath.Dir(s.w.fset.PositionFor(g.Pos(), false).Filename)
			byDir[dir] = append(byDir[dir], g)
		}
	}
	dirs := slices.Sorted(func(yield func(string) bool) {
		for d := range byDir {
			if !yield(d) {
				return
			}
		}
	})
	for _, dir := range dirs {
		sets = append(sets, s.embeddedIn(dir, byDir[dir])...)
	}
	sets = slices.DeleteFunc(sets, func(set *migrationSet) bool { return !set.postgres() })
	for _, set := range sets {
		s.applied(set)
	}
	return slices.DeleteFunc(sets, func(set *migrationSet) bool { return len(set.sinks) == 0 })
}

func (set *migrationSet) postgres() bool {
	for _, file := range set.files {
		text, err := os.ReadFile(set.abs[file])
		if err != nil {
			continue
		}
		if tree, err := pgquery.Parse(string(text)); err == nil && len(tree.Stmts) > 0 {
			return true
		}
	}
	return false
}

func (s *sqlStores) embeddedIn(dir string, globals []*ssa.Global) []*migrationSet {
	pkg, err := build.Default.ImportDir(dir, build.ImportComment)
	if err != nil || len(pkg.EmbedPatterns) == 0 {
		return nil
	}
	listed, err := packages.Load(&packages.Config{Dir: dir, Mode: packages.NeedName | packages.NeedEmbedFiles | packages.NeedEmbedPatterns,
		Env: append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")}, ".")
	if err != nil || len(listed) != 1 {
		return nil
	}
	sets := map[*ssa.Global]*migrationSet{}
	for pattern, positions := range pkg.EmbedPatternPos {
		for _, p := range positions {
			var best *ssa.Global
			bestLine := 0
			for _, g := range globals {
				at := s.w.fset.PositionFor(g.Pos(), false)
				if at.Filename != p.Filename || at.Line <= p.Line {
					continue
				}
				if best == nil || at.Line < bestLine {
					best, bestLine = g, at.Line
				}
			}
			if best == nil {
				continue
			}
			set := sets[best]
			if set == nil {
				set = &migrationSet{global: best, symbol: best.RelString(nil), abs: map[string]string{}, sinks: map[ssa.CallInstruction]bool{}}
				if rel, ok := s.w.files[s.w.fset.File(best.Pos())]; ok {
					set.directive = rel.name + ":" + fmt.Sprint(p.Line)
				}
				sets[best] = set
			}
			set.patterns = append(set.patterns, pattern)
		}
	}
	var out []*migrationSet
	for _, set := range sets {
		slices.Sort(set.patterns)
		set.symbol = set.global.Pkg.Pkg.Path() + "." + set.global.Name()
		goFile := s.w.files[s.w.fset.File(set.global.Pos())].name
		repoDir := path.Dir(goFile)
		for _, file := range listed[0].EmbedFiles {
			if !filepath.IsAbs(file) {
				file = filepath.Join(dir, file)
			}
			rel, err := filepath.Rel(dir, file)
			if err != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			if !embedMatches(set.patterns, rel) {
				continue
			}
			repoPath := path.Join(repoDir, rel)
			set.files = append(set.files, repoPath)
			set.abs[repoPath] = file
		}
		slices.Sort(set.files)
		if len(set.files) > 0 {
			out = append(out, set)
		}
	}
	slices.SortFunc(out, func(a, b *migrationSet) int { return strings.Compare(a.symbol, b.symbol) })
	return out
}

func embedMatches(patterns []string, file string) bool {
	for _, pattern := range patterns {
		pattern = strings.TrimPrefix(pattern, "all:")
		for candidate := file; candidate != "." && candidate != "/"; candidate = path.Dir(candidate) {
			if ok, _ := path.Match(pattern, candidate); ok {
				return true
			}
		}
	}
	return false
}

func carrier(t types.Type) bool {
	switch u := types.Unalias(t).(type) {
	case *types.Basic:
		return u.Info()&types.IsString != 0
	case *types.Named:
		if obj := u.Obj(); obj.Pkg() != nil {
			switch obj.Pkg().Path() + "." + obj.Name() {
			case "context.Context", "time.Time", "time.Duration", "log/slog.Logger":
				return false
			}
		} else if obj.Name() == "error" {
			return false
		}
		return carrier(u.Underlying())
	}
	return true
}

type fact struct {
	v   ssa.Value
	ctx int
}

const contextDepth = 6

type flow struct {
	s        *sqlStores
	facts    map[fact]int
	carried  map[ssa.Value]int
	pulled   map[ssa.Value]bool
	now      []fact
	next     []fact
	level    int
	contexts [][]ssa.CallInstruction
	index    map[string]int
	returns  map[fact]bool
	pulls    map[*ssa.Function]bool
	fields   map[*types.Var]bool
}

func (f *flow) sqlFieldCarries(t types.Type, index int) bool {
	field := fieldOf(t, index)
	if field == nil || f.fields[field] {
		return true
	}
	t = types.Unalias(t)
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return true
	}
	for i := range st.NumFields() {
		if f.fields[st.Field(i)] {
			return false
		}
	}
	return true
}

func (f *flow) context(sites []ssa.CallInstruction) int {
	var key strings.Builder
	for _, site := range sites {
		fmt.Fprintf(&key, "%p,", site)
	}
	if id, ok := f.index[key.String()]; ok {
		return id
	}
	f.contexts = append(f.contexts, sites)
	f.index[key.String()] = len(f.contexts) - 1
	return len(f.contexts) - 1
}

func (f *flow) push(ctx int, site ssa.CallInstruction) int {
	sites := append(slices.Clone(f.contexts[ctx]), site)
	if len(sites) > contextDepth {
		sites = append(sites[:1], sites[len(sites)-contextDepth+1:]...)
	}
	return f.context(sites)
}

func (f *flow) mark(v ssa.Value, ctx int, crossing bool) {
	if v == nil {
		return
	}
	key := fact{v, ctx}
	if _, seen := f.facts[key]; seen {
		return
	}
	switch v.(type) {
	case *ssa.Function, *ssa.Global, *ssa.MakeClosure:
	default:
		if !carrier(v.Type()) {
			return
		}
	}
	level := f.level
	if crossing {
		level++
	}
	f.facts[key] = level
	if old, ok := f.carried[v]; !ok || level < old {
		f.carried[v] = level
	}
	if ctx == 0 {
		f.pulled[v] = true
		switch x := v.(type) {
		case ssa.Instruction:
			f.pulls[x.Parent()] = true
		case *ssa.FreeVar:
			f.pulls[x.Parent()] = true
		}
	}
	if crossing {
		f.next = append(f.next, key)
	} else {
		f.now = append(f.now, key)
	}
}

func (f *flow) referrers(v ssa.Value) []ssa.Instruction {
	switch v.(type) {
	case *ssa.Global, *ssa.Function:
		return f.s.uses[v]
	}
	if refs := v.Referrers(); refs != nil {
		return *refs
	}
	return nil
}

const flowLimit = 400000

func (s *sqlStores) applied(set *migrationSet) {
	f := &flow{s: s, facts: map[fact]int{}, carried: map[ssa.Value]int{}, pulled: map[ssa.Value]bool{},
		index: map[string]int{}, returns: map[fact]bool{}, pulls: map[*ssa.Function]bool{}, fields: map[*types.Var]bool{}}
	f.context(nil)
	f.mark(set.global, 0, false)
	for len(f.now) > 0 || len(f.next) > 0 {
		if len(f.now) == 0 {
			f.now, f.next = f.next, nil
			f.level++
		}
		item := f.now[len(f.now)-1]
		f.now = f.now[:len(f.now)-1]
		if len(f.facts) > flowLimit {
			break
		}
		f.step(item)
	}
	sinkArgs := map[ssa.Value]ssa.CallInstruction{}
	for _, call := range s.calls {
		fn, args := callTarget(call.Common())
		idx := queryArgument(fn)
		if idx < 0 || idx >= len(args) {
			continue
		}
		if _, ok := f.carried[args[idx]]; ok {
			set.sinks[call] = true
			sinkArgs[args[idx]] = call
		}
	}
	if len(set.sinks) == 0 {
		return
	}
	appliers := f.sqlAppliers(sinkArgs)
	type meeting struct {
		call ssa.CallInstruction
		hops int
	}
	var meetings []meeting
	for _, fn := range s.functions {
		if !f.pulls[fn] {
			continue
		}
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				call, ok := ins.(ssa.CallInstruction)
				if !ok {
					continue
				}
				best := -1
				for _, op := range callOperands(call.Common()) {
					if h, ok := f.carried[op]; ok && f.pulled[op] && (best < 0 || h < best) {
						best = h
					}
				}
				if best >= 0 {
					meetings = append(meetings, meeting{call, best})
				}
			}
		}
	}
	slices.SortStableFunc(meetings, func(a, b meeting) int {
		return cmp.Or(cmp.Compare(a.hops, b.hops), s.cmpCalls(a.call, b.call))
	})
	seen := map[*types.TypeName]bool{}
	for _, m := range meetings {
		found := s.anchorTypes(m.call, f)
		for _, obj := range found {
			if seen[obj] {
				continue
			}
			seen[obj] = true
			how := fmt.Sprintf("the type the migrations embedded by %s (//go:embed %s at %s) are applied through at %s (%s)",
				set.global.Name(), strings.Join(set.patterns, " "), set.directive, s.w.pos(m.call.Pos()), calleeName(m.call.Common()))
			set.anchors = append(set.anchors, anchorType{obj, how})
			if set.store == "" {
				set.store = s.w.repoDir(obj)
				set.how = fmt.Sprintf("store %s is the package declaring %s, %s", set.store, obj.Name(), how)
			}
		}
	}
	for i := 0; i < len(set.anchors); i++ {
		a := set.anchors[i]
		st, ok := a.obj.Type().Underlying().(*types.Struct)
		if !ok {
			continue
		}
		for j := range st.NumFields() {
			field := st.Field(j)
			n := typeNameOf(field.Type())
			if n == nil || n.Pkg() != a.obj.Pkg() || seen[n] || !s.isHandle(field.Type()) {
				continue
			}
			if _, isStruct := n.Type().Underlying().(*types.Struct); !isStruct {
				continue
			}
			seen[n] = true
			set.anchors = append(set.anchors, anchorType{n, fmt.Sprintf("the type of field %s of %s, %s", field.Name(), a.obj.Name(), a.how)})
		}
	}
	var storePkg *types.Package
	if len(set.anchors) > 0 && set.store != "" {
		storePkg = set.anchors[0].obj.Pkg()
	}
	set.appliers = slices.DeleteFunc(appliers, func(fn *ssa.Function) bool {
		return fn.Pkg == nil || fn.Pkg != set.global.Pkg && fn.Pkg.Pkg != storePkg
	})
}

func callOperands(c *ssa.CallCommon) []ssa.Value {
	ops := slices.Clone(c.Args)
	if c.IsInvoke() || c.StaticCallee() == nil {
		ops = append(ops, c.Value)
	}
	return ops
}

func (f *flow) sqlAppliers(sinkArgs map[ssa.Value]ssa.CallInstruction) []*ssa.Function {
	seen := map[*ssa.Function]bool{}
	var out []*ssa.Function
	for key := range f.facts {
		sink, ok := sinkArgs[key.v]
		if !ok {
			continue
		}
		fn := sink.Parent()
		if sites := f.contexts[key.ctx]; len(sites) > 0 {
			fn = sites[0].Parent()
		}
		if !seen[fn] {
			seen[fn] = true
			out = append(out, fn)
		}
	}
	slices.SortFunc(out, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })
	return out
}

func (s *sqlStores) anchorTypes(call ssa.CallInstruction, f *flow) []*types.TypeName {
	fn := call.Parent()
	if fn.Pkg == nil {
		return nil
	}
	var out []*types.TypeName
	c := call.Common()
	operands := c.Args
	if c.IsInvoke() {
		operands = append([]ssa.Value{c.Value}, operands...)
	}
	for _, op := range operands {
		if _, carried := f.carried[op]; carried || !s.isHandle(op.Type()) {
			continue
		}
		for cur := peel(op); cur != nil; {
			if n := typeNameOf(cur.Type()); n != nil && n.Pkg() == fn.Pkg.Pkg && !slices.Contains(out, n) {
				if _, isStruct := n.Type().Underlying().(*types.Struct); isStruct {
					out = append(out, n)
				}
			}
			switch x := cur.(type) {
			case *ssa.UnOp:
				if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
					cur = peel(fa.X)
					continue
				}
			case *ssa.FieldAddr:
				cur = peel(x.X)
				continue
			case *ssa.Field:
				cur = peel(x.X)
				continue
			}
			cur = nil
		}
	}
	return out
}

func (f *flow) step(item fact) {
	v, ctx := item.v, item.ctx
	for _, ins := range f.referrers(v) {
		switch x := ins.(type) {
		case *ssa.Store:
			if x.Val != v {
				continue
			}
			if g, ok := x.Addr.(*ssa.Global); ok {
				f.mark(g, 0, true)
				continue
			}
			f.mark(x.Addr, ctx, false)
			switch a := x.Addr.(type) {
			case *ssa.FieldAddr:
				if field := fieldOf(a.X.Type(), a.Field); field != nil {
					f.fields[field] = true
				}
				switch base := peel(a.X).(type) {
				case *ssa.Alloc:
					f.mark(base, ctx, false)
				case *ssa.Global:
					f.mark(base, 0, true)
				}
			case *ssa.IndexAddr:
				f.mark(a.X, ctx, false)
			}
		case *ssa.Field:
			if x.X == v && !f.sqlFieldCarries(x.X.Type(), x.Field) {
				continue
			}
			f.mark(x, ctx, false)
		case *ssa.FieldAddr:
			if x.X == v && !f.sqlFieldCarries(x.X.Type(), x.Field) {
				continue
			}
			c := ctx
			if _, global := v.(*ssa.Global); global {
				c = 0
			}
			f.mark(x, c, false)
		case *ssa.UnOp, *ssa.Index, *ssa.IndexAddr, *ssa.Lookup, *ssa.Slice, *ssa.Convert,
			*ssa.ChangeType, *ssa.MakeInterface, *ssa.ChangeInterface, *ssa.TypeAssert, *ssa.Extract, *ssa.Range,
			*ssa.Next, *ssa.Phi, *ssa.BinOp, *ssa.SliceToArrayPointer, *ssa.MultiConvert:
			c := ctx
			if _, global := v.(*ssa.Global); global {
				c = 0
			}
			f.mark(x.(ssa.Value), c, false)
		case *ssa.MapUpdate:
			if x.Value == v || x.Key == v {
				f.mark(x.Map, ctx, false)
			}
		case *ssa.Send:
			if x.X == v {
				f.mark(x.Chan, ctx, false)
			}
		case *ssa.MakeClosure:
			if fn, ok := x.Fn.(*ssa.Function); ok {
				for i, b := range x.Bindings {
					if b == v && i < len(fn.FreeVars) {
						f.mark(fn.FreeVars[i], ctx, true)
						f.mark(x, ctx, false)
					}
				}
			}
			if x.Fn == v {
				f.mark(x, ctx, false)
			}
		case *ssa.Return:
			f.returned(x.Parent(), ctx)
		case ssa.CallInstruction:
			f.call(x, v, ctx)
		}
	}
}

func (f *flow) call(call ssa.CallInstruction, v ssa.Value, ctx int) {
	c := call.Common()
	result, _ := call.(*ssa.Call)
	var value ssa.Value
	if result != nil {
		value = result
	}
	if _, global := v.(*ssa.Global); global {
		ctx = 0
	}
	callee := c.StaticCallee()
	if c.Value == v && !c.IsInvoke() {
		if callee == nil {
			f.mark(value, ctx, false)
		}
		return
	}
	if callee != nil && len(callee.Blocks) > 0 {
		for i, a := range c.Args {
			if a == v && i < len(callee.Params) {
				f.mark(callee.Params[i], f.push(ctx, call), true)
			}
		}
		return
	}
	f.mark(value, ctx, false)
}

func (f *flow) returned(fn *ssa.Function, ctx int) {
	key := fact{fn, ctx}
	if f.returns[key] {
		return
	}
	f.returns[key] = true
	if fn.Parent() != nil {
		for _, ins := range f.s.uses[fn] {
			switch x := ins.(type) {
			case *ssa.MakeClosure:
				if x.Fn == fn {
					f.mark(x, ctx, true)
				}
			case ssa.CallInstruction:
				if x.Common().Value != fn {
					f.mark(fn, ctx, true)
				}
			}
		}
		return
	}
	if sites := f.contexts[ctx]; len(sites) > 0 {
		site := sites[len(sites)-1]
		outer := f.context(sites[:len(sites)-1])
		if call, ok := site.(*ssa.Call); ok {
			f.mark(call, outer, true)
		}
		return
	}
	for _, site := range f.s.staticSites(fn) {
		if call, ok := site.(*ssa.Call); ok {
			f.mark(call, 0, true)
		}
	}
	for _, ins := range f.s.uses[fn] {
		switch x := ins.(type) {
		case *ssa.MakeClosure:
			if x.Fn == fn {
				f.mark(x, 0, true)
			}
		case ssa.CallInstruction:
			if x.Common().Value != fn {
				f.mark(fn, 0, true)
			}
		}
	}
}

func (s *sqlStores) migrationRows() []row {
	var rows []row
	for _, set := range s.sets {
		if set.store == "" {
			continue
		}
		if s.owners[set.store] == nil {
			s.owners[set.store] = map[string]string{}
		}
		texts := map[string]string{}
		newest := ""
		for _, file := range set.files {
			text, err := os.ReadFile(set.abs[file])
			if err != nil {
				continue
			}
			texts[file] = string(text)
			if sqlBaselineText(string(text)) && (newest == "" || sqlMigrationVersion(file) > sqlMigrationVersion(newest)) {
				newest = file
			}
		}
		for _, file := range set.files {
			query, ok := texts[file]
			if !ok {
				continue
			}
			note := ""
			if sqlBaselineText(query) {
				if file != newest {
					continue
				}
				note = "a baseline (-- pgmigrate:baseline): the runner applies it only to a database whose version table is empty, in place of the files it covers"
			}
			tree, err := pgquery.Parse(query)
			if err != nil {
				rows = append(rows, s.migrationRow(set, file, note, query, 0, len(query), nil,
					"PostgreSQL could not parse the migration file: "+err.Error()))
				continue
			}
			for _, raw := range tree.Stmts {
				if raw.Stmt == nil {
					continue
				}
				s.sqlNoteSequences(set.store, file, query, raw)
				uses, _ := rawStatementUses(raw)
				var kept []tableUse
				for _, u := range distinctUses(uses) {
					if u.role == "create" || u.role == "delete" {
						kept = append(kept, u)
					}
				}
				if len(kept) == 0 {
					continue
				}
				end := len(query)
				if raw.StmtLen > 0 {
					end = int(raw.StmtLocation + raw.StmtLen)
				}
				rows = append(rows, s.migrationRow(set, file, note, query, int(raw.StmtLocation), end, kept, ""))
				for _, u := range kept {
					if u.role == "create" {
						s.owners[set.store][u.name] = file
					}
				}
			}
		}
	}
	return rows
}

func sqlBaselineText(text string) bool {
	line, _, _ := strings.Cut(text, "\n")
	return strings.TrimSuffix(line, "\r") == "-- pgmigrate:baseline"
}

func sqlMigrationVersion(file string) int64 {
	digits, _, _ := strings.Cut(path.Base(file), "_")
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return -1
	}
	return v
}

func (s *sqlStores) migrationRow(set *migrationSet, file, note, query string, start, stop int, uses []tableUse, open string) row {
	start = skipSQLSpace(query, start)
	stop = min(max(stop, start), len(query))
	statement := strings.TrimSpace(query[start:stop])
	line := 1 + strings.Count(query[:start], "\n")
	col := start - strings.LastIndex(query[:start], "\n")
	var from []end
	var names []string
	for _, fn := range set.appliers {
		e := end{File: file, Line: line, Col: col, Symbol: fn.String(), Expr: statement}
		s.w.endFunctions[e] = functionKey(fn)
		from = append(from, e)
		names = append(names, sqlShortName(fn))
	}
	embedded := set.global.Pkg.Pkg.Name() + "." + set.global.Name()
	applied := joinNonEmpty("; ", note, fmt.Sprintf("applied from the embedded set %s by %s (each runs the files of the set its selection picks, which the code decides at run time)", embedded, strings.Join(names, ", ")))
	appliedOpen := ""
	if len(from) == 0 {
		from = []end{{File: file, Line: line, Col: col, Symbol: set.symbol, Expr: statement}}
		applied = joinNonEmpty("; ", note, fmt.Sprintf("the embedded set %s", embedded))
		appliedOpen = "no function that passes the set on to the database calls that run it was found"
	}
	r := row{
		Kind: "sql", Name: statement,
		From: from,
		To:   openEnd{"the PostgreSQL server that runs the migration is outside the analyzed Go modules"},
		Join: join{"migration", fmt.Sprintf("embedded by %s (//go:embed %s at %s); %s", set.symbol, strings.Join(set.patterns, " "), set.directive, cmp.Or(set.how, "no handle type found"))},
	}
	tables, catalogs := sqlSplitCatalogs(uses)
	for _, u := range tables {
		v := via{Medium: "postgres", Store: set.store, Name: u.name, Role: u.role, Group: file, How: u.how + "; " + applied + "; " + set.howOrOpen(), Open: appliedOpen}
		if set.store == "" {
			v.Open = joinNonEmpty("; ", appliedOpen, "store: the migration set reaches a database call, but no call takes it with a handle type its package declares")
		}
		r.Via = append(r.Via, v)
	}
	if open != "" {
		r.Via = append(r.Via, via{Medium: "postgres", Store: set.store, Role: "create", Group: file, How: applied + "; " + set.howOrOpen(), Open: open})
	} else if len(tables) == 0 && len(catalogs) > 0 {
		r.Via = append(r.Via, via{Medium: "postgres", Store: set.store, Role: "call", Group: file,
			How:  joinNonEmpty("; ", sqlCatalogNote(catalogs), applied, set.howOrOpen()),
			Open: "the statement names no store's table: it reads only relations the PostgreSQL server keeps, a quiet read of the server that draws no table line"})
	}
	return r
}

func sqlShortName(fn *ssa.Function) string {
	name := fn.String()
	if fn.Pkg != nil {
		name = strings.ReplaceAll(name, fn.Pkg.Pkg.Path()+".", fn.Pkg.Pkg.Name()+".")
	}
	return name
}

func (set *migrationSet) howOrOpen() string {
	if set.how != "" {
		return set.how
	}
	return fmt.Sprintf("the migrations embedded by %s reach a database call", set.global.Name())
}

func skipSQLSpace(q string, i int) int {
	for i < len(q) {
		switch {
		case q[i] == ' ' || q[i] == '\t' || q[i] == '\n' || q[i] == '\r' || q[i] == ';':
			i++
		case strings.HasPrefix(q[i:], "--"):
			if j := strings.IndexByte(q[i:], '\n'); j >= 0 {
				i += j + 1
			} else {
				return len(q)
			}
		case strings.HasPrefix(q[i:], "/*"):
			if j := strings.Index(q[i:], "*/"); j >= 0 {
				i += j + 2
			} else {
				return len(q)
			}
		default:
			return i
		}
	}
	return i
}
