package store

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func convertAtBoot(ctx context.Context, t *testing.T, dsn, project string) error {
	t.Helper()
	_, err := bootingStore(t, dsn, project).migrateForBoot(ctx, project, preservationSteps())
	return err
}

func convertedOldStore(t *testing.T, project string, seed ...string) (*Store, string) {
	t.Helper()
	old, dsn := sOldStore(t)
	execAll(t, old, seed...)
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store at a boot of %s: %v", project, err)
	}
	return old, dsn
}

func downgradeOf(t *testing.T, st *Store, project string) StoreDowngrade {
	t.Helper()
	return DowngradeTo6ca8f1c4(testwait.Context(t), st.PG(), project)
}

func findingConditions(result StoreDowngrade) []string {
	conditions := make([]string, 0, len(result.Findings))
	for _, finding := range result.Findings {
		conditions = append(conditions, finding.Condition)
	}
	return conditions
}

const representableState = `insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank,
		last_dispatch_seq) values
		('LEGION-601', 'LEGION-601', 'legion', 'two held claims', 'implementing', null, null, 1, 'in_progress', 'A', 1),
		('LEGION-602', 'LEGION-602', 'legion', 'a stopped claim', 'implementing', null, null, 1, 'in_progress', 'B', 1),
		('LEGION-603', 'LEGION-603', 'legion', 'a paused worker', 'implementing', null, null, 1, 'in_progress', 'C', 1),
		('LEGION-604', 'LEGION-604', 'legion', 'a held task', 'held', 'implementing', null, 1, 'in_progress', 'D', 1),
		('LEGION-605', 'LEGION-605', 'legion', 'held at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'E', 1),
		('LEGION-606', 'LEGION-606', 'legion', 'a settled release', 'implementing', null, null, 1, 'in_progress', 'F', 1),
		('LEGION-607', 'LEGION-607', 'legion', 'old encodings', 'implementing', null, null, 1, 'in_progress', 'G', 1),
		('LEGION-608', 'LEGION-608', 'legion', 'a live attempt', 'implementing', null, null, 1, 'in_progress', 'H', 1),
		('LEGION-609', 'LEGION-609', 'legion', 'a stop of a project release', 'implementing', null, null, 1, 'in_progress', 'I', 1)`

