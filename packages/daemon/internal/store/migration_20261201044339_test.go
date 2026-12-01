package store

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// planStepLeaveSessionVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it, and planStepLeaveSessionRelease
// names the release whose way back the migration's header carries, as a failure to read that block
// names it.
const (
	planStepLeaveSessionVersion = 20261201044339
	planStepLeaveSessionRelease = "the release that keeps the session a step's agent leaves"
)

// 20261201044339 adds plan_steps.leave_session (record.PlanStep.LeaveSession), the empty string on
// every row it finds. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), is one transaction, opened by begin and closed by commit: it takes
// `leaveSession` off each queued supervise row (record.SuperviseRequest.LeaveSession), a key the
// release before decodes strictly and refuses, and leaves every other key of that row, every row
// that carries none and every row of another kind as they stand; it drops the column, every step
// kept, and deletes the migration's version row. It runs again with no error, and the roll
// forward's Migrate applies the file again, which adds the column again at its default. The
// negative controls are the store before the migration, whose plan_steps holds no such column, and
// the release before's own decode of the queued start before the way back, which refuses it.
func TestTheLeaveSessionComesEmptyAndItsWayBackStripsWhatTheReleaseBeforeRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planStepLeaveSessionVersion-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'plan_steps' and column_name = 'leave_session'`
	if got := rowsAsText(t, store, column); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("plan_steps before the migration has %v leave_session columns, want none", got)
	}
	// A plan the release before wrote: one task of the default steps, with one step.
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 0, 'default', '', '', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state)
		values ('LEGION-208', 1, 'default', 0, 'The project''s default steps.', true, 'waiting')`)
	exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key)
		values ('LEGION-208', 1, 'default', 1, 'tester', 'testing', '')`)

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the session a step's agent leaves: %v", err)
	}
	const steps = `select task || '/' || position::text || '=' || leave_session from plan_steps order by task, position`
	if got := rowsAsText(t, store, steps); !slices.Equal(got, []string{"default/1="}) {
		t.Fatalf("the steps after the migration (task/place=leave_session) = %v, want the step it found leaving no session", got)
	}
	exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, leave_session)
		values ('LEGION-208', 1, 'default', 2, 'reviewer', 'review', '', 'ses-key-k')`)

	// The queued rows at the rollback: a start that names the session to leave beside another key, a
	// start that names none, and a notice that carries a key of the same name, which is no supervise
	// row's and stays.
	const leaving = `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","task":"Test the change.","resendEntry":true,"leaveSession":"ses-key-k"}`
	queued := []struct{ kind, payload string }{
		{"supervise", leaving},
		{"supervise", `{"op":"start","tree":"LEGION-208","role":"reviewer","generation":1}`},
		{"notice", `{"kind":"phase-finished","leaveSession":"ses-key-k"}`},
	}
	for _, row := range queued {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("queue the %s row %s: %v", row.kind, row.payload, err)
		}
	}
	if err := decodeAsTheReleaseBeforeLeaveSession([]byte(leaving)); err == nil || !strings.Contains(err.Error(), `unknown field "leaveSession"`) {
		t.Fatalf("the release before decoding the start that names a session to leave = %v, want the strict decode's refusal of the key", err)
	}
	const outbox = `select kind || ' ' || payload::text from outbox order by id`
	want := rowsAsText(t, store, `select kind || ' ' || (case when kind = 'supervise' then payload - 'leaveSession' else payload end)::text
		from outbox order by id`)

	block := wayBackOf(t, planStepLeaveSessionVersion, planStepLeaveSessionRelease)
	if lines := strings.Split(block, "\n"); len(lines) < 2 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back is %q, want one transaction opened by begin and closed by commit", lines)
	}
	exec(block)

	if got := rowsAsText(t, store, column); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("plan_steps after the way back has %v leave_session columns, want none", got)
	}
	const version = `select count(*)::text from schema_version where version = 20261201044339`
	if got := rowsAsText(t, store, version); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the migration's version rows after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, store, `select task || '/' || position::text || '=' || role from plan_steps order by task, position`); !slices.Equal(got,
		[]string{"default/1=tester", "default/2=reviewer"}) {
		t.Fatalf("the steps after the way back = %v, want both kept", got)
	}
	if got := rowsAsText(t, store, outbox); !reflect.DeepEqual(got, want) {
		t.Fatalf("the queued rows after the way back =\n%q\nwant\n%q: leaveSession off each supervise row and every other key and row kept", got, want)
	}
	var stripped []byte
	if err := store.Pool().QueryRow(ctx, `select payload from outbox where kind = 'supervise' order by id limit 1`).Scan(&stripped); err != nil {
		t.Fatalf("read the start after the way back: %v", err)
	}
	if err := decodeAsTheReleaseBeforeLeaveSession(stripped); err != nil {
		t.Fatalf("the release before decoding the start after the way back = %v, want it decoded: %s", err, stripped)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindSupervise, Payload: stripped})
	if start, ok := decoded.(record.SuperviseRequest); err != nil || !ok || start.LeaveSession != "" || !start.ResendEntry {
		t.Fatalf("this release reads the start after the way back as %+v (%v), want a start that names no session to leave and keeps resendEntry", decoded, err)
	}
	exec(block)

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, steps); !slices.Equal(got, []string{"default/1=", "default/2="}) {
		t.Fatalf("the steps after the roll forward = %v, want the column again, at its default", got)
	}
}

// decodeAsTheReleaseBeforeLeaveSession decodes payload as the release before this migration
// decodes a supervise row: strictly (record.DecodeOutboxPayload's DisallowUnknownFields), into
// record.SuperviseRequest as it stood then, without LeaveSession.
func decodeAsTheReleaseBeforeLeaveSession(payload []byte) error {
	of := reflect.TypeFor[record.SuperviseRequest]()
	var fields []reflect.StructField
	for i := range of.NumField() {
		if field := of.Field(i); field.Name != "LeaveSession" {
			fields = append(fields, field)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	return decoder.Decode(reflect.New(reflect.StructOf(fields)).Interface())
}
