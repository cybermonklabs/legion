package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

const operatorPauseAfterTheUpgrade = `insert into project_pauses (project, began_at, by_kind, by_session, reason, holds_controller)
	values ('INVPAUSE', now(), 'operator', '', 'the operator paused it after the upgrade', true)`

// The downgrade to 6ca8f1c4 refuses while a pause the upgraded store opened holds the controller,
// and changes no row, no epoch and no version: a logical dump of the store reads the same. Its
// control is the same store with that pause ended, which downgrades.
func TestTheDowngradeTo6ca8f1c4RefusesAnOpenPauseThatHoldsTheControllerAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		end    bool
		status string
	}{
		{name: "the pause is open", status: UpgradeRefused},
		{name: "the pause has ended", end: true, status: Downgraded},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "INVPAUSE"
			st, dsn := convertedOldStore(t, project)
			execAll(t, st, operatorPauseAfterTheUpgrade)
			if row.end {
				execAll(t, st, `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = ''`)
			}
			data, schema := logicalDump(t, dsn, "--data-only"), logicalDump(t, dsn, "--schema-only")
			epochs, versions := rowsAsText(t, st, "select project || ' ' || epoch from leader order by project"), schemaVersionRows(t, st)

			result := downgradeOf(t, st, project)

			if result.Status != row.status {
				t.Fatalf("the downgrade = %+v, want status %s", result, row.status)
			}
			if row.end {
				return
			}
			if conditions := findingConditions(result); len(conditions) != 1 || !strings.Contains(conditions[0], "pause holds the controller") {
				t.Errorf("the refusal names %q, want only the open pause that holds the controller", conditions)
			}
			if logicalDump(t, dsn, "--data-only") != data || logicalDump(t, dsn, "--schema-only") != schema {
				t.Error("a logical dump of the store changed across the refused downgrade, want it the same")
			}
			if got := rowsAsText(t, st, "select project || ' ' || epoch from leader order by project"); !slices.Equal(got, epochs) {
				t.Errorf("the epochs read %v after the refusal, want %v", got, epochs)
			}
			if got := schemaVersionRows(t, st); !slices.Equal(got, versions) {
				t.Errorf("schema_version records %d versions after the refusal, want the %d it held", len(got), len(versions))
			}
		})
	}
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
		('LEGION-608', 'LEGION-608', 'legion', 'a live attempt', 'implementing', null, null, 1, 'in_progress', 'H', 1)`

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
			0, 0, 0, 0, 1, 3, '', null, '` + locatorOf("legion-legion-legion-608-implementer", "5151:1") + `', 1300, 0)`,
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
// stop, person holds of both forms, a release and starts in old encodings, converts and then
// downgrades to 6ca8f1c4: each fact reads as it read on the 6ca8f1c4 store. A fact's control is
// the converted store where the conversion changed it, and a 6ca8f1c4 store without it where the
// conversion kept it, each reading otherwise.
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

func schemaOf(t *testing.T, st *Store) map[schemaObject]bool {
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
	want := schemaOf(t, reference)
	st, _ := convertedOldStore(t, project, representableSeed...)
	if broken := residueBreaksTheOldReader(want, schemaOf(t, st)); len(broken) == 0 {
		t.Fatal("the converted store reads as the 6ca8f1c4 schema, so this check cannot fail")
	}

	if result := downgradeOf(t, st, project); result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}

	if broken := residueBreaksTheOldReader(want, schemaOf(t, st)); len(broken) > 0 {
		t.Errorf("the downgraded schema differs from 6ca8f1c4's in %d ways:\n%s", len(broken), strings.Join(broken, "\n"))
	}
	execAll(t, st, `alter table close_comments alter column attempted_at set not null`,
		`alter table close_comments alter column issue drop not null`)
	broken := strings.Join(residueBreaksTheOldReader(want, schemaOf(t, st)), "\n")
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
	broken = strings.Join(residueBreaksTheOldReader(want, schemaOf(t, st)), "\n")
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

// The check before the compatibility image refuses a store that records a version the image does
// not embed, naming it, and writes nothing; its control, the same converted store with no such
// version, is clean.
func TestTheDowngradeToCompatRefusesAVersionTheImageDoesNotEmbedAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		extra  bool
		status string
	}{
		{name: "a version the image lacks", extra: true, status: UpgradeRefused},
		{name: "every version the image embeds", status: UpgradeClean},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "INVCOMPAT"
			st, dsn := convertedOldStore(t, project)
			if row.extra {
				execAll(t, st, "insert into schema_version (version) values ("+strconv.Itoa(unembeddedVersion)+")")
			}
			data, schema := logicalDump(t, dsn, "--data-only"), logicalDump(t, dsn, "--schema-only")
			var result StoreDowngrade
			if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
				func(ctx context.Context, tx pgx.Tx) error {
					result = CheckDowngradeToCompat(ctx, tx, project)
					return nil
				}); err != nil {
				t.Fatalf("the read-only transaction: %v", err)
			}

			if result.Status != row.status {
				t.Fatalf("the check before the compatibility image = %+v, want %s", result, row.status)
			}
			if row.extra && !slices.Equal(result.Lacking, []int64{unembeddedVersion}) {
				t.Errorf("the check names %v as lacking, want only %d", result.Lacking, unembeddedVersion)
			}
			if !row.extra && len(result.Findings) != 0 {
				t.Errorf("the clean check names %v", findingConditions(result))
			}
			if logicalDump(t, dsn, "--data-only") != data || logicalDump(t, dsn, "--schema-only") != schema {
				t.Error("a logical dump changed across the check, want it the same")
			}
		})
	}
}

// A store that records a version this build does not embed is unknown to the downgrade, which
// writes nothing; a recorded version it cannot reverse is never passed over.
func TestTheDowngradeTo6ca8f1c4IsUnknownWhereAVersionHasNoWayBack(t *testing.T) {
	t.Parallel()
	const project = "INVUNKNOWN"
	st, dsn := convertedOldStore(t, project)
	execAll(t, st, "insert into schema_version (version) values ("+strconv.Itoa(unembeddedVersion)+")")
	data := logicalDump(t, dsn, "--data-only")

	result := downgradeOf(t, st, project)

	if result.Status != UpgradeUnknown || len(result.Findings) != 1 || result.Findings[0].Migration != unembeddedVersion {
		t.Fatalf("the downgrade = %+v, want unknown naming only %d", result, unembeddedVersion)
	}
	if logicalDump(t, dsn, "--data-only") != data {
		t.Error("a logical dump changed across the unknown downgrade, want it the same")
	}
}

const verifyingPlan = `insert into issues (key, tree, project, title, phase, issue_state, generation, status, rank, last_dispatch_seq)
	values ('LEGION-209', 'LEGION-209', 'legion', 'a verifying issue', 'verifying', 'verifying', 1, 'in_progress', 'B', 1)`

const carriedPlan = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-210', 'LEGION-210', 'legion', 'a carried change', 'implementing', 1, 'in_progress', 'C', 1)`