var representableSeed = []string{
	representableState,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		select key, 1, 1, 'owner', 'artifact-' || key, 'architect', now() from issues where key in ('LEGION-604', 'LEGION-605')`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason, running_kind, position, pass)
		values ('LEGION-604', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-604', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 1, 1),
			('LEGION-605', 1, 'c', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1)`,
	`insert into plan_steps (issue, generation, task, position, role, type) values
		('LEGION-604', 1, 'a', 1, 'implementer', 'implementation'), ('LEGION-604', 1, 'b', 1, 'tester', 'test'),
		('LEGION-605', 1, 'c', 1, 'implementer', 'implementation')`,
	`insert into issue_holds (issue, held_at) values ('LEGION-604', '2026-12-21T09:00:00Z'), ('LEGION-605', '2026-12-21T10:00:00Z')`,
	`insert into root_asks (issue, ask, kind, open, seq, waiting_on, waiting_on_seq) values ('LEGION-605', 'ask-7', 'question', true, 4, 'human', 4)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at, locator,
		last_start_row, retired_at_write_mark) values
		('legion-legion-legion-601-tester', 'legion', 'LEGION-601', 'LEGION-601', 'tester', 1, 7, 'ses-t', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z', '` + locatorOf("legion-legion-legion-601-tester", "4242:1") + `', 0, 0),
		('legion-legion-legion-601-reviewer', 'legion', 'LEGION-601', 'LEGION-601', 'reviewer', 1, 7, 'ses-r', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z', null, 0, 0),
		('legion-legion-legion-602-tester', 'legion', 'LEGION-602', 'LEGION-602', 'tester', 1, 7, 'ses-s', '', 'retired',
			0, 0, 0, 0, 1, 3, '', '2026-12-20T12:00:00Z', null, 900, 100),
		('legion-legion-legion-603-tester', 'legion', 'LEGION-603', 'LEGION-603', 'tester', 1, 7, 'ses-p', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'released', '2026-12-20T13:00:00Z', null, 0, 0),
		('legion-legion-legion-606-tester', 'legion', 'LEGION-606', 'LEGION-606', 'tester', 1, 7, 'ses-l', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'released', null, null, 0, 0),
		('legion-legion-legion-607-tester', 'legion', 'LEGION-607', 'LEGION-607', 'tester', 1, 7, 'ses-w', '', 'idle',
			0, 0, 0, 0, 1, 3, '', null, null, 0, 0),
		('legion-legion-legion-608-implementer', 'legion', 'LEGION-608', 'LEGION-608', 'implementer', 1, 7, 'ses-live', '', 'working',
			0, 0, 0, 0, 1, 3, '', null, '` + locatorOf("legion-legion-legion-608-implementer", "5151:1") + `', 1300, 0),
		('legion-legion-legion-609-implementer', 'legion', 'LEGION-609', 'LEGION-609', 'implementer', 1, 7, 'ses-pr', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'project_release', null, null, 0, 0)`,
	`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase)
		values ('legion-legion-legion-609-implementer', 'delivery-609', 'a', '2026-12-20T14:55:00Z', 'implementing')`,
	`insert into pod_holds (id, project, issue, reason, detail, first_at, at, passes)
		values (71, 'legion', 'LEGION-601', 'unowned_operator_suspended', '', '2026-12-20T10:00:00Z', '2026-12-20T10:05:00Z', 2)`,
	`insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ('LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it before the upgrade')`,
	`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
		select id, 'LEGION', 'legion-legion-legion-603-tester', 'LEGION-603', 'tester', '2026-12-20T13:00:00Z',
			'2026-12-20T13:00:00Z', 'stopped', false from project_pauses`,
	`insert into project_pause_pod_holds (pause_id, project, issue, held_at)
		select id, 'LEGION', 'LEGION-603', '2026-12-20T13:00:00Z' from project_pauses`,
	`insert into pod_resumes (id, project, issue, role, kind, at, clock_at, pause_id, claim)
		select 51, 'legion', 'LEGION-603', 'tester', 'resume', '2026-12-20T13:00:00Z', '2026-12-20T13:00:00Z', id,
			'legion-legion-legion-603-tester' from project_pauses`,
	`insert into pod_release_give_ups (id, project, issue, issue_release_id, at) values (61, 'legion', 'LEGION-603', 77, '2026-12-20T13:30:00Z')`,
	`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record, pause_hold_id)
		select 'legion', 'replace-603', 'LEGION-603', 'uid-603', 'pod', 'uid-603-next', '{}', id from project_pause_pod_holds`,
	`insert into project_pause_pod_holds (pause_id, project, issue, held_at, ended_at, ended_why)
		select id, 'LEGION', 'LEGION-603', '2026-12-20T12:00:00Z', '2026-12-20T12:30:00Z', 'deleted' from project_pauses`,
	`insert into pod_release_give_ups (id, project, issue, issue_release_id, at) values (62, 'legion', 'LEGION-607', 78, '2026-12-20T14:30:00Z')`,
	`insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
		values ('LEGION-607', 1, 1105, 'create', 'conflict', 'the branch exists', '2026-12-20T14:00:00Z')`,
	`insert into close_comments (key, issue, repo, number, body_digest, marker, attempted_at)
		values (repeat('a', 64), 'LEGION-607', 'example/widgets', 7, repeat('b', 64), repeat('c', 16), '2026-12-20T14:05:00Z')`,
	`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, kind,
		committed, suspended) values
		('legion', 'LEGION-606', 1, 900, 0, 'tester', 900, 905, 'idle', true, '{legion-legion-legion-606-tester}')`,
	`select setval('outbox_write_mark_seq', 120)`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
		(1001, 'supervise', 'LEGION-602', '{"op":"start","tree":"LEGION-602","role":"tester","generation":1}', 0, now(), '', 90),
		(1002, 'supervise', 'LEGION-602', '{"op":"start","tree":"LEGION-602","role":"reviewer","generation":1}', 0, now(), '', 110),
		(1101, 'supervise', 'LEGION-607',
			'{"op":"start","tree":"LEGION-607","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
			2, '2026-12-26T10:00:00Z', 'tried', 111),
		(1102, 'supervise', 'LEGION-607', '{"op":"start","tree":"LEGION-607","role":"reviewer","generation":1,"releaseResume":true}',
			0, now(), '', 112),
		(1103, 'supervise', 'LEGION-607', '{"op":"suspend","tree":"LEGION-607","role":"implementer","generation":1,"exitWake":true}',
			0, now(), '', 113),
		(1104, 'controller_notice', 'LEGION-607', '{"kind":"provider-errors","issue":"LEGION-607","body":"x"}', 0, now(), '', 114),
		(1204, 'task_branch', 'LEGION-607',
			'{"generation":1,"task":"x","readAttestations":true,"heads":{"main":"0123456789abcdef0123456789abcdef01234567"}}',
			0, now(), '', 115)`,
}

type oldReaderFact struct {
	name, query string
}

func oldReaderFacts() []oldReaderFact {
	claim := func(token string) string {
		return `select state || ' ' || suspended_by || ' ' || coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') ||
			' ' || step_suspended::text || ' ' || retired_at_write_mark::text || ' ' || coalesce(locator->>'incarnation', '-')
			from claims where token = '` + token + `'`
	}
	payload := func(id string) string { return `select kind || ' ' || payload::text from outbox where id = ` + id }
	return []oldReaderFact{
		{"the claim an operator suspended", claim("legion-legion-legion-601-tester")},
		{"the claim the controller suspended", claim("legion-legion-legion-601-reviewer")},
		{"the claim an operator's claims stop retired", claim("legion-legion-legion-602-tester")},
		{"the claim the open pause stopped", claim("legion-legion-legion-603-tester")},
		{"the starts the old admission admits past the stop", `select coalesce(string_agg(o.id::text, ',' order by o.id), 'none')
			from outbox o, claims c where c.token = 'legion-legion-legion-602-tester' and o.issue = c.issue
				and o.kind = 'supervise' and o.payload->>'op' = 'start' and o.write_mark > c.retired_at_write_mark`},
		{"the pause's stop of its worker", `select s.ended_as || ' ' || p.reason || ' ' || coalesce(p.ended_at::text, 'open')
			from project_pause_stops s join project_pauses p on p.id = s.pause_id where s.claim = 'legion-legion-legion-603-tester'`},
		{"the open pause's pod hold", `select issue || ' ' || to_char(held_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI')
			from project_pause_pod_holds where ended_at is null`},
		{"the task a person holds", `select state || ' ' || quote_literal(hold_reason) from plan_tasks where issue = 'LEGION-604' and task = 'a'`},
		{"the issue of the held task", `select phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-')
			from issues where key = 'LEGION-604'`},
		{"the issue a person holds at its own phase", `select phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-')
			from issues where key = 'LEGION-605'`},
		{"the backstop wake", payload("1101")},
		{"the start that resumes a release", payload("1102")},
		{"the end of a session that wakes on exit", payload("1103")},
		{"the controller's provider-errors notice", payload("1104")},
		{"the ancestry read with its heads", payload("1204")},
		{"the write mark sequence past every mark", `select ((select last_value from outbox_write_mark_seq) >=
			(select max(write_mark) from outbox))::text`},
		{"the live attempt", claim("legion-legion-legion-608-implementer")},
		{"the phase task the claim a project release stopped keeps", `select c.state || ' ' || c.suspended_by || ' ' ||
			d.delivery_id || ' ' || d.task || ' ' || d.phase
			from claims c join pending_task_deliveries d on d.claim_token = c.token where c.token = 'legion-legion-legion-609-implementer'`},
		{"the pod hold of the issue an operator suspended", `select issue || ' ' || reason || ' ' || passes::text from pod_holds where not ended`},
		{"the open pause's held wake", `select claim || ' ' || kind || ' ' || (pause_id = (select id from project_pauses))::text
			from pod_resumes where closed_at is null`},
		{"the release give-up the open pause keeps", `select issue || ' ' || issue_release_id::text from pod_release_give_ups where issue = 'LEGION-603'`},
		{"the release give-up of an issue no pause stopped", `select issue || ' ' || issue_release_id::text || ' ' ||
			to_char(at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI') from pod_release_give_ups where issue = 'LEGION-607'`},
		{"the pause's pod hold that ended because its pod was deleted", `select issue || ' ' || ended_why || ' ' ||
			to_char(ended_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI') from project_pause_pod_holds where ended_at is not null`},
		{"the pause hold of the pod replacement", `select r.operation || ' ' || coalesce(h.issue, 'none')
			from pod_replacements r left join project_pause_pod_holds h on h.id = r.pause_hold_id`},
		{"the branch refusal", `select issue || ' ' || generation::text || ' ' || kind || ' ' || reason from branch_refusals`},
		{"the close comment", `select issue || ' ' || repo || ' ' || number::text || ' ' ||
			to_char(attempted_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI') from close_comments`},
	}
}

func readFact(t *testing.T, st *Store, query string) string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), query)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return "unreadable: " + err.Error()
		}
		read = append(read, value)
	}
	if err := rows.Err(); err != nil {
		return "unreadable: " + err.Error()
	}
	return strings.Join(read, "|")
}

