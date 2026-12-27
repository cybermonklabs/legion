package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const restoreProject = "LEGION"

var restoreCaptureKeys = map[string]string{
	"claims":                  "r.token",
	"issue_releases":          "jsonb_build_array(r.project, r.issue)::text",
	"issues":                  "r.key",
	"outbox":                  "r.id::text",
	"pending_task_deliveries": "r.claim_token",
	"plan_tasks":              "jsonb_build_array(r.issue, r.generation, r.task)::text",
	"pod_releases":            "r.id::text",
	"pod_wake_backstops":      "r.id::text",
	"project_releases":        "r.id::text",
}

type restoreCapture struct {
	version   int
	statement string
	relation  string
	rows      string
}

func restoreCaptures() []restoreCapture {
	return []restoreCapture{
		{20261223231252, "231252:543-545", "plan_tasks", "r.state = 'held'"},
		{20261223231252, "231252:582-587", "issues", "r.phase = 'held'"},
		{20261225235258, "258:155-159", "outbox", "true"},
		{20261225235258, "258:178", "claims", "true"},
		{20261225235258, "258:186-187", "issue_releases", "true"},
		{20261225235258, "258:194", "pod_wake_backstops", "not r.fired"},
		{20261225235259, "259:33", "claims", "true"},
		{20261225235300, "300:18", "outbox", "r.kind = 'supervise' and r.payload->>'wakeKind' = 'backstop'"},
		{20261225235301, "301:52", "claims", "true"},
		{20261225235301, "301:52", "pending_task_deliveries", "true"},
		{20261225235301, "301:53", "outbox", "r.kind = 'supervise' and r.payload->>'op' = 'suspend'"},
		{20261225235303, "303:23", "claims", "r.retired_at_write_mark <> 0"},
		{20261225235303, "303:24", "outbox", "r.kind = 'supervise' and r.payload->>'op' = 'start'"},
		{20261225235304, "304:93", "claims", "true"},
		{20261225235306, "306:31-37", "project_releases", "true"},
		{20261225235355, "355:19", "outbox", "r.kind = 'controller_notice' and r.payload->>'kind' = 'provider-errors'"},
		{20261225235356, "356:89", "outbox", "r.kind in ('issue_release', 'issue_bundle')"},
		{20261225235356, "356:95", "pod_releases", "true"},
		{20261225235356, "356:96", "issue_releases", "true"},
	}
}

type conversionRun struct {
	seed   []string
	doctor map[int][]string
}

func (run conversionRun) convert(t *testing.T) (*Store, *upgradeConversion, error) {
	t.Helper()
	ctx := t.Context()
	st := emptyStore(t)
	if _, err := st.migrate(ctx, migrationsThrough(t, int(versionObsoleteHolds)-1)); err != nil {
		t.Fatalf("migrate the store to the versions the old daemon embeds: %v", err)
	}
	execAll(t, st, run.seed...)

	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	c := &upgradeConversion{project: restoreProject, recorded: map[int]bool{}}
	var repair migrations.Migration
	for _, migration := range all {
		switch {
		case migration.Version < int(versionObsoleteHolds):
			c.recorded[migration.Version] = true
		default:
			c.pending = append(c.pending, migration)
		}
		if migration.Version == upgradeRepairVersion {
			repair = migration
		}
	}
	if repair.Version == 0 {
		t.Fatal("the repair migration is not embedded: copy slice 4's file into migrations/")
	}

	session, err := st.pool.pg.Session(ctx)
	if err != nil {
		t.Fatalf("take a session for the conversion: %v", err)
	}
	defer session.Release(ctx)
	err = session.Migrate(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		if _, err := tx.Exec(ctx, `select set_config('legion.migrating_project', $1, true)`, restoreProject); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, repair.SQL); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `insert into upgrade_cutover (state, recorded_versions, admission_contract, capture)
			values ('converted', (select coalesce(array_agg(v.version order by v.version), '{}') from schema_version v),
				'legion-upgrade-repair-1', '{}'::jsonb)
			returning conversion_id::text`).Scan(&c.id); err != nil {
			return err
		}
		for _, migration := range c.pending {
			if err := run.capture(ctx, tx, c, migration.Version); err != nil {
				return err
			}
			var highest int64
			if migration.Version == int(versionIdleReleaseRemoved) {
				if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&highest); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version == int(versionIdleReleaseRemoved) {
				if _, err := tx.Exec(ctx, `insert into upgrade_inserted_rows (conversion_id, version, relation, row_key)
					select $1, $2, 'outbox', o.id::text from outbox o where o.id > $3
					on conflict do nothing`, c.id, migration.Version, highest); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `insert into schema_version (version) values ($1::bigint)`,
				migration.Version); err != nil {
				return err
			}
		}
		if err := repairConversion(ctx, tx, c); err != nil {
			return err
		}
		return verifyConversion(ctx, tx, c)
	})
	return st, c, err
}