// Each condition of 6ca8f1c4 that the store holds refuses the downgrade before any write, named:
// the logical dump reads the same. The control row seeds nothing: its converted store holds the
// import the conversion staged for its active issue and sent nowhere, which refuses nothing and
// stays standing, and it downgrades.
func TestEachConditionThe6ca8f1c4DaemonCannotKeepRefusesTheDowngrade(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, condition string
		seed                     []string
		hold, writer             string
	}{
		{name: "nothing it cannot keep", project: "INVREFNONE"},
		{name: "a start that needs a newer plugin", project: "INVREFFLOOR", condition: "plugin contract above 411",
			seed: []string{`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'LEGION-208',
				'{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"minPluginContract":412}', 0, now(), '')`}},
		{name: "a claim's start work that needs a newer plugin", project: "INVREFSTARTFLOOR", condition: "plugin contract above 411",
			seed: []string{`update claims set start_obligation = start_obligation || '{"minPluginContract": 412}'
				where token = 'legion-legion-legion-208-tester'`}},
		{name: "verifying over a task that is no longer the sink", project: "INVREFSINK", condition: "no longer its plan's sink",
			seed: []string{verifyingPlan,
				`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					values ('LEGION-209', 1, 1, 'owner', 'artifact-209', 'architect', now())`,
				`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, pass, verifying_over) values
					('LEGION-209', 1, 'a', 1, 'Build it.', '{}', 'done', 1, true),
					('LEGION-209', 1, 'b', 1, 'Add to it.', '{a}', 'done', 1, false)`}},
		{name: "a carried change before its gate", project: "INVREFCARRY", condition: "carried change has not opened its gate",
			seed: []string{carriedPlan,
				`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, carried_task_attestations)
					values ('LEGION-210', 1, 1, 'owner', 'artifact-210', 'architect', now(), true)`,
				`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, pass) values
					('LEGION-210', 1, 'a', 1, 'Build it.', '{}', 'passed', 1),
					('LEGION-210', 1, 'b', 1, 'Test it.', '{a}', 'waiting', 1)`}},
		{name: "task custody the engine took", project: "INVREFTASK", condition: "task engine wrote task work",
			seed: []string{`insert into task_issue_custody (issue) values ('LEGION-208')`}},
		{name: "an import sent to Dispatch", project: "INVREFIMPORT", condition: "task engine wrote task work",
			seed: []string{`update task_workflow_imports set payload = jsonb_build_object('import_id', import_id) where issue = 'LEGION-208'`}},
		{name: "an effect not reconciled", project: "INVREFEFFECT", condition: "not reconciled",
			seed: []string{`insert into effect_reconciliations (conversion_id, operation, project, issue, reason)
				select conversion_id, 'notice', 'LEGION', 'LEGION-208', 'a notice may have been sent' from upgrade_cutover`}},
		{name: "a lossy version applied with no capture", project: "INVREFCAPTURE", condition: inverseUncapturedCondition,
			seed: []string{`update upgrade_cutover set capture = capture || '{"20261225235259": "unavailable_history"}'`}},
		{name: "the project's own daemon", project: "INVREFOWN", condition: retireHoldCondition, hold: "INVREFOWN"},
		{name: "the project's own writer gate", project: "INVREFWRITER", condition: retireWriterCondition, writer: "INVREFWRITER"},
		{name: "another project's daemon", project: "INVREFOTHER", condition: censusHoldCondition, hold: "INVREFELSE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			execAll(t, st, row.seed...)
			if row.hold != "" {
				takeHeld(t, st, row.hold, holderOptions())
			}
			if row.writer != "" {
				takeWriterGate(t, st, row.writer)
			}
			data := logicalDump(t, dsn, "--data-only")

			result := downgradeOf(t, st, row.project)

			if row.condition == "" {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with nothing seeded = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select count(*)::text from task_workflow_imports
					where issue = 'LEGION-208' and payload is null and receipt is null and imported_at is null`); got != "1" {
					t.Errorf("the store holds %s staged imports of LEGION-208 after the downgrade, want the one the conversion staged", got)
				}
				return
			}
			if result.Status != UpgradeRefused || !slices.ContainsFunc(findingConditions(result), func(condition string) bool {
				return strings.Contains(condition, row.condition)
			}) {
				t.Fatalf("the downgrade = %+v, want refused naming %q", result, row.condition)
			}
			if logicalDump(t, dsn, "--data-only") != data {
				t.Error("a logical dump changed across the refused downgrade, want it the same")
			}
		})
	}
}

const pendingSlotReservation = `insert into admission_slot_reservations (issue, tree, generation, dispatch_revision, slot_index, reserved_at)
	values ('LEGION-208', 'LEGION-208', 1, 1, 0, now())`

// A pending admission slot reservation, which the way back of 20261226171259 refuses, refuses the
// downgrade in its read-only check, naming the version and the reservation's issue, beside every
// other condition the store holds, and writes nothing: the dumps, the epochs and the version rows
// read the same. Its control is the same store with the reservation cleared, which downgrades and
// reads otherwise.
func TestAPendingAdmissionSlotReservationRefusesTheDowngradeBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	const condition = "admission slot reservations are still pending, which the way back of 20261226171259 refuses"
	for _, row := range []struct {
		name, project  string
		pause, cleared bool
	}{
		{name: "a pending admission slot reservation", project: "INVRESERVED"},
		{name: "a pending reservation beside an open pause", project: "INVRESERVEDPAUSE", pause: true},
		{name: "control: the reservation cleared", project: "INVRESERVEDCLEARED", cleared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			execAll(t, st, pendingSlotReservation)
			if row.pause {
				execAll(t, st, operatorPauseAfterTheUpgrade)
			}
			if row.cleared {
				execAll(t, st, `delete from admission_slot_reservations`)
			}
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if row.cleared {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with the reservation cleared = %+v, want %s", result, Downgraded)
				}
				if storeAsItStands(t, st, dsn) == before {
					t.Error("the store reads the same after the downgrade that ran, so the comparison below could not fail")
				}
				return
			}
			if result.Status != UpgradeRefused || result.Error != nil {
				t.Fatalf("the downgrade = %+v, want refused", result)
			}
			at := slices.IndexFunc(result.Findings, func(finding UpgradeFinding) bool { return finding.Condition == condition })
			if at < 0 || result.Findings[at].Migration != 20261226171259 || result.Findings[at].Rows != 1 ||
				!slices.Equal(result.Findings[at].Issues, []string{"LEGION-208"}) {
				t.Errorf("the refused downgrade names %+v, want the reservation of LEGION-208 under 20261226171259", result.Findings)
			}
			if row.pause && !slices.ContainsFunc(findingConditions(result), func(named string) bool { return strings.Contains(named, "pause holds the controller") }) {
				t.Errorf("the refused downgrade names %q, want the open pause beside the reservation", findingConditions(result))
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

type unchangedStore struct{ data, schema, epochs, versions string }

func storeAsItStands(t *testing.T, st *Store, dsn string) unchangedStore {
	t.Helper()
	return unchangedStore{
		data: logicalDump(t, dsn, "--data-only"), schema: logicalDump(t, dsn, "--schema-only"),
		epochs:   strings.Join(rowsAsText(t, st, "select project || ' ' || epoch from leader order by project"), ","),
		versions: strings.Join(schemaVersionRows(t, st), ","),
	}
}

func refusedNaming(t *testing.T, result StoreDowngrade, condition string) {
	t.Helper()
	if result.Status != UpgradeRefused || !slices.ContainsFunc(findingConditions(result), func(named string) bool {
		return strings.Contains(named, condition)
	}) {
		t.Fatalf("the downgrade = %+v, want refused naming %q", result, condition)
	}
}

const heldClaimsStart = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
	(2001, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '')`

// A standing hold that names the start it owes refuses the downgrade before any write, naming the
// hold: the dumps, the epochs and the version rows read the same. Once an operator's resume
// consumes the hold through ConsumeClaimHold, the same store downgrades and leaves the claim's
// start queued for 6ca8f1c4 to run.
func TestAStandingHoldThatOwesAStartRefusesTheDowngradeUntilAResumeConsumesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		consume bool
	}{
		{name: "the hold stands"},
		{name: "a resume consumed the hold", consume: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "INVOWED"
			st, dsn := convertedOldStore(t, project, killedProjectIssue, killedProjectClaim, heldClaimsStart)
			if got := oneRow(t, st, `select owed_start_row::text from claim_holds where token = 'legion-legion-legion-208-tester'`); got != "2001" {
				t.Fatalf("the conversion's hold owes start %s, want 2001", got)
			}
			if row.consume {
				if taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{Token: "legion-legion-legion-208-tester",
					By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-1", IssueStands: issueStands}); err != nil || !taken.Consumed {
					t.Fatalf("the operator's resume of the held claim = %+v, %v, want the hold consumed", taken, err)
				}
			}
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, project)

			if row.consume {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade after the resume = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select c.state || ' ' || (select count(*) from outbox o where o.id = 2001)::text
					from claims c where c.token = 'legion-legion-legion-208-tester'`); got != "queued 1" {
					t.Errorf("the resumed claim reads %q, want queued with its start 2001 still queued", got)
				}
				return
			}
			refusedNaming(t, result, "a standing claim hold names a start it owes")
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

const otherProjectIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('OTHER-5', 'OTHER-5', 'other', 'another project''s issue', 'implementing', 1, 'in_progress', 'Z', 1)`

const fencedStartOf = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
	(3001, '%s', '%s', '{"op":"start","tree":"%s","role":"tester","generation":1%s}', 0, now(), '')`

func fencedRow(kind, issue, fence string) string {
	return fmt.Sprintf(fencedStartOf, kind, issue, issue, fence)
}

// The downgrade's guard reads the roundFence key alone, so these rows carry it with a placeholder
// value. A fenced start still owed anywhere in the database refuses the downgrade to 6ca8f1c4,
// which takes the whole database back, naming the class, with the dumps, the epochs and the
// version rows the same; a fenced start of the project refuses the check before the compatibility
// image, whose decoder knows no roundFence either. Once the start ran and its lease finished it,
// as record's finishLease deletes a delivered row, both proceed. A start without roundFence and a
// row of another kind refuse nothing.
func TestAFencedStartStillOwedRefusesTheDowngrade(t *testing.T) {
	t.Parallel()
	const fence = `,"roundFence":{"round":3}`
	for _, row := range []struct {
		name                  string
		seed                  []string
		refused, compatRefuse bool
	}{
		{name: "a fenced start of the project", seed: []string{fencedRow("supervise", "LEGION-208", fence)}, refused: true, compatRefuse: true},
		{name: "a fenced start of another resident project", seed: []string{otherProjectIssue, fencedRow("supervise", "OTHER-5", fence)},
			refused: true},
		{name: "the fenced start ran and its lease finished it", seed: []string{fencedRow("supervise", "LEGION-208", fence),
			`update outbox set lease_token = 'lease-3001', lease_until = now() + interval '1 minute' where id = 3001`,
			`delete from outbox where id = 3001 and lease_token = 'lease-3001'`}},
		{name: "a start without roundFence", seed: []string{fencedRow("supervise", "LEGION-208", "")}},
		{name: "a row of another kind", seed: []string{fencedRow("notice", "LEGION-208", fence)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "LEGION"
			st, dsn := convertedOldStore(t, project, killedProjectIssue)
			execAll(t, st, row.seed...)
			before := storeAsItStands(t, st, dsn)
			var compat StoreDowngrade
			if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
				func(ctx context.Context, tx pgx.Tx) error {
					compat = CheckDowngradeToCompat(ctx, tx, project)
					return nil
				}); err != nil {
				t.Fatalf("the read-only transaction: %v", err)
			}

			result := downgradeOf(t, st, project)

			if row.compatRefuse {
				refusedNaming(t, compat, fencedStartClass)
			} else if compat.Status != UpgradeClean {
				t.Errorf("with %s the compat check = %+v, want clean", row.name, compat)
			}
			if !row.refused {
				if result.Status != Downgraded {
					t.Fatalf("with %s the downgrade = %+v, want %s", row.name, result, Downgraded)
				}
				return
			}
			refusedNaming(t, result, fencedStartClass)
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

const (
	checkStartCapture       = "testdata/check-start-capture.json"
	checkStartCaptureSHA256 = "28b31602ca2f7081fbb2f1a5bd701ceaac686a59e7b0fc0f699c6f1777e6cd92"
)

type capturedCheckStarts struct {
	Armed, Marked json.RawMessage
	Issue         string
}

func readCheckStartCapture(t *testing.T) capturedCheckStarts {
	t.Helper()
	raw, err := os.ReadFile(checkStartCapture)
	if err != nil {
		t.Fatalf("read %s: %v", checkStartCapture, err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != checkStartCaptureSHA256 {
		t.Fatalf("%s hashes to %x, want %s, the bytes this test pins", checkStartCapture, sum, checkStartCaptureSHA256)
	}
	var capture capturedCheckStarts
	if err := json.Unmarshal(raw, &capture); err != nil || len(capture.Armed) == 0 || len(capture.Marked) == 0 || capture.Issue == "" {
		t.Fatalf("%s holds no armed and marked start of an issue (%v)", checkStartCapture, err)
	}
	return capture
}

// The two fenced starts of a check start in testdata/check-start-capture.json, armed before its
// mark and marked after it, each refuse the downgrade to 6ca8f1c4 while queued, for the project
// they belong to and for another project of the same database, naming the class, with the dumps,
// the epochs and the version rows the same. Once the ordinary finish retires the row, as record's
// finishLease deletes it, the downgrade proceeds.
func TestTheCapturedFencedStartsRefuseTheDowngradeUntilTheirFinish(t *testing.T) {
	t.Parallel()
	capture := readCheckStartCapture(t)
	project := strings.SplitN(capture.Issue, "-", 2)[0]
	issue := `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('` + capture.Issue + `', '` + capture.Issue + `', '` + strings.ToLower(project) + `', 'a protected merge', 'implementing', 8, 'in_progress', 'A', 1)`
	for _, payload := range []struct {
		name string
		body json.RawMessage
	}{{"armed", capture.Armed}, {"marked", capture.Marked}} {
		for _, row := range []struct {
			name, project string
			finished      bool
		}{
			{name: "its own project", project: project},
			{name: "another project", project: "LEGION"},
			{name: "after its finish", project: project, finished: true},
		} {
			t.Run(payload.name+" "+row.name, func(t *testing.T) {
				t.Parallel()
				st, dsn := convertedOldStore(t, row.project, issue)
				execAll(t, st, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
					values (4001, 'supervise', '`+capture.Issue+`', '`+strings.ReplaceAll(string(payload.body), "'", "''")+`', 0, now(), '')`)
				if row.finished {
					execAll(t, st, `update outbox set lease_token = 'lease-4001', lease_until = now() + interval '1 minute' where id = 4001`,
						`delete from outbox where id = 4001 and lease_token = 'lease-4001'`)
				}
				before := storeAsItStands(t, st, dsn)

				result := downgradeOf(t, st, row.project)

				if row.finished {
					if result.Status != Downgraded {
						t.Fatalf("the downgrade after the finish = %+v, want %s", result, Downgraded)
					}
					return
				}
				refusedNaming(t, result, fencedStartClass)
				if after := storeAsItStands(t, st, dsn); after != before {
					t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
				}
			})
		}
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

