package waysback

import (
	"context"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// widening says why a DELETE ($2 true) or an UPDATE ($2 false) of table $1, held to one project's
// rows by its WHERE, can change rows that the WHERE does not hold; "" where none is so:
//   - the database holds no plain table of that name that no table inherits from;
//   - a foreign key that references the table acts on the rows that reference a changed row
//     (CASCADE, SET NULL or SET DEFAULT), whatever column the UPDATE sets;
//   - a trigger of the table, enabled or not, runs on the change, and it is not a fence trigger: one
//     whose function is legion_tree_fence as the release's migration 20261222035058_tree_fence
//     creates it, in PL/pgSQL, not SECURITY DEFINER, with body $3, and where that body calls
//     legion_fence_cascades ($4 not ""), the database's one legion_fence_cascades is so with body
//     $4. That function reads and raises LGT01 or returns null, and writes no row: a raise aborts
//     the way back, so no row of another project changes. $3 "" exempts no trigger;
//   - a rule rewrites the change.
//
// A foreign key with NO ACTION or RESTRICT changes no row: the way back fails where a row of
// another project references a row it deletes.
const widening = `with changed as (
	select oid, relkind, relhassubclass from pg_class where oid = to_regclass($1::text)
), fence as (
	select $3::text <> '' and ($4::text = '' or (
		select count(*) = 1 and coalesce(bool_and(l.lanname = 'plpgsql' and not p.prosecdef and p.prosrc = $4::text), false)
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.proname = 'legion_fence_cascades')) as sound
)
select coalesce(
	(select format('the database holds no table %s', $1::text) where not exists (select 1 from changed)),
	(select format('%s is no plain table', $1::text) from changed where relkind <> 'r'),
	(select format('tables inherit from %s', $1::text) from changed where relhassubclass),
	(select format('the foreign key %s of %s %s each row that references a row of %s that the way back %s',
			con.conname, con.conrelid::regclass,
			case action when 'c' then case when $2::bool then 'deletes' else 'updates' end
				when 'n' then 'sets to null the key of' else 'sets to its default the key of' end,
			$1::text, case when $2::bool then 'deletes' else 'updates' end)
		from changed
		join pg_constraint con on con.confrelid = changed.oid and con.contype = 'f'
		cross join lateral (select case when $2::bool then con.confdeltype else con.confupdtype end as action) a
		where action in ('c', 'n', 'd')
		order by con.conname limit 1),
	(select format('the trigger %s of %s runs on each %s, and %s', tg.tgname, $1::text,
			case when $2::bool then 'delete' else 'update' end,
			case when p.proname = 'legion_tree_fence'
				then 'its legion_tree_fence or legion_fence_cascades is not the one that 20261222035058_tree_fence creates'
				else format('the runner cannot tell what its function %s writes', tg.tgfoid::regprocedure) end)
		from changed
		join pg_trigger tg on tg.tgrelid = changed.oid and not tg.tgisinternal
		left join pg_proc p on p.oid = tg.tgfoid
		left join pg_language l on l.oid = p.prolang
		where (tg.tgtype::int & (case when $2::bool then 8 else 16 end)) <> 0
			and not coalesce(p.proname = 'legion_tree_fence' and l.lanname = 'plpgsql' and not p.prosecdef
				and p.prosrc = $3::text and (select sound from fence), false)
		order by tg.tgname limit 1),
	(select format('the rule %s of %s rewrites each %s', ru.rulename, $1::text,
			case when $2::bool then 'delete' else 'update' end)
		from changed
		join pg_rewrite ru on ru.ev_class = changed.oid
		where ru.ev_type = (case when $2::bool then '4' else '2' end)::"char"
		order by ru.rulename limit 1),
	'')`

// treeFence is the migration that creates legion_tree_fence, the function of the fence triggers,
// and legion_fence_cascades, which it calls.
const treeFence = 20261222035058

// widens asks the database whether a foreign key, a trigger or a rule carries one of changes, the
// changes of a way back whose text holds each to one project's rows (localChanges), to rows that
// the way back's WHERE does not hold, and says why for the first that it does; "" where none does.
// The runner asks only where every selected step is one project's: no step then changes the
// schema, so the catalog it reads is the one the way back, run by hand, meets.
func widens(ctx context.Context, tx *pg.MigrationTx, changes []change) (string, error) {
	fence, cascades := fenceBodies()
	for _, c := range changes {
		var why string
		if err := tx.QueryRow(ctx, widening, c.table, c.delete, fence, cascades).Scan(&why); err != nil {
			return "", err
		}
		if why != "" {
			return why, nil
		}
	}
	return "", nil
}

// fenceBodies returns the body of legion_tree_fence, and of legion_fence_cascades where the first
// calls it, as the migration 20261222035058_tree_fence that this release embeds creates them; ""
// for both where the runner cannot read them, so that no trigger is a fence trigger.
func fenceBodies() (string, string) {
	all, err := migrations.All()
	if err != nil {
		return "", ""
	}
	for _, m := range all {
		if m.Version != treeFence {
			continue
		}
		fence, ok := dollarBody(m.SQL, "create function legion_tree_fence() returns trigger language plpgsql as $$")
		if !ok {
			return "", ""
		}
		if !strings.Contains(fence, "legion_fence_cascades(") {
			return fence, ""
		}
		cascades, ok := dollarBody(m.SQL, "create function legion_fence_cascades(relid oid, kind text, columns text[], seen oid[] default '{}')\nreturns boolean language plpgsql stable as $$")
		if !ok {
			return "", ""
		}
		return fence, cascades
	}
	return "", ""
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