func (run conversionRun) capture(ctx context.Context, tx *pg.MigrationTx, c *upgradeConversion, version int) error {
	for _, capture := range restoreCaptures() {
		if capture.version != version {
			continue
		}
		key, named := restoreCaptureKeys[capture.relation]
		if !named {
			return errorOfCapture(capture)
		}
		if _, err := tx.Exec(ctx, `insert into upgrade_captured_rows (conversion_id, version, statement, relation, row_key, row_image)
			select $1, $2, $3, $4, `+key+`, to_jsonb(r) from `+capture.relation+` r where `+capture.rows+`
			on conflict do nothing`, c.id, version, capture.statement, capture.relation); err != nil {
			return err
		}
	}
	for _, doctored := range run.doctor[version] {
		if _, err := tx.Exec(ctx, doctored, c.id); err != nil {
			return err
		}
	}
	return nil
}

func errorOfCapture(capture restoreCapture) error {
	return &captureRelationError{relation: capture.relation}
}

type captureRelationError struct{ relation string }

func (e *captureRelationError) Error() string {
	return "the test capture names no key for the relation " + e.relation
}

func convertedStore(t *testing.T, run conversionRun) (*Store, *upgradeConversion) {
	t.Helper()
	st, c, err := run.convert(t)
	if err != nil {
		t.Fatalf("convert the store: %v", err)
	}
	return st, c
}

func rowsOf(t *testing.T, st *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a row of %q: %v", query, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return read
}

func oneRow(t *testing.T, st *Store, query string, args ...any) string {
	t.Helper()
	read := rowsOf(t, st, query, args...)
	if len(read) != 1 {
		t.Fatalf("%q read %d rows, want one: %q", query, len(read), read)
	}
	return read[0]
}


func locatorOf(token, incarnation string) string {
	return `{"runtime":"tmux","claim":"` + token + `","incarnation":"` + incarnation +
		`","tmux":{"window":"@1","pane":"%1"}}`
}

func seedRows(statements ...string) []string { return statements }


func TestAConversionHoldsEachClaimAnOperatorOrAControllerStopped(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'legion', 'a stopped tree', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at, locator) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z',
				'`+locatorOf("legion-legion-legion-208-tester", "4242:1")+`'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z', null),
			('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 7, 'ses-i', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'daemon', null, null),
			('legion-legion-legion-208-planner', 'legion', 'LEGION-208', 'LEGION-208', 'planner', 1, 7, 'ses-p', '',
				'suspended', 0, 0, 0, 0, 1, 3, '', null, null)`,
	)})

	held := rowsOf(t, st, `select token || ' ' || class || ' ' || issue || ' ' || claim_generation::text || ' ' ||
		issue_generation::text || ' ' || entry::text || ' ' || incarnation || ' ' || to_char(held_at, 'YYYY-MM-DD')
		from claim_holds where conversion_id = $1 order by token`, c.id)
	want := []string{
		"legion-legion-legion-208-reviewer controller LEGION-208 1 1 3  2026-12-20",
		"legion-legion-legion-208-tester operator LEGION-208 1 1 3 4242:1 2026-12-20",
	}
	if strings.Join(held, "|") != strings.Join(want, "|") {
		t.Fatalf("the holds the conversion restored = %q, want %q", held, want)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'claims' order by row_key`, c.id)
	if len(archived) != 1 || archived[0] != "legion-legion-legion-208-planner no_authority" {
		t.Fatalf("the archived captures = %q, want only the planner's stop, whose source names no authority", archived)
	}
}

