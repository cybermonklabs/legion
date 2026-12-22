package store

import "testing"

func TestFaultsRecordedBeforeTheUpgradeAreQueuedOnce(t *testing.T) {
	t.Parallel()
	const version = 20261222115315
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	ctx := t.Context()
	_, err := st.Pool().Exec(ctx, `insert into operator_faults (project, issue, kind, dedupe, evidence, opened_at) values
		('LEGION', 'LEGION-41', 'workspace-no-reader', 'old:workspace', '{"reason":"A pod needs consent."}', '2020-01-01 00:00:00+00'),
		('OTHER', 'OTHER', 'intake-gave-up', 'old:give-up', '{"count":2}', '2020-01-02 00:00:00+00')`)
	if err != nil {
		t.Fatal(err)
	}
	queued := func() int {
		t.Helper()
		var total int
		if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'operator_notice'`).Scan(&total); err != nil {
			t.Fatal(err)
		}
		return total
	}
	if got := queued(); got != 0 {
		t.Fatalf("before the upgrade %d operator notices are queued; want none", got)
	}
	migrateThrough(t, st, version)
	if got := queued(); got != 2 {
		t.Fatalf("after the upgrade %d operator notices are queued; want two", got)
	}
	var matched int
	if err := st.Pool().QueryRow(ctx, `select count(*) from operator_faults f join outbox o
		on o.project = f.project and o.issue = f.issue and o.payload = jsonb_build_object('faultId', f.id)
		where o.kind = 'operator_notice' and o.next_at <= now()`).Scan(&matched); err != nil || matched != 2 {
		t.Fatalf("%d of two historical faults have due notices on their own projects: %v", matched, err)
	}
	if _, err := st.Pool().Exec(ctx, `delete from outbox where kind = 'operator_notice' and project = 'LEGION'`); err != nil {
		t.Fatal(err)
	}
	// An older daemon can still write the original fault record after another project migrates the DB.
	if _, err := st.Pool().Exec(ctx, `insert into operator_faults (project, issue, kind, dedupe, evidence, opened_at)
		values ('ROLL', 'ROLL-1', 'workspace-no-reader', 'mixed:workspace', '{"reason":"The reader did not answer."}', now())`); err != nil {
		t.Fatal(err)
	}
	var rolled int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'operator_notice' and project = 'ROLL'`).Scan(&rolled); err != nil || rolled != 1 {
		t.Fatalf("an older writer has %d pending notices after the upgrade; want one (%v)", rolled, err)
	}
	if applied := migrateThrough(t, st, version); applied != 0 {
		t.Fatalf("restart applied %d migrations; want none", applied)
	}
	if got := queued(); got != 2 {
		t.Fatalf("restart left %d operator notices; want one undelivered historical fault and one new fault", got)
	}
}
