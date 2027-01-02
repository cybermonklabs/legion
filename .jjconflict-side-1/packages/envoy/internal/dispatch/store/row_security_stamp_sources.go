//go:build testhooks

package store

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// RowSecurityInsertSource describes one insert source's lock and native row order.
//
// When reads only the inserted row, aliased t. On joins that row to the source, aliased p.
//
// KeyColumns are native source ordering columns, including any immutable prefix before the primary key.
type RowSecurityInsertSource struct {
	Table      string
	When, On   string
	KeyColumns []string
	LockOrder  int
}

// RowSecurityInsertSources returns setup metadata for insert prelocks, in the stamp's source order.
// Compose the registry and call it before serving writes; the result owns its ordering-column slices.
func RowSecurityInsertSources(classes RowSecurityList, table string) ([]RowSecurityInsertSource, error) {
	sources, err := classes.stampSourcePlan(table)
	if err != nil {
		return nil, err
	}
	var result []RowSecurityInsertSource
	for _, source := range sources {
		lock := classes.sourceLock(source, classes.stampGuardsParent(table))
		if !lock.orders {
			continue
		}
		order, err := classes.rowOrder(source.Table)
		if err != nil {
			return nil, err
		}
		rank := classes[source.Table].LockOrder
		if rank == 0 {
			return nil, fmt.Errorf("row security: insert source %s has no LockOrder", source.Table)
		}
		for _, held := range result {
			if held.Table != source.Table && held.LockOrder == rank {
				return nil, fmt.Errorf("row security: insert sources %s and %s share LockOrder %d", held.Table, source.Table, rank)
			}
		}
		result = append(result, RowSecurityInsertSource{Table: source.Table, When: source.When, On: source.Join, KeyColumns: slices.Clone(order), LockOrder: rank})
	}
	return result, nil
}

func (l RowSecurityList) stampSourcePlan(name string) ([]stampSource, error) {
	if _, found := l[name]; !found {
		return nil, fmt.Errorf("row security: unknown table %q", name)
	}
	sources := l.stampSources(name)
	for index := range sources {
		source := &sources[index]
		if _, found := l[source.Table]; !found {
			return nil, fmt.Errorf("row security: %s reads unknown source %s", name, source.Table)
		}
		when, join, err := splitStampSource(source.On)
		if err != nil {
			return nil, fmt.Errorf("row security: %s source %s: %w", name, source.Table, err)
		}
		source.When, source.Join = when, join
	}
	slices.SortStableFunc(sources, func(a, b stampSource) int {
		return cmp.Compare(l[a.Table].LockOrder, l[b.Table].LockOrder)
	})
	return sources, nil
}

var stampSourceToken = regexp.MustCompile(`'(?:[^']|'')*'|[a-zA-Z_][a-zA-Z_0-9]*|[().]`)

func splitStampSource(on string) (string, string, error) {
	if _, err := columnsRead(on, "t", "p"); err != nil {
		return "", "", err
	}
	plainSQL := sqlString.ReplaceAllString(on, "")
	if strings.ContainsAny(plainSQL, "';") {
		return "", "", fmt.Errorf("unsupported source condition %q", on)
	}
	var parts []string
	start, depth, cases := 0, 0, 0
	between, disjunction := false, false
	spans := stampSourceToken.FindAllStringIndex(on, -1)
	for index, span := range spans {
		word := strings.ToLower(on[span[0]:span[1]])
		if strings.HasPrefix(word, "'") || index > 0 && on[spans[index-1][0]:spans[index-1][1]] == "." {
			continue
		}
		switch word {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return "", "", fmt.Errorf("unbalanced source condition %q", on)
			}
		case "case":
			cases++
		case "end":
			cases--
			if cases < 0 {
				return "", "", fmt.Errorf("unbalanced source CASE %q", on)
			}
		}
		if depth != 0 || cases != 0 {
			continue
		}
		switch word {
		case "between":
			between = true
		case "or":
			disjunction = true
		case "and":
			if between {
				between = false
				continue
			}
			parts = append(parts, strings.TrimSpace(on[start:span[0]]))
			start = span[1]
		}
	}
	if depth != 0 || cases != 0 {
		return "", "", fmt.Errorf("unbalanced source condition %q", on)
	}
	parts = append(parts, strings.TrimSpace(on[start:]))
	if disjunction {
		parts = []string{on}
	}
	var child, join []string
	for _, part := range parts {
		plain := sqlString.ReplaceAllString(part, "''")
		rowOnly := true
		for _, token := range stampSourceToken.FindAllString(plain, -1) {
			if strings.EqualFold(token, "select") || strings.EqualFold(token, "exists") {
				rowOnly = false
			}
		}
		for _, column := range rowColumn.FindAllStringSubmatch(plain, -1) {
			if column[2] == "p" {
				rowOnly = false
			} else if column[2] != "t" {
				rowOnly = false
			}
		}
		expression := "(" + part + ")"
		if rowOnly {
			child = append(child, expression)
		} else {
			join = append(join, expression)
		}
	}
	return cmp.Or(strings.Join(child, " and "), "true"), cmp.Or(strings.Join(join, " and "), "true"), nil
}