func TestAConversionArchivesAStopWhoseClaimMovedOn(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{
		seed: seedRows(
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-208', 'LEGION-208', 'legion', 'a stopped tree', 'implementing', 1, 'in_progress', 'A', 1)`,
			`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
				suspended_by, stopped_at) values
				('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
					'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`,
		),
		doctor: map[int][]string{20261225235258: {
			`update upgrade_captured_rows set row_image = jsonb_set(row_image, '{serving_generation}', '2'::jsonb)
				where conversion_id = $1 and relation = 'claims'`,
		}},
	})

	if held := rowsOf(t, st, `select token from claim_holds where conversion_id = $1`, c.id); len(held) != 0 {
		t.Fatalf("the conversion restored %q, want no hold: the claim no longer serves the generation the stop names", held)
	}
	if got := oneRow(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'claims'`, c.id); got != "legion-legion-legion-208-tester superseded" {
		t.Fatalf("the archived capture = %q, want the tester's stop superseded", got)
	}
}

func TestAConversionHoldsTheTasksAndTheIssuesThatWaitForAPerson(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank,
			last_dispatch_seq) values
			('LEGION-300', 'LEGION-300', 'legion', 'two tasks, one held', 'implementing', null, null, 1, 'in_progress', 'A', 1),
			('LEGION-301', 'LEGION-301', 'legion', 'held at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'B', 1),
			('LEGION-302', 'LEGION-302', 'legion', 'a held task with no claim', 'implementing', null, null, 1, 'in_progress', 'C', 1),
			('LEGION-303', 'LEGION-303', 'legion', 'held for its children', 'implementing', null, null, 1, 'in_progress', 'D', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			select key, 1, 1, 'owner', 'artifact-' || key, 'architect', now() from issues`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason,
			running_kind, position, pass) values
			('LEGION-300', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-300', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 1, 1),
			('LEGION-301', 1, 'c', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1),
			('LEGION-302', 1, 'd', 1, 'Build it.', '{}', 'held', 'escalated', 'step', 1, 1),
			('LEGION-303', 1, 'e', 1, 'Build it.', '{}', 'held', 'children', 'step', 1, 1)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-300', 1, 'a', 1, 'implementer', 'implementation'),
			('LEGION-300', 1, 'b', 1, 'tester', 'test'),
			('LEGION-301', 1, 'c', 1, 'implementer', 'implementation'),
			('LEGION-302', 1, 'd', 1, 'implementer', 'implementation'),
			('LEGION-303', 1, 'e', 1, 'implementer', 'implementation')`,
		`insert into issue_holds (issue, held_at) values ('LEGION-300', '2026-12-21T09:00:00Z'),
			('LEGION-301', '2026-12-21T10:00:00Z'), ('LEGION-302', '2026-12-21T11:00:00Z')`,
		`insert into root_asks (issue, ask, kind, open, seq, waiting_on, waiting_on_seq)
			values ('LEGION-301', 'ask-7', 'question', true, 4, 'human', 4)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry)
			values ('legion-legion-legion-300-implementer', 'legion', 'LEGION-300', 'LEGION-300', 'implementer', 1, 7,
				'ses-i', '', 'idle', 0, 0, 0, 0, 1, 3)`,
	)})

	holds := rowsOf(t, st, `select issue || ' ' || quote_literal(task) || ' ' || quote_literal(hold_reason) || ' ' ||
		quote_literal(waits_for) || ' ' || plan_version::text || ' ' || to_char(held_at, 'HH24:MI')
		from person_holds where conversion_id = $1 order by issue, task`, c.id)
	want := []string{
		"LEGION-300 'a' '' '' 1 09:00",
		"LEGION-301 '' 'escalated' 'ask-7' 1 10:00",
		"LEGION-302 'd' 'escalated' '' 1 11:00",
	}
	if strings.Join(holds, "|") != strings.Join(want, "|") {
		t.Fatalf("the person holds = %q, want %q: a held task is task-scoped, an issue held at its own phase is "+
			"issue-scoped, and a hold for an issue's children is no person's", holds, want)
	}
	sibling := oneRow(t, st, `select state from plan_tasks where issue = 'LEGION-300' and task = 'b'`)
	if sibling != "running" {
		t.Fatalf("the sibling of the held task = %q, want it still running", sibling)
	}
}

func TestAConversionArchivesEachStartAnOperatorsStopOutlived(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a stopped worker', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			last_start_row, retired_at_write_mark) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'retired', 0, 0, 0, 0, 1, 3, 900, 100),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'queued', 0, 0, 0, 0, 1, 3, 0, 0)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
			(1001, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '', 90),
			(1002, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '', 110),
			(1003, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"reviewer","generation":1}', 0, now(), '', 50)`,
	)})

	left := rowsOf(t, st, `select id::text from outbox where id between 1000 and 1100 order by id`)
	if strings.Join(left, ",") != "1002,1003" {
		t.Fatalf("the starts left queued = %q, want the start written after the stop and the other claim's start", left)
	}
	if got := oneRow(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox'`, c.id); got != "1001 superseded" {
		t.Fatalf("the archived start = %q, want row 1001 superseded: its mark is not greater than the stop's", got)
	}
	fenced := oneRow(t, st, `select stopped_start_row::text from claims where token = 'legion-legion-legion-208-tester'`)
	if fenced != "1001" {
		t.Fatalf("the stopped claim's fence = %s, want 1001: no launch until a start above it is handed over", fenced)
	}
	if open := oneRow(t, st, `select stopped_start_row::text from claims
		where token = 'legion-legion-legion-208-reviewer'`); open != "0" {
		t.Fatalf("the claim no stop reached is fenced at %s, want 0", open)
	}
}