// A condition the 6ca8f1c4 daemon cannot keep, written after the downgrade's read-only check and
// before its locks, refuses the downgrade under its locks, which writes nothing: the dumps, the
// epochs and the version rows read as they read once that condition was written. Its control is
// the same downgrade with nothing written there, which downgrades.
func TestAConditionWrittenBeforeTheLocksRefusesTheDowngradeUnderThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		write         bool
	}{
		{name: "an open pause written before the locks", project: "INVRECHECK", write: true},
		{name: "control: nothing written", project: "INVRECHECKNONE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			var once sync.Once
			var written unchangedStore
			fired := false
			onConversionStage(t, row.project, func(_ context.Context, _ *upgradeConversion, stage string) {
				if stage != "inverse:attempt" || !row.write {
					return
				}
				once.Do(func() {
					fired = true
					execAll(t, st, operatorPauseAfterTheUpgrade)
					written = storeAsItStands(t, st, dsn)
				})
			})

			result := downgradeOf(t, st, row.project)

			if !row.write {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with nothing written before its locks = %+v, want %s", result, Downgraded)
				}
				return
			}
			if !fired {
				t.Fatal("the downgrade never reached its locked transaction, so nothing was written before its locks")
			}
			refusedNaming(t, result, "pause holds the controller")
			if after := storeAsItStands(t, st, dsn); after != written {
				t.Error("the dumps, the epochs or the version rows changed across the downgrade refused under its locks, want each the same")
			}
		})
	}
}

