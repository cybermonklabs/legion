package store

import (
	"reflect"
	"testing"
)

// retiredMergeRowsVersion is the version of the migration this file tests, which deletes the
// queued outbox rows of the merged-into-base notice and the stacked carry read.
const retiredMergeRowsVersion = 20261223090502

// retiredMergeRowsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const retiredMergeRowsRelease = "the release that judges no merge by its base"

// retiredMergeRowsQueued is a row of each kind the release before queues that this release decodes
// no more, with a control beside each: a notice of a kind this release still decodes, and a row of
// another kind whose payload names the retired notice kind.
var retiredMergeRowsQueued = []string{
	`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('notice', 'LEGION-2', '{"kind":"pr-merged-into-base","role":"architect","reason":"pull request #42 merged into legion/LEGION-1"}', 0, now(), ''),
	('notice', 'LEGION-2', '{"kind":"pr-merged","role":"architect","reason":"pull request #42 merged at c0de"}', 0, now(), ''),
	('stacked_carry_read', 'LEGION-2', '{"repo":"acme/widgets","branch":"legion/LEGION-2","base":"legion/LEGION-1.b","after":"2026-12-22T03:00:00Z","commit":"c0de","number":45,"head":"h45"}', 0, now(), ''),
	('dispatch_message', 'LEGION-2', '{"kind":"pr-merged-into-base"}', 0, now(), '')`,
}

// retiredMergeRowsKept is the outbox after the migration: the two controls alone.
var retiredMergeRowsKept = []string{"notice pr-merged", "dispatch_message pr-merged-into-base"}

// queuedKinds is each outbox row's kind and payload kind, in queue order.
const queuedKinds = `select kind || ' ' || coalesce(payload->>'kind', '') from outbox order by id`

// This migration deletes each queued notice of kind pr-merged-into-base and each queued
// stacked_carry_read row, which this release decodes no more, so no such row fails at every
// attempt and holds its lane. It keeps every other row, and the columns and indexes the release
// before reads and writes of a merge into another issue's branch and of a production check's
// stacked wait, with the values they hold. The controls are the rows of the release before that
// this release decodes, and the columns and indexes before the migration: a migration that deleted
// too much, or dropped what the release before reads, fails on them.
func TestTheRetiredMergeRowsLeaveTheOutbox(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, retiredMergeRowsVersion-1)
	legacy := []struct{ table, column string }{
		{"pull_requests", "merged_into_issue_base"}, {"pull_requests", "stacked_check_base"}, {"pull_requests", "stacked_check_after"},
	}
	for _, c := range legacy {
		if columnShape(t, store, c.table, c.column) == "" {
			t.Fatalf("%s.%s is absent before the migration; this test would pass while keeping nothing", c.table, c.column)
		}
	}
	const indexes = `select coalesce(to_regclass('pull_requests_stacked_on_base')::text, '') || ' ' ||
		coalesce(to_regclass('pull_requests_stacked_check_wait')::text, '')`
	indexesBefore := rowsAsText(t, store, indexes)
	if !reflect.DeepEqual(indexesBefore, []string{"pull_requests_stacked_on_base pull_requests_stacked_check_wait"}) {
		t.Fatalf("the stacked indexes before the migration = %q, want both; this test would pass while keeping neither", indexesBefore)
	}
	execAll(t, store, retiredMergeRowsQueued...)
	if got, want := rowsAsText(t, store, queuedKinds), []string{"notice pr-merged-into-base", "notice pr-merged", "stacked_carry_read ",
		"dispatch_message pr-merged-into-base"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox before the migration = %q, want %q: nothing to compare", got, want)
	}

	if applied := migrateThrough(t, store, retiredMergeRowsVersion); applied != 1 {
		t.Fatalf("migrate through the retired merge rows applied %d migrations, want this one", applied)
	}
	if got := rowsAsText(t, store, queuedKinds); !reflect.DeepEqual(got, retiredMergeRowsKept) {
		t.Errorf("the outbox after the migration = %q, want %q: only the retired notice and the stacked carry read go", got, retiredMergeRowsKept)
	}
	for _, c := range legacy {
		if columnShape(t, store, c.table, c.column) == "" {
			t.Errorf("%s.%s after the migration is gone, want it kept for the release before", c.table, c.column)
		}
	}
	if got := rowsAsText(t, store, indexes); !reflect.DeepEqual(got, indexesBefore) {
		t.Errorf("the stacked indexes after the migration = %q, want %q kept for the release before", got, indexesBefore)
	}
}

