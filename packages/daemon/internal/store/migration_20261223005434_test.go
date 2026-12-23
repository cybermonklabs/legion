package store

import (
	"reflect"
	"testing"
)

// retiredMergeRowsVersion is the version of the migration this file tests, which deletes the
// queued outbox rows of the merged-into-base notice and the stacked carry read.
const retiredMergeRowsVersion = 20261223005434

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

// 20261223005434 deletes each queued notice of kind pr-merged-into-base and each queued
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

// The way back of 20261223005434, the last paragraph of its header (migrations.WayBack), leaves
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