const claimsStopToken = "legion-legion-legion-620-tester"

var claimsStopSeed = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-620', 'LEGION-620', 'legion', 'a claims stop', 'implementing', 1, 'in_progress', 'A', 1)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, stopped_at, last_start_row, retired_at_write_mark)
		values ('` + claimsStopToken + `', 'legion', 'LEGION-620', 'LEGION-620', 'tester', 1, 7, 'ses-s', '', 'retired',
			0, 0, 0, 0, 1, 3, '2026-12-20T12:00:00Z', 900, 100)`,
	`select setval('outbox_write_mark_seq', 120)`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
		(2101, 'supervise', 'LEGION-620', '{"op":"start","tree":"LEGION-620","role":"tester","generation":1}', 0, now(), '', 90),
		(2102, 'supervise', 'LEGION-620', '{"op":"start","tree":"LEGION-620","role":"tester","generation":1}', 0, now(), '', 110)`,
}

const (
	stoppedClaimRead = `select state || ' ' || retired_at_write_mark::text || ' ' ||
		coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') || ' ' || coalesce(locator->>'incarnation', '-')
		from claims where token = '` + claimsStopToken + `'`
	startsPastTheStop = `select coalesce(string_agg(o.id::text, ',' order by o.id), 'none') from outbox o, claims c
		where c.token = '` + claimsStopToken + `' and o.issue = c.issue and o.kind = 'supervise' and o.payload->>'op' = 'start'
			and o.write_mark > c.retired_at_write_mark`
)

// A claims stop is no hold: the conversion holds no stopped claim, and the downgrade puts a stopped
// claim back retired, with its mark and stopped_at from the capture, while no start of it has run
// since. The start written after the stop stays queued above that mark, so 6ca8f1c4 runs it once,
// as it read on the 6ca8f1c4 store. A claim whose later start ran keeps that run: working with its
// incarnation, or queued once its session ended, where the way back of 20261225235304 would retire
// it again.
func TestTheDowngradePutsAClaimsStopBackWhileNoLaterStartHasRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		ran           []string
		claim         string
	}{
		{name: "the later start is still queued", project: "INVSTOPQUEUED"},
		{name: "the later start ran and its session runs", project: "INVSTOPRAN", ran: []string{`delete from outbox where id = 2102`,
			`update claims set state = 'working', locator = '` + locatorOf(claimsStopToken, "7777:1") + `', last_start_row = 2102
				where token = '` + claimsStopToken + `'`}, claim: "working 0 - 7777:1"},
		{name: "the later start ran and its session ended", project: "INVSTOPENDED", ran: []string{`delete from outbox where id = 2102`,
			`update claims set last_start_row = 2102 where token = '` + claimsStopToken + `'`}, claim: "queued 0 - -"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, claimsStopSeed...)
			claim, starts := cmp.Or(row.claim, readFact(t, old, stoppedClaimRead)), readFact(t, old, startsPastTheStop)
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			if got := oneRow(t, old, `select count(*)::text from claim_holds where token = $1`, claimsStopToken); got != "0" {
				t.Fatalf("the conversion holds the stopped claim with %s holds, want none: a claims stop is no hold", got)
			}
			if got := readFact(t, old, stoppedClaimRead); got == claim {
				t.Fatalf("the converted store reads the stopped claim as %q, the reading the downgrade must make, so this check cannot fail", got)
			}
			execAll(t, old, row.ran...)

			result := downgradeOf(t, old, row.project)

			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if got := readFact(t, old, stoppedClaimRead); got != claim {
				t.Errorf("after the downgrade the stopped claim reads %q, want %q", got, claim)
			}
			if row.ran == nil {
				if got := readFact(t, old, startsPastTheStop); got != starts || starts != "2102" {
					t.Errorf("after the downgrade the starts 6ca8f1c4 admits past the stop read %q, want %q as on the 6ca8f1c4 store", got, starts)
				}
			}
		})
	}
}

// A claims stop stays a mark through a conversion, the downgrade to 6ca8f1c4 and a conversion
// again: neither conversion holds the stopped claim, and each fences its launches at a nonzero
// stopped start row. Its control is the same claim suspended by an operator instead, which each
// conversion holds.
func TestAClaimsStopStaysAMarkThroughTheDowngradeAndAnUpgradeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		edit          []string
	}{
		{name: "a claims stop", project: "INVSTOPAGAIN"},
		{name: "control: an operator's suspension", project: "INVSTOPHELD", edit: []string{`update claims set state = 'suspended',
			suspended_by = 'operator', retired_at_write_mark = 0 where token = '` + claimsStopToken + `'`,
			`delete from outbox where issue = 'LEGION-620'`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, claimsStopSeed...)
			execAll(t, old, row.edit...)
			const mark = `select (select count(*) from claim_holds where token = $1)::text || ' held, fenced ' ||
				(select (stopped_start_row > 0)::text from claims where token = $1)`
			for round, step := range []string{"the conversion", "the conversion again"} {
				if round > 0 {
					if result := downgradeOf(t, old, row.project); result.Status != Downgraded {
						t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
					}
					if err := oldBootEpoch(t, old, row.project); err != nil {
						t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
					}
				}
				if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				got := oneRow(t, old, mark, claimsStopToken)
				if stop := row.edit == nil; stop != (got == "0 held, fenced true") {
					t.Errorf("after %s the claim reads %q, want 0 holds and a fence exactly for the claims stop", step, got)
				}
				if row.edit != nil && !strings.HasPrefix(got, "1 held") {
					t.Errorf("after %s the suspended claim reads %q, want it held once", step, got)
				}
			}
		})
	}
}

const (
	heldTaskIssue  = "LEGION-630"
	heldClaimToken = "legion-legion-legion-631-tester"
)

var standingHoldSeed = []string{
	`insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq) values
		('LEGION-630', 'LEGION-630', 'legion', 'a held task', 'held', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-631', 'LEGION-631', 'legion', 'a held claim', 'implementing', null, 1, 'in_progress', 'B', 1)`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-630', 1, 1, 'owner', 'artifact-630', 'architect', now())`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason, running_kind, position, pass)
		values ('LEGION-630', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1)`,
	`insert into plan_steps (issue, generation, task, position, role, type) values ('LEGION-630', 1, 'a', 1, 'implementer', 'implementation')`,
	`insert into issue_holds (issue, held_at) values ('LEGION-630', '2026-12-21T09:00:00Z')`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at)
		values ('` + heldClaimToken + `', 'legion', 'LEGION-631', 'LEGION-631', 'tester', 1, 7, 'ses-h', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`,
}