func (l RowSecurityList) stampGuardsParent(name string) bool {
	switch name {
	case "question_document_revisions", "question_version_revisions", "question_owner_revisions":
		return l[name].Owner != ""
	case "issue_sessions", "search_coverage_issues":
		return l[name].ParentGuard
	default:
		return requiresParent(name)
	}
}

type stampSessionSource struct {
	Source         stampSource
	Named, Session string
}

func (l RowSecurityList) stampSessionPlan(name string) ([]stampSessionSource, error) {
	sources, err := l.stampSourcePlan(name)
	if err != nil {
		return nil, err
	}
	var sessions []stampSessionSource
	for _, source := range sources {
		if !source.live || source.Table != "agent_sessions" && source.Table != "graph_nodes" {
			continue
		}
		named, session, err := namedSession(source.RowSecurityParent)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, stampSessionSource{Source: source, Named: named, Session: session})
	}
	return sessions, nil
}

var markerVariables = map[string]string{NobodyTarget: "marked_nobody", EveryProjectTarget: "marked_every_project"}

type stampFactKind uint8

const (
	stampHome stampFactKind = iota
	stampProjects
	stampPeople
	stampParties
	stampExists
)

type stampFact struct {
	kind                  stampFactKind
	expression, predicate string
	owner, parties        string
	id                    int
}

type cachedStampSource struct {
	stampSource
	facts   []stampFact
	present string
}

type stampScalar struct{ expression, variable string }

type stampSourceCache struct {
	classes  RowSecurityList
	name     string
	sources  []cachedStampSource
	scalars  []stampScalar
	nextFact int
	err      error
}

var namedValue = regexp.MustCompile(`^\(p\.\w+(?:::\w+)? = (t\.\w+(?:::\w+)?|\(?t\.\w+(?: -> '\w+')* ->> '\w+'\)?|(?:coalesce|nullif)\([^()]*\))\)$`)

func namesSource(when, join string) string {
	for _, term := range conjuncts(join) {
		if named := namedValue.FindStringSubmatch(term); named != nil {
			when += " and (" + named[1] + ") is not null"
		}
	}
	return strings.TrimPrefix(when, "true and ")
}

func newStampSourceCache(classes RowSecurityList, name string) (*stampSourceCache, error) {
	plan, err := classes.stampSourcePlan(name)
	if err != nil {
		return nil, err
	}
	cache := &stampSourceCache{classes: classes, name: name}
	for _, source := range plan {
		source.When = namesSource(source.When, source.Join)
		cache.sources = append(cache.sources, cachedStampSource{stampSource: source, present: fmt.Sprintf("source_%d_present", len(cache.sources))})
	}
	return cache, nil
}

func (c *stampSourceCache) source(edge RowSecurityParent) *cachedStampSource {
	for index := range c.sources {
		source := &c.sources[index]
		if source.Table == edge.Table && source.On == edge.On {
			return source
		}
	}
	c.err = fmt.Errorf("row security: %s has an unplanned source %s on %q", c.name, edge.Table, edge.On)
	return nil
}

func (c *stampSourceCache) fact(source *cachedStampSource, wanted stampFact) stampFact {
	if source == nil {
		return wanted
	}
	for _, held := range source.facts {
		if held.kind == wanted.kind && held.expression == wanted.expression && held.predicate == wanted.predicate && held.owner == wanted.owner && held.parties == wanted.parties {
			return held
		}
	}
	wanted.id = c.nextFact
	c.nextFact++
	source.facts = append(source.facts, wanted)
	return wanted
}

func stampFactName(fact stampFact, field string) string {
	return fmt.Sprintf("source_fact_%d_%s", fact.id, field)
}

func (c *stampSourceCache) home(edge RowSecurityParent, project, owner, parties, predicate string) (string, string, string, string) {
	fact := c.fact(c.source(edge), stampFact{kind: stampHome, expression: project, owner: owner, parties: parties})
	rows := "where " + stampFactName(fact, "present")
	if predicate != "" {
		rows += " and (" + predicate + ")"
	}
	return stampFactName(fact, "project"), stampFactName(fact, "owner"), stampFactName(fact, "parties"), rows
}

