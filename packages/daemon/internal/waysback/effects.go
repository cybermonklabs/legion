package waysback

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// fenceText is what the runner reads, from the migration 20261222035058_tree_fence that this
// release embeds, of the functions of the fence triggers (fenceBodies): the body of
// legion_tree_fence, and of legion_fence_cascades where the first calls it; and the names in them
// that PostgreSQL finds by the search path: the functions they call but those two and the
// operators they use (names), and the relations they read (relations).
type fenceText struct {
	body, cascades          string
	calls, operators, reads []string
}

// A check asks the database one question about a change of a way back whose text holds it to one
// project's rows: it returns why the change reaches rows that the way back's WHERE does not hold,
// or "" where it does not. args gives the check's parameters, each it uses and no other, as
// PostgreSQL refuses a parameter that a query does not use.
type check struct {
	sql  string
	args func(c change, f fenceText) []any
}

// checks are the questions widens asks of each change, in order: the first that gives a reason
// answers for the change.
var checks = []check{
	{tableCheck, func(c change, _ fenceText) []any { return []any{c.table} }},
	{foreignKeyCheck, func(c change, _ fenceText) []any { return []any{c.table, c.delete} }},
	{triggerCheck, func(c change, f fenceText) []any {
		return []any{c.table, c.delete, f.body, f.cascades, f.calls, f.operators, f.reads}
	}},
	{ruleCheck, func(c change, _ fenceText) []any { return []any{c.table, c.delete} }},
	{rowSecurityCheck, ofTable},
	{generatedCheck, ofTable},
	{checkConstraintCheck, ofTable},
	{domainCheck, ofTable},
	{rangeCheck, ofTable},
	{castCheck, ofTable},
	{indexCheck, ofTable},
	{callCheck, func(c change, _ fenceText) []any { return []any{c.calls} }},
	{operatorCheck, func(c change, _ fenceText) []any { return []any{c.operators} }},
	{typeCheck, func(c change, _ fenceText) []any { return []any{c.types} }},
	{readCheck, func(c change, _ fenceText) []any { return []any{c.reads} }},
}

// ofTable gives a check the table a change changes, its one parameter.
func ofTable(c change, _ fenceText) []any { return []any{c.table} }

// tableCheck says why table $1 is not one whose rows a DELETE or an UPDATE changes alone: the
// database holds no plain table of that name that no table inherits from.
const tableCheck = `with changed as (
	select oid, relkind, relhassubclass from pg_class where oid = to_regclass($1::text)
)
select coalesce(
	(select format('the database holds no table %s', $1::text) where not exists (select 1 from changed)),
	(select format('%s is no plain table', $1::text) from changed where relkind <> 'r'),
	(select format('tables inherit from %s', $1::text) from changed where relhassubclass),
	'')`

// foreignKeyCheck says why a DELETE ($2 true) or an UPDATE ($2 false) of table $1 changes other
// rows by a foreign key that references the table and acts on the rows that reference a changed
// row (CASCADE, SET NULL or SET DEFAULT), whatever column the UPDATE sets. A foreign key with NO
// ACTION or RESTRICT changes no row: the way back fails where a row of another project references
// a row it deletes.
const foreignKeyCheck = `select coalesce(
	(select format('the foreign key %s of %s %s each row that references a row of %s that the way back %s',
			con.conname, con.conrelid::regclass,
			case action when 'c' then case when $2::bool then 'deletes' else 'updates' end
				when 'n' then 'sets to null the key of' else 'sets to its default the key of' end,
			$1::text, case when $2::bool then 'deletes' else 'updates' end)
		from pg_constraint con
		cross join lateral (select case when $2::bool then con.confdeltype else con.confupdtype end as action) a
		where con.confrelid = to_regclass($1::text) and con.contype = 'f' and action in ('c', 'n', 'd')
		order by con.conname limit 1),
	'')`