func TestAConversionTranslatesEachBackstopWakeAClaimStillOwes(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a woken worker', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'legion', 'a worker with a newer start', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3),
			('legion-legion-legion-209-tester', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, created_at) values
			(1001, 'supervise', 'LEGION-208',
				'{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				2, '2026-12-26T10:00:00Z', 'tried', '2026-12-26T09:00:00Z'),
			(1002, 'supervise', 'LEGION-209',
				'{"op":"start","tree":"LEGION-209","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
				0, now(), '', now()),
			(1003, 'supervise', 'LEGION-209', '{"op":"start","tree":"LEGION-209","role":"tester","generation":1}',
				0, now(), '', now())`,
	)})

	translated := oneRow(t, st, `select payload::text || ' attempts ' || attempts::text || ' due ' ||
		to_char(next_at, 'HH24:MI') || ' made ' || to_char(created_at, 'HH24:MI') from outbox where id = 1001`)
	const want = `{"op": "start", "role": "tester", "tree": "LEGION-208", "generation": 1} attempts 2 due 10:00 made 09:00`
	if translated != want {
		t.Fatalf("the translated start = %s, want %s", translated, want)
	}
	if left := rowsOf(t, st, `select id::text from outbox where id = 1002`); len(left) != 0 {
		t.Fatalf("the wake of a claim that holds a newer start is still queued: %q", left)
	}
	if got := oneRow(t, st, `select reason from upgrade_archived_rows where conversion_id = $1
		and relation = 'outbox' and row_key = '1002'`, c.id); got != "superseded" {
		t.Fatalf("the archived wake's reason = %q, want superseded", got)
	}
}

func TestAConversionOwesOneResumeStartToEachRoleAReleaseStopped(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-400', 'LEGION-400', 'legion', 'a committed release', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-401', 'LEGION-401', 'legion', 'a release in flight', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by) values
			('legion-legion-legion-400-tester', 'legion', 'LEGION-400', 'LEGION-400', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released'),
			('legion-legion-legion-400-reviewer', 'legion', 'LEGION-400', 'LEGION-400', 'reviewer', 1, 7, 'ses-r', '',
				'idle', 0, 0, 0, 0, 1, 3, ''),
			('legion-legion-legion-401-tester', 'legion', 'LEGION-401', 'LEGION-401', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released')`,
		`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row,
			kind, committed, suspended) values
			('legion', 'LEGION-400', 1, 900, 0, 'tester', 900, 905, 'idle', true, '{legion-legion-legion-400-tester}'),
			('legion', 'LEGION-401', 1, 1010, 0, 'tester', 1010, 1015, 'idle', false, '{legion-legion-legion-401-tester}')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1010, 'issue_release', 'LEGION-401', '{"tree":"LEGION-401","generation":1,"treeGeneration":1}', 0, now(), ''),
			(1011, 'supervise', 'LEGION-401', '{"op":"release","tree":"LEGION-401","role":"tester","generation":1}', 0, now(), '')`,
	)})

	owed := rowsOf(t, st, `select r.issue || ' ' || r.kind || ' ' || r.stage || ' ' || r.claim_token || ' ' ||
		case when r.owed_start_row is null then 'no start' else 'start ' ||
			(select o.payload->>'role' from outbox o where o.id = r.owed_start_row) end
		from release_obligations r where r.conversion_id = $1 order by r.issue`, c.id)
	want := []string{
		"LEGION-400 idle committed legion-legion-legion-400-tester start tester",
		"LEGION-401 idle uncommitted legion-legion-legion-401-tester start tester",
	}
	if strings.Join(owed, "|") != strings.Join(want, "|") {
		t.Fatalf("the release obligations = %q, want %q", owed, want)
	}
	if left := rowsOf(t, st, `select id::text from outbox where id in (1010, 1011) order by id`); len(left) != 0 {
		t.Fatalf("the rows of the release in flight are still queued: %q", left)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, c.id)
	if strings.Join(archived, "|") != "1010 cancelled|1011 cancelled" {
		t.Fatalf("the archived rows of the cancelled release = %q, want rows 1010 and 1011 cancelled", archived)
	}
	starts := rowsOf(t, st, `select payload->>'role' from outbox where kind = 'supervise'
		and payload->>'op' = 'start' and issue = 'LEGION-400'`)
	if strings.Join(starts, ",") != "tester" {
		t.Fatalf("the starts of LEGION-400 = %q, want one, for the role the release stopped", starts)
	}
}

func TestAConversionKeepsThePhaseTaskOfAHeldClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		doctor map[int][]string
		want   string
	}{
		{name: "the captured delivery is still the current one", want: "true"},
		{
			name: "the claim holds another delivery now",
			doctor: map[int][]string{20261225235301: {
				`update upgrade_captured_rows set row_image = jsonb_set(row_image, '{delivery_id}', '"outbox:77"'::jsonb)
					where conversion_id = $1 and relation = 'pending_task_deliveries'`,
			}},
			want: "false",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, _ := convertedStore(t, conversionRun{
				seed: seedRows(
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-208', 'LEGION-208', 'legion', 'a held worker', 'implementing', 1, 'in_progress', 'A', 1)`,
					`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
						state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation,
						served_entry, suspended_by, stopped_at) values
						('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
							'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`,
					`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at,
						marked_by, interrupted)
						values ('legion-legion-legion-208-tester', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false)`,
				),
				doctor: tc.doctor,
			})
			if got := oneRow(t, st, `select end_kept_task::text from claims
				where token = 'legion-legion-legion-208-tester'`); got != tc.want {
				t.Fatalf("end_kept_task = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAConversionRefusesTwoCurrentDeliveriesOfOneAttempt(t *testing.T) {
	t.Parallel()
	_, _, err := conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'one attempt, two deliveries', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'idle', 0, 0, 0, 0, 1, 3)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at, marked_by,
			interrupted) values
			('legion-legion-legion-208-tester', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false),
			('legion-legion-legion-208-reviewer', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false)`,
	)}.convert(t)
	if err == nil || !strings.Contains(err.Error(), "two current deliveries claim one attempt") {
		t.Fatalf("the conversion ended %v, want a refusal naming the two deliveries of one attempt", err)
	}
	if err != nil && !strings.Contains(err.Error(), "outbox:42") {
		t.Fatalf("the refusal = %v, want the delivery named", err)
	}
}

func TestAConversionRefusesAHoldOnAClaimWorkingUnderAnotherIncarnation(t *testing.T) {
	t.Parallel()
	_, _, err := conversionRun{
		seed: seedRows(
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-208', 'LEGION-208', 'legion', 'a worker that came back', 'implementing', 1, 'in_progress', 'A', 1)`,
			`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
				locator) values
				('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
					'working', 0, 0, 0, 0, 1, 3, '`+locatorOf("legion-legion-legion-208-tester", "4343:2")+`')`,
		),
		doctor: map[int][]string{20261225235258: {
			`update upgrade_captured_rows set row_image = row_image || jsonb_build_object('state', 'suspended',
				'suspended_by', 'operator', 'locator', '` +
				locatorOf("legion-legion-legion-208-tester", "4242:1") + `'::jsonb)
				where conversion_id = $1 and relation = 'claims'`,
		}},
	}.convert(t)
	if err == nil || !strings.Contains(err.Error(), "working under another incarnation") {
		t.Fatalf("the conversion ended %v, want a refusal naming the claim that works under another incarnation", err)
	}
	if err != nil && !strings.Contains(err.Error(), "4343:2") {
		t.Fatalf("the refusal = %v, want the incarnation the claim works under", err)
	}
}

