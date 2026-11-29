package store

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// planStepLeaveSessionDroppedVersion is the version of the migration this file tests, so the test
// can migrate through everything before it whatever lands beside it.
const planStepLeaveSessionDroppedVersion = 20261129060709

// planStepLeaveSessionDroppedRelease names the release whose way back the migration's header
// carries, as a failure to read that block names it.
const planStepLeaveSessionDroppedRelease = "the release that drops the session a step's agent leaves"

// 20261129060709 drops plan_steps.leave_session, which no writer sets, and keeps every row of the
// table. It takes the key `leaveSession` off each queued supervise row that carries it, a key this
// release does not know and decodes strictly, so the start would fail its decode at every attempt:
// the start keeps every other key and decodes after it. A start without the key, and a row of
// another kind that carries one, are left as they were. A database that ran 20261128145833 in its
// first form holds no such column, and the drop passes over it: the migration runs over that
// database in TestTheStepAgentMigrationsFirstFormLeavesItsRowsUnnamedAfterTheUpgrade.
//
// The way back, the last paragraph of the migration's header (migrations.WayBack), adds the column
// again, at the empty string on every row, which the release before's plan writes name, and deletes
// the version row, so the roll forward runs the migration again and drops the column once more.
func TestTheSessionAStepLeavesIsDroppedAndTheWayBackAddsItsColumnAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planStepLeaveSessionDroppedVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	column := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select column_name::text from information_schema.columns
			where table_name = 'plan_steps' and column_name = 'leave_session'`)
	}
	// The tester's step as an earlier build wrote it, with the session of key k's agent to leave.
	seedPlanSteps(t, store, "LEGION-208", 1, [2]string{"implementer", "k"}, [2]string{"tester", ""})
	exec(`update plan_steps set leave_session = 'ses-key-k' where role = 'tester'`)

	const leaving = `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","entry":2,"task":"Test it.","leaveSession":"ses-key-k"}`
	const plain = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}`
	const notice = `{"kind":"task-stopped","role":"tester","leaveSession":"ses-key-k"}`
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindSupervise, Payload: []byte(leaving)}); err == nil ||
		!strings.Contains(err.Error(), `unknown field "leaveSession"`) {
		t.Fatalf("this release decoding a start that names leaveSession = %v, want the strict decode's refusal of the key", err)
	}
	ids := map[string]int64{}
	for _, row := range []struct{ kind, payload string }{{"supervise", leaving}, {"supervise", plain}, {"notice", notice}} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, row.kind, row.payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row %s: %v", row.kind, row.payload, err)
		}
		ids[row.payload] = id
	}
	payloadOf := func(queued string) []byte {
		t.Helper()
		var payload []byte
		if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[queued]).Scan(&payload); err != nil {
			t.Fatalf("read the row queued as %s: %v", queued, err)
		}
		return payload
	}
	keysOf := func(payload []byte) map[string]any {
		t.Helper()
		var keys map[string]any
		if err := json.Unmarshal(payload, &keys); err != nil {
			t.Fatalf("decode %s: %v", payload, err)
		}
		return keys
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the drop of the session a step leaves: %v", err)
	}
	if got := column(); len(got) != 0 {
		t.Fatalf("the columns of plan_steps after the migration hold %v, want no leave_session", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from plan_steps where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"2"}) {
		t.Fatalf("plan_steps after the migration holds %v rows, want both steps kept", got)
	}
	before, stripped := keysOf([]byte(leaving)), payloadOf(leaving)
	delete(before, "leaveSession")
	if after := keysOf(stripped); !reflect.DeepEqual(before, after) {
		t.Fatalf("the start after the migration = %v, want %v: leaveSession taken off and every other key kept", after, before)
	}
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{ID: ids[leaving], Kind: record.OutboxKindSupervise, Payload: stripped}); err != nil {
		t.Fatalf("this release decoding the start after the migration: %v", err)
	}
	if after, queued := keysOf(payloadOf(plain)), keysOf([]byte(plain)); !reflect.DeepEqual(after, queued) {
		t.Fatalf("the start without the key after the migration = %v, want it as it was queued, %v", after, queued)
	}
	if !jsonHas(t, string(payloadOf(notice)), "leaveSession") {
		t.Fatalf("the notice after the migration = %s, want it as it was: the migration takes the key off supervise rows alone", payloadOf(notice))
	}

	exec(wayBackOf(t, planStepLeaveSessionDroppedVersion, planStepLeaveSessionDroppedRelease))
	if got := rowsAsText(t, store, `select leave_session from plan_steps where issue = 'LEGION-208' order by position`); !reflect.DeepEqual(got, []string{"", ""}) {
		t.Fatalf("leave_session after the way back = %q, want the column back at the empty string on both steps", got)
	}
	// The release before's write of a step names the column.
	exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, leave_session)
		values ('LEGION-208', 1, 'a', 3, 'reviewer', 'review', '', 'reviewer', '')`)
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = 20261129060709`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the version rows of the migration after the way back = %v, want none", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := column(); len(got) != 0 {
		t.Fatalf("the columns of plan_steps after the roll forward hold %v, want no leave_session", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from plan_steps where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"3"}) {
		t.Fatalf("plan_steps after the roll forward holds %v rows, want the three steps kept", got)
	}
}