// A store the 6ca8f1c4 daemon wrote, holding an inherited pause, holds of both classes, a claims
// stop, person holds of both forms, a release, a claim a project release stopped with the phase
// task it keeps, and starts in old encodings, converts and then downgrades to 6ca8f1c4: each fact
// reads as it read on the 6ca8f1c4 store. A fact's control is the converted store where the
// conversion changed it, and a 6ca8f1c4 store without it where the conversion kept it, each
// reading otherwise.
func TestTheDowngradeTo6ca8f1c4RestoresEachFactForTheOldReader(t *testing.T) {
	t.Parallel()
	const project = "LEGION"
	old, dsn := sOldStore(t)
	execAll(t, old, representableSeed...)
	facts := oldReaderFacts()
	want := make([]string, len(facts))
	for i, fact := range facts {
		want[i] = readFact(t, old, fact.query)
		if strings.HasPrefix(want[i], "unreadable") || want[i] == "" {
			t.Fatalf("the 6ca8f1c4 store does not hold %s: %s", fact.name, want[i])
		}
	}
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	unseeded, _ := sOldStore(t)
	for i, fact := range facts {
		if got := readFact(t, old, fact.query); got == want[i] {
			if without := readFact(t, unseeded, fact.query); without == want[i] {
				t.Errorf("both the converted store and a 6ca8f1c4 store without the seed read %s as %s, so this check cannot fail", fact.name, without)
			}
		}
	}
	converted := oneRow(t, old, `select epoch::text from leader where project = $1`, project)
	captured := oneRow(t, old, `select max((row_image->>'id')::bigint)::text from upgrade_captured_rows where relation = 'issue_releases'`)

	result := downgradeOf(t, old, project)

	if result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	for i, fact := range facts {
		if got := readFact(t, old, fact.query); got != want[i] {
			t.Errorf("after the downgrade %s reads %q, want %q as on the 6ca8f1c4 store", fact.name, got, want[i])
		}
	}
	if got := oneRow(t, old, `select c.state || ' ' || (select count(*) from outbox o where o.issue = c.issue and o.kind = 'supervise'
			and o.payload->>'op' = 'start' and o.payload->>'role' = c.role)::text
		from claims c where c.token = 'legion-legion-legion-606-tester'`); got != "queued 1" {
		t.Errorf("the role the settled release stopped reads %q, want it queued with the one start that resumes it", got)
	}
	if next := mustInt(t, oneRow(t, old, `select nextval(pg_get_serial_sequence('issue_releases', 'id'))::text`)); next <= mustInt(t, captured) {
		t.Errorf("the next issue_releases id is %d, want it past %s, the id the store held", next, captured)
	}
	assertRepairRetired(t, old, project, converted)
	standing := map[int64]bool{}
	for _, version := range result.Standing {
		standing[version] = true
	}
	for _, version := range schemaVersionRows(t, old) {
		number := mustInt(t, version)
		if !slices.Contains(sOldVersions, int(number)) && !standing[number] {
			t.Errorf("schema_version records %d after the downgrade, which is neither a 6ca8f1c4 version nor one the downgrade left standing", number)
		}
	}
	for _, version := range migrations.LossyVersions {
		if slices.Contains(schemaVersionRows(t, old), strconv.Itoa(version)) {
			t.Errorf("the lossy version %d is still recorded, so an upgrade again would not capture it", version)
		}
	}
}