func TestAPauseOpenedBeforeTheUpgradeLeavesTheControllerRunning(t *testing.T) {
	t.Parallel()
	st, _ := convertedStore(t, conversionRun{seed: seedRows(
		`insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ('LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it')`,
	)})
	if got := oneRow(t, st, `select holds_controller::text from project_pauses`); got != "false" {
		t.Fatalf("a pause the old daemon opened holds the controller: %s", got)
	}
	if got := oneRow(t, st, `select count(*)::text from schema_version where version = $1`,
		upgradeRepairVersion); got != "1" {
		t.Fatalf("the repair migration is recorded %s times, want once", got)
	}
}

func TestThePauseScopeBackfillHoldsTheControllerWhereAStopNamesIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	if _, err := st.migrate(ctx, migrationsThrough(t, upgradeRepairVersion-1)); err != nil {
		t.Fatalf("migrate the store to the version before the repair migration: %v", err)
	}
	execAll(t, st,
		`insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ('LEGION', now(), 'operator', '', 'the operator paused it')`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-legion-controller', 'legion', '', '', 'controller', 1, 0, 'ses-c', '', 'idle', 0, 0, 0, 0)`,
		`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			select id, 'LEGION', 'legion-legion-controller', '', 'controller', now() from project_pauses`,
	)
	applyVersion(t, st, upgradeRepairVersion)

	if got := oneRow(t, st, `select holds_controller::text from project_pauses`); got != "true" {
		t.Fatalf("a pause whose stop names the controller reads %s, want true: the backfill can tell the two apart", got)
	}
}

func TestAConversionLeavesTheWorkspaceCheckItKeepsDecodable(t *testing.T) {
	t.Parallel()
	st, _ := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a closing pod', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1001, 'issue_bundle', 'LEGION-208',
				'{"tree":"LEGION-208","generation":1,"treeGeneration":1,"close":true,"launcher":true,"allHeads":true}',
				0, now(), '')`,
	)})

	payload := oneRow(t, st, `select payload::text from outbox where id = 1001`)
	if strings.Contains(payload, "allHeads") {
		t.Fatalf("the kept workspace check = %s, want no allHeads member: this build's record.IssueWorkspaceCheck "+
			"has none and its decoder refuses an unknown one", payload)
	}
	row := record.OutboxRow{ID: 1001, Kind: record.OutboxKindIssueBundle, Issue: "LEGION-208",
		Payload: json.RawMessage(payload)}
	if _, err := record.DecodeOutboxPayload(row); err != nil {
		t.Fatalf("the kept workspace check does not decode: %v", err)
	}
	refused := row
	refused.Payload = json.RawMessage(strings.Replace(payload, "{", `{"allHeads": true, `, 1))
	if _, err := record.DecodeOutboxPayload(refused); err == nil {
		t.Fatal("a workspace check carrying allHeads decodes, so this check could not fail: the restore must not write it back")
	}
}

func TestAConversionRecordsEachTaskWhoseSavedStartWaitedForItsJoin(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-500', 'LEGION-500', 'legion', 'a task waiting for its join', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-500', 1, 1, 'owner', 'artifact-500', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason,
			running_kind, position, pass, step_wait, step_wait_since, join_attempt) values
			('LEGION-500', 1, 'a', 1, 'Build it.', '{}', 'running', '', 'step', 2, 1, 'join', now(), 1),
			('LEGION-500', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 3, 1, '', null, 0)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-500', 1, 'a', 2, 'implementer', 'build'), ('LEGION-500', 1, 'b', 3, 'tester', 'test')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1001, 'task_branch', 'LEGION-500', '{"task":"a","generation":1,"attempt":1}', 0, now(), ''),
			(1002, 'task_branch', 'LEGION-500', '{"task":"b","generation":1,"attempt":0}', 0, now(), '')`,
	)})

	waiting := rowsOf(t, st, `select issue || ' ' || task || ' row ' || archived_row::text
		from upgrade_join_wait_tasks where conversion_id = $1 order by task`, c.id)
	if strings.Join(waiting, "|") != "LEGION-500 a row 1001" {
		t.Fatalf("the join-waiting tasks = %q, want only task a, with its archived row", waiting)
	}
}

