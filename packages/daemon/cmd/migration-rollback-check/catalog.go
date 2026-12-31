//go:build cgo

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// replayAccepted starts each line that names a trigger or foreign key the replay accepted.
const replayAccepted = "rollback replay accepted "

// replayCatalog is what the replay checks against the previous schema before it applies the
// candidate migrations, with what the previous release's shipped code writes and names, the part
// of its source that code is, and the migrations it embeds.
type replayCatalog struct {
	Indexes     []indexCheck
	Triggers    []triggerCheck
	ForeignKeys []foreignKeyCheck
	Writes      []previousWrite
	Names       []previousName
	Shipped     shippedSummary
	Migrations  []embeddedMigration
	Bounded     string `json:",omitempty"`
}

// without leaves out the writes and names of the embedded migrations in exempt.
func (catalog replayCatalog) without(exempt map[migrationFile]bool) replayCatalog {
	catalog.Writes = slices.DeleteFunc(slices.Clone(catalog.Writes), func(write previousWrite) bool { return exempt[write.Migration] })
	catalog.Names = slices.DeleteFunc(slices.Clone(catalog.Names), func(name previousName) bool { return exempt[name.Migration] })
	return catalog
}

// newTableFacts is what the previous schema and release say about a table a migration creates:
// whether the previous schema has it, the relations of its name in other schemas, the places the
// previous release's SQL names it, and that SQL's writes the check cannot read.
type newTableFacts struct {
	Exists  bool
	Shadows []string
	Named   []previousName
	Unknown []previousWrite
}

// problems are the ways the previous release can reach the new table name: through a relation of
// that name, by naming it, or by SQL that can write any table.
func (table newTableFacts) problems(name column) []string {
	var problems []string
	for _, shadow := range table.Shadows {
		problems = append(problems, fmt.Sprintf("the previous catalog's %s shares the name %s, which an unqualified older statement can reach", shadow, name.table))
	}
	for _, found := range table.Named {
		problems = append(problems, fmt.Sprintf("the previous release names %s at %s", found, found.At))
	}
	for _, write := range table.Unknown {
		problems = append(problems, fmt.Sprintf("the previous release runs %s at %s, which can write any table", write.description(), write.At))
	}
	return problems
}

// cascadeSource is a table the parent references in the previous schema, directly or through
// other tables. Cascades says whether its deletes or key updates cascade into the parent; Keys
// are its columns whose updates cascade.
type cascadeSource struct {
	Schema   string
	Table    string
	Cascades bool
	Keys     []string
	oid      int64
}

// beforeTrigger is a BEFORE UPDATE row trigger on the parent or on a cascade source. Change says
// how its function can change a referenced or cascading key, or is empty when it cannot.
type beforeTrigger struct {
	Name     string
	Table    string
	Function string
	Change   string
}

// parentFacts is what the previous schema says about the table a new foreign key references:
// the table, its referenced columns and cascade sources, what else can reach their rows
// (Blockers), and their BEFORE UPDATE triggers. New holds the facts of a parent the previous
// schema lacks, which is not the new table itself.
type parentFacts struct {
	Exists   bool
	Schema   string
	Table    string
	Columns  []string
	Sources  []cascadeSource
	Blockers []string
	Triggers []beforeTrigger
	New      newTableFacts
}

// judgeTrigger accepts a trigger only on a table the previous release cannot reach: its schema
// has no relation of the table's name, its SQL never names the table, and it runs no SQL whose
// writes the check cannot read.
func judgeTrigger(trigger triggerCheck, table newTableFacts) (string, error) {
	if table.Exists {
		return "", trigger.refusal(fmt.Sprintf("the previous release has %s, and its writes there would fire the trigger", trigger.table()))
	}
	if problems := table.problems(trigger.table()); len(problems) > 0 {
		return "", trigger.refusal(strings.Join(problems, "; "))
	}
	return fmt.Sprintf("%strigger %s on %s (%s): the previous release's schema has no relation named %s; "+
		"the previous release's SQL never names it and runs no SQL whose writes the check cannot read",
		replayAccepted, trigger.Name, trigger.table(), trigger.Migration, trigger.table().table), nil
}