func mustInt(t *testing.T, text string) int64 {
	t.Helper()
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("%q is no number", text)
	}
	return number
}

func assertRepairRetired(t *testing.T, st *Store, project, convertedEpoch string) {
	t.Helper()
	for _, holds := range []string{"claim_holds", "person_holds"} {
		if !tableHeld(t, st, holds) {
			t.Errorf("%s is gone after the downgrade, want it kept with each consumption it records", holds)
		} else if got := oneRow(t, st, `select count(*)::text from `+holds+` where consumed_at is null`); got != "0" {
			t.Errorf("%s holds %s standing rows after the downgrade, so an upgrade again would read a stale hold", holds, got)
		}
	}
	if got := oneRow(t, st, `select count(*)::text from pg_trigger where tgname = 'leader_admission'`); got != "0" {
		t.Error("leader_admission outlives the downgrade, so 6ca8f1c4 takes no epoch")
	}
	if got := oneRow(t, st, `select count(*)::text from information_schema.columns
		where table_name = 'project_pauses' and column_name = 'holds_controller'`); got != "0" {
		t.Error("project_pauses.holds_controller outlives the downgrade, so 6ca8f1c4 opens no pause")
	}
	if got := oneRow(t, st, `select string_agg(state, ',') from upgrade_cutover`); got != "reversed" {
		t.Errorf("the cutover rows read %s, want the one conversion reversed", got)
	}
	if !tableHeld(t, st, "upgrade_captured_rows") || !tableHeld(t, st, "writer_retirements") {
		t.Error("the capture or writer_retirements is gone, want both kept as the archive")
	}
	if got := oneRow(t, st, `select epoch::text from leader where project = $1`, project); mustInt(t, got) != mustInt(t, convertedEpoch)+1 {
		t.Errorf("the epoch of %s is %s after the downgrade, want %s moved on once", project, got, convertedEpoch)
	}
}

type schemaObject struct{ kind, table, text string }

const schemaObjects = `select 'column', table_name::text, table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' ||
		coalesce(column_default, '') from information_schema.columns where table_schema = current_schema()
	union all
	select case when contype = 'n' then 'not null' else 'constraint' end, conrelid::regclass::text,
		case when contype = 'n' then conrelid::regclass::text || '.' ||
				(select attname::text from pg_attribute where attrelid = conrelid and attnum = conkey[1]) || ' ' || pg_get_constraintdef(oid)
			else conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) end
		from pg_constraint where connamespace = current_schema()::regnamespace and conrelid <> 0
	union all
	select case when i.indisunique then 'unique index' else 'index' end, c.relname::text, pg_get_indexdef(i.indexrelid)
		from pg_index i join pg_class c on c.oid = i.indrelid where c.relnamespace = current_schema()::regnamespace
	union all
	select 'trigger', tgrelid::regclass::text, pg_get_triggerdef(oid) from pg_trigger
		where not tgisinternal and tgrelid in (select oid from pg_class where relnamespace = current_schema()::regnamespace)
	union all
	select 'function', '', p.oid::regprocedure::text || ' ' || md5(pg_get_functiondef(p.oid)) from pg_proc p
		where p.pronamespace = current_schema()::regnamespace and p.prokind in ('f', 'p')
	union all
	select 'view', viewname::text, viewname || ' ' || md5(definition) from pg_views where schemaname = current_schema()
	union all
	select 'sequence', '', sequence_name::text from information_schema.sequences where sequence_schema = current_schema()`

func schemaObjectsOf(t *testing.T, st *Store) map[schemaObject]bool {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), schemaObjects)
	if err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	objects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (schemaObject, error) {
		var o schemaObject
		return o, row.Scan(&o.kind, &o.table, &o.text)
	})
	if err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	set := make(map[schemaObject]bool, len(objects))
	for _, object := range objects {
		set[object] = true
	}
	return set
}

func columnOf(object schemaObject) string {
	column, _, _ := strings.Cut(object.text, " ")
	return column
}

func residueBreaksTheOldReader(old, downgraded map[schemaObject]bool) []string {
	tables, columns := map[string]bool{}, map[string]bool{}
	for object := range old {
		if object.kind == "column" {
			tables[object.table] = true
			columns[columnOf(object)] = true
		}
	}
	var broken []string
	for object := range old {
		if !downgraded[object] && !widenedReviewHead(object) {
			broken = append(broken, "missing "+object.kind+": "+object.text)
		}
	}
	for object := range downgraded {
		if old[object] || !tables[object.table] || widenedReviewHead(object) {
			continue
		}
		switch {
		case object.kind == "not null" && columns[columnOf(object)]:
			broken = append(broken, "extra not-null constraint on a 6ca8f1c4 column: "+object.text)
		case object.kind == "trigger", object.kind == "constraint", object.kind == "unique index":
			broken = append(broken, "extra "+object.kind+" on a 6ca8f1c4 table: "+object.text)
		case object.kind == "column" && strings.Contains(object.text, " NO ") && strings.HasSuffix(object.text, " NO "):
			broken = append(broken, "extra column 6ca8f1c4 writes no value for: "+object.text)
		}
	}
	slices.Sort(broken)
	return broken
}

