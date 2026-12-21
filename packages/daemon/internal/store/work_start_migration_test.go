package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestWorkStartUpgradeKeepsStartedIssues(t *testing.T) {
	t.Parallel()
	const migration = 20261221081849
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, migration-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-821', 'LEGION-821', 'LEGION', 'Started by phase', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-822', 'LEGION-822', 'LEGION', 'Started by task', 'admitted', 2, 'in_progress', 'B', 1),
		('LEGION-823', 'LEGION-823', 'LEGION', 'No work yet', 'admitted', 1, 'in_progress', 'C', 1),
		('LEGION-824', 'LEGION-824', 'LEGION', 'Started by its child', 'admitted', 1, 'in_progress', 'D', 1),
		('LEGION-825', 'LEGION-825', 'LEGION', 'Released by its design gate', 'admitted', 1, 'in_progress', 'E', 1),
		('LEGION-826', 'LEGION-826', 'LEGION', 'Still waiting for its design gate', 'admitted', 1, 'in_progress', 'F', 1)`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, role, entry, branch)
		values ('LEGION-822', 1, 'default', 'step', 1, 1, 'legion-legion-legion-822-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-822')`,
		`insert into run_retros (issue, generation, tree, started_at) values ('LEGION-824', 1, 'LEGION-824', now())`,
		// The spec approval alone did not release LEGION-826: its criteria were registered before that approval.
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened) values
		('LEGION-825', 'spec', 'doc-825', 1, 1, true),
		('LEGION-826', 'spec', 'doc-826', 1, 1, true),
		('LEGION-826', 'criteria', 'criteria-826', 1, null, false)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const marked = `select key from issues where work_start is not null order by key`
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821", "LEGION-822", "LEGION-824", "LEGION-825"}; !reflect.DeepEqual(got, want) {
		t.Errorf("work started for %q, want %q", got, want)
	}

	wayBack, err := migrations.WayBack(migration)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, st, wayBack)
	var hasReceiptColumn bool
	if err := st.Pool().QueryRow(ctx, `select exists (
		select 1 from information_schema.columns
		where table_schema = current_schema() and table_name = 'issues' and column_name = 'work_start'
	)`).Scan(&hasReceiptColumn); err != nil || hasReceiptColumn {
		t.Fatalf("work-start column after rollback = %t (%v), want absent", hasReceiptColumn, err)
	}
	execAll(t, st, `update issues set phase = 'planning' where key = 'LEGION-823'`,
		// A new spec version closes the gate without taking back the earlier start.
		`update design_gates set latest_version = 2 where issue = 'LEGION-825' and step = 'spec'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821", "LEGION-822", "LEGION-823", "LEGION-824", "LEGION-825"}; !reflect.DeepEqual(got, want) {
		t.Errorf("work started before the second upgrade for %q, want %q", got, want)
	}
}