// judgeForeignKey accepts a foreign key from a new table only when no write of the previous
// release reaches it: no DELETE, TRUNCATE or MERGE on the referenced table or on a table that
// cascades into it, no UPDATE of a referenced or cascading key, by the release's SQL or by a
// BEFORE UPDATE trigger, and no view, rule, partition or inheritance that reaches those rows under
// another name. The constraint then refuses no previous write, and nothing cascades into the new
// table to fire its triggers.
func judgeForeignKey(fk foreignKeyCheck, child newTableFacts, parent parentFacts, writes []previousWrite) (string, error) {
	if child.Exists {
		return "", fk.refusal(fmt.Sprintf("the previous release has %s", fk.child()))
	}
	problems := child.problems(fk.child())
	if !parent.Exists {
		problems = append(problems, parent.New.problems(fk.parent())...)
		if len(problems) > 0 {
			return "", fk.refusal(strings.Join(problems, "; "))
		}
		return fmt.Sprintf("%sthe foreign key from %s to %s (%s): the previous release's schema has neither table; "+
			"the previous release's SQL never names them and runs no SQL whose writes the check cannot read",
			replayAccepted, fk.child(), fk.parent(), fk.Migration), nil
	}
	target := column{relation: named(parent.Schema, parent.Table)}
	if len(parent.Columns) == 0 {
		return "", fk.refusal(fmt.Sprintf("cannot name the columns of %s it references in the previous release", target))
	}
	problems = append(problems, parent.Blockers...)
	var kept []string
	for _, trigger := range parent.Triggers {
		if trigger.Change != "" {
			problems = append(problems, fmt.Sprintf("BEFORE UPDATE trigger %s on %s runs %s, %s", trigger.Name, trigger.Table, trigger.Function, trigger.Change))
		} else {
			kept = append(kept, fmt.Sprintf("%s on %s", trigger.Name, trigger.Table))
		}
	}
	var harmless []string
	keep := func(write previousWrite) {
		if text := write.description() + " at " + write.At; write.Catalog && !slices.Contains(harmless, text) {
			harmless = append(harmless, text)
		}
	}
	for _, write := range writes {
		if write.Unknown != "" {
			// The new table's own facts refuse SQL that can write any table.
			continue
		}
		if write.reaches(target.relation) {
			if write.Kind != "UPDATE" || slices.Contains(parent.Columns, write.Column) {
				problems = append(problems, "the previous release runs "+write.place(target.relation))
			} else {
				keep(write)
			}
		}
		for _, source := range parent.Sources {
			from := named(source.Schema, source.Table)
			if !write.reaches(from) {
				continue
			}
			// TRUNCATE ... CASCADE reaches the parent through any foreign key.
			if write.Kind == "TRUNCATE" || source.Cascades && write.Kind != "UPDATE" ||
				write.Kind == "UPDATE" && slices.Contains(source.Keys, write.Column) {
				problems = append(problems, fmt.Sprintf("the previous release runs %s, which cascades into %s", write.place(from), target))
			} else {
				keep(write)
			}
		}
	}
	if len(problems) > 0 {
		return "", fk.refusal(strings.Join(problems, "; "))
	}
	referenced := make([]string, len(parent.Columns))
	for i, name := range parent.Columns {
		referenced[i] = column{relation: target.relation, name: name}.String()
	}
	parts := []string{
		fmt.Sprintf("the previous release's schema has no relation named %s", fk.child().table),
		fmt.Sprintf("the previous release's SQL never names it, runs no SQL whose writes the check cannot read, and runs no DELETE, TRUNCATE or MERGE on %s and no UPDATE of %s",
			target, strings.Join(referenced, ", ")),
	}
	var cascading, other []string
	for _, source := range parent.Sources {
		if name := (column{relation: named(source.Schema, source.Table)}).String(); source.Cascades {
			cascading = append(cascading, name)
		} else {
			other = append(other, name)
		}
	}
	if len(cascading) > 0 {
		parts = append(parts, fmt.Sprintf("nor writes that cascade into it from %s", strings.Join(cascading, ", ")))
	} else {
		parts = append(parts, fmt.Sprintf("no foreign key of %s cascades from another table", target))
	}
	if len(other) > 0 {
		parts = append(parts, fmt.Sprintf("no TRUNCATE on %s, which it references without a cascade", strings.Join(other, ", ")))
	}
	parts = append(parts, fmt.Sprintf("no view, rule, partition or inheritance reaches %s or a table that cascades into it", target))
	if len(kept) > 0 {
		parts = append(parts, "these BEFORE UPDATE triggers leave every referenced and cascading key: "+strings.Join(kept, ", "))
	}
	if len(harmless) > 0 {
		parts = append(parts, "these writes of the previous schema's functions and rules change only other columns: "+strings.Join(harmless, ", "))
	}
	return fmt.Sprintf("%sthe foreign key from %s to %s (%s): %s", replayAccepted, fk.child(), target, fk.Migration, strings.Join(parts, "; ")), nil
}