func widenedReviewHead(object schemaObject) bool {
	return object.kind == "constraint" && (strings.Contains(object.text, "review_assignments_head_check") ||
		strings.Contains(object.text, "submitted_reviews_head_check"))
}

// After the downgrade the store holds every table, column, constraint, index, trigger, function,
// view and sequence a store at 6ca8f1c4's versions holds, as that store holds it, and nothing more
// on a table 6ca8f1c4 writes that could refuse its writes: no trigger, constraint or unique index,
// no not-null constraint on a column 6ca8f1c4 has, and no column without a value 6ca8f1c4 does not
// write. A not-null constraint PostgreSQL 18 catalogues for a column the downgrade keeps counts
// with that column. The one difference is the head checks of 20261224171038, whose header keeps
// them widened. The reference is a store at 6ca8f1c4's versions built from 6ca8f1c4's own migration
// files, byte for byte the ones this build embeds for those versions. It leaves out by construction
// what 6ca8f1c4 keeps outside the migrated schema: claims_architect, which 6ca8f1c4 builds
// concurrently while it serves (20261225235304_claims_over.up.sql:65-66), is in neither store, and
// the archive the downgrade keeps (upgrade_cutover, the capture tables, writer_retirements and the
// consumed holds)
// is on no table 6ca8f1c4 writes, so it is no residue. The controls are the converted store, and the
// downgraded store with a 6ca8f1c4 column made not null and another one made nullable, an index of
// claims dropped and a check constraint added to close_comments, which each differ.
func TestTheDowngradeTo6ca8f1c4LeavesTheSchemaThe6ca8f1c4DaemonReads(t *testing.T) {
	t.Parallel()
	const project = "INVSCHEMA"
	reference, _ := sOldStore(t)
	want := schemaObjectsOf(t, reference)
	st, _ := convertedOldStore(t, project, representableSeed...)
	if broken := residueBreaksTheOldReader(want, schemaObjectsOf(t, st)); len(broken) == 0 {
		t.Fatal("the converted store reads as the 6ca8f1c4 schema, so this check cannot fail")
	}

	if result := downgradeOf(t, st, project); result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}

	if broken := residueBreaksTheOldReader(want, schemaObjectsOf(t, st)); len(broken) > 0 {
		t.Errorf("the downgraded schema differs from 6ca8f1c4's in %d ways:\n%s", len(broken), strings.Join(broken, "\n"))
	}
	execAll(t, st, `alter table close_comments alter column attempted_at set not null`,
		`alter table close_comments alter column issue drop not null`)
	broken := strings.Join(residueBreaksTheOldReader(want, schemaObjectsOf(t, st)), "\n")
	for _, changed := range []string{"close_comments.attempted_at", "close_comments.issue"} {
		if !strings.Contains(broken, changed) {
			t.Errorf("control: with %s's nullability changed the comparison reads\n%s\nwant %s named", changed, broken, changed)
		}
	}
	if version := mustInt(t, oneRow(t, st, `select current_setting('server_version_num')`)); version >= 180000 {
		for _, named := range []string{"extra not-null constraint on a 6ca8f1c4 column: close_comments.attempted_at",
			"missing not null: close_comments.issue"} {
			if !strings.Contains(broken, named) {
				t.Errorf("control: PostgreSQL %d's not-null constraints read\n%s\nwant %q", version, broken, named)
			}
		}
	}
	dropped := oneRow(t, st, `select c.relname::text from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'claims'::regclass and not i.indisunique order by c.relname limit 1`)
	execAll(t, st, `drop index `+pgx.Identifier{dropped}.Sanitize(),
		`alter table close_comments add constraint planted_issue_named check (issue <> '')`)
	broken = strings.Join(residueBreaksTheOldReader(want, schemaObjectsOf(t, st)), "\n")
	for _, named := range []string{"missing index: CREATE INDEX " + dropped + " ON public.claims",
		"extra constraint on a 6ca8f1c4 table: close_comments planted_issue_named CHECK"} {
		if !strings.Contains(broken, named) {
			t.Errorf("control: with an index dropped and a constraint added the comparison reads\n%s\nwant %q", broken, named)
		}
	}
}

const killedProjectClaim = `insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
	state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at)
	values ('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '', 'suspended',
		0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`

const killedProjectIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-208', 'LEGION-208', 'legion', 'a held claim', 'implementing', 1, 'in_progress', 'A', 1)`