// triggerCheck says why a trigger of table $1, enabled or not, that runs on a DELETE ($2 true) or
// an UPDATE ($2 false) can change other rows: it is not a fence trigger, one with no WHEN condition
// whose function is legion_tree_fence as the release's migration 20261222035058_tree_fence creates
// it, in PL/pgSQL, not SECURITY DEFINER, with no setting of its own (such as a search_path), with
// body $3, and where that body calls legion_fence_cascades ($4 not ""), the database's one
// legion_fence_cascades is so with body $4. That function reads and raises LGT01 or returns null,
// and writes no row: a raise aborts the way back, so no row of another project changes. A WHEN
// condition is an expression PostgreSQL runs on each row, which can call any function. $3 ""
// exempts no trigger. Each name in the two bodies is found by the search path of the runner's
// session, pg_catalog first, so a fence trigger is also no fence where a schema after pg_catalog
// on that path holds a function with the name of one the bodies call ($5), which PostgreSQL
// chooses where its arguments match closer, or an operator with the name of one they use ($6), or
// where a relation they read ($7) runs code the runner cannot read (readsReason).
var triggerCheck = `with fence as (
	select $3::text <> '' and ($4::text = '' or (
		select count(*) = 1 and coalesce(bool_and(l.lanname = 'plpgsql' and not p.prosecdef and p.proconfig is null
			and p.prosrc = $4::text), false)
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.proname = 'legion_fence_cascades')) as sound
)
select coalesce(
	(select format('the trigger %s of %s runs on each %s, and %s', tg.tgname, $1::text,
			case when $2::bool then 'delete' else 'update' end, r.reason)
		from pg_trigger tg
		left join pg_proc p on p.oid = tg.tgfoid
		left join pg_language l on l.oid = p.prolang
		cross join lateral (select case
			when p.proname is distinct from 'legion_tree_fence'
				then format('the runner cannot tell what its function %s writes', tg.tgfoid::regprocedure)
			when tg.tgqual is not null then 'the runner cannot tell what its WHEN condition writes'
			when not coalesce(l.lanname = 'plpgsql' and not p.prosecdef and p.proconfig is null and p.prosrc = $3::text
				and (select sound from fence), false)
				then 'its legion_tree_fence or legion_fence_cascades is not the one that 20261222035058_tree_fence creates'
			else coalesce(
				(select format('%s, a function outside pg_catalog, has the name of one that legion_tree_fence or legion_fence_cascades calls',
						` + functionName + `)
					from pg_proc f join pg_namespace n on n.oid = f.pronamespace
					where f.proname = any ($5::text[]) and ` + onThePath + `
					order by 1 limit 1),
				(select format('%s, an operator outside pg_catalog, has the name of one that legion_tree_fence or legion_fence_cascades uses',
						` + operatorName + `)
					from pg_operator o join pg_namespace n on n.oid = o.oprnamespace
					where o.oprname = any ($6::text[]) and ` + onThePath + `
					order by 1 limit 1),
				` + readsReason("$7", "'legion_tree_fence or legion_fence_cascades'") + `)
			end as reason) r
		where tg.tgrelid = to_regclass($1::text) and not tg.tgisinternal
			and (tg.tgtype::int & (case when $2::bool then 8 else 16 end)) <> 0 and r.reason is not null
		order by tg.tgname limit 1),
	'')`

// ruleCheck says why a DELETE ($2 true) or an UPDATE ($2 false) of table $1 does what its text
// does not say: a rule rewrites it.
const ruleCheck = `select coalesce(
	(select format('the rule %s of %s rewrites each %s', ru.rulename, $1::text,
			case when $2::bool then 'delete' else 'update' end)
		from pg_rewrite ru
		where ru.ev_class = to_regclass($1::text) and ru.ev_type = (case when $2::bool then '4' else '2' end)::"char"
		order by ru.rulename limit 1),
	'')`

// rowSecurityCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot
// read: the table applies a row security policy that holds an expression that can (userCode),
// which PostgreSQL runs on each row the change reads or writes, for each role that row security
// applies to.
var rowSecurityCheck = `select coalesce(
	(select format('the row security policy %s of %s holds an expression, and the runner cannot tell what it writes', pol.polname, $1::text)
		from pg_class c join pg_policy pol on pol.polrelid = c.oid
		where c.oid = to_regclass($1::text) and c.relrowsecurity
			and (` + userCode("pol.polqual") + ` or ` + userCode("pol.polwithcheck") + `)
		order by pol.polname limit 1),
	'')`

// generatedCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot read:
// a generated column of the table holds an expression that can (userCode), which PostgreSQL
// computes on each row an UPDATE writes, and for a virtual column on each read of it.
var generatedCheck = `select coalesce(
	(select format('the generated column %s of %s holds an expression, and the runner cannot tell what it writes', a.attname, $1::text)
		from pg_attribute a join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = to_regclass($1::text) and a.attnum > 0 and not a.attisdropped and a.attgenerated <> ''
			and ` + userCode("d.adbin") + `
		order by a.attnum limit 1),
	'')`

// checkConstraintCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot
// read: a check constraint of the table holds an expression that can (userCode), which PostgreSQL
// runs on each row an UPDATE writes, and which the planner can run to exclude the table from a
// plan (constraint_exclusion).
var checkConstraintCheck = `select coalesce(
	(select format('the check constraint %s of %s holds an expression, and the runner cannot tell what it writes', con.conname, $1::text)
		from pg_constraint con
		where con.conrelid = to_regclass($1::text) and con.contype = 'c' and ` + userCode("con.conbin") + `
		order by con.conname limit 1),
	'')`

// typesMet is a CTE, met, of each type that a change of table $1 meets: the type of each column of
// the table and of each column of a foreign key that references it, whose check compares them;
// and, in turn, the base type of each domain, the element type of each array, the type of each
// attribute of a composite type, the subtype of each range and the range of each multirange.
const typesMet = `with recursive met (oid) as (
	select k.oid from (
		select a.atttypid from pg_attribute a
			where a.attrelid = to_regclass($1::text) and a.attnum > 0 and not a.attisdropped
		union all
		select a.atttypid from pg_constraint con
			join pg_attribute a on a.attrelid = con.conrelid and a.attnum = any (con.conkey)
			where con.confrelid = to_regclass($1::text) and con.contype = 'f') k (oid)
	union
	select x.oid from met
		join pg_type t on t.oid = met.oid
		cross join lateral (
			select t.typbasetype
			union all select t.typelem
			union all select a.atttypid from pg_attribute a
				where t.typrelid <> 0 and a.attrelid = t.typrelid and a.attnum > 0 and not a.attisdropped
			union all select r.rngsubtype from pg_range r where r.rngtypid = t.oid
			union all select r.rngtypid from pg_range r where r.rngmultitypid = t.oid) x (oid)
		where x.oid <> 0
)
`

// domainCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot read: a
// domain among the types the change meets (typesMet) has a check constraint that holds an
// expression that can (userCode), which PostgreSQL runs on each value it gives the domain.
var domainCheck = typesMet + `select coalesce(
	(select format('a change of %s meets the domain %s, whose check constraint %s holds an expression, and the runner cannot tell what it writes',
			$1::text, t.oid::regtype, con.conname)
		from met join pg_type t on t.oid = met.oid and t.typtype = 'd'
		join pg_constraint con on con.contypid = t.oid and con.contype = 'c'
		where ` + userCode("con.conbin") + `
		order by 1 limit 1),
	'')`

// rangeCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot read: a
// range type among the types the change meets (typesMet) has a canonical or a subtype_diff
// function outside pg_catalog, which PostgreSQL runs on each range value it makes, and on each
// insertion into a GiST index of the type.
var rangeCheck = typesMet + `select coalesce(
	(select format('a change of %s meets the range type %s, whose %s function %s is outside pg_catalog, and the runner cannot tell what it writes',
			$1::text, r.rngtypid::regtype, s.role, ` + functionName + `)
		from met join pg_range r on r.rngtypid = met.oid
		cross join lateral (values ('canonical', r.rngcanonical::oid), ('subtype_diff', r.rngsubdiff::oid)) s (role, fn)
		join pg_proc f on f.oid = s.fn
		join pg_namespace n on n.oid = f.pronamespace
		where n.nspname <> 'pg_catalog'
		order by 1 limit 1),
	'')`

// castCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot read: a type
// outside pg_catalog among the types the change meets (typesMet) has a cast to or from it by a
// function outside pg_catalog, which PostgreSQL runs where it gives a value of one type to a
// column of the other, as an assignment cast does. A cast between two types of pg_catalog takes
// the superuser, who owns them.
var castCheck = typesMet + `select coalesce(
	(select format('a change of %s meets the type %s, whose cast from %s to %s is the function %s outside pg_catalog, and the runner cannot tell what it writes',
			$1::text, t.oid::regtype, k.castsource::regtype, k.casttarget::regtype, ` + functionName + `)
		from met join pg_type t on t.oid = met.oid and t.typnamespace <> 'pg_catalog'::regnamespace
		join pg_cast k on t.oid in (k.castsource, k.casttarget)
		join pg_proc f on f.oid = k.castfunc
		join pg_namespace n on n.oid = f.pronamespace
		where n.nspname <> 'pg_catalog'
		order by 1 limit 1),
	'')`

// indexCheck says why a DELETE or an UPDATE of table $1 can run code the runner cannot read: an
// index of the table holds an expression or a predicate that can (userCode), which PostgreSQL
// runs on each row an UPDATE writes, and which the planner can run to choose the index.
var indexCheck = `select coalesce(
	(select format('the index %s of %s holds an expression, and the runner cannot tell what it writes', ic.relname, $1::text)
		from pg_index i join pg_class ic on ic.oid = i.indexrelid
		where i.indrelid = to_regclass($1::text) and (` + userCode("i.indexprs") + ` or ` + userCode("i.indpred") + `)
		order by ic.relname limit 1),
	'')`

// callCheck says why a statement of a way back that calls functions by the names $1 (a text[], each
// with the schema its text gives it) can run code the runner cannot read: a schema of the search
// path but pg_catalog holds a function by the name of a call with no schema, which PostgreSQL
// chooses where its arguments match closer than pg_catalog's, as jsonb_set(jsonb, text, text)
// takes jsonb_set(payload, '{kind}', '"x"') from pg_catalog's jsonb_set(jsonb, text[], jsonb,
// boolean); or a call names a schema other than pg_catalog, in which PostgreSQL finds the function
// whatever the search path.
var callCheck = `select coalesce(
	(select format('the way back calls %s, and %s, a function outside pg_catalog, has that name', f.proname, ` + functionName + `)
		from pg_proc f join pg_namespace n on n.oid = f.pronamespace
		where f.proname = any ($1::text[]) and ` + onThePath + `
		order by 1 limit 1),
	(select format('the way back calls %s, a function of the schema %s, outside pg_catalog, and the runner cannot tell what it writes',
			c.name, q.parts[cardinality(q.parts) - 1])
		from unnest($1::text[]) c (name)
		cross join lateral (select string_to_array(c.name, '.') as parts) q
		where cardinality(q.parts) > 1 and q.parts[cardinality(q.parts) - 1] <> 'pg_catalog'
		order by 1 limit 1),
	'')`

// operatorCheck says why a statement of a way back that uses the operators $1 (a text[], their
// names) can run code the runner cannot read: a schema of the search path but pg_catalog holds an
// operator by one of those names, which PostgreSQL chooses where its operands match closer than
// pg_catalog's, or where pg_catalog has none for them.
var operatorCheck = `select coalesce(
	(select format('the way back uses the operator %s, and %s, an operator outside pg_catalog, has that name', o.oprname, ` + operatorName + `)
		from pg_operator o join pg_namespace n on n.oid = o.oprnamespace
		where o.oprname = any ($1::text[]) and ` + onThePath + `
		order by 1 limit 1),
	'')`

// typeCheck says why a statement of a way back that names the types $1 (a text[], each with the
// schema its text gives it) in a cast or a typed string can run code the runner cannot read: a
// name finds a type outside pg_catalog, whose input, domain checks or casts can. A name with no
// schema finds pg_catalog's type where pg_catalog has one, as pg_catalog comes first in the search
// path.
var typeCheck = `select coalesce(
	(select format('the way back names the type %s, which is outside pg_catalog, and the runner cannot tell what its input or casts write', w.name)
		from unnest($1::text[]) w (name)
		cross join lateral (select string_to_array(w.name, '.') as parts) q
		cross join lateral (select q.parts[cardinality(q.parts)] as type_name, q.parts[cardinality(q.parts) - 1] as schema_name) x
		where exists (select from pg_type t join pg_namespace n on n.oid = t.typnamespace
				where t.typname = x.type_name and n.nspname <> 'pg_catalog'
					and (n.nspname = x.schema_name or x.schema_name is null and n.nspname = any (current_schemas(false))))
			and (x.schema_name is not null or not exists (select from pg_type t
				where t.typname = x.type_name and t.typnamespace = 'pg_catalog'::regnamespace))
		order by 1 limit 1),
	'')`

