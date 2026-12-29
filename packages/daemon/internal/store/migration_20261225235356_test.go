package store

import (
	"reflect"
	"strings"
	"testing"
)

const unownedReleaseRemovedVersion = 20261225235356

func TestTheUpgradeRequiresReleaseSettlementBeforeDroppingReleaseTables(t *testing.T) {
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
		select 'legion', 'LEGION-1', 1, now(), id from issue_releases`,
		`insert into issue_release_worker_sessions (issue_release_id, claim, role, session)
		select id, 'legion-legion-legion-1-implementer', 'implementer', 'ses_pending' from issue_releases`)

	assertAutomaticReleaseRefusal(t, st, "20261225235356")
}

func TestTheUpgradeArchivesSettledPodReleaseReceiptsBeforeDroppingTheTables(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, unownedReleaseRemovedVersion-1)
	execAll(t, st, `alter default privileges grant select on tables to public, pg_signal_backend`)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'LEGION-2', 'implementing', 1, 'in_progress', 'B', 1, 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(13, 'issue_bundle', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1,"launcher":true,"close":true}', 0, now(), ''),
		(14, 'issue_bundle', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1,"role":"planner","closeRoles":["planner"]}', 0, now(), ''),
		(15, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), '')`,
		`insert into pod_releases (id, project, issue, generation, roles, at, bundle_bytes, issue_release_id, claims) values
		(7, 'legion', 'LEGION-1', 3, 'implementer', '2000-01-01T12:00:00Z', 117, 9, 'legion-legion-legion-1-implementer'),
		(8, 'other', 'OTHER-9', 4, 'architect', '2000-01-02T12:00:00Z', 82, null, 'legion-other-other-9-architect')`)
	const source = `select row_to_json(r)::text from pod_releases r order by id`
	const archive = `select row_to_json(r)::text from pod_releases_archive r order by id, at`
	const versions = `select version::text from schema_version order by version`
	const outbox = `select row_to_json(o)::text from outbox o order by id`
	receipts := rowsAsText(t, st, source)
	if len(receipts) != 2 {
		t.Fatalf("expected both settled receipts, got %q", receipts)
	}
	beforeVersions, beforeOutbox := rowsAsText(t, st, versions), rowsAsText(t, st, outbox)

	// A failed drop must roll back both the archive and the version record.
	execAll(t, st, `create view pod_release_drop_blocker as select id from pod_releases`)
	const defaultReaderGrants = `select count(distinct a.grantee)::text
		from pg_catalog.pg_class c cross join lateral pg_catalog.aclexplode(c.relacl) a
		where c.oid = $1::regclass and a.privilege_type = 'SELECT'
		  and a.grantee in (0, 'pg_signal_backend'::regrole::oid)`
	if got := rowsAsText(t, st, defaultReaderGrants, "pod_release_drop_blocker"); !reflect.DeepEqual(got, []string{"2"}) {
		t.Fatalf("default read grants on the control view = %q, want both grants", got)
	}
	if applied, err := st.Migrate(t.Context()); applied != 0 || err == nil || !strings.Contains(err.Error(), "cannot drop table pod_releases") {
		t.Fatalf("upgrade with a dependent view: applied=%d err=%v, want the drop to fail", applied, err)
	}
	if got := rowsAsText(t, st, `select (to_regclass('pod_releases_archive') is null)::text`); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("archive after the failed drop = %q, want it absent", got)
	}
	if !reflect.DeepEqual(rowsAsText(t, st, source), receipts) ||
		!reflect.DeepEqual(rowsAsText(t, st, versions), beforeVersions) ||
		!reflect.DeepEqual(rowsAsText(t, st, outbox), beforeOutbox) {
		t.Fatal("failed drop changed the receipts, version history, or outbox")
	}
	execAll(t, st, `drop view pod_release_drop_blocker`)
	migrateThrough(t, st, unownedReleaseRemovedVersion)
	if got := rowsAsText(t, st, archive); !reflect.DeepEqual(got, receipts) {
		t.Fatalf("archived receipts = %q, want %q", got, receipts)
	}
	if got := rowsAsText(t, st, defaultReaderGrants, "pod_releases_archive"); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("default read grants on the audit archive = %q, want zero", got)
	}
	if got := rowsAsText(t, st, outbox); !reflect.DeepEqual(got, beforeOutbox) {
		t.Fatalf("the release migration changed the kept outbox rows: %q", got)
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

	if err := runWayBack(t, st, wayBackOf(t, unownedReleaseRemovedVersion, "automatic release removal")); err != nil {
		t.Fatal(err)
	}
	execAll(t, st,
		`insert into pod_releases select * from pod_releases_archive where id = 7`,
		`insert into pod_releases (id, project, issue, generation, roles, at, bundle_bytes, issue_release_id, claims) values
		(8, 'other', 'OTHER-9', 4, 'architect', '2000-01-03T12:00:00Z', 82, null, 'legion-other-other-9-architect')`)
	reusedID := rowsAsText(t, st, `select row_to_json(r)::text from pod_releases r where id = 8`)
	if len(reusedID) != 1 || reusedID[0] == receipts[1] {
		t.Fatalf("reused ID fixture must have one different receipt, got %q", reusedID)
	}
	migrateThrough(t, st, unownedReleaseRemovedVersion)
	if got, want := rowsAsText(t, st, archive), append(receipts, reusedID[0]); !reflect.DeepEqual(got, want) {
		t.Fatalf("archived receipts after the way back and upgrade = %q, want %q", got, want)
	}
}