// A downgrade killed at any point of its one transaction before its commit, once it holds the
// conversion's locks, after a way back, after the restores and after the epoch fence, leaves the
// store as a logical dump read it before; run again, it downgrades. The control is the rerun's
// store, which the same dump reads otherwise.
func TestADowngradeKilledBeforeItsCommitLeavesNothingAndRunsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ project, stage string }{
		{"INVKILLLOCKED", "inverse:locked"},
		{"INVKILLREVERSED", "inverse:reversed:" + strconv.FormatInt(versionClaimsOver, 10)},
		{"INVKILLRESTORED", "inverse:restored"},
		{"INVKILLFENCED", "inverse:fenced"},
	} {
		t.Run(row.stage, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, representableSeed...)
			data, schema := logicalDump(t, dsn, "--data-only"), logicalDump(t, dsn, "--schema-only")
			var killed sync.Once
			fired := false
			onConversionStage(t, row.project, func(ctx context.Context, _ *upgradeConversion, stage string) {
				if stage != row.stage {
					return
				}
				killed.Do(func() {
					fired = true
					if _, err := st.PG().ExecText(ctx, `select pg_terminate_backend(pid) from pg_locks
						where locktype = 'advisory' and granted and classid = 0 and objid = 1208001 and objsubid = 1
							and database = (select oid from pg_database where datname = current_database())`); err != nil {
						t.Errorf("kill the downgrade's session: %v", err)
					}
				})
			})

			first := downgradeOf(t, st, row.project)

			if !fired || first.Status != UpgradeUnknown {
				t.Fatalf("the downgrade killed at %s = %+v (killed %t), want unknown", row.stage, first, fired)
			}
			if logicalDump(t, dsn, "--data-only") != data || logicalDump(t, dsn, "--schema-only") != schema {
				t.Fatalf("a logical dump changed across the downgrade killed at %s, want nothing of it left", row.stage)
			}
			again := downgradeOf(t, st, row.project)
			if again.Status != Downgraded {
				t.Fatalf("the downgrade run again = %+v, want %s", again, Downgraded)
			}
			if logicalDump(t, dsn, "--data-only") == data {
				t.Error("the dump reads the same after the downgrade that ran, so the dump comparison above could not fail")
			}
			if got := oneRow(t, st, `select state || ' ' || suspended_by from claims where token = 'legion-legion-legion-601-tester'`); got != "suspended operator" {
				t.Errorf("the held claim reads %q after the rerun, want it suspended by the operator again", got)
			}
		})
	}
}

const laterOldSuspension = `insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
	state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at)
	values ('legion-legion-legion-208-reviewer', 'legion', 'LEGION-208', 'LEGION-208', 'reviewer', 1, 7, 'ses-v', '', 'suspended',
		0, 0, 0, 0, 1, 3, 'operator', '2026-12-22T09:00:00Z')`

// A boot after the downgrade, once the 6ca8f1c4 daemon took its epoch and suspended another claim,
// finds the cutover row reversed and every lossy version pending, and converts again with a
// capture of its own: the first conversion's capture stays, the claim the downgrade suspended
// again is held again, and the claim the old daemon suspended after the downgrade is held by the
// second conversion. The control is the downgraded store before that boot, which records no lossy
// version and no second capture.
func TestAnUpgradeAgainAfterTheDowngradeCapturesAgain(t *testing.T) {
	t.Parallel()
	const project = "INVAGAIN"
	st, dsn := convertedOldStore(t, project, killedProjectIssue, killedProjectClaim)
	first := oneRow(t, st, `select conversion_id::text from upgrade_cutover`)
	if result := downgradeOf(t, st, project); result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	if got := oneRow(t, st, `select count(*)::text from upgrade_captured_rows where conversion_id <> $1::uuid`, first); got != "0" {
		t.Fatalf("the downgraded store holds %s captured rows of another conversion before the boot", got)
	}
	if err := oldBootEpoch(t, st, project); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
	}
	execAll(t, st, laterOldSuspension)

	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("the boot after the downgrade: %v", err)
	}

	cutovers := rowsAsText(t, st, `select case when conversion_id = $1::uuid then 'first ' else 'second ' end || state
		from upgrade_cutover order by written_at`, first)
	if !slices.Equal(cutovers, []string{"first reversed", "second converted"}) {
		t.Fatalf("the cutover rows read %v, want the first reversed and a second converted", cutovers)
	}
	if got := rowsAsText(t, st, `select distinct case when conversion_id = $1::uuid then 'first' else 'second' end
		from upgrade_captured_rows where relation = 'claims' and row_key = 'legion-legion-legion-208-tester' order by 1`, first); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("the held claim is captured by %v, want by both conversions", got)
	}
	holds := rowsAsText(t, st, `select token || ' ' || class || ' ' || (conversion_id = $1::uuid)::text from claim_holds
		where consumed_at is null order by token`, first)
	if want := []string{"legion-legion-legion-208-reviewer operator false", "legion-legion-legion-208-tester operator false"}; !slices.Equal(holds, want) {
		t.Errorf("the holds after the second conversion read %v, want %v: each suspension held by the second conversion", holds, want)
	}
}

