package main

import (
	"cmp"
	"fmt"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type statementVia struct {
	uses          []tableUse
	kinds         []string
	how           string
	open          string
	endOpen       string
	runtimeTables int
	param         *ssa.Parameter
	fields        []int
	templated     bool
}

func (s *sqlStores) runtimeStatement(call ssa.CallInstruction, v ssa.Value) statementVia {
	if got, ok := s.statements[call]; ok {
		return got
	}
	got := s.resolveRuntimeStatement(call, v)
	s.statements[call] = got
	return got
}

func (s *sqlStores) resolveRuntimeStatement(call ssa.CallInstruction, v ssa.Value) statementVia {
	for _, set := range s.sets {
		if set.sinks[call] {
			return statementVia{open: fmt.Sprintf("the statement is the text of each file embedded by %s (%d files, //go:embed %s at %s); the migration rows give their tables",
				set.symbol, len(set.files), strings.Join(set.patterns, " "), set.directive)}
		}
	}
	if daemonStatement(v.Type()) {
		if inner, ok := daemonStatementText(v); ok {
			v = inner
		}
	}
	if param, ok := peel(v).(*ssa.Parameter); ok {
		return s.wrapperStatement(call, param, nil)
	}
	if param, fields, ok := sqlParamField(v); ok && s.sqlFieldResolvable(param, fields, sqlPassDepth-1) {
		return s.wrapperStatement(call, param, fields)
	}
	return s.statementFrom(binding{value: v}, "")
}

func (s *sqlStores) statementFrom(b binding, prefix string) statementVia {
	ev := s.w.evaluator()
	ev.formatStrings = true
	budget := templateBudget
	e := templater{ev, s, &budget}
	return s.sqlStatementOf(e.templates(b, 24), prefix)
}

func (s *sqlStores) sqlStatementOf(alternatives [][]sqlPiece, prefix string) statementVia {
	var out statementVia
	var holes []string
	parsed := 0
	seen := map[[2]string]bool{}
	for _, pieces := range alternatives {
		constant := true
		for _, p := range pieces {
			if p.hole {
				constant = false
			}
		}
		var uses []tableUse
		var runtimeTables int
		var err error
		var pieceHoles []string
		if constant {
			var text strings.Builder
			for _, p := range pieces {
				text.WriteString(p.text)
			}
			var su statementUses
			su, err = sqlUses(text.String())
			uses = su.uses
		} else {
			uses, runtimeTables, pieceHoles, err = templateUses(pieces)
		}
		holes = append(holes, pieceHoles...)
		if err != nil {
			continue
		}
		parsed++
		out.runtimeTables += runtimeTables
		for _, u := range uses {
			if key := [2]string{u.role, u.name}; !seen[key] {
				seen[key] = true
				out.uses = append(out.uses, u)
			}
		}
	}
	holes = slices.Compact(slices.Sorted(slices.Values(holes)))
	if parsed == 0 {
		if len(holes) == 0 {
			holes = []string{"no template PostgreSQL could parse"}
		}
		out.open = joinNonEmpty("; ", prefix, "statement depends on values SSA could not resolve: "+strings.Join(holes, "; "))
		return out
	}
	out.templated = len(alternatives) > 1 || len(holes) > 0
	var how []string
	if prefix != "" {
		how = append(how, prefix)
	}
	if len(alternatives) > 1 {
		how = append(how, fmt.Sprintf("the statement is one of %d texts (%d parsed), and the tables are those of all of them", len(alternatives), parsed))
	}
	if len(holes) > 0 {
		how = append(how, fmt.Sprintf("statement template with runtime pieces (%s), parsed with each piece as a parameter, an identifier or nothing; a runtime piece may add tables the template does not show", strings.Join(holes, "; ")))
	}
	out.how = strings.Join(how, "; ")
	if len(out.uses) == 0 && out.runtimeTables > 0 {
		out.open = "a table name is a runtime value: " + strings.Join(holes, "; ")
	} else if len(out.uses) == 0 {
		out.open = "the statement template names no table"
	}
	return out
}

func (s *sqlStores) wrapperStatement(call ssa.CallInstruction, p *ssa.Parameter, fields []int) statementVia {
	out, _ := s.wrapperStatementAt(call, p, fields, nil)
	out.param, out.fields = p, fields
	return out
}

func sqlStatementName(p *ssa.Parameter, fields []int) string {
	if len(fields) == 0 {
		return fmt.Sprintf("parameter %s of %s", p.Name(), p.Parent().String())
	}
	return fmt.Sprintf("field %s of parameter %s of %s", sqlFieldPath(p.Type(), fields), p.Name(), p.Parent().String())
}

func (s *sqlStores) sqlPassedStatement(arg ssa.Value, p *ssa.Parameter, fields []int) (statementVia, string) {
	if len(fields) == 0 {
		return s.statementFrom(binding{value: arg}, ""), ""
	}
	return s.sqlFieldStatement(binding{value: arg}, fields, sqlIsPointer(p.Type()), sqlStatementName(p, fields))
}

func (s *sqlStores) wrapperStatementAt(call ssa.CallInstruction, p *ssa.Parameter, fields []int, keep map[ssa.CallInstruction]bool) (statementVia, bool) {
	fn := p.Parent()
	what := sqlStatementName(p, fields)
	if obj, ok := fn.Object().(*types.Func); ok && queryArgument(obj) >= 0 {
		return statementVia{open: fmt.Sprintf("the statement is %s, and each call of %s is a row of its own", what, obj.Name())}, true
	}
	index := slices.Index(fn.Params, p)
	type site struct {
		args []ssa.Value
		skip int
	}
	var sites []site
	for _, c := range s.staticSites(fn) {
		if keep == nil || keep[c] {
			sites = append(sites, site{c.Common().Args, 0})
		}
	}
	for _, d := range s.dynamicSites(fn) {
		if keep == nil || keep[d.call] {
			sites = append(sites, site{d.call.Common().Args, d.skip})
		}
	}
	if len(sites) == 0 {
		if keep != nil {
			return statementVia{}, false
		}
		return statementVia{open: fmt.Sprintf("the statement is %s, which has no caller in the analyzed code", what)}, true
	}
	if len(sites) > sqlCallerLimit {
		return statementVia{open: fmt.Sprintf("the statement is %s, which has %d callers", what, len(sites))}, true
	}
	var out statementVia
	resolved := 0
	var opens []string
	for _, c := range sites {
		at := index - c.skip
		if at < 0 || at >= len(c.args) {
			continue
		}
		one, _ := s.sqlPassedStatement(c.args[at], p, fields)
		if one.open != "" && len(one.uses) == 0 {
			opens = append(opens, one.open)
			continue
		}
		resolved++
		out.runtimeTables += one.runtimeTables
		out.templated = out.templated || one.templated
		out.uses = sqlAddUses(out.uses, one.uses)
	}
	out.how = fmt.Sprintf("the statement is %s; the tables are those its callers pass (%d of %d callers resolved)", what, resolved, len(sites))
	if keep != nil {
		out.how = fmt.Sprintf("the statement is %s; the tables are those passed by its callers that hand it this row's store (%d of %d resolved)", what, resolved, len(sites))
	}
	if resolved == 0 {
		opens = slices.Compact(slices.Sorted(slices.Values(opens)))
		out.open = fmt.Sprintf("the statement is %s, and no caller passes a statement SSA resolves: %s", what, strings.Join(opens, " | "))
	}
	return out, true
}

func (s *sqlStores) storeRows(r row, call ssa.CallInstruction, statement statementVia, o origins) []row {
	if len(o.found) < 2 {
		r.Via = s.viasOf(o, statement)
		return []row{r}
	}
	var out []row
	for _, store := range slices.Sorted(maps.Keys(o.found)) {
		one := origins{found: map[string]string{store: o.found[store]}}
		kept := statement
		if keep, ok := o.first[store]; ok && statement.param != nil {
			if got, hit := s.wrapperStatementAt(call, statement.param, statement.fields, keep); hit {
				got.param, got.fields, got.endOpen = statement.param, statement.fields, statement.endOpen
				kept = got
			}
		}
		kept = s.sqlOwnTables(store, kept)
		split := r
		split.From = slices.Clone(r.From)
		if names := sqlEntryNames(o.entry, store); names != nil {
			for i := range split.From {
				split.From[i].StoreFrom = &names
			}
		}
		split.Via = s.viasOf(one, kept)
		out = append(out, split)
	}
	return out
}

const sqlCallerLimit = 64

const sqlPassDepth = 4

func (s *sqlStores) callerRows(r row, call ssa.CallInstruction, statement statementVia, o origins) ([]row, bool) {
	p := statement.param
	if p == nil {
		return nil, false
	}
	runs := fmt.Sprintf("and %s runs it at %s (%s)", p.Parent().Name(), s.w.pos(call.Pos()), calleeName(call.Common()))
	return s.passedRows(r, call, statement, o, runs, 0)
}

func (s *sqlStores) passedRows(r row, call ssa.CallInstruction, statement statementVia, o origins, tail string, depth int) ([]row, bool) {
	p := statement.param
	fn := p.Parent()
	if obj, ok := fn.Object().(*types.Func); ok && queryArgument(obj) >= 0 {
		return nil, false
	}
	index := slices.Index(fn.Params, p)
	type site struct {
		call ssa.CallInstruction
		skip int
	}
	var sites []site
	for _, c := range s.staticSites(fn) {
		sites = append(sites, site{c, 0})
	}
	for _, d := range s.dynamicSites(fn) {
		sites = append(sites, site{d.call, d.skip})
	}
	if len(sites) == 0 || len(sites) > sqlCallerLimit {
		return nil, false
	}
	runs := fmt.Sprintf("the call passes the statement to %s as its parameter %s, %s", fn.String(), p.Name(), tail)
	if len(statement.fields) > 0 {
		runs = fmt.Sprintf("the call passes %s the struct whose field %s is the statement, as its parameter %s, %s", fn.String(), sqlFieldPath(p.Type(), statement.fields), p.Name(), tail)
	}
	var out []row
	unsited := map[ssa.CallInstruction]bool{}
	for _, c := range sites {
		args := c.call.Common().Args
		at := index - c.skip
		if at < 0 || at >= len(args) {
			continue
		}
		passed, ok := s.w.callSite(c.call)
		if !ok {
			unsited[c.call] = true
			continue
		}
		cr := r
		cr.From = []end{passed}
		cr.Name, cr.Call = "(runtime statement)", fn.Name()
		at0 := o
		if depth == 0 {
			at0 = sqlOriginsAt(o, c.call)
		}
		if q, qFields, ok := sqlPassedOn(args[at]); ok && depth+1 < sqlPassDepth && q.Parent() != fn &&
			(len(qFields) == 0 || len(statement.fields) == 0 || !sqlIsPointer(p.Type())) &&
			(len(qFields) == 0 || s.sqlFieldResolvable(q, append(slices.Clone(qFields), statement.fields...), sqlPassDepth-depth-2)) {
			on := statementVia{param: q, fields: append(slices.Clone(qFields), statement.fields...), endOpen: statement.endOpen}
			next := fmt.Sprintf("and %s passes it on at %s: %s", q.Parent().Name(), s.w.pos(c.call.Pos()), runs)
			if made, ok := s.passedRows(cr, c.call, on, at0, next, depth+1); ok {
				out = append(out, made...)
				continue
			}
		}
		one, text := s.sqlPassedStatement(args[at], p, statement.fields)
		one.how = joinNonEmpty("; ", one.how, runs)
		one.endOpen = statement.endOpen
		if len(statement.fields) == 0 {
			text, _ = s.w.statementText(args[at])
		}
		if strings.TrimSpace(text) != "" {
			cr.Name, cr.Call = text, ""
		}
		out = append(out, s.storeRows(cr, call, one, at0)...)
	}
	if len(unsited) > 0 {
		if rest, ok := s.wrapperStatementAt(call, p, statement.fields, unsited); ok {
			rest.param, rest.fields, rest.endOpen = p, statement.fields, statement.endOpen
			rest.how = joinNonEmpty("; ", rest.how, "these callers' calls have no source position, so the end is the call that runs the statement")
			out = append(out, s.storeRows(r, call, rest, o)...)
		}
	}
	return out, len(out) > 0
}

func sqlPassedOn(v ssa.Value) (*ssa.Parameter, []int, bool) {
	if q, ok := peel(v).(*ssa.Parameter); ok {
		return q, nil, true
	}
	return sqlParamField(v)
}

func sqlOriginsAt(o origins, c ssa.CallInstruction) origins {
	if len(o.found) < 2 {
		return o
	}
	out := origins{open: o.open, found: map[string]string{}}
	for store, how := range o.found {
		first, crosses := o.first[store]
		if crosses && !first[c] {
			continue
		}
		out.found[store] = how
		if set, ok := o.entry[store]; ok {
			if out.entry == nil {
				out.entry = map[string]map[*ssa.Function]bool{}
			}
			out.entry[store] = set
		}
		if crosses {
			if out.first == nil {
				out.first = map[string]map[ssa.CallInstruction]bool{}
			}
			out.first[store] = first
		}
	}
	if len(out.found) == 0 {
		return o
	}
	return out
}

func sqlEntryNames(entry map[string]map[*ssa.Function]bool, store string) []string {
	set := sqlEntrySet(entry, store)
	if set[nil] {
		return nil
	}
	names := make([]string, 0, len(set))
	for fn := range set {
		names = append(names, fn.String())
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (s *sqlStores) sqlOwnTables(store string, statement statementVia) statementVia {
	owners := s.owners[store]
	if owners == nil {
		return statement
	}
	owned := func(table string) bool {
		if _, ok := owners[table]; ok {
			return true
		}
		if bare, ok := strings.CutPrefix(table, "public."); ok {
			_, ok = owners[bare]
			return ok
		}
		_, ok := owners["public."+table]
		return ok
	}
	var kept []tableUse
	var others []string
	for _, u := range statement.uses {
		if u.catalog || owned(u.name) || s.sequences[store][u.name] != nil {
			kept = append(kept, u)
		} else {
			others = append(others, u.name)
		}
	}
	if len(others) == 0 {
		return statement
	}
	statement.uses = kept
	if !slices.ContainsFunc(kept, func(u tableUse) bool { return !u.catalog }) {
		statement.open = joinNonEmpty("; ", statement.open, fmt.Sprintf("the tables the statement names (%s) are not created by this store's migrations", strings.Join(slices.Compact(slices.Sorted(slices.Values(others))), ", ")))
	}
	return statement
}

func sqlCompareVias(a, b []via) int {
	return slices.CompareFunc(a, b, func(x, y via) int {
		return cmp.Or(strings.Compare(x.Store, y.Store), strings.Compare(x.Name, y.Name), strings.Compare(x.Role, y.Role),
			strings.Compare(x.Medium, y.Medium), strings.Compare(x.How, y.How), strings.Compare(x.Open, y.Open))
	})
}

func sqlAddUses(out, more []tableUse) []tableUse {
	for _, u := range more {
		i := slices.IndexFunc(out, func(o tableUse) bool { return o.role == u.role && o.name == u.name })
		switch {
		case i < 0:
			out = append(out, u)
		case cmp.Or(cmp.Compare(len(u.how), len(out[i].how)), strings.Compare(u.how, out[i].how)) < 0:
			out[i] = u
		}
	}
	return out
}

func daemonStatementText(v ssa.Value) (ssa.Value, bool) {
	call, ok := peel(v).(*ssa.Call)
	if !ok {
		return nil, false
	}
	f, args := callTarget(call.Common())
	if packagePath(f) != daemonPGPkg || len(args) == 0 {
		return nil, false
	}
	switch f.Name() {
	case "Read", "Write", "Observe":
		return args[0], true
	}
	return nil, false
}

func (s *sqlStores) via(call ssa.CallInstruction, statement statementVia) []via {
	return s.viasOf(s.storeOf(call), statement)
}

func (s *sqlStores) viasOf(o origins, statement statementVia) []via {
	stores := slices.Sorted(maps.Keys(o.found))
	storeOpen := ""
	if len(stores) == 0 {
		stores = []string{""}
		storeOpen = "store: " + o.open
	}
	storeOpen = joinNonEmpty("; ", statement.endOpen, storeOpen)
	storeTables, catalogs := sqlSplitCatalogs(statement.uses)
	catalogHow := ""
	if len(catalogs) > 0 {
		catalogHow = sqlCatalogNote(catalogs)
	}
	var out []via
	for _, store := range stores {
		storeHow := ""
		if store != "" {
			storeHow = "store: " + o.found[store]
		}
		tables, sequences := s.sqlSplitSequences(store, storeTables)
		sequenceHow := ""
		if len(sequences) > 0 {
			sequenceHow = sqlSequenceNote(sequences)
		}
		tables, unseen := s.sqlSeenTables(store, tables, statement.templated)
		if len(unseen) > 0 {
			sequenceHow = joinNonEmpty("; ", sequenceHow, sqlUnseenNote(store, unseen, s))
		}
		for _, u := range tables {
			out = append(out, via{
				Medium: "postgres", Store: store, Name: u.name, Role: u.role, Group: s.group(store, u.name),
				How: joinNonEmpty("; ", u.how, statement.how, catalogHow, sequenceHow, storeHow), Open: storeOpen,
			})
		}
		if len(tables) == 0 {
			open := statement.open
			switch {
			case open == "" && statement.runtimeTables > 0:
				open = fmt.Sprintf("%d table names in the statement are runtime values", statement.runtimeTables)
			case open == "" && len(unseen) > 0:
				open = "the statement template names no table that the migrations or the code create: a runtime piece of the template may define each name it reads in a WITH clause"
			case open == "" && len(sequences) > 0 && len(catalogs) > 0:
				open = "the statement names no store's table: it names only sequences this store's migrations create and relations the PostgreSQL server keeps, which draw no table line"
			case open == "" && len(sequences) > 0:
				open = "the statement names no store's table: it names only sequences this store's migrations create, which draw no table line"
			case open == "" && len(catalogs) > 0:
				open = "the statement names no store's table: it reads only relations the PostgreSQL server keeps, a quiet read of the server that draws no table line"
			case open == "":
				open = fmt.Sprintf("the statement names no table (%s)", strings.Join(statement.kinds, ", "))
			}
			out = append(out, via{
				Medium: "postgres", Store: store, Role: "call",
				How:  joinNonEmpty("; ", "the call sends a statement to PostgreSQL", catalogHow, sequenceHow, statement.how, storeHow),
				Open: joinNonEmpty("; ", open, storeOpen),
			})
		} else if statement.runtimeTables > 0 {
			out = append(out, via{
				Medium: "postgres", Store: store, Role: "call",
				How:  joinNonEmpty("; ", statement.how, storeHow),
				Open: joinNonEmpty("; ", fmt.Sprintf("%d table names in the statement are runtime values", statement.runtimeTables), storeOpen),
			})
		}
	}
	return out
}

func sqlSplitCatalogs(uses []tableUse) (tables []tableUse, catalogs []string) {
	for _, u := range uses {
		if u.catalog {
			catalogs = append(catalogs, u.name+" ("+u.role+")")
		} else {
			tables = append(tables, u)
		}
	}
	slices.Sort(catalogs)
	return tables, slices.Compact(catalogs)
}

func sqlCatalogNote(catalogs []string) string {
	return fmt.Sprintf("system catalog: the statement reads %s, which the PostgreSQL server keeps (the parser puts each in schema pg_catalog or information_schema, or it is an unqualified name that resolves in pg_catalog); a read of them is a quiet read of the server, not a table line", strings.Join(catalogs, ", "))
}

func joinNonEmpty(sep string, parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}

func (s *sqlStores) group(store, table string) string {
	if owners := s.owners[store]; owners != nil {
		if file, ok := owners[table]; ok {
			return file
		}
		if bare, ok := strings.CutPrefix(table, "public."); ok {
			if file, ok := owners[bare]; ok {
				return file
			}
		} else if file, ok := owners["public."+table]; ok {
			return file
		}
	}
	if i := strings.LastIndexByte(table, '.'); i > 0 {
		return table[:i]
	}
	return store
}