type previousTable struct {
	oid    int64
	schema string
	table  string
}

// previousRelation resolves a table name in the previous schema as the migration would; oid is
// 0 when the schema has no such table.
func previousRelation(ctx context.Context, tx pg.Tx, schema, table string) (previousTable, error) {
	var found previousTable
	err := tx.QueryRow(ctx, pg.Read(`
		select coalesce(c.oid::bigint, 0), coalesce(n.nspname::text, ''), coalesce(c.relname::text, '')
		from (
			select pg_catalog.to_regclass(case when $1::text = ''
				then pg_catalog.format('%I', $2::text)
				else pg_catalog.format('%I.%I', $1::text, $2::text)
				end) as oid
		) target
		left join pg_catalog.pg_class c on c.oid = target.oid
		left join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	`, schema, table)).Scan(&found.oid, &found.schema, &found.table)
	return found, err
}

// previousRelease is what the previous release runs that the replay judges new tables against:
// the writes and table names of its shipped Go SQL and embedded files and of its schema's functions
// and rules, with how much of its source it read and how many embedded migrations it left out.
type previousRelease struct {
	writes    []previousWrite
	names     []previousName
	functions int
	rules     int
	shipped   shippedSummary
	exempt    int
}

// readPreviousRelease adds the writes and table names of the previous schema's functions and
// rules to those of the previous release's Go SQL. It reads every function outside PostgreSQL's
// own schemas and extensions: PL/pgSQL with PostgreSQL's PL/pgSQL parser, and SQL functions
// statement by statement. A function in any other language can write any table.
func readPreviousRelease(ctx context.Context, tx pg.Tx, catalog replayCatalog) (previousRelease, error) {
	release := previousRelease{}
	reader := newSQLReader(true)
	rows, err := tx.Query(ctx, pg.Read(`
		select p.oid::regprocedure::text, l.lanname::text,
		       case when l.lanname in ('plpgsql', 'sql') then pg_catalog.pg_get_functiondef(p.oid) else '' end
		from pg_catalog.pg_proc p
		join pg_catalog.pg_namespace n on n.oid = p.pronamespace
		join pg_catalog.pg_language l on l.oid = p.prolang
		where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		  and p.prokind <> 'a'
		  and not exists (
			select from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass and d.objid = p.oid and d.deptype = 'e')
		order by 1
	`))
	if err != nil {
		return release, err
	}
	type function struct{ signature, language, definition string }
	var functions []function
	for rows.Next() {
		var f function
		if err := rows.Scan(&f.signature, &f.language, &f.definition); err != nil {
			rows.Close()
			return release, err
		}
		functions = append(functions, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return release, err
	}
	for _, f := range functions {
		at := "function " + f.signature
		switch f.language {
		case "plpgsql":
			reader.plpgsql(f.definition, at)
		case "sql":
			reader.sqlFunction(f.definition, at)
		default:
			reader.unknown(fmt.Sprintf("a function in language %s", f.language), at)
		}
	}
	rows, err = tx.Query(ctx, pg.Read(`
		select pg_catalog.format('rule %I on %I.%I', r.rulename, n.nspname, c.relname), pg_catalog.pg_get_ruledef(r.oid)
		from pg_catalog.pg_rewrite r
		join pg_catalog.pg_class c on c.oid = r.ev_class
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where r.rulename <> '_RETURN' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		order by 1
	`))
	if err != nil {
		return release, err
	}
	type rule struct{ at, definition string }
	var rules []rule
	for rows.Next() {
		var r rule
		if err := rows.Scan(&r.at, &r.definition); err != nil {
			rows.Close()
			return release, err
		}
		rules = append(rules, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return release, err
	}
	for _, r := range rules {
		parsed, err := pgquery.Parse(r.definition)
		if err != nil {
			reader.unknown("a rule the check cannot parse", r.at)
			continue
		}
		for _, statement := range parsed.GetStmts() {
			reader.statement(statement.GetStmt().ProtoReflect(), r.at)
		}
	}
	release.functions, release.rules, release.shipped = len(functions), len(rules), catalog.Shipped
	release.writes = append(slices.Clone(catalog.Writes), reader.use.Writes...)
	release.names = append(slices.Clone(catalog.Names), reader.use.Names...)
	return release, nil
}

// sqlFunction reads a SQL function: the statements of a BEGIN ATOMIC body, and those of each
// string body.
func (reader *sqlReader) sqlFunction(definition, at string) {
	parsed, err := pgquery.Parse(definition)
	if err != nil {
		reader.unknown("a SQL function the check cannot parse", at)
		return
	}
	for _, statement := range parsed.GetStmts() {
		create := statement.GetStmt().GetCreateFunctionStmt()
		if create == nil {
			reader.unknown("a SQL function the check cannot parse", at)
			continue
		}
		reader.statement(create.ProtoReflect(), at)
		for _, option := range create.GetOptions() {
			if option.GetDefElem().GetDefname() != "as" {
				continue
			}
			for _, item := range option.GetDefElem().GetArg().GetList().GetItems() {
				body, err := pgquery.Parse(item.GetString_().GetSval())
				if err != nil {
					reader.unknown("a SQL function body the check cannot parse", at)
					continue
				}
				for _, inner := range body.GetStmts() {
					reader.statement(inner.GetStmt().ProtoReflect(), at)
				}
			}
		}
	}
}

// unknown lists the previous release's SQL whose writes the check cannot read.
func (release previousRelease) unknown() []previousWrite {
	var unknown []previousWrite
	for _, write := range release.writes {
		if write.Unknown != "" {
			unknown = append(unknown, write)
		}
	}
	return unknown
}

// read says what the replay read of the previous release, for its acceptance lines.
func (release previousRelease) read() string {
	shipped := release.shipped
	scope := fmt.Sprintf("the %d Go files and %d embedded files of the %d packages that its %d main packages (%s) import",
		shipped.Files, shipped.Embedded, shipped.Packages, len(shipped.Mains), strings.Join(shipped.Mains, ", "))
	if shipped.Unknown != "" {
		scope = fmt.Sprintf("the %d Go files and %d embedded files of every package of its module, since %s matches no package",
			shipped.Files, shipped.Embedded, shipped.Unknown)
	}
	return fmt.Sprintf(" (read %d distinct writes and %d table names in %s, leaving out %d embedded migrations its databases record as applied, "+
		"and in the previous schema's %d functions and %d rules)",
		len(release.writes), len(release.names), scope, release.exempt, release.functions, release.rules)
}

// newTable reads what the previous schema and release say about a table a migration creates.
func newTable(ctx context.Context, tx pg.Tx, schema, table string, release previousRelease) (newTableFacts, error) {
	found, err := previousRelation(ctx, tx, schema, table)
	if err != nil {
		return newTableFacts{}, err
	}
	facts := newTableFacts{Exists: found.oid != 0, Unknown: release.unknown()}
	// Any relation or type of the name in any schema: a new table takes over an unqualified older
	// nextval('name') or 'x'::name as well as an older statement on a table. A relation's own row
	// type is the relation's row.
	rows, err := tx.Query(ctx, pg.Read(`
		select pg_catalog.format('%s %I.%I', case c.relkind
			when 'r' then 'table' when 'p' then 'partitioned table' when 'v' then 'view'
			when 'm' then 'materialized view' when 'f' then 'foreign table' when 'S' then 'sequence'
			when 'i' then 'index' when 'I' then 'partitioned index' when 'c' then 'composite type'
			else 'relation' end, n.nspname, c.relname)
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = $1::text and c.oid <> $2::bigint::oid
		union all
		select pg_catalog.format('type %I.%I', n.nspname, t.typname)
		from pg_catalog.pg_type t
		join pg_catalog.pg_namespace n on n.oid = t.typnamespace
		where t.typname = $1::text and t.typrelid = 0
		order by 1
	`, table, found.oid))
	if err != nil {
		return newTableFacts{}, err
	}
	for rows.Next() {
		var shadow string
		if err := rows.Scan(&shadow); err != nil {
			rows.Close()
			return newTableFacts{}, err
		}
		facts.Shadows = append(facts.Shadows, shadow)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return newTableFacts{}, err
	}
	target := named(schema, table)
	for _, name := range release.names {
		if name.reaches(target) {
			facts.Named = append(facts.Named, name)
		}
	}
	return facts, nil
}

func checkReplayTrigger(ctx context.Context, tx pg.Tx, trigger triggerCheck, release previousRelease) (string, error) {
	table, err := newTable(ctx, tx, trigger.Schema, trigger.Table, release)
	if err != nil {
		return "", trigger.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
	}
	line, err := judgeTrigger(trigger, table)
	if err != nil {
		return "", err
	}
	return line + release.read(), nil
}

func checkReplayForeignKey(ctx context.Context, tx pg.Tx, fk foreignKeyCheck, release previousRelease) (string, error) {
	child, err := newTable(ctx, tx, fk.Schema, fk.Table, release)
	if err != nil {
		return "", fk.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
	}
	parent, err := previousRelation(ctx, tx, fk.ParentSchema, fk.ParentTable)
	if err != nil {
		return "", fk.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
	}
	facts := parentFacts{Exists: parent.oid != 0, Schema: parent.schema, Table: parent.table, Columns: fk.ParentColumns}
	if !facts.Exists {
		if fk.parent() != fk.child() {
			if facts.New, err = newTable(ctx, tx, fk.ParentSchema, fk.ParentTable, release); err != nil {
				return "", fk.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
			}
			// The child's facts refuse the SQL the check cannot read.
			facts.New.Unknown = nil
		}
	} else {
		if len(facts.Columns) == 0 {
			err := tx.QueryRow(ctx, pg.Read(`
				select coalesce(pg_catalog.array_agg(a.attname::text order by u.n), '{}')
				from pg_catalog.pg_constraint k
				cross join lateral unnest(k.conkey) with ordinality as u(attnum, n)
				join pg_catalog.pg_attribute a on a.attrelid = k.conrelid and a.attnum = u.attnum
				where k.conrelid = $1::bigint::oid and k.contype = 'p'
			`, parent.oid)).Scan(&facts.Columns)
			if err != nil {
				return "", fk.refusal(fmt.Sprintf("could not read the primary key of %s in the previous release: %v", fk.parent(), err))
			}
		}
		if facts.Sources, err = previousCascadeSources(ctx, tx, parent.oid); err != nil {
			return "", fk.refusal(fmt.Sprintf("could not read the foreign keys of %s in the previous release: %v", fk.parent(), err))
		}
		// The parent's own keys are its referenced columns; a source's are those whose updates
		// cascade into the parent. A path back to the parent adds the keys whose updates cascade
		// round it to the parent's own.
		reached := []cascadeSource{{Schema: parent.schema, Table: parent.table, Keys: slices.Clone(facts.Columns), oid: parent.oid}}
		for _, source := range facts.Sources {
			if source.oid != parent.oid {
				reached = append(reached, source)
				continue
			}
			for _, key := range source.Keys {
				if !slices.Contains(reached[0].Keys, key) {
					reached[0].Keys = append(reached[0].Keys, key)
				}
			}
		}
		for _, table := range reached {
			name := column{relation: named(table.Schema, table.Table)}
			blockers, err := previousBlockers(ctx, tx, table.oid, name)
			if err != nil {
				return "", fk.refusal(fmt.Sprintf("could not read the views, rules and inheritance of %s in the previous release: %v", name, err))
			}
			facts.Blockers = append(facts.Blockers, blockers...)
			if len(table.Keys) == 0 {
				continue
			}
			generated, err := previousGeneratedKeys(ctx, tx, table.oid, name, table.Keys)
			if err != nil {
				return "", fk.refusal(fmt.Sprintf("could not read the generated columns of %s in the previous release: %v", name, err))
			}
			facts.Blockers = append(facts.Blockers, generated...)
			triggers, err := previousBeforeTriggers(ctx, tx, table.oid, table.Keys)
			if err != nil {
				return "", fk.refusal(fmt.Sprintf("could not read the BEFORE UPDATE triggers of %s in the previous release: %v", name, err))
			}
			facts.Triggers = append(facts.Triggers, triggers...)
		}
	}
	line, err := judgeForeignKey(fk, child, facts, release.writes)
	if err != nil {
		return "", err
	}
	return line + release.read(), nil
}

// previousGeneratedKeys names each of keys of a table in the previous release that PostgreSQL
// computes from other columns: an older update of those columns changes the key.
func previousGeneratedKeys(ctx context.Context, tx pg.Tx, oid int64, table column, keys []string) ([]string, error) {
	rows, err := tx.Query(ctx, pg.Read(`
		select a.attname::text
		from pg_catalog.pg_attribute a
		where a.attrelid = $1::bigint::oid and a.attname = any($2::text[]) and a.attgenerated <> ''
		order by a.attnum
	`, oid, keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var generated []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		generated = append(generated, fmt.Sprintf("%s.%s is a generated column, which an older update of the columns it is computed from can change", table, key))
	}
	return generated, rows.Err()
}

// previousBlockers lists what reaches a table's rows under another name in the previous schema:
// a view over it, a rule on it, its partitions and the tables it inherits or that inherit it.
func previousBlockers(ctx context.Context, tx pg.Tx, oid int64, table column) ([]string, error) {
	rows, err := tx.Query(ctx, pg.Read(`
		select 1, pg_catalog.format('%I.%I', vn.nspname, v.relname), v.relkind = 'm'
		from pg_catalog.pg_depend d
		join pg_catalog.pg_rewrite r on r.oid = d.objid
		join pg_catalog.pg_class v on v.oid = r.ev_class
		join pg_catalog.pg_namespace vn on vn.oid = v.relnamespace
		where d.classid = 'pg_catalog.pg_rewrite'::pg_catalog.regclass and d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
		  and d.refobjid = $1::bigint::oid and r.rulename = '_RETURN' and v.oid <> $1::bigint::oid
		union
		select 2, r.rulename::text, false
		from pg_catalog.pg_rewrite r
		where r.ev_class = $1::bigint::oid and r.rulename <> '_RETURN'
		union
		select 3, '', false
		from pg_catalog.pg_class c
		where c.oid = $1::bigint::oid and c.relkind = 'p'
		union
		select 4, pg_catalog.format('%I.%I', n.nspname, p.relname), c.relispartition
		from pg_catalog.pg_inherits i
		join pg_catalog.pg_class c on c.oid = i.inhrelid
		join pg_catalog.pg_class p on p.oid = i.inhparent
		join pg_catalog.pg_namespace n on n.oid = p.relnamespace
		where i.inhrelid = $1::bigint::oid
		union
		select 5, pg_catalog.format('%I.%I', n.nspname, c.relname), c.relispartition
		from pg_catalog.pg_inherits i
		join pg_catalog.pg_class c on c.oid = i.inhrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where i.inhparent = $1::bigint::oid
		order by 1, 2
	`, oid))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blockers []string
	for rows.Next() {
		var kind int
		var name string
		var flag bool
		if err := rows.Scan(&kind, &name, &flag); err != nil {
			return nil, err
		}
		switch {
		case kind == 1 && flag:
			blockers = append(blockers, fmt.Sprintf("the previous catalog has %s, a materialized view over %s", name, table))
		case kind == 1:
			blockers = append(blockers, fmt.Sprintf("the previous catalog has %s, a view over %s", name, table))
		case kind == 2:
			blockers = append(blockers, fmt.Sprintf("the previous catalog has rule %s on %s", name, table))
		case kind == 3:
			blockers = append(blockers, fmt.Sprintf("%s is partitioned", table))
		case kind == 4 && flag:
			blockers = append(blockers, fmt.Sprintf("%s is a partition of %s", table, name))
		case kind == 4:
			blockers = append(blockers, fmt.Sprintf("%s inherits from %s", table, name))
		case kind == 5 && flag:
			blockers = append(blockers, fmt.Sprintf("%s is a partition of %s", name, table))
		case kind == 5:
			blockers = append(blockers, fmt.Sprintf("%s inherits from %s", name, table))
		}
	}
	return blockers, rows.Err()
}

// previousBeforeTriggers reads each BEFORE UPDATE row trigger on a table, and how its function
// can change one of keys in the row PostgreSQL writes. A function in a language other than
// PL/pgSQL, or one the check cannot read, can change any column.
func previousBeforeTriggers(ctx context.Context, tx pg.Tx, oid int64, keys []string) ([]beforeTrigger, error) {
	rows, err := tx.Query(ctx, pg.Read(`
		select t.tgname::text, pg_catalog.format('%I.%I', n.nspname, c.relname), p.oid::regprocedure::text, l.lanname::text,
		       case when l.lanname = 'plpgsql' then pg_catalog.pg_get_functiondef(p.oid) else '' end
		from pg_catalog.pg_trigger t
		join pg_catalog.pg_class c on c.oid = t.tgrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		join pg_catalog.pg_proc p on p.oid = t.tgfoid
		join pg_catalog.pg_language l on l.oid = p.prolang
		where t.tgrelid = $1::bigint::oid and not t.tgisinternal and t.tgtype::integer & 19 = 19
		order by 1
	`, oid))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var triggers []beforeTrigger
	for rows.Next() {
		var trigger beforeTrigger
		var language, definition string
		if err := rows.Scan(&trigger.Name, &trigger.Table, &trigger.Function, &language, &definition); err != nil {
			return nil, err
		}
		switch {
		case language != "plpgsql":
			article := "a"
			if strings.ContainsRune("aeiou", rune(language[0])) {
				article = "an"
			}
			trigger.Change = fmt.Sprintf("%s %s function", article, language)
		default:
			change, err := keyChange(definition, keys)
			if err != nil {
				change = fmt.Sprintf("whose body the check cannot read: %v", err)
			}
			trigger.Change = change
		}
		triggers = append(triggers, trigger)
	}
	return triggers, rows.Err()
}

// previousCascadeSources walks the previous schema's foreign keys up from the parent. A table is
// a cascading source when each step from it down to the parent cascades deletes or key updates.
// A cascading path back to the parent, through its own foreign key or a cycle of tables, makes
// the parent a source of its own.
func previousCascadeSources(ctx context.Context, tx pg.Tx, parent int64) ([]cascadeSource, error) {
	type step struct {
		oid       int64
		cascading bool
	}
	var sources []cascadeSource
	position := map[int64]int{}
	queue := []step{{oid: parent, cascading: true}}
	seen := map[step]bool{queue[0]: true}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		rows, err := tx.Query(ctx, pg.Read(`
			select c.confrelid::bigint, n.nspname::text, p.relname::text,
			       c.confdeltype in ('c', 'n', 'd'), c.confupdtype in ('c', 'n', 'd'),
			       array(select a.attname::text from unnest(c.confkey) with ordinality as k(attnum, n)
			             join pg_catalog.pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum
			             order by k.n)
			from pg_catalog.pg_constraint c
			join pg_catalog.pg_class p on p.oid = c.confrelid
			join pg_catalog.pg_namespace n on n.oid = p.relnamespace
			where c.conrelid = $1::bigint::oid and c.contype = 'f'
			order by c.conname
		`, current.oid))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var oid int64
			var schema, table string
			var deletes, updates bool
			var keys []string
			if err := rows.Scan(&oid, &schema, &table, &deletes, &updates, &keys); err != nil {
				rows.Close()
				return nil, err
			}
			cascading := current.cascading && (deletes || updates)
			if oid == parent && !cascading {
				continue
			}
			i, known := position[oid]
			if !known {
				i = len(sources)
				position[oid] = i
				sources = append(sources, cascadeSource{Schema: schema, Table: table, oid: oid})
			}
			sources[i].Cascades = sources[i].Cascades || cascading
			if current.cascading && updates {
				for _, key := range keys {
					if !slices.Contains(sources[i].Keys, key) {
						sources[i].Keys = append(sources[i].Keys, key)
					}
				}
			}
			if next := (step{oid: oid, cascading: cascading}); !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return sources, nil
}