func TestAConversionRecordsEachEffectTheOldExecutorMayHaveSent(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a leased end of session', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, locator) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator',
				'`+locatorOf("legion-legion-legion-208-tester", "4242:1")+`'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'launch_uncertain', 0, 0, 0, 0, 1, 3, '',
				'`+locatorOf("legion-legion-legion-208-reviewer", "4343:2")+`')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1001, 'supervise', 'LEGION-208', '{"op":"suspend","tree":"LEGION-208","role":"tester","generation":1}',
				1, now(), '', 'lease-1', '2026-12-26T12:00:00Z'),
			(1002, 'supervise', 'LEGION-208', '{"op":"suspend","tree":"LEGION-208","role":"reviewer","generation":1}',
				0, now(), '', '', null)`,
	)})

	effects := rowsOf(t, st, `select operation || ' ' || claim_token || ' ' || incarnation || ' ' ||
		coalesce(outbox_row::text, 'no row') || ' ' || coalesce(lease_token, '')
		from effect_reconciliations where conversion_id = $1 order by operation, claim_token`, c.id)
	want := []string{
		"launch_uncertain legion-legion-legion-208-reviewer 4343:2 no row ",
		"suspend legion-legion-legion-208-tester 4242:1 1001 lease-1",
	}
	if strings.Join(effects, "|") != strings.Join(want, "|") {
		t.Fatalf("the effect records = %q, want %q: an unleased end of session needs no reconciliation", effects, want)
	}
}

func TestAConversionListsEachControllerNoticeItDoesNotDeliver(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a tree with provider errors', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
			(1001, 'controller_notice', 'LEGION-208', '{"kind":"provider-errors","issue":"LEGION-208","body":"x"}', 0, now(), ''),
			(1002, 'controller_notice', 'LEGION-208', '{"kind":"tick","body":"y"}', 0, now(), '')`,
	)})

	listed := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, c.id)
	if strings.Join(listed, "|") != "1001 not_delivered" {
		t.Fatalf("the notices the conversion lists = %q, want row 1001 as not delivered", listed)
	}
	if left := oneRow(t, st, `select count(*)::text from outbox where id = 1002`); left != "1" {
		t.Fatalf("the controller's other notice is gone: %s rows left", left)
	}
}

func standingHoldOf(t *testing.T, st *Store, token claim.Token) (ClaimHold, bool) {
	t.Helper()
	var holds map[claim.Token]ClaimHold
	if err := TransactWith(t.Context(), st.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			holds, err = StandingClaimHoldsTx(ctx, tx, []claim.Token{token})
			return err
		}); err != nil {
		t.Fatalf("read the standing hold of %s: %v", token, err)
	}
	hold, held := holds[token]
	return hold, held
}

func resumedByAnOperator(t *testing.T, st *Store, token claim.Token, consumption string) int64 {
	t.Helper()
	tag, err := st.Pool().Exec(t.Context(), `update claim_holds set consumed_at = now(), consumed_by = 'operator',
		consumed_by_session = '', consumption_id = $2 where token = $1 and consumed_at is null`,
		string(token), consumption)
	if err != nil {
		t.Fatalf("resume %s: %v", token, err)
	}
	return tag.RowsAffected()
}