// A hold standing at the downgrade that the downgrade cannot put back refuses it before any write,
// naming the hold's issue: a person hold on a task a later plan version gave again, and a claim
// hold whose claim moved to a new generation. The dumps, the epochs and the version rows read the
// same. The control is the same store with both holds as the conversion wrote them, which
// downgrades with the task held and the claim suspended by the operator again.
func TestAStandingHoldTheDowngradeCannotPutBackRefusesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, issue string
		edit                 []string
	}{
		{name: "a person hold on a task a later plan version gave again", project: "INVHOLDPLAN", issue: heldTaskIssue, edit: []string{
			`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-630', 1, 2, 'owner', 'artifact-630-2', 'architect', now())`,
			`update plan_tasks set plan_version = 2 where issue = 'LEGION-630' and task = 'a'`}},
		{name: "a claim hold whose claim moved to a new generation", project: "INVHOLDCLAIM", issue: "LEGION-631", edit: []string{
			`update claims set generation = 2 where token = '` + heldClaimToken + `'`}},
		{name: "control: both holds as the conversion wrote them", project: "INVHOLDNONE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, standingHoldSeed...)
			if got := oneRow(t, st, `select (select count(*) from person_holds where consumed_at is null and issue = 'LEGION-630' and task = 'a')::text
				|| ' ' || (select count(*) from claim_holds where consumed_at is null and token = $1)::text`, heldClaimToken); got != "1 1" {
				t.Fatalf("the conversion's standing person and claim holds read %q, want one of each", got)
			}
			execAll(t, st, row.edit...)
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if row.edit == nil {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with both holds as the conversion wrote them = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select (select state from plan_tasks where issue = 'LEGION-630' and task = 'a') || ' ' ||
					(select state || ' ' || suspended_by from claims where token = $1)`, heldClaimToken); got != "held suspended operator" {
					t.Errorf("after the downgrade the held task and the held claim read %q, want the task held and the claim suspended by the operator", got)
				}
				return
			}
			refusedNaming(t, result, "cannot put back")
			if !slices.ContainsFunc(result.Findings, func(finding UpgradeFinding) bool { return slices.Contains(finding.Issues, row.issue) }) {
				t.Errorf("the refusal %+v names no finding of %s", result.Findings, row.issue)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

const (
	heldByOperator        = "legion-legion-legion-701-tester"
	heldByController      = "legion-legion-legion-701-reviewer"
	resumedFromOperator   = "legion-legion-legion-702-tester"
	resumedFromController = "legion-legion-legion-702-reviewer"
)

var holdScopeSeed = []string{
	`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq) values
		('LEGION-701', 'LEGION-701', 'legion', 'two held claims', 'implementing', null, null, 1, 'in_progress', 'A', 1),
		('LEGION-702', 'LEGION-702', 'legion', 'two resumed claims', 'implementing', null, null, 1, 'in_progress', 'B', 1),
		('LEGION-704', 'LEGION-704', 'legion', 'a held task', 'held', 'implementing', null, 1, 'in_progress', 'C', 1),
		('LEGION-705', 'LEGION-705', 'legion', 'held at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'D', 1),
		('LEGION-706', 'LEGION-706', 'legion', 'a released task', 'held', 'implementing', null, 1, 'in_progress', 'E', 1),
		('LEGION-707', 'LEGION-707', 'legion', 'released at its own phase', 'held', 'implementing', 'escalated', 1, 'in_progress', 'F', 1)`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		select key, 1, 1, 'owner', 'artifact-' || key, 'architect', now() from issues where phase = 'held'`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason, running_kind, position, pass)
		values ('LEGION-704', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-704', 1, 'b', 1, 'Test it.', '{a}', 'running', '', 'step', 1, 1),
			('LEGION-705', 1, 'c', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1),
			('LEGION-706', 1, 'd', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1),
			('LEGION-707', 1, 'e', 1, 'Build it.', '{}', 'running', '', 'step', 1, 1)`,
	`insert into plan_steps (issue, generation, task, position, role, type) values
		('LEGION-704', 1, 'a', 1, 'implementer', 'implementation'), ('LEGION-704', 1, 'b', 1, 'tester', 'test'),
		('LEGION-705', 1, 'c', 1, 'implementer', 'implementation'), ('LEGION-706', 1, 'd', 1, 'implementer', 'implementation'),
		('LEGION-707', 1, 'e', 1, 'implementer', 'implementation')`,
	`insert into issue_holds (issue, held_at) select key, '2026-12-21T09:00:00Z' from issues where phase = 'held'`,
	`insert into root_asks (issue, ask, kind, open, seq, waiting_on, waiting_on_seq) values
		('LEGION-705', 'ask-705', 'question', true, 4, 'human', 4), ('LEGION-707', 'ask-707', 'question', true, 4, 'human', 4)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at) values
		('` + heldByOperator + `', 'legion', 'LEGION-701', 'LEGION-701', 'tester', 1, 7, 'ses-a', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z'),
		('` + heldByController + `', 'legion', 'LEGION-701', 'LEGION-701', 'reviewer', 1, 7, 'ses-b', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T11:00:00Z'),
		('` + resumedFromOperator + `', 'legion', 'LEGION-702', 'LEGION-702', 'tester', 1, 7, 'ses-c', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T12:00:00Z'),
		('` + resumedFromController + `', 'legion', 'LEGION-702', 'LEGION-702', 'reviewer', 1, 7, 'ses-d', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'controller', '2026-12-20T13:00:00Z')`,
}

type holdFact struct {
	name, query, held string
	consumed          bool
}

func holdScopeFacts() []holdFact {
	claim := func(token string) string {
		return `select state || ' ' || suspended_by || ' ' || coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-')
			from claims where token = '` + token + `'`
	}
	task := func(issue, task string) string {
		return `select state || ' ' || quote_literal(hold_reason) from plan_tasks where issue = '` + issue + `' and task = '` + task + `'`
	}
	issue := func(key string) string {
		return `select phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-') from issues where key = '` + key + `'`
	}
	return []holdFact{
		{"the claim an operator suspended", claim(heldByOperator), "suspended", false},
		{"the claim the controller suspended", claim(heldByController), "suspended", false},
		{"the task a person holds, which no claim serves", task("LEGION-704", "a"), "held", false},
		{"the issue of the held task", issue("LEGION-704"), "held", false},
		{"the issue a person holds at its own phase", issue("LEGION-705"), "held", false},
		{"the claim whose operator hold a resume consumed", claim(resumedFromOperator), "suspended", true},
		{"the claim whose controller hold the controller's resume consumed", claim(resumedFromController), "suspended", true},
		{"the task whose hold a person's decision consumed", task("LEGION-706", "d"), "held", true},
		{"the issue of the released task", issue("LEGION-706"), "held", true},
		{"the issue whose own hold a person's decision consumed", issue("LEGION-707"), "held", true},
	}
}

func resumeHeldClaim(t *testing.T, st *Store, token claim.Token, by HoldClass, consumption string) ClaimHoldConsumption {
	t.Helper()
	taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{Token: token, By: by,
		Session: "ses_" + string(by), ConsumptionID: consumption, IssueStands: issueStands})
	if err != nil {
		t.Fatalf("the %s's resume %s of %s: %v", by, consumption, token, err)
	}
	return taken
}

func decideHeldIssue(t *testing.T, st *Store, issue, consumption string) []PersonHold {
	t.Helper()
	var released []PersonHold
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := takeExclusiveForTest(ctx, tx); err != nil {
			return err
		}
		var err error
		released, err = ConsumePersonHoldsTx(ctx, tx, issue, "person alice", consumption)
		return err
	}); err != nil {
		t.Fatalf("the person's decision %s on %s: %v", consumption, issue, err)
	}
	return released
}

const standingHoldsOfBothKinds = `select 'claim ' || token from claim_holds where consumed_at is null
	union all select 'person ' || issue || '/' || task from person_holds where consumed_at is null order by 1`