// A COMMIT of the downgrade whose reply is lost is settled by reading the cutover row: when the
// server committed, the downgrade reports it once and runs nothing again; when it did not, the
// downgrade runs again from its check and commits once.
func TestALostDowngradeCommitReplyReversesOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		cut           testdb.Cut
		attempts      int32
	}{
		{name: "the server committed", project: "INVLOSTAFTER", cut: testdb.CutAfterCommit, attempts: 1},
		{name: "the server did not commit", project: "INVLOSTBEFORE", cut: testdb.CutBeforeCommit, attempts: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			proxied, fault := testdb.CommitFaults(t, dsn)
			through, err := Open(ctx, proxied)
			if err != nil {
				t.Fatalf("open the store through the fault proxy: %v", err)
			}
			t.Cleanup(through.Close)
			var attempts atomic.Int32
			onConversionStage(t, row.project, func(_ context.Context, _ *upgradeConversion, stage string) {
				if stage == "inverse:attempt" {
					attempts.Add(1)
				}
			})
			fired := fault.Cut("update upgrade_cutover set state = 'reversed'", row.cut)

			result := DowngradeTo6ca8f1c4(ctx, through.PG(), row.project)

			testdb.Met(t, fired)
			if result.Status != Downgraded {
				t.Fatalf("the downgrade over a lost COMMIT reply = %+v, want %s", result, Downgraded)
			}
			if got := attempts.Load(); got != row.attempts {
				t.Errorf("the downgrade ran its transaction %d times, want %d", got, row.attempts)
			}
			if got := oneRow(t, st, `select string_agg(state, ',') from upgrade_cutover`); got != "reversed" {
				t.Errorf("the cutover rows read %s, want the one conversion reversed once", got)
			}
			if got := oneRow(t, st, `select state || ' ' || suspended_by from claims where token = 'legion-legion-legion-208-tester'`); got != "suspended operator" {
				t.Errorf("the held claim reads %q, want it suspended by the operator again", got)
			}
		})
	}
}

var pausedWorkerSeed = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-603', 'LEGION-603', 'legion', 'a paused worker', 'implementing', 1, 'in_progress', 'C', 1)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at)
		values ('legion-legion-legion-603-tester', 'legion', 'LEGION-603', 'LEGION-603', 'tester', 1, 7, 'ses-p', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'released', '2026-12-20T13:00:00Z')`,
	`insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ('LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it before the upgrade')`,
	`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
		select id, 'LEGION', 'legion-legion-legion-603-tester', 'LEGION-603', 'tester', '2026-12-20T13:00:00Z',
			'2026-12-20T13:00:00Z', 'stopped', false from project_pauses`,
}

const pauseStopCapture = `insert into upgrade_captured_rows (conversion_id, version, statement, relation, row_key, row_image)
	select c.conversion_id, 20261227053450, 'repair:pause-stops', 'project_pause_stops', s.id::text,
		jsonb_set(to_jsonb(s), '{launch_owed}', 'false'::jsonb)
	from upgrade_cutover c, project_pause_stops s on conflict do nothing`

// The conversion owes an open pause the launch of each worker it stopped; the downgrade puts back
// what each such stop owed before, from the capture the conversion keeps of it, so a stop of a
// worker that held no task owes 6ca8f1c4 no launch again. Its control is the same store with that
// capture gone, where the stop keeps the conversion's value.
func TestTheDowngradeTo6ca8f1c4PutsBackWhatAnOpenPausesStopOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		captured bool
		want     string
	}{
		{name: "the conversion captured the stop", captured: true, want: "false"},
		{name: "control: no capture of the stop", want: "true"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "LEGION"
			st, _ := convertedOldStore(t, project, pausedWorkerSeed...)
			if got := oneRow(t, st, `select launch_owed::text from project_pause_stops`); got != "true" {
				t.Fatalf("the converted stop owes %s, want true: the conversion owes the pause the stopped worker's launch", got)
			}
			if row.captured {
				execAll(t, st, pauseStopCapture)
			} else {
				execAll(t, st, `delete from upgrade_captured_rows where relation = 'project_pause_stops'`)
			}

			if result := downgradeOf(t, st, project); result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}

			if got := oneRow(t, st, `select launch_owed::text from project_pause_stops`); got != row.want {
				t.Errorf("after the downgrade the stop owes %s, want %s", got, row.want)
			}
		})
	}
}

// A writer retired before the conversion stays retired through the conversion's fence and the
// downgrade's: the census reads the store clean after each, and an upgrade again converts with no
// second retirement.
func TestARetirementOutlivesTheConversionsAndTheDowngradesFences(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	seed, dsn := sOldStore(t)
	recordBoot(t, seed, precheckProject)
	execAll(t, seed, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
	if err := oldBootEpoch(t, seed, censusOther); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon of %s took no epoch: %v", censusOther, err)
	}
	if retired := retirementOf(t, seed, censusOther); retired.Status != WriterRetired {
		t.Fatalf("the retirement of %s = %+v, want retired", censusOther, retired)
	}
	assertCensus(t, precheckRead(t, seed, precheckProject), "once the writer is retired", UpgradeClean, "", nil)

	if err := convertAtBoot(ctx, t, dsn, precheckProject); err != nil {
		t.Fatalf("the conversion at a boot of %s: %v", precheckProject, err)
	}
	assertCensus(t, precheckRead(t, seed, precheckProject), "after the conversion's fence", UpgradeClean, "", nil)
	if result := downgradeOf(t, seed, precheckProject); result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	assertCensus(t, precheckRead(t, seed, precheckProject), "after the downgrade's fence", UpgradeClean, "", nil)
	if err := convertAtBoot(ctx, t, dsn, precheckProject); err != nil {
		t.Fatalf("the second conversion with no second retirement: %v", err)
	}
	assertCensus(t, precheckRead(t, seed, precheckProject), "after the second conversion's fence", UpgradeClean, "", nil)
}

var preparationArchiveSeed = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-640', 'LEGION-640', 'legion', 'prepared tasks', 'implementing', 1, 'in_progress', 'A', 1)`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-640', 1, 1, 'owner', 'artifact-640', 'architect', now())`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason, running_kind, position, pass)
		values ('LEGION-640', 1, 'a', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1),
			('LEGION-640', 1, 'b', 1, 'Test it.', '{a}', 'waiting', '', '', 0, 0)`,
	`insert into plan_steps (issue, generation, task, position, role, type) values
		('LEGION-640', 1, 'a', 1, 'implementer', 'implementation'), ('LEGION-640', 1, 'b', 1, 'tester', 'test')`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(2201, 'task_branch', 'LEGION-640', '{"generation":1,"task":"a"}', 0, now(), ''),
		(2202, 'task_branch', 'LEGION-640', '{"generation":1,"task":"b"}', 0, now(), ''),
		(2203, 'issue_branch', 'LEGION-640', '{"generation":1}', 0, now(), '')`,
}