func TestAConversionHoldsTheClaimAnOperatorsStopRetired(t *testing.T) {
	t.Parallel()
	const stopped = claim.Token("legion-legion-legion-208-tester")
	const retired = claim.Token("legion-legion-legion-208-reviewer")
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a stopped worker', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			stopped_at, last_start_row, retired_at_write_mark) values
			('`+string(stopped)+`', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T10:00:00Z', 900, 100),
			('`+string(retired)+`', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'retired', 0, 0, 0, 0, 1, 3, '2026-12-20T11:00:00Z', 900, 0)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at,
			marked_by, interrupted)
			values ('`+string(stopped)+`', 'outbox:42', 'Carry on.', 'implementing', 1, now(), '', false)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
			(1001, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '', 90),
			(1002, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '', 110)`,
	)})

	hold, held := standingHoldOf(t, st, stopped)
	if !held {
		t.Fatal("the claim an operator's stop retired holds nothing, so a delivery to it is not refused")
	}
	if hold.Class != HoldByOperator || hold.Reason != stopMarkHoldReason || hold.Issue != "LEGION-208" ||
		hold.DeliveryID != "outbox:42" || hold.OwedStartRow != 1002 || hold.ConversionID != c.id {
		t.Fatalf("the stop's hold = %+v, want the operator's hold of LEGION-208 naming the stop, delivery outbox:42 "+
			"and the start that outlived the stop", hold)
	}
	if _, free := standingHoldOf(t, st, retired); free {
		t.Fatal("a claim that retired under no stop is held, so its delivery would be refused for ever")
	}
	if left := rowsOf(t, st, `select id::text from outbox where id between 1000 and 1100 order by id`); strings.Join(left, ",") != "1002" {
		t.Fatalf("the starts left queued = %q, want only the start written after the stop", left)
	}

	if consumed := resumedByAnOperator(t, st, stopped, "resume-1"); consumed != 1 {
		t.Fatalf("the operator's resume consumed %d holds, want one", consumed)
	}
	if _, still := standingHoldOf(t, st, stopped); still {
		t.Fatal("the hold still stands after the operator's resume, so no delivery would ever reach the claim")
	}
	if again := resumedByAnOperator(t, st, stopped, "resume-2"); again != 0 {
		t.Fatalf("a second resume consumed %d holds, want none: a hold is consumed once", again)
	}
	if got := oneRow(t, st, `select consumption_id from claim_holds where token = $1`, string(stopped)); got != "resume-1" {
		t.Fatalf("the hold records consumption %q, want the first resume's", got)
	}
}

func TestAConversionWritesTheConfiguredProjectKeyOnEveryRecordItRepairs(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('ACME-7', 'ACME-7', 'legion', 'a tree of another key', 'implementing', 1, 'in_progress', 'A', 1),
			('ACME-8', 'ACME-7', 'legion', 'a child under release', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by, stopped_at, locator, last_start_row, retired_at_write_mark) values
			('legion-legion-acme-7-tester', 'legion', 'ACME-7', 'ACME-7', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z', null, 0, 0),
			('legion-legion-acme-7-reviewer', 'legion', 'ACME-7', 'ACME-7', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z', null, 0, 0),
			('legion-legion-acme-7-planner', 'legion', 'ACME-7', 'ACME-7', 'planner', 1, 7, 'ses-p', '',
				'launch_uncertain', 0, 0, 0, 0, 1, 3, '', null,
				'`+locatorOf("legion-legion-acme-7-planner", "4242:1")+`', 0, 0),
			('legion-legion-acme-7-merger', 'legion', 'ACME-7', 'ACME-7', 'merger', 1, 7, 'ses-m', '',
				'retired', 0, 0, 0, 0, 1, 3, '', '2026-12-20T12:00:00Z', null, 900, 100),
			('legion-legion-acme-8-tester', 'legion', 'ACME-7', 'ACME-8', 'tester', 1, 7, 'ses-8', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released', null, null, 0, 0)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until,
			write_mark) values
			(1001, 'supervise', 'ACME-7', '{"op":"start","tree":"ACME-7","role":"merger","generation":1}',
				0, now(), '', 'lease-s', '2026-12-26T12:00:00Z', 90),
			(1002, 'supervise', 'ACME-7', '{"op":"suspend","tree":"ACME-7","role":"reviewer","generation":1}',
				0, now(), '', 'lease-r', '2026-12-26T12:00:00Z', 0),
			(1009, 'issue_bundle', 'ACME-8', '{"tree":"ACME-7","generation":1,"treeGeneration":1,"role":"tester"}',
				0, now(), '', 'lease-b', '2026-12-26T12:00:00Z', 0),
			(1010, 'issue_release', 'ACME-8', '{"tree":"ACME-7","generation":1,"treeGeneration":1,"podUid":"pod-9"}',
				0, now(), '', 'lease-t', '2026-12-26T12:00:00Z', 0)`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role,
			kind, committed, suspended) values
			('legion', 'ACME-8', 1, 1009, 1010, 1010, 0, 'tester', 'idle', false, '{legion-legion-acme-8-tester}')`,
		`insert into project_releases (project, started_at, bound_at)
			values ('legion', '2026-12-20T05:00:00Z', '2026-12-20T05:30:00Z')`,
	)})

	written := rowsOf(t, st, `select r.record || ' ' || r.project from (
			select 'claim hold of ' || token as record, project from claim_holds where conversion_id = $1
			union all
			select 'release obligation ' || kind || ' of ' || coalesce(nullif(issue, ''), 'the project'), project
				from release_obligations where conversion_id = $1
			union all
			select 'effect ' || operation, project from effect_reconciliations where conversion_id = $1) r
		order by r.record collate "C"`, c.id)
	want := []string{
		"claim hold of legion-legion-acme-7-merger LEGION",
		"claim hold of legion-legion-acme-7-reviewer LEGION",
		"claim hold of legion-legion-acme-7-tester LEGION",
		"effect launch_uncertain LEGION",
		"effect release_teardown LEGION",
		"effect supervise_start LEGION",
		"effect suspend LEGION",
		"effect workspace_removal LEGION",
		"release obligation idle of ACME-8 LEGION",
		"release obligation project of the project LEGION",
	}
	if strings.Join(written, "|") != strings.Join(want, "|") {
		t.Fatalf("the records the repair wrote = %q, want %q: every one names the project the daemon is configured "+
			"with, which the gates match on", written, want)
	}
	sources := oneRow(t, st, `select (select string_agg(distinct project, ',' order by project) from claims) || ' ' ||
		(select string_agg(distinct split_part(issue, '-', 1), ',' order by split_part(issue, '-', 1))
			from effect_reconciliations where conversion_id = $1 and issue <> '')`, c.id)
	if sources != "legion ACME" {
		t.Fatalf("the values the records could have been copied from = %q, want %q: the claims hold the lowercase "+
			"token and the records name another key's issues, so neither reads as the configured project", sources,
			"legion ACME")
	}
}

func TestAConversionCarriesTheReleasesTreeIntoItsTeardownRecord(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('ACME-7', 'ACME-7', 'legion', 'a tree', 'implementing', 1, 'in_progress', 'A', 1),
			('ACME-8', 'ACME-7', 'legion', 'a child the release tears down', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1010, 'issue_release', 'ACME-8', '{"tree":"ACME-7","generation":1,"treeGeneration":1,"podUid":"pod-9"}',
				0, now(), '', 'lease-t', '2026-12-26T12:00:00Z')`,
	)})

	teardown := oneRow(t, st, `select coalesce(payload->>'tree', '<none>') || ' ' || issue || ' ' || pod_uid
		from effect_reconciliations where conversion_id = $1 and operation = 'release_teardown'`, c.id)
	if teardown != "ACME-7 ACME-8 pod-9" {
		t.Fatalf("the teardown record reads %q, want %q: its reconciler reads the tree from the payload, and the "+
			"issue key names another tree", teardown, "ACME-7 ACME-8 pod-9")
	}
}

