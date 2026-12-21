package store

import (
	"reflect"
	"slices"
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
		('LEGION-825', 'LEGION-825', 'LEGION', 'Gate opened but no work started', 'admitted', 1, 'in_progress', 'E', 1),
		('LEGION-826', 'LEGION-826', 'LEGION', 'Still waiting for its design gate', 'admitted', 1, 'in_progress', 'F', 1),
		('LEGION-827', 'LEGION-827', 'LEGION', 'Readmitted after an older task start', 'admitted', 2, 'in_progress', 'G', 1),
		('LEGION-828', 'LEGION-828', 'LEGION', 'Readmitted after an older run', 'admitted', 2, 'in_progress', 'H', 1)`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, role, entry, branch)
		values ('LEGION-822', 2, 'default', 'step', 1, 1, 'legion-legion-legion-822-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-822'),
		('LEGION-827', 1, 'default', 'step', 1, 1, 'legion-legion-legion-827-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-827')`,
		`insert into run_retros (issue, generation, tree, started_at) values
		('LEGION-824', 1, 'LEGION-824', now()),
		('LEGION-828', 1, 'LEGION-828', now())`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened) values
		('LEGION-825', 'spec', 'doc-825', 1, 1, true),
		('LEGION-826', 'spec', 'doc-826', 1, 1, true),
		('LEGION-826', 'criteria', 'criteria-826', 1, null, false)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const marked = `select key from issues where work_start is not null order by key`
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821", "LEGION-822", "LEGION-824"}; !reflect.DeepEqual(got, want) {
		t.Errorf("work started for %q, want %q", got, want)
	}

	execAll(t, st, `update design_gates set approved_version = 1, ever_opened = true where issue = 'LEGION-826' and step = 'criteria'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, `select key from issues where key = 'LEGION-826' and work_start is not null`); len(got) != 0 {
		t.Errorf("a gate opened after the upgrade: %q took a legacy receipt", got)
	}

	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-825', '{"op":"start","role":"architect","childDesign":true}', 0, now(), ''),
		('notice', 'LEGION-825', '{"kind":"design-report-needed"}', 0, now(), ''),
		('notice', 'LEGION-825', '{"kind":"phase-finished"}', 0, now(), '')`,
		`insert into processed_events (source, event_id) values
		('design-report-needed', 'LEGION-825:1'), ('dispatch', 'LEGION-825:1')`)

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
	var keptStart bool
	if err := st.Pool().QueryRow(ctx, `select payload = '{"op":"start","role":"architect"}'::jsonb
		from outbox where kind = 'supervise' and issue = 'LEGION-825'`).Scan(&keptStart); err != nil || !keptStart {
		t.Errorf("rollback kept the queued supervise start without childDesign = %t (%v), want true", keptStart, err)
	}
	if got, want := rowsAsText(t, st, `select payload->>'kind' from outbox where kind = 'notice' and issue = 'LEGION-825' order by id`), []string{"phase-finished"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rollback leaves notices %q, want only %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select source from processed_events where event_id = 'LEGION-825:1' order by source`), []string{"dispatch"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rollback leaves processed event sources %q, want only %q", got, want)
	}
	execAll(t, st, `update issues set phase = 'planning' where key = 'LEGION-823'`,
		`update design_gates set latest_version = 2 where issue = 'LEGION-825' and step = 'spec'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821", "LEGION-822", "LEGION-823", "LEGION-824"}; !reflect.DeepEqual(got, want) {
		t.Errorf("work started before the second upgrade for %q, want %q", got, want)
	}
}

func TestWorkStartUpgradeReadsLegacyStepGenerations(t *testing.T) {
	t.Parallel()
	const version = 20261221081849
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	current := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
	if current < 0 {
		t.Fatalf("no work-start migration at %d", version)
	}
	step := all[current]
	st := emptyStore(t)
	before := slices.DeleteFunc(all[:current], notOnMain)
	if _, err := st.migrate(t.Context(), before); err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-821', 'LEGION-821', 'LEGION', 'Current step start', 'admitted', 2, 'in_progress', 'A', 1),
		('LEGION-822', 'LEGION-822', 'LEGION', 'Older step start', 'admitted', 2, 'in_progress', 'B', 1),
		('LEGION-823', 'LEGION-823', 'LEGION', 'Start of unknown generation', 'admitted', 2, 'in_progress', 'C', 1)`,
		`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record) values
		('LEGION-821', 'default', 'step', 1, 1, 'legion-legion-legion-821-planner', now(), 'ended', '{"generation":2}'),
		('LEGION-822', 'default', 'step', 1, 1, 'legion-legion-legion-822-planner', now(), 'ended', '{"generation":1}'),
		('LEGION-823', 'default', 'step', 1, 1, 'legion-legion-legion-823-planner', now(), 'ended', null)`)
	if _, err := st.migrate(t.Context(), []migrations.Migration{step}); err != nil {
		t.Fatal(err)
	}
	const marked = `select key from issues where work_start is not null order by key`
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821"}; !reflect.DeepEqual(got, want) {
		t.Errorf("legacy step starts gave receipts to %q, want %q", got, want)
	}
}