func TestTheCutoverOpensPendingProductionChecksForDoneIssues(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, retiredMergeRowsVersion-1)
	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, dispatch_status)
		select issue, issue, 'LEGION', 'test issue', phase, 4, status, 'A', 1, status
		from (values ('LEGION-2','done','done'), ('LEGION-3','done','done'), ('LEGION-4','verifying','verifying'),
			('LEGION-5','done','done'), ('LEGION-6','done','backlog')) as test(issue, phase, status)`,
		`update issues set merge_number = case key when 'LEGION-2' then 42 else 48 end,
			merge_repo = 'acme/widgets' where key in ('LEGION-2', 'LEGION-3')`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-2', 4, 1, 'owner', 'artifact', 'legion-legion-legion-2-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, needs)
			values ('LEGION-2',4,'first',1,'Prepare the work.','done','{}'),
			('LEGION-2',4,'finish',1,'Finish the work.','done','{first}')`,
		`insert into pull_requests (issue, repo, number, branch, base, state, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, merge_sha,
			stacked_check_base, stacked_check_after)
		select issue, 'acme/widgets', number, 'legion/' || issue, 'legion/LEGION-9', 'merged', 'head', now(),
			'[]', 0, 0, '[]', generation, '', '', 'merge-' || number,
			case when pending then 'legion/LEGION-9' else '' end, case when pending then now() end
		from (values ('LEGION-2',41,true,4), ('LEGION-2',42,true,4), ('LEGION-3',43,true,4),
			('LEGION-3',48,true,4), ('LEGION-4',44,true,4),
			('LEGION-5',45,false,4), ('LEGION-6',46,true,3)) as test(issue, number, pending, generation)`,
		`insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at,
			role, looks, look_open, opened_generation, generation)
		values ('LEGION-3','LEGION','LEGION-3','acme/widgets',43,'merge-43',now(),now() + interval '1 day',
			'tester',2,true,4,4)`)
	const checks = `select concat_ws(' ', issue, pr_number, merge_sha, role, looks, look_open, generation,
		opened_generation, coalesce(look_id, 'no-id'), coalesce(nullif(task, ''), 'no-task'),
		extract(epoch from bound_at - opened_at)::bigint)
		from production_checks where closed_at is null order by issue, opened_at`
	const existing = "LEGION-3 43 merge-43 tester 2 t 4 4 no-id no-task 86400"
	if got, want := rowsAsText(t, store, checks), []string{existing}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before migration: open production checks = %q, want only %q", got, want)
	}
	migrateThrough(t, store, retiredMergeRowsVersion)
	const opened = "LEGION-2 42 merge-42 tester 1 t 4 4 no-id finish 1209600" // 336 hours
	if got, want := rowsAsText(t, store, checks), []string{opened, existing}; !reflect.DeepEqual(got, want) {
		t.Errorf("after migration: open production checks = %q, want %q", got, want)
	}
	const deadlines = `select concat_ws(' ', o.issue, o.kind, coalesce(o.payload->>'look', '-'),
		(o.payload->>'openedAt')::timestamptz = c.opened_at, extract(epoch from o.next_at - c.opened_at)::bigint,
		case when o.kind = 'check_bound' then o.next_at = c.bound_at end)
		from outbox o join production_checks c on c.issue = o.issue order by o.issue, o.kind`
	if got, want := rowsAsText(t, store, deadlines),
		[]string{"LEGION-2 check_bound - t 1209600 t", "LEGION-2 check_look 1 t 7200"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after migration: scheduled deadlines = %q, want %q", got, want)
	}
	const pending = `select concat_ws(' ', issue, number) from pull_requests where stacked_check_after is not null order by issue, number`
	if got, want := rowsAsText(t, store, pending), []string{"LEGION-3 43", "LEGION-3 48", "LEGION-4 44", "LEGION-6 46"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after migration: remaining waits = %q, want %q", got, want)
	}
}