// A converted store keeps person holds of both forms and claim holds of both classes, and a resume
// or a person's decision consumed some of them before the downgrade. The downgrade puts each hold
// still standing back at the scope 6ca8f1c4 held it at: the task held with its hold_reason, the
// issue at its held phase with held_from and hold_reason, the claim suspended by its class with its
// stopped_at. No consumed hold comes back. Each fact's control is the converted store, which reads
// it otherwise.
func TestTheDowngradePutsBackEachStandingHoldAtItsScopeAndNoConsumedOne(t *testing.T) {
	t.Parallel()
	const project = "INVHOLDSCOPE"
	old, dsn := sOldStore(t)
	execAll(t, old, holdScopeSeed...)
	facts := holdScopeFacts()
	held := make([]string, len(facts))
	for i, fact := range facts {
		held[i] = readFact(t, old, fact.query)
		if state, _, _ := strings.Cut(held[i], " "); state != fact.held {
			t.Fatalf("the 6ca8f1c4 store reads %s as %q, not %s, so the check that its hold comes back or not cannot fail", fact.name, held[i], fact.held)
		}
	}
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	for i, fact := range facts {
		if got := readFact(t, old, fact.query); got == held[i] {
			t.Fatalf("the converted store reads %s as %q, as the 6ca8f1c4 store held it, so this check cannot fail", fact.name, got)
		}
	}
	for _, resume := range []struct {
		token claim.Token
		by    HoldClass
	}{{resumedFromOperator, HoldByOperator}, {resumedFromController, HoldByController}} {
		if taken := resumeHeldClaim(t, old, resume.token, resume.by, "resume-"+string(resume.token)); !taken.Consumed {
			t.Fatalf("the %s's resume of %s = %+v, want its hold consumed", resume.by, resume.token, taken)
		}
	}
	for _, issue := range []string{"LEGION-706", "LEGION-707"} {
		if released := decideHeldIssue(t, old, issue, "dispatch-"+issue); len(released) == 0 {
			t.Fatalf("the person's decision on %s released no hold", issue)
		}
	}
	if got, want := rowsAsText(t, old, standingHoldsOfBothKinds), []string{"claim " + heldByController, "claim " + heldByOperator,
		"person LEGION-704/", "person LEGION-704/a", "person LEGION-705/"}; !slices.Equal(got, want) {
		t.Fatalf("the holds standing at the downgrade read %v, want %v", got, want)
	}

	result := downgradeOf(t, old, project)

	if result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	for i, fact := range facts {
		got := readFact(t, old, fact.query)
		state, _, _ := strings.Cut(got, " ")
		switch {
		case !fact.consumed && got != held[i]:
			t.Errorf("after the downgrade %s reads %q, want %q as the 6ca8f1c4 store held it", fact.name, got, held[i])
		case fact.consumed && (state == fact.held || strings.HasPrefix(got, "unreadable")):
			t.Errorf("after the downgrade %s reads %q, want it readable and not %s: its hold was consumed", fact.name, got, fact.held)
		}
	}
	kept := rowsAsText(t, old, `select 'claim ' || token || ' ' || coalesce(consumption_id, 'standing') from claim_holds
		union all select 'person ' || issue || '/' || task || ' ' || coalesce(consumption_id, 'standing') from person_holds order by 1`)
	if want := []string{"claim " + resumedFromController + " resume-" + resumedFromController,
		"claim " + resumedFromOperator + " resume-" + resumedFromOperator, "person LEGION-706/ dispatch-LEGION-706",
		"person LEGION-706/d dispatch-LEGION-706", "person LEGION-707/ dispatch-LEGION-707"}; !slices.Equal(kept, want) {
		t.Errorf("after the downgrade the hold records read %v, want each consumption kept and no hold standing: %v", kept, want)
	}
}

const heldClaimsOfLegion701 = `select token || ' ' || state || ' ' || suspended_by || ' ' ||
	coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') from claims where token in ($1, $2) order by token`

// A claim an operator suspended and a claim the controller suspended, of an issue that left the
// workflow for icebox on the 6ca8f1c4 store or after the conversion, come back suspended by their
// class with their stopped_at, as 6ca8f1c4 stored them, though the way back of 20261225235304
// retires each claim it finds over. Each row's control is the converted store, which marks both
// claims over only where the issue left the workflow, and the issue still in the workflow, which
// the way back leaves queued.
func TestTheDowngradePutsBackTheClaimHoldsOfAnIssueThatLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	const icebox = `update issues set status = 'icebox' where key = 'LEGION-701'`
	for _, row := range []struct {
		name, project string
		before, after []string
		over          string
	}{
		{name: "the issue in icebox on the 6ca8f1c4 store", project: "INVOVEROLD", before: []string{icebox}, over: "true true"},
		{name: "the issue moved to icebox after the conversion", project: "INVOVERNEW", after: []string{icebox}, over: "true true"},
		{name: "control: the issue stays in the workflow", project: "INVOVERNONE", over: "false false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, holdScopeSeed...)
			execAll(t, old, row.before...)
			held := rowsAsText(t, old, heldClaimsOfLegion701, heldByOperator, heldByController)
			if want := []string{heldByController + " suspended controller 2026-12-20T11:00",
				heldByOperator + " suspended operator 2026-12-20T10:00"}; !slices.Equal(held, want) {
				t.Fatalf("the 6ca8f1c4 store reads the claims of LEGION-701 as %v, want %v", held, want)
			}
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			execAll(t, old, row.after...)
			if got := oneRow(t, old, `select string_agg(over::text, ' ' order by token) || ' ' ||
				(select count(*) from claim_holds where consumed_at is null and token in ($1, $2))::text
				from claims where token in ($1, $2)`, heldByOperator, heldByController); got != row.over+" 2" {
				t.Fatalf("the converted store reads the claims of LEGION-701 over and their standing holds as %q, want %q", got, row.over+" 2")
			}

			result := downgradeOf(t, old, row.project)

			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if got := rowsAsText(t, old, heldClaimsOfLegion701, heldByOperator, heldByController); !slices.Equal(got, held) {
				t.Errorf("after the downgrade the claims of LEGION-701 read %v, want %v as the 6ca8f1c4 store held them", got, held)
			}
		})
	}
}

const (
	suspendedOnExit      = "legion-legion-legion-711-architect"
	suspendedByTheDaemon = "legion-legion-legion-711-tester"
	unheldSuspensions    = `select token || ' ' || state || ' ' || suspended_by || ' ' ||
		coalesce(to_char(stopped_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI'), '-') || ' ' || step_suspended::text
		from claims where token in ($1, $2) order by token`
)