// readCheck says why a statement of a way back that reads the relations $1 (a text[], each by the
// name its text gives it), other than the table it changes, can run code the runner cannot read
// (readsReason).
var readCheck = `select coalesce(` + readsReason("$1", "'the way back'") + `, '')`

// onThePath holds for a schema n (pg_namespace) of the search path other than pg_catalog: one whose
// function, operator or type PostgreSQL can find by name in place of pg_catalog's.
const onThePath = `n.nspname <> 'pg_catalog' and n.nspname = any (current_schemas(false))`

// functionName is the function f (pg_proc) in schema n, as schema.name(argument types), and
// operatorName the operator o (pg_operator) in schema n, as schema.name(left type, right type).
const (
	functionName = `format('%s.%s(%s)', quote_ident(n.nspname), quote_ident(f.proname), pg_get_function_identity_arguments(f.oid))`
	operatorName = `format('%s.%s(%s, %s)', quote_ident(n.nspname), o.oprname, o.oprleft::regtype, o.oprright::regtype)`
)

// safeTags are the nodes of a stored expression that run no code of their own: a column, a
// constant, a call of a function or an operator, which userCode reads, and the nodes of logic,
// null tests, CASE, COALESCE, arrays, rows, fields and subscripts of builtin types, and the value
// that a domain's check reads (COERCETODOMAINVALUE). Every other node can run code the runner
// cannot read: a subquery, an aggregate, a coercion to a domain, which runs its checks, or by input
// and output functions, which run a domain's or a row's.
var safeTags = []string{"VAR", "CONST", "OPEXPR", "DISTINCTEXPR", "NULLIFEXPR", "SCALARARRAYOPEXPR", "FUNCEXPR",
	"NAMEDARGEXPR", "BOOLEXPR", "NULLTEST", "BOOLEANTEST", "RELABELTYPE", "ARRAYCOERCEEXPR", "ARRAYEXPR", "ROWEXPR",
	"FIELDSELECT", "CASEEXPR", "CASEWHEN", "CASETESTEXPR", "COALESCEEXPR", "COLLATEEXPR", "SQLVALUEFUNCTION",
	"SUBSCRIPTINGREF", "COERCETODOMAINVALUE"}

// userCode is a condition that holds where expr, a stored expression (pg_node_tree), can run code
// the runner cannot read: a node outside safeTags, a function that is not pg_catalog's and
// immutable, or an operator outside pg_catalog or whose function is not pg_catalog's and
// immutable. A function of the store's schema can write the rows of every project, and so can
// an immutable one that calls one that writes; a stable or volatile builtin can run SQL it is
// given (query_to_xml) or a cast of a user's type (to_jsonb). It reads the text of the tree by
// patterns with no backslash, whose meaning standard_conforming_strings does not change.
func userCode(expr string) string {
	return fmt.Sprintf(`(exists (select from regexp_matches(%[1]s::text, '[{]([A-Z0-9_]+)', 'g') m (tag)
			where m.tag[1] <> all (array['%[2]s']))
		or exists (select from regexp_matches(%[1]s::text, ':(funcid|opfuncid|hashfuncid|negfuncid) ([0-9]+)', 'g') m (id)
			left join pg_proc p on p.oid = m.id[2]::oid
			where m.id[2] <> '0' and not coalesce(p.pronamespace = 'pg_catalog'::regnamespace and p.provolatile = 'i', false))
		or exists (select from regexp_matches(%[1]s::text, ':opno ([0-9]+)', 'g') m (id)
			left join pg_operator o on o.oid = m.id[1]::oid
			left join pg_proc p on p.oid = o.oprcode
			where not coalesce(o.oprnamespace = 'pg_catalog'::regnamespace and p.pronamespace = 'pg_catalog'::regnamespace
				and p.provolatile = 'i', false)))`, expr, strings.Join(safeTags, "', '"))
}

