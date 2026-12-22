package store

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const firstPlanSettlementsVersion = 20261222132027

func TestFirstPlanSettlementUpgradeDistinguishesSelectionFromRegistration(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, firstPlanSettlementsVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-821', 'LEGION-821', 'LEGION', 'Registered only', 'admitted', 2, 'in_progress', 'A', 1),
		('LEGION-822', 'LEGION-822', 'LEGION', 'Selected a default plan', 'admitted', 2, 'in_progress', 'B', 1),
		('LEGION-823', 'LEGION-823', 'LEGION', 'Started an owner plan', 'implementing', 2, 'in_progress', 'C', 1),
		('LEGION-824', 'LEGION-824', 'LEGION', 'Reported design in the previous generation', 'admitted', 3, 'in_progress', 'D', 1),
		('LEGION-825', 'LEGION-825', 'LEGION', 'Closed after a child ran', 'done', 2, 'done', 'E', 1),
		('LEGION-826', 'LEGION-826', 'LEGION', 'Reserved a task branch', 'admitted', 2, 'in_progress', 'F', 1),
		('LEGION-827', 'LEGION-827', 'LEGION', 'Kept the owner plan despite the default draw', 'admitted', 2, 'in_progress', 'G', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
		('LEGION-821', 0, 1, 'owner', 'doc-821', 'legion-legion-legion-821-architect', '2026-12-21'),
		('LEGION-821', 2, 1, 'owner', 'doc-821', 'legion-legion-legion-821-architect', '2026-12-22'),
		('LEGION-822', 2, 0, 'default', '', '', '2026-12-22'),
		('LEGION-823', 2, 1, 'owner', 'doc-823', 'legion-legion-legion-823-architect', '2026-12-22'),
		('LEGION-824', 2, 1, 'owner', 'doc-824', 'legion-legion-legion-824-architect', '2026-12-22'),
		('LEGION-825', 2, 0, 'default', '', '', '2026-12-22'),
		('LEGION-826', 2, 1, 'owner', 'doc-826', 'legion-legion-legion-826-architect', '2026-12-22'),
		('LEGION-827', 2, 1, 'owner', 'doc-827', 'legion-legion-legion-827-architect', '2026-12-22')`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position) values
		('LEGION-821', 0, 'a', 1, 'Build it.', 'waiting', '', 0),
		('LEGION-821', 2, 'a', 1, 'Build it.', 'waiting', '', 0),
		('LEGION-822', 2, 'default', 0, 'The project''s default steps.', 'waiting', '', 0),
		('LEGION-823', 2, 'a', 1, 'Build it.', 'running', 'step', 1),
		('LEGION-824', 2, 'a', 1, 'Build it.', 'waiting', '', 0),
		('LEGION-825', 2, 'default', 0, 'The project''s default steps.', 'waiting', '', 0),
		('LEGION-826', 2, 'a', 1, 'Build it.', 'waiting', '', 0),
		('LEGION-827', 2, 'a', 1, 'Build it.', 'waiting', '', 0)`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, role, entry, branch)
		values ('LEGION-823', 2, 'a', 'step', 1, 1, 'legion-legion-legion-823-implementer', now(), 'open', 'implementer', 1, 'legion/LEGION-823')`,
		`insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent)
		values ('LEGION-825', 2, 'LEGION-825', '2026-12-21', '2026-12-22', '2026-12-22', '2026-12-23', 'legion-legion-legion-825-retro')`,
		`update plan_tasks set branch = 'legion/LEGION-826' where issue = 'LEGION-826'`,
		`insert into experiment_owner_plan_selections (issue_key, generation) values ('LEGION-827', 2)`,
		`update issues set work_start = '{"at":"2026-12-22T01:00:00Z","generation":2}' where key = 'LEGION-821'`,
		`update issues set work_start = '{"at":"2026-12-22T01:00:00Z","generation":2,"claim":"legion-legion-legion-824-architect","session":"ses_architect","summary":"Build it.","report":"{\"summary\":\"Build it.\"}"}'
		where key = 'LEGION-824'`)
	if applied := migrateThrough(t, st, firstPlanSettlementsVersion); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want the settlement migration alone", applied)
	}
	got := rowsAsText(t, st, `select issue || '/' || generation from first_plan_settlements order by issue, generation`)
	want := []string{"LEGION-822/2", "LEGION-823/2", "LEGION-824/2", "LEGION-826/2", "LEGION-827/2"}
	if !slices.Equal(got, want) {
		t.Errorf("backfilled settlements = %q, want %q", got, want)
	}
}

func TestWorkStartUpgradeKeepsStartedIssues(t *testing.T) {
	t.Parallel()
	const migration = 20261221215755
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
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, next_change) values
		('LEGION-831', 'LEGION-831', 'LEGION', 'Earlier run started before this next change', 'admitted', 2, 'in_progress', 'K', 1, 2)`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, role, entry, branch)
		values ('LEGION-822', 2, 'default', 'step', 1, 1, 'legion-legion-legion-822-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-822'),
		('LEGION-827', 1, 'default', 'step', 1, 1, 'legion-legion-legion-827-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-827')`,
		`insert into run_retros (issue, generation, tree, started_at) values
		('LEGION-824', 1, 'LEGION-824', now()),
		('LEGION-828', 1, 'LEGION-828', now()),
		('LEGION-831', 1, 'LEGION-831', now())`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened) values
		('LEGION-825', 'spec', 'doc-825', 1, 1, true),
		('LEGION-826', 'spec', 'doc-826', 1, 1, true),
		('LEGION-826', 'criteria', 'criteria-826', 1, null, false)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const marked = `select key from issues where work_start is not null order by key`
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821", "LEGION-822", "LEGION-824", "LEGION-831"}; !reflect.DeepEqual(got, want) {
		t.Errorf("work started for %q, want %q", got, want)
	}

	execAll(t, st, `update design_gates set approved_version = 1, ever_opened = true where issue = 'LEGION-826' and step = 'criteria'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, `select key from issues where key = 'LEGION-826' and work_start is not null`); len(got) != 0 {
		t.Errorf("a gate opened after the upgrade: %q took a legacy receipt", got)
	}

	execAll(t, st, `insert into issues (key, tree, project, title, parent, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-829', 'LEGION-825', 'LEGION', 'Design start queued', 'LEGION-825', 'admitted', 1, 'in_progress', 'I', 1),
		('LEGION-830', 'LEGION-825', 'LEGION', 'Design task delivered', 'LEGION-825', 'admitted', 1, 'in_progress', 'J', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-830-architect', 'legion', 'LEGION-825', 'LEGION-830', 'architect', 1, 'ses_child', '', 'ready', 0, 0, 0, 0),
		('legion-legion-legion-825-architect', 'legion', 'LEGION-825', 'LEGION-825', 'architect', 1, 'ses_root', '', 'ready', 0, 0, 0, 0)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, generation, queued_at, delivered_at, role) values
		('legion-legion-legion-830-architect', 'child-design:outbox:17',
			'Design report: Own the design of LEGION-830. Report the completed design with handoff_complete and design_complete: true.', 1, now(), now(), 'architect'),
		('legion-legion-legion-825-architect', 'outbox:18', 'Continue the existing task.', 1, now(), now(), 'architect')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-829', '{"op":"start","tree":"LEGION-825","role":"architect","generation":1,"childDesign":true,"task":"Design report: Own the design of LEGION-829. Report the completed design with handoff_complete and design_complete: true."}', 0, now(), ''),
		('supervise', 'LEGION-825', '{"op":"start","tree":"LEGION-825","role":"architect","generation":1}', 0, now(), ''),
		('notice', 'LEGION-825', '{"kind":"design-report-needed"}', 0, now(), ''),
		('notice', 'LEGION-825', '{"kind":"phase-finished"}', 0, now(), '')`,
		`insert into processed_events (source, event_id) values
		('design-report-needed', 'LEGION-825:1'),
		('design-report-needed:LEGION-825', '1:2:ses_root'),
		('design-report-needed-other', 'LEGION-825:1'),
		('dispatch', 'LEGION-825:1')`)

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
	if got := rowsAsText(t, st, `select payload::text from outbox where kind = 'supervise' and issue = 'LEGION-829'`); len(got) != 0 {
		t.Errorf("rollback left a design-only start queued: %q", got)
	}
	var keptStart bool
	if err := st.Pool().QueryRow(ctx, `select payload = '{"op":"start","tree":"LEGION-825","role":"architect","generation":1}'::jsonb
		from outbox where kind = 'supervise' and issue = 'LEGION-825'`).Scan(&keptStart); err != nil || !keptStart {
		t.Errorf("rollback kept the compatible queued supervise start = %t (%v), want true", keptStart, err)
	}
	const pending = `select concat_ws('|', d.delivery_id, c.session, d.task,
		(d.delivered_at is not null)::text, (d.confirmed_at is null)::text)
		from pending_task_deliveries d join claims c on c.token = d.claim_token order by d.delivery_id`
	if got, want := rowsAsText(t, st, pending), []string{
		"child-design:outbox:17|ses_child||true|true",
		"outbox:18|ses_root|Continue the existing task.|true|true",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("rollback left pending deliveries %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select payload->>'kind' from outbox where kind = 'notice' and issue = 'LEGION-825' order by id`), []string{"phase-finished"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rollback leaves notices %q, want only %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select source from processed_events where event_id in ('LEGION-825:1', '1:2:ses_root') order by source`), []string{"design-report-needed-other", "dispatch"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rollback leaves processed event sources %q, want only %q", got, want)
	}
	execAll(t, st, `update issues set phase = 'planning' where key = 'LEGION-823'`,
		`update design_gates set latest_version = 2 where issue = 'LEGION-825' and step = 'spec'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, marked), []string{"LEGION-821", "LEGION-822", "LEGION-823", "LEGION-824", "LEGION-831"}; !reflect.DeepEqual(got, want) {
		t.Errorf("work started before the second upgrade for %q, want %q", got, want)
	}
}

func TestWorkStartUpgradeReadsLegacyStepGenerations(t *testing.T) {
	t.Parallel()
	const version = 20261221215755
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