func TestAConversionCapturesEachPauseStopBeforeItOwesItsLaunch(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a paused tree', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			suspended_by) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'suspended', 0, 0, 0, 0, 1, 3, 'released')`,
		`insert into project_pauses (id, project, began_at, by_kind, by_session, reason)
			values (77, 'LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it')`,
		`insert into project_pause_stops (id, pause_id, project, claim, issue, role, asked_at, ended_at, ended_as,
			launch_owed) values
			(501, 77, 'LEGION', 'legion-legion-legion-208-tester', 'LEGION-208', 'tester',
				'2026-12-20T08:01:00Z', '2026-12-20T08:02:00Z', 'stopped', false),
			(502, 77, 'LEGION', 'legion-legion-legion-208-reviewer', 'LEGION-208', 'reviewer',
				'2026-12-20T08:01:00Z', '2026-12-20T08:03:00Z', 'taken_over', false)`,
	)})

	captured := rowsOf(t, st, `select version::text || ' ' || statement || ' ' || relation || ' ' || row_key || ' ' ||
		(row_image->>'launch_owed') || ' ' || (row_image->>'claim') || ' ' || (row_image->>'ended_as')
		from upgrade_captured_rows where conversion_id = $1 and relation = 'project_pause_stops'
		order by row_key`, c.id)
	want := []string{fmt.Sprintf(
		"%d repair:pause-stops project_pause_stops 501 false legion-legion-legion-208-tester stopped",
		upgradeRepairVersion)}
	if strings.Join(captured, "|") != strings.Join(want, "|") {
		t.Fatalf("the captured pause stops = %q, want %q: the row the repair is about to owe a launch, as it "+
			"stood, and no row the repair leaves alone", captured, want)
	}
	whole := oneRow(t, st, `select ((k.row_image || jsonb_build_object('launch_owed', true)) = to_jsonb(s))::text
		from upgrade_captured_rows k join project_pause_stops s on s.id = k.row_key::bigint
		where k.conversion_id = $1 and k.relation = 'project_pause_stops'`, c.id)
	if whole != "true" {
		t.Fatalf("the captured image with launch_owed owed again equals the repaired row: %s, want true: the "+
			"downgrade puts the row back from this image alone", whole)
	}
	owed := rowsOf(t, st, `select id::text || ' ' || launch_owed::text from project_pause_stops order by id`)
	if strings.Join(owed, "|") != "501 true|502 false" {
		t.Fatalf("the pause stops after the conversion = %q, want the stopped claim's launch owed and the "+
			"taken-over claim's untouched", owed)
	}
}

func TestAConversionRecordsEachLeasedRoleStopTheOldExecutorMayHaveSent(t *testing.T) {
	t.Parallel()
	st, c := convertedStore(t, conversionRun{seed: seedRows(
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'legion', 'a release that stops two roles', 'implementing', 1,
				'in_progress', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry,
			locator) values
			('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '',
				'idle', 0, 0, 0, 0, 1, 3, '`+locatorOf("legion-legion-legion-208-tester", "4242:1")+`'),
			('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-r', '',
				'idle', 0, 0, 0, 0, 1, 3, '`+locatorOf("legion-legion-legion-208-reviewer", "4343:2")+`')`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			(1001, 'supervise', 'LEGION-208', '{"op":"release","tree":"LEGION-208","role":"tester","generation":1}',
				2, '2026-12-26T10:00:00Z', 'tried', 'lease-1001', '2026-12-26T12:00:00Z'),
			(1002, 'supervise', 'LEGION-208', '{"op":"release","tree":"LEGION-208","role":"reviewer","generation":1}',
				0, '2026-12-26T11:00:00Z', '', '', null)`,
	)})

	stopped := rowsOf(t, st, `select operation || ' ' || project || ' ' || issue || ' ' || claim_token || ' ' ||
		incarnation || ' ' || coalesce(outbox_row::text, 'no row') || ' ' || coalesce(nullif(lease_token, ''), 'no lease') ||
		' ' || coalesce(to_char(lease_until, 'HH24:MI'), 'no lease') || ' attempts ' ||
		coalesce(attempts::text, 'none') || ' due ' || coalesce(to_char(next_at, 'HH24:MI'), 'never') ||
		' ' || (payload->>'op') || ' ' || state
		from effect_reconciliations where conversion_id = $1 order by claim_token`, c.id)
	want := []string{"suspend LEGION LEGION-208 legion-legion-legion-208-tester 4242:1 1001 lease-1001 12:00 " +
		"attempts 2 due 10:00 release pending"}
	if strings.Join(stopped, "|") != strings.Join(want, "|") {
		t.Fatalf("the records of the role stops = %q, want %q: the leased stop may have reached the runtime, and "+
			"the unleased one was never taken", stopped, want)
	}
	archived := rowsOf(t, st, `select row_key || ' ' || reason from upgrade_archived_rows
		where conversion_id = $1 and relation = 'outbox' order by row_key`, c.id)
	if strings.Join(archived, "|") != "1001 cancelled|1002 cancelled" {
		t.Fatalf("the archived role stops = %q, want both rows kept as the file removed them", archived)
	}
	if left := rowsOf(t, st, `select id::text from outbox where id in (1001, 1002)`); len(left) != 0 {
		t.Fatalf("a role stop this build has no kind for is still queued: %q", left)
	}
}