// readsReason is a query that says why reading a relation that names lists (a text[]), by the name
// that reader's text gives it, as who (an SQL string), can run code the runner cannot read, for
// the first that can; null where none can: the relation is no plain table (a view runs its query),
// it applies a row security policy that holds an expression that can (userCode), or it has a
// column of a type outside pg_catalog, whose casts and input can. A name that finds no relation
// reads none: a statement that reads it fails.
func readsReason(names, who string) string {
	return `(select format('%s reads %s, which %s', ` + who + `, r.name, w.why)
		from unnest(` + names + `::text[]) with ordinality r (name, n)
		join pg_class c on c.oid = to_regclass(r.name)
		cross join lateral (select case
			when c.relkind <> 'r' then 'is no plain table'
			when c.relrowsecurity and exists (select from pg_policy pol where pol.polrelid = c.oid
					and (` + userCode("pol.polqual") + ` or ` + userCode("pol.polwithcheck") + `))
				then 'applies a row security policy that holds an expression, and the runner cannot tell what it writes'
			when exists (select from pg_attribute a join pg_type t on t.oid = a.atttypid
					where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and t.typnamespace <> 'pg_catalog'::regnamespace)
				then 'has a column of a type outside pg_catalog, and the runner cannot tell what its casts write'
			end as why) w
		where w.why is not null
		order by r.n limit 1)`
}

// treeFence is the migration that creates legion_tree_fence, the function of the fence triggers,
// and legion_fence_cascades, which it calls.
const treeFence = 20261222035058

// widens asks the database whether one of changes, the changes of a way back whose text holds each
// to one project's rows (localChanges), reaches rows that the way back's WHERE does not hold
// (checks), and says why for the first that does; "" where none does. The runner asks only where
// every selected step is one project's: no step then changes the schema, so the catalog it reads
// is the one the way back, run by hand, meets.
func widens(ctx context.Context, tx *pg.MigrationTx, changes []change) (string, error) {
	f := fenceBodies()
	for _, c := range changes {
		for _, k := range checks {
			var why string
			if err := tx.QueryRow(ctx, k.sql, k.args(c, f)...).Scan(&why); err != nil {
				return "", err
			}
			if why != "" {
				return why, nil
			}
		}
	}
	return "", nil
}

// fenceBodies returns the body of legion_tree_fence, and of legion_fence_cascades where the first
// calls it, as the migration 20261222035058_tree_fence that this release embeds creates them, and
// the names in them; a fence with no body where the runner cannot read them, or cannot read a
// body in full (lex) or its relations in full (relations), so that no trigger is a fence trigger.
func fenceBodies() fenceText {
	all, err := migrations.All()
	if err != nil {
		return fenceText{}
	}
	for _, m := range all {
		if m.Version != treeFence {
			continue
		}
		body, ok := dollarBody(m.SQL, "create function legion_tree_fence() returns trigger language plpgsql as $$")
		if !ok {
			return fenceText{}
		}
		f := fenceText{body: body}
		if strings.Contains(body, "legion_fence_cascades(") {
			if f.cascades, ok = dollarBody(m.SQL, "create function legion_fence_cascades(relid oid, kind text, columns text[], seen oid[] default '{}')\nreturns boolean language plpgsql stable as $$"); !ok {
				return fenceText{}
			}
		}
		for _, text := range []string{f.body, f.cascades} {
			tokens, ok := lex(text)
			if !ok {
				return fenceText{}
			}
			calls, operators, _ := names(tokens)
			reads, whole := relations(tokens)
			if !whole {
				return fenceText{}
			}
			f.calls = append(f.calls, calls...)
			f.operators = append(f.operators, operators...)
			f.reads = append(f.reads, reads...)
		}
		f.calls = slices.DeleteFunc(f.calls, func(call string) bool {
			return call == "legion_tree_fence" || call == "legion_fence_cascades"
		})
		return f
	}
	return fenceText{}
}

// dollarBody returns the text between the $$ that ends head, which sql holds once, and the next $$.
func dollarBody(sql, head string) (string, bool) {
	if strings.Count(sql, head) != 1 {
		return "", false
	}
	rest := sql[strings.Index(sql, head)+len(head):]
	end := strings.Index(rest, "$$")
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}
