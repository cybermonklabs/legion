package store

import (
	"reflect"
	"testing"
)

const unownedReleaseRemovedVersion = 20261224115059

func TestTheUpgradeDropsEveryQueuedReleaseRowAndTheReleaseTables(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, unownedReleaseRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'LEGION-2', 'implementing', 1, 'in_progress', 'B', 1, 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(11, 'issue_bundle', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":1,"launcher":true,"podUid":"pod-a"}', 0, now(), ''),
		(12, 'issue_release', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":1,"podUid":"pod-a"}', 0, now(), ''),
		(13, 'issue_bundle', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1,"launcher":true,"close":true}', 0, now(), ''),
		(14, 'issue_bundle', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1,"role":"planner","closeRoles":["planner"]}', 0, now(), ''),
		(15, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), '')`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox))`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind, committed, teardown)
		values ('legion', 'LEGION-1', 1, 11, 12, 12, 0, '', 'unowned', true, 'reached')`,
		`insert into pod_releases (project, issue, generation, at, issue_release_id)
		select 'legion', 'LEGION-1', 1, now(), id from issue_releases`)

	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade the store: %v", err)
	}

	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`),
		[]string{"13 issue_bundle", "14 issue_bundle", "15 supervise"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the outbox holds %q, want %q: no queued release teardown and no workspace check of a release, "+
			"and every left pod's close check and other row kept", got, want)
	}
	const tables = `select coalesce(to_regclass('issue_releases')::text, 'none') || ' ' ||
		coalesce(to_regclass('pod_releases')::text, 'none') || ' ' || coalesce(to_regclass('issue_release_worker_sessions')::text, 'none')`
	if got, want := rowsAsText(t, st, tables), []string{"none none none"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the release tables are %q, want %q: nothing reads them", got, want)
	}
}