var unheldSuspensionSeed = []string{
	`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-711', 'LEGION-711', 'legion', 'two suspensions no hold stands for', 'implementing', 1, 'in_progress', 'A', 1)`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at, step_suspended,
		last_start_row) values
		('` + suspendedOnExit + `', 'legion', 'LEGION-711', 'LEGION-711', 'architect', 1, 7, 'ses-x', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'exit', '2026-12-20T14:00:00Z', false, 40),
		('` + suspendedByTheDaemon + `', 'legion', 'LEGION-711', 'LEGION-711', 'tester', 1, 7, 'ses-y', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'daemon', '2026-12-20T15:00:00Z', true, 41)`,
}

// A claim suspended on its exit and a claim the daemon suspended, which no hold stands for, come
// back suspended by their source with their stopped_at and step mark, as 6ca8f1c4 stored them,
// while neither has started since the conversion: 6ca8f1c4 would otherwise start each at its boot.
// The control is the same two claims after each started and its session ended since the
// conversion, which the downgrade leaves queued with no source and no stop.
func TestTheDowngradePutsBackASuspensionNoHoldStandsForWhileItsClaimHasNotStarted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		ran           []string
	}{
		{name: "neither claim started since the conversion", project: "INVUNHELD"},
		{name: "control: both claims started and their sessions ended", project: "INVUNHELDRAN", ran: []string{
			`update claims set last_start_row = last_start_row + 100 where issue = 'LEGION-711'`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			old, dsn := sOldStore(t)
			execAll(t, old, unheldSuspensionSeed...)
			suspended := rowsAsText(t, old, unheldSuspensions, suspendedOnExit, suspendedByTheDaemon)
			if want := []string{suspendedOnExit + " suspended exit 2026-12-20T14:00 false",
				suspendedByTheDaemon + " suspended daemon 2026-12-20T15:00 true"}; !slices.Equal(suspended, want) {
				t.Fatalf("the 6ca8f1c4 store reads the two claims as %v, want %v", suspended, want)
			}
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("convert the 6ca8f1c4 store: %v", err)
			}
			if got := oneRow(t, old, `select (select count(*) from claim_holds where token in ($1, $2))::text || ' ' ||
				(select string_agg(state, ' ' order by token) from claims where token in ($1, $2))`,
				suspendedOnExit, suspendedByTheDaemon); got != "0 queued queued" {
				t.Fatalf("the converted store reads the holds and the states of the two claims as %q, want no hold and both queued", got)
			}
			execAll(t, old, row.ran...)

			result := downgradeOf(t, old, row.project)

			if result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			want := suspended
			if row.ran != nil {
				want = []string{suspendedOnExit + " queued  - false", suspendedByTheDaemon + " queued  - false"}
			}
			if got := rowsAsText(t, old, unheldSuspensions, suspendedOnExit, suspendedByTheDaemon); !slices.Equal(got, want) {
				t.Errorf("after the downgrade the two claims read %v, want %v", got, want)
			}
		})
	}
}

// A standing hold the downgrade chose to put back, whose claim or task a way back left where the
// restores do not put the hold back, refuses the downgrade inside its transaction after the ways
// back, naming the hold's issue, and writes nothing: the dumps, the epochs and the version rows read
// the same. A project release marks the claim an operator suspended stopped after the conversion,
// so the way back of 20261225235301 suspends it by project_release, which the 6ca8f1c4 boot starts
// again; a trigger makes the held task of LEGION-704 refuse to be held again, as a way back that
// moved the task would. The control is the same store with neither, which downgrades with the
// claim suspended by the operator and the task held.
func TestAHoldTheRestoresDidNotPutBackRefusesTheDowngradeAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, issue string
		edit                 []string
	}{
		{name: "the held claim marked stopped by a project release", project: "INVHOLDMOVED", issue: "LEGION-701", edit: []string{
			`update claims set release_stopped = true where token = '` + heldByOperator + `'`}},
		{name: "the held task a trigger keeps from being held again", project: "INVHOLDTASK", issue: "LEGION-704", edit: []string{
			`create function inverse_test_keeps_the_task() returns trigger language plpgsql as $$ begin return null; end $$`,
			`create trigger inverse_test_keeps_the_task before update on plan_tasks for each row
				when (new.issue = 'LEGION-704' and new.task = 'a' and new.state = 'held') execute function inverse_test_keeps_the_task()`}},
		{name: "control: the held claim and task as the conversion left them", project: "INVHOLDKEPT"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, holdScopeSeed...)
			execAll(t, st, row.edit...)
			var mu sync.Mutex
			var reached []string
			onConversionStage(t, row.project, func(_ context.Context, _ *upgradeConversion, stage string) {
				mu.Lock()
				reached = append(reached, stage)
				mu.Unlock()
			})
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			mu.Lock()
			stages := slices.Clone(reached)
			mu.Unlock()
			if row.edit == nil {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with the held claim and task as the conversion left them = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select (select state || ' ' || suspended_by from claims where token = $1) || ' ' ||
					(select state from plan_tasks where issue = 'LEGION-704' and task = 'a')`, heldByOperator); got != "suspended operator held" {
					t.Errorf("after the downgrade the held claim and task read %q, want the claim suspended by the operator and the task held", got)
				}
				if !slices.Contains(stages, "inverse:fenced") {
					t.Errorf("the downgrade reached %v, want its epoch fence among them, so the check below that a refusal fences nothing could fail", stages)
				}
				if storeAsItStands(t, st, dsn) == before {
					t.Error("the store reads the same after the downgrade that ran, so the comparison below could not fail")
				}
				return
			}
			if result.Status != UpgradeRefused || result.Error != nil || len(result.Findings) != 1 ||
				result.Findings[0].Rows != 1 || !slices.Equal(result.Findings[0].Issues, []string{row.issue}) {
				t.Fatalf("the downgrade = %+v, want refused with one finding of the one hold of %s", result, row.issue)
			}
			waysBackRan := slices.Contains(stages, "inverse:reversed:"+strconv.FormatInt(versionClaimSuspensionRemoved, 10))
			if !waysBackRan || slices.Contains(stages, "inverse:fenced") {
				t.Errorf("the refused downgrade reached %v, want the way back of %d run and no epoch fenced", stages, versionClaimSuspensionRemoved)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

// A consumption run again after the downgrade and an upgrade again consumes no hold of the second
// conversion: the operator's resume and the person's decision of the first conversion, replayed
// with the same consumption, leave standing the second conversion's holds of the claim and of the
// task that 6ca8f1c4 held again. Its control is a new resume and a new decision, which each consume
// those holds.
func TestAConsumptionReplayedAfterAnUpgradeAgainConsumesNoLaterHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, resume, decision string
		consumes                        bool
	}{
		{name: "the first conversion's consumptions replayed", project: "INVREPLAY", resume: "resume-702", decision: "dispatch-706"},
		{name: "control: a new resume and a new decision", project: "INVREPLAYNEW", resume: "resume-702-again",
			decision: "dispatch-706-again", consumes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, holdScopeSeed...)
			first := oneRow(t, st, `select conversion_id::text from upgrade_cutover`)
			if taken := resumeHeldClaim(t, st, resumedFromOperator, HoldByOperator, "resume-702"); !taken.Consumed {
				t.Fatalf("the first conversion's resume = %+v, want its hold consumed", taken)
			}
			if released := decideHeldIssue(t, st, "LEGION-706", "dispatch-706"); len(released) == 0 {
				t.Fatal("the first conversion's decision on LEGION-706 released no hold")
			}
			if result := downgradeOf(t, st, row.project); result.Status != Downgraded {
				t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
			}
			if err := oldBootEpoch(t, st, row.project); err != nil {
				t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
			}
			execAll(t, st, `update claims set state = 'suspended', suspended_by = 'operator', stopped_at = '2026-12-22T09:00:00Z'
					where token = '`+resumedFromOperator+`'`,
				`update plan_tasks set state = 'held', hold_reason = '' where issue = 'LEGION-706' and task = 'd'`,
				`update issues set phase = 'held', held_from = 'implementing', hold_reason = null where key = 'LEGION-706'`,
				`insert into issue_holds (issue, held_at) values ('LEGION-706', '2026-12-22T09:00:00Z')
					on conflict (issue) do update set held_at = excluded.held_at`)
			if err := convertAtBoot(testwait.Context(t), t, dsn, row.project); err != nil {
				t.Fatalf("the upgrade again: %v", err)
			}
			laterHolds := `select (select count(*) from claim_holds where token = '` + resumedFromOperator + `'
					and conversion_id <> $1::uuid and consumed_at is null)::text || ' ' ||
				(select count(*) from person_holds where issue = 'LEGION-706' and task = 'd'
					and conversion_id <> $1::uuid and consumed_at is null)::text`
			if got := oneRow(t, st, laterHolds, first); got != "1 1" {
				t.Fatalf("the second conversion's standing holds of the claim and of the task read %q, want one of each", got)
			}

			resumed := resumeHeldClaim(t, st, resumedFromOperator, HoldByOperator, row.resume)
			decided := decideHeldIssue(t, st, "LEGION-706", row.decision)

			want := "1 1"
			if row.consumes {
				want = "0 0"
			}
			if got := oneRow(t, st, laterHolds, first); got != want {
				t.Errorf("after the resume %s (%+v) and the decision %s (%d released) the second conversion's standing holds read %q, want %q",
					row.resume, resumed, row.decision, len(decided), got, want)
			}
		})
	}
}