func (c *stampSourceCache) values(edge RowSecurityParent, expression, predicate string, kind stampFactKind) string {
	fact := c.fact(c.source(edge), stampFact{kind: kind, expression: expression, predicate: predicate})
	return "select unnest(" + stampFactName(fact, "values") + ")"
}

func (c *stampSourceCache) projects(edge RowSecurityParent, project string) string {
	return c.values(edge, project, "", stampProjects) + " as project"
}

func (c *stampSourceCache) parties(edge RowSecurityParent, parties, predicate string) string {
	fact := c.fact(c.source(edge), stampFact{kind: stampParties, expression: parties, predicate: predicate})
	return "select " + stampFactName(fact, "parties") + " as parties where " + stampFactName(fact, "required")
}

func (c *stampSourceCache) answeredPeople(answered RowSecurityParent) string {
	return c.values(answered, "unnest(p.parties)", "p.project_key is null", stampPeople) + " as person"
}

func (c *stampSourceCache) present(edge RowSecurityParent) string {
	if source := c.source(edge); source != nil {
		return source.present
	}
	return "false"
}

func (c *stampSourceCache) exists(edge RowSecurityParent, predicate string) string {
	fact := c.fact(c.source(edge), stampFact{kind: stampExists, predicate: predicate})
	return stampFactName(fact, "exists")
}

func (c *stampSourceCache) ruled(edge RowSecurityParent, predicate string) string {
	return c.exists(edge, predicate)
}

func (c *stampSourceCache) unready(edge RowSecurityParent, unfilled string) string {
	return c.exists(edge, unfilled)
}

func (c *stampSourceCache) ownerValue(owner string) string {
	if !strings.Contains(strings.ToLower(owner), "select ") {
		return owner
	}
	expression := "(" + owner + ")::text"
	for _, scalar := range c.scalars {
		if scalar.expression == expression {
			return scalar.variable
		}
	}
	variable := fmt.Sprintf("source_scalar_%d", len(c.scalars))
	c.scalars = append(c.scalars, stampScalar{expression: expression, variable: variable})
	return variable
}

func (c *stampSourceCache) condition(sql string) string { return c.ownerValue(sql) + "::boolean" }

func (c *stampSourceCache) marker(_ RowSecurityTable, marker string) string {
	return markerVariables[marker]
}

func (c *stampSourceCache) writerKeys(RowSecurityList, string) string {
	return "(select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin)"
}

func (c *stampSourceCache) declarations() string {
	var sql strings.Builder
	sql.WriteString("source_scan boolean;\n")
	for _, marker := range c.classes[c.name].ownMarkers() {
		fmt.Fprintf(&sql, "%s boolean := false;\n", markerVariables[marker])
	}
	for _, source := range c.sources {
		fmt.Fprintf(&sql, "%s boolean := false;\n", source.present)
		for _, fact := range source.facts {
			switch fact.kind {
			case stampHome:
				fmt.Fprintf(&sql, "%s boolean := false; %s text; %s text; %s text[];\n", stampFactName(fact, "present"), stampFactName(fact, "project"), stampFactName(fact, "owner"), stampFactName(fact, "parties"))
			case stampParties:
				fmt.Fprintf(&sql, "%s boolean := false; %s text[] := '{}'::text[];\n", stampFactName(fact, "required"), stampFactName(fact, "parties"))
			case stampExists:
				fmt.Fprintf(&sql, "%s boolean := false;\n", stampFactName(fact, "exists"))
			default:
				fmt.Fprintf(&sql, "%s text[] := '{}'::text[];\n", stampFactName(fact, "values"))
			}
		}
	}
	for _, scalar := range c.scalars {
		fmt.Fprintf(&sql, "%s text;\n", scalar.variable)
	}
	return sql.String()
}

func (c *stampSourceCache) scalarSQL() string {
	var sql strings.Builder
	for _, scalar := range c.scalars {
		fmt.Fprintf(&sql, "%s := %s;\n", scalar.variable, scalar.expression)
	}
	return sql.String()
}

