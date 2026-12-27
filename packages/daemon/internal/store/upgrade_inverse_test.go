package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func convertedOldStore(t *testing.T, project string, seed ...string) (*Store, string) {
	t.Helper()
	old, dsn := sOldStore(t)
	execAll(t, old, seed...)
	if _, err := bootingStore(t, dsn, project).MigrateForBoot(testwait.Context(t), project); err != nil {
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
		('LEGION-607', 'LEGION-607', 'legion', 'old encodings', 'implementing', null, null, 1, 'in_progress', 'G', 1)`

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
			0, 0, 0, 0, 1, 3, '', null, null, 0, 0)`,
	`insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ('LEGION', '2026-12-20T08:00:00Z', 'operator', '', 'the operator paused it before the upgrade')`,
	`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
		select id, 'LEGION', 'legion-legion-legion-603-tester', 'LEGION-603', 'tester', '2026-12-20T13:00:00Z',
			'2026-12-20T13:00:00Z', 'stopped', false from project_pauses`,
	`insert into project_pause_pod_holds (pause_id, project, issue, held_at)
		select id, 'LEGION', 'LEGION-603', '2026-12-20T13:00:00Z' from project_pauses`,
	`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, kind,
		committed, suspended) values
		('legion', 'LEGION-606', 1, 900, 0, 'tester', 900, 905, 'idle', true, '{legion-legion-legion-606-tester}')`,
	`select setval('outbox_write_mark_seq', 120)`,
	`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, write_mark) values
		(1001, 'supervise', 'LEGION-602', '{"op":"start","tree":"LEGION-602","role":"tester","generation":1}', 0, now(), '', 90),
		(1002, 'supervise', 'LEGION-602', '{"op":"start","tree":"LEGION-602","role":"tester","generation":1}', 0, now(), '', 110),
		(1101, 'supervise', 'LEGION-607',
			'{"op":"start","tree":"LEGION-607","role":"tester","generation":1,"wakeKind":"backstop","wakeDetail":"idle"}',
			2, '2026-12-26T10:00:00Z', 'tried', 111),
		(1102, 'supervise', 'LEGION-607', '{"op":"start","tree":"LEGION-607","role":"reviewer","generation":1,"releaseResume":true}',
			0, now(), '', 112),
		(1103, 'supervise', 'LEGION-607', '{"op":"suspend","tree":"LEGION-607","role":"implementer","generation":1,"exitWake":true}',
			0, now(), '', 113),
		(1104, 'controller_notice', 'LEGION-607', '{"kind":"provider-errors","issue":"LEGION-607","body":"x"}', 0, now(), '', 114)`,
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
		{"the write mark sequence past every mark", `select ((select last_value from outbox_write_mark_seq) >=
			(select max(write_mark) from outbox))::text`},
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
	if _, err := bootingStore(t, dsn, project).MigrateForBoot(testwait.Context(t), project); err != nil {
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
	if tableHeld(t, st, "claim_holds") || tableHeld(t, st, "person_holds") {
		t.Error("the hold records outlive the downgrade, so an upgrade again would read a stale hold")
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
	select 'constraint', conrelid::regclass::text, conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid)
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

func residueBreaksTheOldReader(old, downgraded map[schemaObject]bool) []string {
	tables := map[string]bool{}
	for object := range old {
		if object.kind == "column" {
			tables[object.table] = true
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
// and no column without a value 6ca8f1c4 does not write. The one difference is the head checks of
// 20261224171038, whose header keeps them widened. The control is the converted store, which
// differs.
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
}

const killedProjectClaim = `insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file,
	state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at)
	values ('legion-legion-legion-208-tester', 'legion', 'LEGION-208', 'LEGION-208', 'tester', 1, 7, 'ses-t', '', 'suspended',
		0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`

const killedProjectIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-208', 'LEGION-208', 'legion', 'a held claim', 'implementing', 1, 'in_progress', 'A', 1)`

// A downgrade killed after it restored what it owes, before its commit, leaves the store as a
// logical dump read it before; run again, it downgrades. The control is the rerun's store, which
// the same dump reads otherwise.
func TestADowngradeKilledBeforeItsCommitLeavesNothingAndRunsAgain(t *testing.T) {
	t.Parallel()
	const project = "INVKILLED"
	st, dsn := convertedOldStore(t, project, killedProjectIssue, killedProjectClaim)
	data, schema := logicalDump(t, dsn, "--data-only"), logicalDump(t, dsn, "--schema-only")
	var killed sync.Once
	fired := false
	onConversionStage(t, project, func(ctx context.Context, _ *upgradeConversion, stage string) {
		if stage != "inverse:restored" {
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

	first := downgradeOf(t, st, project)

	if !fired || first.Status != UpgradeUnknown {
		t.Fatalf("the killed downgrade = %+v (killed %t), want unknown", first, fired)
	}
	if logicalDump(t, dsn, "--data-only") != data || logicalDump(t, dsn, "--schema-only") != schema {
		t.Fatal("a logical dump changed across the killed downgrade, want nothing of it left")
	}
	again := downgradeOf(t, st, project)
	if again.Status != Downgraded {
		t.Fatalf("the downgrade run again = %+v, want %s", again, Downgraded)
	}
	if logicalDump(t, dsn, "--data-only") == data {
		t.Error("the dump reads the same after the downgrade that ran, so the dump comparison above could not fail")
	}
	if got := oneRow(t, st, `select state || ' ' || suspended_by from claims where token = 'legion-legion-legion-208-tester'`); got != "suspended operator" {
		t.Errorf("the held claim reads %q after the rerun, want it suspended by the operator again", got)
	}
}

// A boot after the downgrade finds the cutover row reversed and every lossy version pending, and
// converts again with a capture of its own, keeping the first conversion's capture. The control is
// the downgraded store before that boot, which records no lossy version and no second capture.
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

	if _, err := bootingStore(t, dsn, project).MigrateForBoot(testwait.Context(t), project); err != nil {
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
	if got := oneRow(t, st, `select class from claim_holds where consumed_at is null and token = 'legion-legion-legion-208-tester'`); got != "operator" {
		t.Errorf("the held claim's hold after the second conversion = %q, want operator", got)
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
		hold                     string
	}{
		{name: "nothing it cannot keep", project: "INVREFNONE"},
		{name: "a start that needs a newer plugin", project: "INVREFFLOOR", condition: "plugin contract above 411",
			seed: []string{`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'LEGION-208',
				'{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"minPluginContract":412}', 0, now(), '')`}},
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
		{name: "an admission slot reservation", project: "INVREFSLOT", condition: "admission slot reservations",
			seed: []string{`insert into admission_slot_reservations (issue, tree, generation, dispatch_revision, slot_index, reserved_at)
				values ('LEGION-208', 'LEGION-208', 1, 1, 0, now())`}},
		{name: "a lossy version applied with no capture", project: "INVREFCAPTURE", condition: inverseUncapturedCondition,
			seed: []string{`update upgrade_cutover set capture = capture || '{"20261225235259": "unavailable_history"}'`}},
		{name: "the project's own daemon", project: "INVREFOWN", condition: retireHoldCondition, hold: "INVREFOWN"},
		{name: "another project's daemon", project: "INVREFOTHER", condition: censusHoldCondition, hold: "INVREFELSE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue)
			execAll(t, st, row.seed...)
			if row.hold != "" {
				takeHeld(t, st, row.hold, holderOptions())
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