// A person's decision that intake applied stays recorded through the downgrade and an upgrade
// again, whether 6ca8f1c4 applied it before the conversion or this release applied it with the
// release of a person hold, so intake drops its replay before any hold is consumed. Its control is
// a row 20261223231252 deletes, which the conversion leaves out.
func TestThePersonDecisionsIntakeAppliedOutliveTheDowngradeAndAnUpgradeAgain(t *testing.T) {
	t.Parallel()
	const project = "INVDECIDED"
	old, dsn := sOldStore(t)
	execAll(t, old, holdScopeSeed...)
	execAll(t, old, `insert into processed_events (source, event_id) values
		('dispatch', 'dispatch-before-the-upgrade'), ('sinks-held-worker-lost', 'LEGION-706')`)
	const decisions = `select coalesce(string_agg(event_id, ',' order by event_id), 'none') from processed_events where source = 'dispatch'`
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("convert the 6ca8f1c4 store: %v", err)
	}
	if got := oneRow(t, old, `select count(*)::text from processed_events where source = 'sinks-held-worker-lost'`); got != "0" {
		t.Fatalf("control: the conversion keeps %s rows 20261223231252 deletes, so a deletion this test looks for would not show", got)
	}
	if err := Transact(t.Context(), old.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := takeExclusiveForTest(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('dispatch', 'dispatch-706')`); err != nil {
			return err
		}
		released, err := ConsumePersonHoldsTx(ctx, tx, "LEGION-706", "person alice", "dispatch-706")
		if err == nil && len(released) == 0 {
			err = errors.New("it released no hold")
		}
		return err
	}); err != nil {
		t.Fatalf("the person's decision on LEGION-706: %v", err)
	}
	const want = "dispatch-706,dispatch-before-the-upgrade"
	if result := downgradeOf(t, old, project); result.Status != Downgraded {
		t.Fatalf("the downgrade = %+v, want %s", result, Downgraded)
	}
	if got := oneRow(t, old, decisions); got != want {
		t.Errorf("after the downgrade intake's record of the person decisions reads %s, want %s", got, want)
	}
	if err := oldBootEpoch(t, old, project); err != nil {
		t.Fatalf("the 6ca8f1c4 daemon's epoch after the downgrade: %v", err)
	}
	if err := convertAtBoot(testwait.Context(t), t, dsn, project); err != nil {
		t.Fatalf("the upgrade again: %v", err)
	}
	if got := oneRow(t, old, decisions); got != want {
		t.Errorf("after the upgrade again intake's record of the person decisions reads %s, want %s", got, want)
	}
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

// A downgrade whose census cannot tell whether another project's writer is gone answers unknown
// with writer_unknown and one finding naming that project, and writes nothing. Its control is the
// same store once that project's writer is retired, which downgrades.
func TestADowngradeTheCensusCannotReadNamesTheProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		retire        bool
	}{
		{name: "another project's writer is not retired", project: "INVUNREAD"},
		{name: "control: that writer is retired", project: "INVUNREADRETIRED", retire: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project)
			execAll(t, st, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
			if row.retire {
				if retired := retirementOf(t, st, censusOther); retired.Status != WriterRetired {
					t.Fatalf("the retirement of %s = %+v, want retired", censusOther, retired)
				}
			}
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if row.retire {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade once %s is retired = %+v, want %s", censusOther, result, Downgraded)
				}
				return
			}
			if result.Status != UpgradeUnknown || result.Error == nil || *result.Error != PrecheckErrorWriterUnknown {
				t.Fatalf("the downgrade = %+v, want unknown with %s", result, PrecheckErrorWriterUnknown)
			}
			if len(result.Findings) != 1 || !slices.Equal(result.Findings[0].Projects, []string{censusOther}) {
				t.Errorf("the unknown downgrade names %+v, want one finding naming %s", result.Findings, censusOther)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the unknown downgrade, want each the same")
			}
		})
	}
}

// A downgrade whose census meets a lock no recorded daemon names answers unknown with
// writer_unknown and one finding saying which lock, and writes nothing: a writer gate under a key no
// project the store records owns, and the hold key of a retired project taken by a session that
// names no daemon. Its control is the same store with no such lock, which downgrades.
func TestADowngradeTheCensusCannotReadNamesTheUnnamedLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, condition string
		projects                 []string
		lock                     func(t *testing.T, st *Store)
	}{
		{name: "a writer gate no recorded project owns", project: "INVUNNAMEDWRITER", condition: inverseUnnamedWriterCondition,
			lock: func(t *testing.T, st *Store) { takeWriterGate(t, st, "INVNOSUCHWRITER") }},
		{name: "a retired project's hold key taken unnamed", project: "INVUNNAMEDHOLD", condition: inverseUnnamedHoldCondition,
			projects: []string{censusOther}, lock: func(t *testing.T, st *Store) { takeHoldKeyUnnamed(t, st, censusOther) }},
		{name: "control: no such lock", project: "INVUNNAMEDNONE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project)
			execAll(t, st, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
			if retired := retirementOf(t, st, censusOther); retired.Status != WriterRetired {
				t.Fatalf("the retirement of %s = %+v, want retired", censusOther, retired)
			}
			if row.lock == nil {
				if result := downgradeOf(t, st, row.project); result.Status != Downgraded {
					t.Fatalf("the downgrade with no unnamed lock = %+v, want %s", result, Downgraded)
				}
				return
			}
			row.lock(t, st)
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if result.Status != UpgradeUnknown || result.Error == nil || *result.Error != PrecheckErrorWriterUnknown {
				t.Fatalf("the downgrade = %+v, want unknown with %s", result, PrecheckErrorWriterUnknown)
			}
			if len(result.Findings) != 1 || result.Findings[0].Condition != row.condition || result.Findings[0].Rows != 1 ||
				!slices.Equal(result.Findings[0].Projects, row.projects) {
				t.Errorf("the unknown downgrade names %+v, want one finding of %q naming %v", result.Findings, row.condition, row.projects)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the unknown downgrade, want each the same")
			}
		})
	}
}

// An unknown downgrade that names no condition prints an empty list of findings, as every other
// answer of the store commands does; its control, a check that names one, prints that one.
func TestAnUnknownDowngradePrintsAListOfFindings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		check inverseCheck
		want  string
	}{
		{check: inverseCheck{code: PrecheckErrorWriterUnknown}, want: `"findings":[]`},
		{check: inverseCheck{code: PrecheckErrorWriterUnknown, unknown: []UpgradeFinding{{Condition: "x", Issues: []string{}}}},
			want: `"findings":[{"migration":0,"condition":"x","rows":0,"issues":[]}]`},
	} {
		printed, err := json.Marshal(row.check.result("LEGION"))
		if err != nil || !strings.Contains(string(printed), row.want) {
			t.Errorf("the unknown downgrade prints %s (%v), want %s", printed, err, row.want)
		}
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

// A recorded version this build embeds with no way back and no step of the downgrade's own leaves
// the downgrade unknown, naming it, rather than passing over it. Its control is the downgrade's own
// list of the versions it leaves standing, where that version stands and nothing is unknown.
func TestAnEmbeddedVersionWithNoWayBackLeavesTheDowngradeUnknown(t *testing.T) {
	t.Parallel()
	const version = 20261224023049
	if _, err := migrations.WayBack(version); err == nil {
		t.Fatalf("%d carries a way back, so this check cannot reach the version with none", version)
	}
	st, _ := convertedOldStore(t, "INVNOWAYBACK")
	for _, row := range []struct {
		name     string
		standing map[int]string
		unknown  bool
	}{
		{name: "no version left standing", standing: map[int]string{}, unknown: true},
		{name: "control: the versions the downgrade leaves standing", standing: inverseStanding},
	} {
		var plan inversePlan
		var unknown []UpgradeFinding
		if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(ctx context.Context, tx pgx.Tx) error {
				var err error
				plan, unknown, err = planInverse(ctx, tx, row.standing)
				return err
			}); err != nil {
			t.Fatalf("%s: plan the downgrade: %v", row.name, err)
		}
		named := slices.ContainsFunc(unknown, func(finding UpgradeFinding) bool {
			return finding.Migration == version && finding.Condition == inverseNoWayBackCondition
		})
		if row.unknown {
			if !named || slices.ContainsFunc(plan.steps, func(step inverseStep) bool { return step.version == version }) {
				t.Errorf("%s: the plan reads %d as unknown %t, with steps %+v; want it unknown and no step of it", row.name, version, named, plan.steps)
			}
			continue
		}
		if len(unknown) != 0 || !slices.Contains(plan.standing, version) {
			t.Errorf("%s: the plan leaves %v standing and reads %+v unknown, want %d standing and nothing unknown", row.name, plan.standing, unknown, version)
		}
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