func (c *stampSourceCache) sourceQuery(source cachedStampSource, order []string) (columns, ordering, expressions, variables string, err error) {
	var reads, facts, names, joins []string
	names = append(names, source.present)
	for _, fact := range source.facts {
		reads = append(reads, fact.expression, fact.predicate, fact.owner, fact.parties)
		rows := "from source_rows p"
		if fact.predicate != "" {
			rows += " where " + fact.predicate
		}
		switch fact.kind {
		case stampHome:
			alias := fmt.Sprintf("source_home_%d", fact.id)
			joins = append(joins, "left join lateral (select true as present, ("+fact.expression+")::text as project, ("+fact.owner+")::text as owner, ("+fact.parties+")::text[] as parties "+rows+" order by project limit 1) "+alias+" on true")
			facts = append(facts, "coalesce("+alias+".present, false)", alias+".project", alias+".owner", alias+".parties")
			names = append(names, stampFactName(fact, "present"), stampFactName(fact, "project"), stampFactName(fact, "owner"), stampFactName(fact, "parties"))
		case stampParties:
			parties := "select " + fact.expression + " as parties " + rows
			facts = append(facts, "exists (select from ("+parties+") required)", ownerIntersection(parties))
			names = append(names, stampFactName(fact, "required"), stampFactName(fact, "parties"))
		case stampExists:
			facts = append(facts, "exists (select "+rows+")")
			names = append(names, stampFactName(fact, "exists"))
		default:
			facts = append(facts, "array(select ("+fact.expression+")::text "+rows+")")
			names = append(names, stampFactName(fact, "values"))
		}
	}
	if len(facts) == 0 {
		facts = append(facts, "true")
		names = append(names, "source_scan")
	}
	read, err := columnsRead(strings.Join(reads, " "), "p")
	if err != nil {
		return "", "", "", "", err
	}
	selected := make([]string, len(read))
	for index, column := range read {
		selected[index] = "p." + column
	}
	columns = strings.Join(selected, ", ")
	if columns == "" {
		columns = "1 as source_row"
	}
	ordered := make([]string, len(order))
	for index, column := range order {
		ordered[index] = "p." + column
	}
	ordering = strings.Join(ordered, ", ")
	expressions = strings.Join(facts, ", ")
	if len(joins) != 0 {
		variables = " from (values (0)) one " + strings.Join(joins, " ")
	}
	return columns, ordering, expressions, strings.Join(names, ", ") + variables, nil
}

var artifactByEither = regexp.MustCompile(`^\(\(p\.ref_key = t\.(\w+) or p\.id::text = t\.(\w+)\)\)$`)

func artifactNamedBy(join string) string {
	columns := artifactByEither.FindStringSubmatch(join)
	if columns == nil || columns[1] != columns[2] {
		return ""
	}
	return columns[1]
}

func (l RowSecurityList) eachSearch(name, join string, write func(join string) string) string {
	column := artifactNamedBy(join)
	if column == "" || l[name].OneArtifactSearch {
		return write(join)
	}
	value := "t." + column
	return "  if strpos(" + value + ", '/') > 0 then\n" + write("(p.ref_key = "+value+")") + "  else\n" + write("(p.id::text = "+value+")") + "  end if;\n"
}

func stampSourceUnlockedSQL(columns, table, join, ordering, expressions, variables string) string {
	order := ""
	if ordering != "" {
		order = " order by " + ordering
	}
	return "with source_rows as materialized (select " + columns + " from public." + table + " p where " + join + order + ") select (select count(*) <> 0 from source_rows), " + expressions + " into " + variables + ";"
}

var stampSourceByID = regexp.MustCompile(`^\(p\.id = t\.\w+\)$`)

func (s cachedStampSource) pinsPrimaryKey(parent RowSecurityTable) bool {
	order := parent.KeyOrder
	return (len(order) == 1 || len(order) == 2 && parent.KeyOrderReason != "") &&
		order[len(order)-1] == "id" && stampSourceByID.MatchString(s.Join)
}

func (c *stampSourceCache) readsByPrimaryKey(source cachedStampSource, lock sourceLock) bool {
	return lock.held() && source.pinsPrimaryKey(c.classes[source.Table])
}

func (c *stampSourceCache) projectAssignment(guardParent bool) string {
	table := c.classes[c.name]
	if table.Writer || table.TargetOnly || table.Owner != "" || len(table.Parents) != 1 || table.Parents[0].Copy ||
		!slices.Equal(c.classes.KeyColumns(c.name), []string{table.KeyColumn()}) || len(c.sources) != 1 {
		return ""
	}
	source := c.sources[0]
	lock := c.classes.sourceLock(source.stampSource, guardParent)
	if len(source.facts) != 1 || source.facts[0].kind != stampHome || !c.readsByPrimaryKey(source, lock) {
		return ""
	}
	project := stampFactName(source.facts[0], "project")
	if missing := c.classes.missingSource(table.Parents, c); missing != "" {
		project = "case when " + missing + " then '" + NobodyTarget + "' else " + project + " end"
	}
	return "new." + table.KeyColumn() + " := " + project + ";\n"
}

