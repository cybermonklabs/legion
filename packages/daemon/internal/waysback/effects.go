package waysback

import (
	"context"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// fenceText is what the runner reads, from the migration 20261222035058_tree_fence that this
// release embeds, of the functions of the fence triggers (fenceBodies): the body of
// legion_tree_fence, and of legion_fence_cascades where the first calls it.
type fenceText struct {
	body, cascades string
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
	{triggerCheck, func(c change, f fenceText) []any { return []any{c.table, c.delete, f.body, f.cascades} }},
	{ruleCheck, func(c change, _ fenceText) []any { return []any{c.table, c.delete} }},
}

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
// exempts no trigger.
const triggerCheck = `with fence as (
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
// calls it, as the migration 20261222035058_tree_fence that this release embeds creates them; a
// fence with no body where the runner cannot read them, so that no trigger is a fence trigger.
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
		if !strings.Contains(body, "legion_fence_cascades(") {
			return fenceText{body: body}
		}
		cascades, ok := dollarBody(m.SQL, "create function legion_fence_cascades(relid oid, kind text, columns text[], seen oid[] default '{}')\nreturns boolean language plpgsql stable as $$")
		if !ok {
			return fenceText{}
		}
		return fenceText{body: body, cascades: cascades}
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