func TestTheCutoverReopensAmbiguousMergeReads(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, retiredMergeRowsVersion-1)
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('merge_read','LEGION-2','{"issue":"LEGION-2","generation":1,"requester":"architect","request":"check merge",
			"progress":{"stage":"candidates","state":"unread","attempts":8,"refreshes":1,"candidates":[
				{"repo":"acme/widgets","number":42,"source":"link","answer":{"merged":true,"names":false}},
				{"repo":"acme/widgets","number":43,"source":"cleared","answer":{"merged":true,"names":false}},
				{"repo":"acme/widgets","number":44,"source":"link","answer":{"merged":true,"names":true}},
				{"repo":"acme/widgets","number":45,"source":"link","answer":{"merged":false,"names":false}}]}}',
			0,now()+interval '1 day',''),
		('merge_read','LEGION-3','{"issue":"LEGION-3","generation":1,"requester":"architect","request":"check merge",
			"progress":{"stage":"candidates","state":"unread","candidates":[
				{"repo":"acme/widgets","number":46,"source":"link","answer":{"merged":false,"names":false}}]}}',
			0,now()+interval '1 day','')`)
	const progress = `select issue || ' ' || concat_ws(' ', coalesce(payload#>>'{progress,state}', 'reading'),
		next_at <= now(), (select string_agg(
			(c->>'number') || ':' || coalesce((c->'answer'->>'merged') || ',' || (c->'answer'->>'names'), 'unread'),
			' ' order by ord) from jsonb_array_elements(payload#>'{progress,candidates}') with ordinality as candidates(c, ord)))
		from outbox order by issue`
	const unaffected = "LEGION-3 unread f 46:false,false"
	if got, want := rowsAsText(t, store, progress), []string{
		"LEGION-2 unread f 42:true,false 43:true,false 44:true,true 45:false,false", unaffected,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before migration: merge reads = %q, want %q", got, want)
	}
	migrateThrough(t, store, retiredMergeRowsVersion)
	if got, want := rowsAsText(t, store, progress), []string{
		"LEGION-2 reading t 42:unread 43:unread 44:true,true 45:false,false", unaffected,
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("after migration: merge reads = %q, want %q", got, want)
	}
	const counters = `select concat_ws(' ', payload->>'request', payload#>>'{progress,stage}',
		payload#>>'{progress,attempts}', payload#>>'{progress,refreshes}') from outbox where issue = 'LEGION-2'`
	if got, want := rowsAsText(t, store, counters), []string{"check merge candidates 8 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after migration: remaining progress = %q, want %q", got, want)
	}
}

// The migration's way back (migrations.WayBack) leaves
// the schema the release before runs, since the migration changes none, and deletes the version
// row: it runs twice with no error. A deleted row does not come back. The roll forward runs the
// migration again, which deletes the retired rows the release before queued in the meantime.
//
// The faults it catches are a header whose way back is not its last paragraph, which runs the
// header's prose as SQL; a way back that leaves the version row, so the roll forward deletes no row
// the release before queued; and a way back that changes the schema.
func TestTheRetiredMergeRowsWayBackRestoresTheReleaseBefore(t *testing.T) {
	t.Parallel()
	before := emptyStore(t)
	migrateThrough(t, before, retiredMergeRowsVersion-1)
	shapeBefore := schemaShape(t, before)

	store := emptyStore(t)
	migrateThrough(t, store, retiredMergeRowsVersion)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, retiredMergeRowsVersion, retiredMergeRowsRelease))
		if got := timesRecorded(t, store, retiredMergeRowsVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shapeBefore) {
		extra, missing := shapeDiff(got, shapeBefore)
		t.Fatalf("the schema after the way back differs from the release before's: extra %q; missing %q", extra, missing)
	}
	execAll(t, store, retiredMergeRowsQueued...)
	if applied := migrateThrough(t, store, retiredMergeRowsVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations; want this one", applied)
	}
	if got := rowsAsText(t, store, queuedKinds); !reflect.DeepEqual(got, retiredMergeRowsKept) {
		t.Errorf("the outbox after the roll forward = %q, want %q: the rows the release before queued are deleted again", got, retiredMergeRowsKept)
	}
}