func (s cachedStampSource) primaryKeyReadSQL() string {
	expressions, variables := []string{"true"}, []string{s.present}
	missing := []string{s.present + " := false;"}
	add := func(fact stampFact, field, expression, absent string) {
		variable := stampFactName(fact, field)
		expressions = append(expressions, expression)
		variables = append(variables, variable)
		if absent != "" {
			missing = append(missing, variable+" := "+absent+";")
		}
	}
	const empty = "'{}'::text[]"
	for _, fact := range s.facts {
		present, where := "true", ""
		if fact.predicate != "" {
			present = "coalesce((" + fact.predicate + "), false)"
			where = " where " + fact.predicate
		}
		switch fact.kind {
		case stampHome:
			add(fact, "present", "true", "false")
			add(fact, "project", "("+fact.expression+")::text", "")
			add(fact, "owner", "("+fact.owner+")::text", "")
			add(fact, "parties", "("+fact.parties+")::text[]", "")
		case stampParties:
			add(fact, "required", present, "false")
			add(fact, "parties", ownerIntersection("select "+fact.expression+" as parties"+where), empty)
		case stampExists:
			add(fact, "exists", present, "false")
		default:
			add(fact, "values", "array(select ("+fact.expression+")::text"+where+")", empty)
		}
	}
	return fmt.Sprintf("  select %s into %s from public.%s p where %s;\n  if not found then %s end if;\n",
		strings.Join(expressions, ", "), strings.Join(variables, ", "), s.Table, s.Join, strings.Join(missing, " "))
}

func (l RowSecurityList) stampSourceReadSQL(name string, source stampSource, lock sourceLock, nativeKeyOrder, unlockedRead string) (string, error) {
	when, err := l.lockCondition(name, source, lock)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, "if %s then\n  if %s then\n%s  end if;\n%send if;\n", source.When, when, l.eachSearch(name, source.Join, func(join string) string {
		return fmt.Sprintf("    perform 1 from public.%s p where %s order by %s for key share;\n", source.Table, join, nativeKeyOrder)
	}), unlockedRead)
	return sql.String(), nil
}

func (c *stampSourceCache) sourceNeed(source cachedStampSource) string {
	if source.live || source.reversed {
		return "true"
	}
	needed := "tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled"
	table := c.classes[c.name]
	if table.HasTargets() {
		needed += " or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null"
	}
	if pending := c.classes.markedCopyPending(c.name, "new"); pending != "" {
		needed += " or (" + pending + ")"
	}
	return needed
}

func (c *stampSourceCache) readSQL(guardParent bool) (string, error) {
	if c.err != nil {
		return "", c.err
	}
	var sql strings.Builder
	for _, source := range c.sources {
		order := c.classes[source.Table].KeyOrder
		lock := c.classes.sourceLock(source.stampSource, guardParent)
		when, err := c.classes.lockCondition(c.name, source.stampSource, lock)
		if err != nil {
			return "", err
		}
		if when != "" {
			order, err = c.classes.rowOrder(source.Table)
			if err != nil {
				return "", err
			}
		}
		columns, ordering, facts, variables, err := c.sourceQuery(source, order)
		if err != nil {
			return "", fmt.Errorf("row security: %s source %s: %w", c.name, source.Table, err)
		}
		need := c.sourceNeed(source)
		if when != "" {
			need = "(" + need + ") or (" + when + ")"
		}
		fmt.Fprintf(&sql, "if %s then\n", need)
		unlocked := c.classes.eachSearch(c.name, source.Join, func(join string) string {
			return "  " + stampSourceUnlockedSQL(columns, source.Table, join, ordering, facts, variables) + "\n"
		})
		if when == "" || c.name == "search_coverage_issues" && source.Table == "issues" {
			fmt.Fprintf(&sql, "if %s then\n%send if;\n", source.When, unlocked)
		} else {
			if c.classes[c.name].primaryKeyRead && c.readsByPrimaryKey(source, lock) {
				unlocked = source.primaryKeyReadSQL()
			}
			read, err := c.classes.stampSourceReadSQL(c.name, source.stampSource, lock, ordering, unlocked)
			if err != nil {
				return "", err
			}
			sql.WriteString(read)
		}
		sql.WriteString("end if;\n")
	}
	return sql.String(), nil
}
