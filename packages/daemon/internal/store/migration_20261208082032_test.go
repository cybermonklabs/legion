package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const runPermitVersion = 20261208082032

// The cutover grants only runs with evidence of a start. Its way back clears the selected
// project's permits and cutover row and unmarks starts the earlier reader would strand.
func TestRunPermitMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, runPermitVersion-1)
	exec := func(statement string) {
		t.Helper()
		execAll(t, st, statement)
	}
	truth := func(query string) bool {
		t.Helper()
		var got bool
		if err := st.Pool().QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, released_for_wait_at) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'slot holder designing', 'admitted', 3, 'todo', 'A', 1, null, null),
		('LEGION-2', 'LEGION-2', 'LEGION', 'released while designing', 'admitted', 3, 'todo', 'B', 2, null, '2026-12-01 09:00:00+00'),
		('LEGION-3', 'LEGION-3', 'LEGION', 'working without a slot', 'implementing', 3, 'in_progress', 'C', 3, null, null),
		('LEGION-4', 'LEGION-4', 'LEGION', 'waiting on a person', 'implementing', 3, 'in_progress', 'D', 4, null, null),
		('LEGION-5', 'LEGION-5', 'LEGION', 'waiting on children', 'implementing', 3, 'in_progress', 'E', 5, null, null),
		('LEGION-6', 'LEGION-6', 'LEGION', 'held from testing', 'held', 3, 'testing', 'F', 6, 'testing', null),
		('LEGION-7', 'LEGION-7', 'LEGION', 'never started queued root', 'admitted', 3, 'todo', 'G', 7, null, null),
		('LEGION-8', 'LEGION-8', 'LEGION', 'held before a start', 'held', 3, 'todo', 'H', 8, 'admitted', null),
		('LEGION-9', 'LEGION-9', 'LEGION', 'done with a stale slot', 'done', 3, 'done', 'I', 9, null, null),
		('LEGION-10', 'LEGION-10', 'LEGION', 'parked with a stale slot', 'implementing', 3, 'backlog', 'J', 10, null, null),
		('LEGION-11', 'LEGION-3', 'LEGION', 'unstarted member', 'admitted', 3, 'todo', 'K', 11, null, null),
		('LEGION-12', 'LEGION-12', 'LEGION', 'acceptance without a slot', 'accepting', 3, 'needs_review', 'L', 12, null, null),
		('LEGION-13', 'LEGION-13', 'LEGION', 'retro without a slot', 'retro', 3, 'retro', 'M', 13, null, null),
		('LEGION-14', 'LEGION-14', 'LEGION', 'merge without a slot', 'merging', 3, 'in_progress', 'N', 14, null, null),
		('LEGION-15', 'LEGION-15', 'LEGION', 'handed-over acceptance awaiting first admission', 'accepting', 4, 'todo', 'O', 15, null, null),
		('LEGION-16', 'LEGION-16', 'LEGION', 're-admitted root awaiting promotion', 'admitted', 4, 'todo', 'P', 16, null, null),
		('LEGION-17', 'LEGION-16', 'LEGION', 'testing member from the ended tree run', 'testing', 3, 'in_progress', 'Q', 17, null, null),
		('LEGION-18', 'LEGION-18', 'LEGION', 'earlier daemon already promoted this root', 'admitted', 4, 'in_progress', 'R', 18, null, null),
		('LEGION-19', 'LEGION-18', 'LEGION', 'testing member of the already promoted tree', 'testing', 3, 'in_progress', 'S', 19, null, null),
		('LEGION-20', 'LEGION-10', 'LEGION', 'working member of a parked tree', 'implementing', 3, 'in_progress', 'T', 20, null, null),
		('OTHER-1', 'OTHER-1', 'OTHER', 'another project', 'implementing', 3, 'in_progress', 'A', 1, null, null)`)
	exec(`update issues set handed_over_from = 'LEGION-OLD' where key = 'LEGION-15'`)
	// Both re-admissions still carry the durable members-owed mark. The unpromoted root has
	// no evidence of a start; the other root's slot proves an earlier daemon promoted it.
	exec(`update issues set members_owed = true, readmitted_generation = generation, readmitted_seq = 20, handed_over = true
		where key in ('LEGION-16', 'LEGION-18')`)
	exec(`update issues set parent = tree where key in ('LEGION-17', 'LEGION-19', 'LEGION-20')`)
	exec(`update issues set phase = 'awaiting_person', awaiting_ask = 'ask-person' where key = 'LEGION-4'`)
	exec(`update issues set phase = 'awaiting_children', children_wait_start = 'implementing',
		children_wait_task = 'continue the work', children_wait_reason = 'open child',
		children_wait_since = '2026-12-01 10:00:00+00' where key = 'LEGION-5'`)
	// The release before keeps a plan of one task for each run (20261207052831_step_runs), and the
	// roll forward below names that task the owner of LEGION-5's wait on its children
	// (20261209072212_children_wait_owner), which refuses a wait with no such task.
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-5', 3, 0, 'default', '', '', '2026-12-01 09:00:00+00')`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state)
		values ('LEGION-5', 3, 'default', 0, 'The project''s default steps.', true, 'waiting')`)
	exec(`insert into slots (issue, index, admitted_at) values
		('LEGION-1', 0, '2026-12-01 08:00:00+00'),
		('LEGION-9', 1, '2026-12-01 08:00:00+00'),
		('LEGION-10', 2, '2026-12-01 08:00:00+00'),
		('LEGION-18', 3, '2026-12-01 08:00:00+00')`)
	// LEGION-13's retro runs under a live binding of its approval, which the earlier release keeps
	// a row for; LEGION-12's acceptance has none, so the earlier release keeps no row for it.
	exec(`update issues set slot_binding_tree = 'LEGION-13', slot_binding_generation = 3, slot_binding_task = 'default',
		slot_binding_pr = 13, slot_binding_entry = 1, slot_binding_head = 'head-13',
		slot_binding_at = '2026-12-01 08:00:00+00', slot_binding_owed = false where key = 'LEGION-13'`)
	exec(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_until) values
		(101, 'supervise', 'LEGION-3', '{"op":"start","phase":"implementing","task":"work","needsSlot":true}',
			2, '2026-12-08 10:00:00+00', 'retry', '2026-12-08 11:00:00+00'),
		(102, 'supervise', 'OTHER-1', '{"op":"start","phase":"implementing","task":"other work"}',
			1, '2026-12-08 10:00:00+00', 'retry', null),
		(103, 'supervise', 'LEGION-12', '{"op":"start","phase":"accepting","task":"accept","needsSlot":true}',
			3, '2026-12-08 10:00:00+00', 'retry', '2026-12-08 11:00:00+00'),
		(104, 'supervise', 'LEGION-13', '{"op":"start","phase":"retro","task":"retro","needsSlot":true}',
			1, '2026-12-08 10:00:00+00', '', null),
		(105, 'supervise', 'OTHER-1', '{"op":"start","phase":"merging","task":"merge","needsSlot":true}',
			1, '2026-12-08 10:00:00+00', '', null)`)
	// legacyRows is every row the earlier release reads, with a queued start's slot mark read on its
	// own (marked): the way back unmarks the starts the earlier release would strand.
	legacyRows := func() string {
		t.Helper()
		var got string
		if err := st.Pool().QueryRow(ctx, `select jsonb_build_object(
			'issues', (select jsonb_agg(to_jsonb(i) - array['run_permit_generation', 'run_permit_granted_at',
				'run_permit_source', 'run_permit_owner', 'run_permit_session'] order by key) from issues i),
			'slots', (select jsonb_agg(to_jsonb(s) order by issue) from slots s),
			'outbox', (select jsonb_agg(to_jsonb(o) || jsonb_build_object('payload', o.payload - 'needsSlot') order by id)
				from outbox o))::text`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	marked := func() []string {
		t.Helper()
		return rowsAsText(t, st, `select id::text from outbox where payload->>'needsSlot' = 'true' order by id`)
	}
	before := legacyRows()
	migrateThrough(t, st, runPermitVersion)
	if got := legacyRows(); got != before {
		t.Fatal("the cutover changed a row an earlier release reads")
	}
	got := rowsAsText(t, st, `select key from issues where run_permit_generation is not null order by key`)
	want := []string{"LEGION-1", "LEGION-12", "LEGION-13", "LEGION-14", "LEGION-18", "LEGION-19", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6", "OTHER-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("permitted runs after cutover = %v, want %v", got, want)
	}
	if !truth(`select bool_and(run_permit_generation = generation and run_permit_source = 'admission'
		and run_permit_granted_at is not null and run_permit_owner is null and run_permit_session is null)
		from issues where run_permit_generation is not null`) {
		t.Fatal("the cutover did not write complete admission permissions at each current generation")
	}
	if !truth(`select run_permit_granted_at = '2026-12-01 08:00:00+00' from issues where key = 'LEGION-1'`) ||
		!truth(`select run_permit_granted_at = released_for_wait_at from issues where key = 'LEGION-2'`) {
		t.Fatal("the cutover lost the recorded slot or wait time")
	}
	// A later project's bootstrap must use the same rule as the initial migration, including
	// the member whose carried phase belongs to a re-admitted tree that has not reopened.
	exec(`update issues set run_permit_generation = null, run_permit_granted_at = null,
		run_permit_source = null, run_permit_owner = null, run_permit_session = null where project = 'LEGION'`)
	var projectGranted []string
	var tookCutover bool
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		projectGranted, tookCutover, err = record.NewStore().CutOverRunPermits(ctx, tx, "LEGION", time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !tookCutover || !reflect.DeepEqual(projectGranted, want[:len(want)-1]) {
		t.Fatalf("per-project bootstrap granted %v, took cutover %t; want the initial migration's LEGION grants %v",
			projectGranted, tookCutover, want[:len(want)-1])
	}
	if got := legacyRows(); got != before {
		t.Fatal("the per-project bootstrap changed a row an earlier release reads")
	}
	for _, assignment := range []string{
		`run_permit_generation = 3`,
		`run_permit_generation = 3, run_permit_granted_at = now(), run_permit_source = 'unknown'`,
		`run_permit_generation = 3, run_permit_granted_at = now(), run_permit_source = 'force'`,
		`run_permit_generation = 3, run_permit_granted_at = now(), run_permit_source = 'force', run_permit_session = 'session'`,
		`run_permit_generation = 3, run_permit_granted_at = now(), run_permit_source = 'force', run_permit_owner = '', run_permit_session = 'session'`,
		`run_permit_generation = 3, run_permit_granted_at = now(), run_permit_source = 'admission', run_permit_owner = 'owner'`,
		`run_permit_generation = 3, run_permit_granted_at = now(), run_permit_source = 'admission', run_permit_session = 'session'`,
	} {
		_, err := st.Pool().Exec(ctx, `update issues set `+assignment+` where key = 'LEGION-7'`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != "issues_run_permit_shape" {
			t.Fatalf("incomplete permission %s: %v, want the shape constraint", assignment, err)
		}
	}
	// Both projects now have attributed force permission, so clearing one proves
	// that the way back removes attribution too without changing the other's grant.
	exec(`update issues set run_permit_source = 'force', run_permit_owner = 'credential-owner'
		where key in ('LEGION-1', 'OTHER-1')`)
	exec(`update issues set run_permit_session = '' where key = 'LEGION-1'`)
	exec(`update issues set run_permit_session = 'request-session' where key = 'OTHER-1'`)
	// LEGION took its real cutover above. Record the other project's equivalent: the way back
	// takes only LEGION's, so its next pass on this release takes its runs in again.
	exec(`insert into run_permit_cutovers (project, cut_over_at) values ('OTHER', '2026-12-08 09:00:00+00')`)
	before = legacyRows()
	if got := marked(); !reflect.DeepEqual(got, []string{"101", "103", "104", "105"}) {
		t.Fatalf("starts marked for a slot before the way back = %v, want every fixture's", got)
	}
	exec(strings.ReplaceAll(wayBackOf(t, runPermitVersion, "the run permit migration"), "<PROJECT>", "LEGION"))
	if got := legacyRows(); got != before {
		t.Fatal("the way back changed an issue, slot or queued row the earlier release reads, beyond a start's slot mark")
	}
	// The earlier release keeps no row for LEGION-12's unbound acceptance, so its start loses the
	// mark it would wait on for ever; the bound retro, the implementer's start and the other
	// project's start keep theirs.
	if got := marked(); !reflect.DeepEqual(got, []string{"101", "104", "105"}) {
		t.Fatalf("starts marked for a slot after the way back = %v, want all but the unbound acceptance's", got)
	}
	const emptyPermit = `num_nonnulls(run_permit_generation, run_permit_granted_at,
		run_permit_source, run_permit_owner, run_permit_session) = 0`
	if !truth(`select bool_and(` + emptyPermit + `) from issues where project = 'LEGION'`) {
		t.Fatal("the way back left some permission or force attribution in its project")
	}
	if !truth(`select run_permit_generation = 3 and run_permit_source = 'force'
		and run_permit_owner = 'credential-owner' and run_permit_session = 'request-session'
		from issues where key = 'OTHER-1'`) {
		t.Fatal("the way back changed another project's permission")
	}
	if got := rowsAsText(t, st, `select project from run_permit_cutovers order by project`); !reflect.DeepEqual(got, []string{"OTHER"}) {
		t.Fatalf("cutovers after the way back = %v, want only OTHER's: LEGION's next pass takes its runs in again", got)
	}
	// The earlier writer knows none of the new columns. It can end and restart
	// work while rolled back, and the next migration pass must not reuse its old grant.
	exec(`update issues set generation = generation + 1, phase = 'admitted', status = 'todo' where key = 'LEGION-1'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if !truth(`select ` + emptyPermit + ` from issues where key = 'LEGION-1'`) {
		t.Fatal("rolling forward revived a permission the earlier writer made stale")
	}
	if !truth(`select count(*) = 1 from schema_version where version = 20261208082032`) {
		t.Fatal("the way back removed the shared migration version")
	}
	// Only a fresh grant may permit this generation; it must not recover force attribution.
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: "LEGION-1", Index: 0, AdmittedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	if !truth(`select run_permit_generation = 4 and run_permit_source = 'admission'
		and run_permit_owner is null and run_permit_session is null
		from issues where key = 'LEGION-1'`) {
		t.Fatal("the fresh grant did not create new admission permission without force attribution")
	}
}