const preparationRows = `select coalesce(string_agg(id::text || ' ' || kind, ',' order by id), 'none') from outbox
	where issue = 'LEGION-640' and kind in ('task_branch', 'issue_branch')`

// The downgrade puts back from the archives of 20261224031636 and 20261224031758 only the queued
// preparation rows still owed: a row of a task that finished since the conversion, or of a
// generation the issue left, is spent and stays out. The control, with nothing spent, reads every
// row as the 6ca8f1c4 store read it.
func TestTheDowngradePutsBackOnlyThePreparationWorkStillOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, want string
		spend               []string
	}{
		{name: "control: nothing spent", project: "INVPREPNONE"},
		{name: "a task finished since the conversion", project: "INVPREPDONE", want: "2202 task_branch,2203 issue_branch",
			spend: []string{`update plan_tasks set state = 'done', running_kind = '', progress.position = 0 where issue = 'LEGION-640' and task = 'a'`}},
		{name: "the issue left the generation", project: "INVPREPGEN", want: "none",
			spend: []string{`update issues set generation = 2 where key = 'LEGION-640'`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, preparationArchiveSeed...)
			want := cmp.Or(row.want, readFact(t, old, preparationRows))
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			if got := readFact(t, old, preparationRows); got != "none" {
				t.Fatalf("the converted store queues the preparation rows %q, want none: the conversion archives them", got)
			}
			execAll(t, old, row.spend...)

			if result := downgradeOf(t, old, row.project); result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}

			if got := readFact(t, old, preparationRows); got != want {
				t.Errorf("after the downgrade the queued preparation rows read %q, want %q", got, want)
			}
		})
	}
}

// A boot killed after its conversion's COMMIT returned, before the daemon serves, leaves a store
// each target takes back: the check before the compatibility image reads it clean and writes
// nothing, and the downgrade to 6ca8f1c4 suspends the held claim again. Its control is a boot
// killed after the conversion's last repair, before that COMMIT, which leaves no conversion for
// either target to take back and writes nothing.
func TestARollbackFromAConversionKilledAfterItsCommitReachesEachTarget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stage string
		converted   bool
	}{
		{name: "killed after COMMIT returned", stage: interruptCommitted, converted: true},
		{name: "control: killed before COMMIT", stage: "repaired"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := sOldStore(t)
			execAll(t, st, killedProjectIssue, killedProjectClaim)
			interruptStore{dsn: dsn, st: st}.killAt(t, row.stage)
			before := storeAsItStands(t, st, dsn)
			var compat StoreDowngrade
			if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
				func(ctx context.Context, tx pgx.Tx) error {
					compat = CheckDowngradeToCompat(ctx, tx, interruptProject)
					return nil
				}); err != nil {
				t.Fatalf("the read-only transaction: %v", err)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Fatal("the check before the compatibility image changed the dumps, the epochs or the version rows")
			}

			result := downgradeOf(t, st, interruptProject)

			if !row.converted {
				if compat.Status != UpgradeRefused {
					t.Errorf("the check before the compatibility image of a store with no conversion = %+v, want refused", compat)
				}
				refusedNaming(t, result, "no converted cutover row stands")
				if after := storeAsItStands(t, st, dsn); after != before {
					t.Error("the refused downgrade changed the dumps, the epochs or the version rows")
				}
				return
			}
			if compat.Status != UpgradeClean {
				t.Errorf("the check before the compatibility image = %+v, want clean", compat)
			}
			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if got := oneRow(t, st, `select state || ' ' || suspended_by from claims where token = 'legion-legion-legion-208-tester'`); got != "suspended operator" {
				t.Errorf("the held claim reads %q after the downgrade, want it suspended by the operator again", got)
			}
		})
	}
}

// The versions the check before the compatibility image takes that image to embed are the ones
// this build embeds, so a store this build converted reads clean there. A migration this build
// adds beyond them fails this test, for its author to pin a compatibility image that embeds it.
func TestTheCompatibilityImageEmbedsTheVersionsThisBuildEmbeds(t *testing.T) {
	t.Parallel()
	var built []int
	for _, migration := range embedded(t) {
		built = append(built, migration.Version)
	}
	compat := slices.Concat(sOldVersions, compatImageVersions)
	slices.Sort(compat)
	slices.Sort(built)
	if !slices.Equal(compat, built) {
		t.Errorf("the compatibility image embeds %d versions and this build %d; the ones only one of them holds: %v",
			len(compat), len(built), symmetricDifference(compat, built))
	}
}

func symmetricDifference(a, b []int) []int {
	var only []int
	for _, version := range a {
		if !slices.Contains(b, version) {
			only = append(only, version)
		}
	}
	for _, version := range b {
		if !slices.Contains(a, version) {
			only = append(only, version)
		}
	}
	return only
}
