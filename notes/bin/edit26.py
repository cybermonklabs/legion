import subprocess,sys,os
g=['git','--git-dir='+sys.argv[1]]; T=sys.argv[2]; S='packages/envoy/internal/dispatch/store/'
rows=dict(l.split('\t') for l in open('e26.tsv').read().splitlines())
def load(p):
    if p in rows: return open(rows[p]).read()
    return subprocess.run(g+['show',T+':'+p],stdout=subprocess.PIPE,check=True).stdout.decode()
def save(p,s):
    f='m26/'+p.split('/')[-1]; open(f,'w').write(s); rows[p]=f
def sub(p,*pairs):
    s=load(p)
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    save(p,s)
sub(S+'migrations/20270101142001_key_fill_leaves_role_holder_marks.up.sql',
("""-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done.
insert into public.key_fills (table_name, done_at)
  values ('project_role_holder_marks', now())
  on conflict (table_name) do update set done_at = excluded.done_at where key_fills.done_at is null;
""","""-- The row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of an earlier release passes over a step only where
-- the row has both. With done_at alone it would begin the step and fail on the missing table.
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('project_role_holder_marks', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
"""))
sub(S+'key_fill_background.go',
("""// it sets done_at, inserts the row where there is none, and leaves started_at empty, which would say that the fill has
// begun. Every row without a done_at keeps the fill from being done, and an older server adds a missing row again at each
// start (NameKeyFillSteps), so the migration does not delete the row.
""","""// it sets started_at and done_at, and inserts the row where there is none. An older server passes over a step only where the
// row has both (prepareKeyFill). Every row without a done_at keeps the fill from being done, and an older server adds a
// missing row again at each start (NameKeyFillSteps), so the migration does not delete the row.
"""))
names="`check_ins`, `embedding_issue_sources` and `search_coverage_issues`"
sub(S+'README.md',
("Leave the rows of "+names+" out of the first condition, because each has a `started_at` also where the fill has not begun: the migration of `check_ins` writes its row, and [the removal of the older search upkeep](#removing-the-older-search-upkeep) writes the other two.\n",
 "Leave the rows of `check_ins`, `embedding_issue_sources`, `project_role_holder_marks` and `search_coverage_issues` out of the first condition, because each has a `started_at` also where the fill has not begun: a migration writes the rows of `check_ins` and `project_role_holder_marks`, and [the removal of the older search upkeep](#removing-the-older-search-upkeep) writes the other two.\n"),
("In the first case the migration also ends the table's row there: it sets `done_at`, inserts the row where there is none, and leaves `started_at` empty.\n",
 "In the first case the migration also ends the table's row there: it sets `started_at` and `done_at`, and inserts the row where there is none.\n"
 "A server of the release before still lists the table, and its fill passes over a step only where the row has both: with `done_at` alone it begins the step and stops with SQLSTATE 42P01.\n"
 "Add the table to the rows left out above and to the query of step 1 in [the key fill's runbook](../../../../../docs/site/src/content/docs/dispatch/server/backfills.md), since its `started_at` is no beginning either.\n"),
("From the merge until every server runs the new build, start no fill and let no paused one go on: a server of the release before still lists the table, and its fill would stop with SQLSTATE 42P01.\n",
 "From the merge until the migrations have run, start no fill and let no paused one go on: a fill that is at the table when it goes stops with SQLSTATE 42P01.\n"),
("It lists `events_repo_project` too, which a marked build makes and no migration drops.\n",
 "It lists `events_repo_project` too, which the newest baseline makes and no migration drops, so the index goes only through its entry here.\n"))
sub('docs/site/src/content/docs/dispatch/server/backfills.md',
("where table_name not in ('check_ins', 'embedding_issue_sources', 'search_coverage_issues');`","where table_name not in ('check_ins', 'embedding_issue_sources', 'project_role_holder_marks', 'search_coverage_issues');`"),
("   The query leaves out three steps that are recorded as started and ended although the fill did not run them.\n   The migration of `check_ins` records its own, and the worker records the other two when it drops their tables with the older search upkeep.\n",
 "   The query leaves out four steps that are recorded as started and ended although the fill did not run them.\n   A migration records `check_ins` and `project_role_holder_marks`, and the worker records the other two when it drops their tables with the older search upkeep.\n"))
sub(S+'retired_indexes_test.go',
('var narrowIndexes = []string{"public.user_threads_unread", "public.user_threads_dismissed", "public.issues_rank_order"}\n',
 'var narrowIndexes = []string{"public.user_threads_unread", "public.user_threads_dismissed", "public.issues_rank_order", "public.events_repo_project"}\n'))
p=S+'retired_indexes_hooks_test.go'
sub(p,
('"public.user_threads_dismissed", "public.issues_rank_order"}, repeatKeyIndexes), []string{"public.user_threads_unread"}}','"public.user_threads_dismissed", "public.issues_rank_order", "public.events_repo_project"}, repeatKeyIndexes), []string{"public.user_threads_unread"}}'),
('"public.user_threads_unread", "public.issues_rank_order"}, repeatKeyIndexes), []string{"public.user_threads_dismissed"}}','"public.user_threads_unread", "public.issues_rank_order", "public.events_repo_project"}, repeatKeyIndexes), []string{"public.user_threads_dismissed"}}'),
('"public.user_threads_unread", "public.user_threads_dismissed"}, repeatKeyIndexes), []string{"public.issues_rank_order"}}','"public.user_threads_unread", "public.user_threads_dismissed", "public.events_repo_project"}, repeatKeyIndexes), []string{"public.issues_rank_order"}}'))
sub(S+'row_security_classes.go',
("// LockOrder is the table's place in the order in which one write takes the rows of several tables. The tables without\n// one come after the rest, by name.\n",
 "// LockOrder is the table's place in the order in which one write takes the rows of several tables. The tables without\n// one come after the rest, by name.\n//\n"
 "// OfRepository says that a row belongs to the project of its repository, which no relation records, so Parents does not name\n"
 "// it. Most such tables have no Parents at all, and code that reads empty Parents as \"the row names its own project\" is wrong\n"
 "// for them: storetest's namesItsOwnProject takes each for such a table, and RowSecurityClosingSQLForTest gives it no stamp.\n"))
sub(S+'migration_lock_forms_test.go',
("// A standingRelation is a table or view that a migration finds. root is itself, or the partitioned table that it belongs to.\ntype standingRelation struct {\n\troot        string\n\tpartitioned bool\n}\n",
 "// A standingRelation is a table or view that a migration finds. root is itself, or the partitioned table that it belongs to.\n// pointsTo are the tables that its foreign keys name.\ntype standingRelation struct {\n\troot        string\n\tpartitioned bool\n\tpointsTo    []string\n}\n"),
("		select c.relname, coalesce(root.relname, c.relname), c.relkind = 'p'\n","		select c.relname, coalesce(root.relname, c.relname), c.relkind = 'p',\n			array(select distinct r.relname::text from pg_constraint k join pg_class r on r.oid = k.confrelid where k.conrelid = c.oid and k.contype = 'f')\n"),
("[]any{&name, &relation.root, &relation.partitioned}","[]any{&name, &relation.root, &relation.partitioned, &relation.pointsTo}"),
("// most and while it holds no other, and then drop tables beside it, each of which it takes without a wait. A table that the\n// migration drops is not busy, whatever its name.\n",
 "// most and while it holds no other, and then drop tables that point to it, each of which it takes without a wait. A table that\n// the migration drops is not busy, whatever its name.\n"))
sub(S+'migration_lock_forms_generator_test.go',
("	for _, name := range l.idle {\n",
 "	for _, name := range slices.Sorted(maps.Keys(l.locks)) {\n		if busy != \"\" && name != busy && !slices.Contains(standing[name].pointsTo, busy) {\n			failures = append(failures, fmt.Sprintf(\"drops %s beside the busy table %s, to which it does not point\", name, busy))\n		}\n	}\n	for _, name := range l.idle {\n"),
("		{\"a table that is not busy, waited for, beside a table that it drops\",",
 "		{\"a busy table beside two tables that it drops, one of which does not point there\", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks, quiet_too in access exclusive mode nowait; drop table marks; drop table quiet_too`, \"drops quiet_too beside the busy table projects, to which it does not point\"},\n"
 "		{\"a table that is not busy, waited for, beside a table that it drops\","))
new='''package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
)

// TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks runs the step that a release before the drop still has for
// project_role_holder_marks. The control is the row with done_at alone: the fill then begins the step and misses the table.
func TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks(t *testing.T) {
	t.Parallel()
	const table = "project_role_holder_marks"
	database := openTestStore(t)
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	classes[table] = droppedTables[table]
	steps := slices.DeleteFunc(classes.keyFills(), func(fill keyFill) bool { return fill.table != table })
	if len(steps) != 1 {
		t.Fatalf("the earlier release's fill has %d steps over %s, want 1", len(steps), table)
	}
	if err := database.fillKeys(t.Context(), discardLog, classes, steps); err != nil {
		t.Fatalf("the earlier release's step over the dropped %s: %v", table, err)
	}
	changeRow(t, database, `update key_fills set started_at = null where table_name = $1`, table)
	if err := database.fillKeys(t.Context(), discardLog, classes, steps); !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Fatalf("control: with done_at alone the step ended with %v, want it to miss the table", err)
	}
}
'''
save(S+'drop_project_role_holder_marks_test.go',new)
open('e26.tsv','w').write(''.join(f'{p}\t{f}\n' for p,f in rows.items()))
