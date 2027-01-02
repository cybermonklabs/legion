package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const outboxFirstAttemptVersion = 20270101215502

const outboxFirstAttemptRelease = "the release that counts a task end's bound from its first attempt"

// TestTheWayBackOfTheFirstAttemptParksEachTaskEndAndTheBootAfterTheRollForwardPutsItBack runs the way back of
// the first-attempt column over an outbox that holds task ends of every shape this release queues: a
// fresh one, one whose close its bound freed, a cancellation, one never attempted and one that carries no
// mark, each with what its deliveries left on its row. The release before cannot read any of them,
// so the way back moves each, whole, into the parking table and names it in a warning with its
// issue, task, end and mark. It keeps every other row in the outbox, each as it was but for the
// column it drops, and every mark spent, the marks of the parked ends among them, which the release
// before reads under no source it names. A second run changes nothing. The roll-forward adds the
// column alone and leaves the rows parked; the boot step that follows it
// (RestoreParkedTaskEndsAtBoot) puts each parked row back as it was, under its id and with its first
// attempt, gives each, drops the parking table and leaves the outbox's sequence where it was, ahead
// of every row put back; the column comes back null on every other row, which is otherwise as it
// was. A second boot finds no parking table and puts nothing back.
func TestTheWayBackOfTheFirstAttemptParksEachTaskEndAndTheBootAfterTheRollForwardPutsItBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	st.Pool().UseProject("LEGION")
	migrateThrough(t, st, outboxFirstAttemptVersion)
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, outboxFirstAttemptVersion); len(got) != 1 {
		t.Fatalf("the store migrated through %d records %v, want the first-attempt migration applied", outboxFirstAttemptVersion, got)
	}
	const (
		doneMark      = "LEGION-1/done/work/run-work"
		stoppedMark   = "LEGION-1/stopped/check/release-check"
		cancelledMark = "LEGION-2/extra/cancellation/5b2e7c1a-9d43-4f6e-8a10-2c7d9e3f4b61/2"
		deliveredMark = "LEGION-1/done/earlier/run-earlier"
	)
	type seeded struct {
		kind, issue, payload string
		end, mark            string
	}
	rows := []seeded{
		{kind: "notice", issue: "LEGION-1", end: "work ended done", mark: doneMark,
			payload: `{"kind":"task-finished","role":"architect","reason":"Task work of LEGION-1 is done.","taskFinished":{"task":"work","generation":1,"ended":"done","mark":"` + doneMark + `"}}`},
		{kind: "notice", issue: "LEGION-1", payload: `{"kind":"phase-finished","role":"architect","reason":"Planning of LEGION-1 is done."}`},
		{kind: "notice", issue: "LEGION-1", end: "check ended stopped", mark: stoppedMark,
			payload: `{"kind":"task-finished","role":"architect","reason":"Task check of LEGION-1 is stopped.","taskFinished":{"task":"check","generation":1,"ended":"stopped","closeFreed":true,"mark":"` + stoppedMark + `"}}`},
		{kind: "linger_close", issue: "LEGION-1", payload: `{"generation":1}`},
		{kind: "notice", issue: "LEGION-2", end: "extra ended cancelled", mark: cancelledMark,
			payload: `{"kind":"task-finished","role":"architect","reason":"Task extra of LEGION-2 is cancelled.","taskFinished":{"task":"extra","generation":1,"ended":"cancelled","cancellation":{"planId":"5b2e7c1a-9d43-4f6e-8a10-2c7d9e3f4b61","version":2},"mark":"` + cancelledMark + `"}}`},
		{kind: "dispatch_message", issue: "LEGION-2", payload: `{"body":"A comment the release before posts."}`},
		{kind: "notice", issue: "LEGION-3", end: "plain ended done",
			payload: `{"kind":"task-finished","role":"architect","reason":"Task plain of LEGION-3 is done.","taskFinished":{"task":"plain","generation":1,"ended":"done"}}`},
	}
	var ids []int64
	// Each attempted row carries what its deliveries leave: its attempts, the error of the last, a
	// lease, a first publish, a send fault and the time of its first attempt, all at times of their
	// own, so a column the roll-forward drops or rewrites reads differently.
	insert := func(row seeded, attempts int) int64 {
		t.Helper()
		got := rowsAsText(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token,
				lease_until, first_publish, refusals, send_fault, first_attempt_at)
			values ($1, $2, $3::jsonb, $4, now() + interval '7 minutes', case when $4 > 0 then 'listener refused' else '' end,
				now() - interval '3 hours', case when $4 > 0 then 'lease-of-an-attempt' else '' end,
				case when $4 > 0 then now() - interval '1 hour' end,
				case when $4 > 0 then '{"key":"legion-outbox:sent","payload":"bytes"}'::jsonb end, $4,
				case when $4 > 0 then '{"fault":"listener"}'::jsonb end,
				case when $4 > 0 then now() - interval '2 hours' end)
			returning id::text`, row.kind, row.issue, row.payload, attempts)
		id, err := strconv.ParseInt(got[0], 10, 64)
		if err != nil {
			t.Fatalf("read the id of the seeded %s row: %v", row.kind, err)
		}
		return id
	}
	for _, row := range rows {
		ids = append(ids, insert(row, 1))
	}
	// A task end never attempted is parked too, though its row holds nothing that a delivery leaves.
	// It names an earlier row and carries that row's mark.
	copied := seeded{kind: "notice", issue: "LEGION-1", end: "work ended done", mark: doneMark,
		payload: fmt.Sprintf(`{"kind":"task-finished","role":"architect","reason":"Task work of LEGION-1 is done.","resends":1,"resend_of":%d,"taskFinished":{"task":"work","generation":1,"ended":"done","mark":"%s"}}`, ids[0], doneMark)}
	rows = append(rows, copied)
	ids = append(ids, insert(copied, 0))
	execAll(t, st, `insert into processed_events (source, event_id) values
		('dispatch-task-finished', '`+doneMark+`'), ('dispatch-task-finished', '`+stoppedMark+`'),
		('dispatch-task-finished', '`+cancelledMark+`'), ('dispatch-task-finished', '`+deliveredMark+`'),
		('task-finished-close-freed', '`+stoppedMark+`'), ('dispatch-task-other', '`+doneMark+`')`)
	whole := func(table string) map[string]string {
		t.Helper()
		byID := map[string]string{}
		for _, line := range rowsAsText(t, st, `select id::text || ' ' || (to_jsonb(r) - 'project')::text from `+table+` r`) {
			id, row, _ := strings.Cut(line, " ")
			byID[id] = row
		}
		return byID
	}
	before := whole("outbox")
	// keptWhole holds each row the way back keeps to every column it had before the way back but
	// its first attempt, which the way back drops and the roll-forward brings back null.
	keptWhole := func(stage string, rows map[string]string, kept []string) {
		t.Helper()
		withoutFirstAttempt := func(row string) string {
			t.Helper()
			var columns map[string]json.RawMessage
			if err := json.Unmarshal([]byte(row), &columns); err != nil {
				t.Fatalf("%s read the outbox row %q: %v", stage, row, err)
			}
			delete(columns, "first_attempt_at")
			text, err := json.Marshal(columns)
			if err != nil {
				t.Fatalf("%s write the outbox row %q back: %v", stage, row, err)
			}
			return string(text)
		}
		for _, id := range kept {
			if got, want := withoutFirstAttempt(rows[id]), withoutFirstAttempt(before[id]); got != want {
				t.Fatalf("%s the outbox holds the row %s as %s, want it as it was before the way back but for its first attempt: %s",
					stage, id, got, want)
			}
		}
	}
	marks := func() []string {
		t.Helper()
		return rowsAsText(t, st, `select source || ' ' || event_id from processed_events
			where source in ('dispatch-task-finished', 'task-finished-close-freed', 'dispatch-task-other') order by 1`)
	}
	wantMarks := marks()
	if len(wantMarks) != 6 {
		t.Fatalf("the seeded marks are %v, want six", wantMarks)
	}
	sequence := func() string {
		t.Helper()
		return rowsAsText(t, st, `select last_value::text from outbox_id_seq`)[0]
	}
	drawn := sequence()

	conn := openWayBackConn(t, st)
	warned, err := conn.run(t, wayBackOf(t, outboxFirstAttemptVersion, outboxFirstAttemptRelease), "")
	if err != nil {
		t.Fatalf("run the way back of %s: %v", outboxFirstAttemptRelease, err)
	}
	var wantWarned, wantKept, wantParked []string
	for i, row := range rows {
		id := strconv.FormatInt(ids[i], 10)
		if row.end == "" {
			wantKept = append(wantKept, id)
			continue
		}
		wantParked = append(wantParked, id)
		mark := "no mark"
		if row.mark != "" {
			mark = "mark " + row.mark + ", which stays spent"
		}
		wantWarned = append(wantWarned, fmt.Sprintf("parked task-finished notice row %d of %s: task %s, under %s; the release before cannot read it",
			ids[i], row.issue, row.end, mark))
	}
	slices.Sort(wantKept)
	slices.Sort(wantParked)
	if len(warned) != len(wantWarned) {
		t.Fatalf("the way back warned %q, want one warning for each of the %d task ends it parks", warned, len(wantWarned))
	}
	for _, want := range wantWarned {
		if !slices.ContainsFunc(warned, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Fatalf("the way back warned %q, want one that begins %q", warned, want)
		}
	}
	if left := rowsAsText(t, st, `select id::text from outbox order by id::text`); !slices.Equal(left, wantKept) {
		t.Fatalf("after the way back the outbox holds the rows %v, want the rows the release before reads, %v", left, wantKept)
	}
	keptWhole("after the way back", whole("outbox"), wantKept)
	parked := whole(parkedTaskEndsTable)
	if len(parked) != len(wantParked) {
		t.Fatalf("after the way back the parking table holds %v, want the rows %v", parked, wantParked)
	}
	for _, id := range wantParked {
		if parked[id] != before[id] {
			t.Fatalf("the way back parked the row %s as %q, want it whole, as the outbox held it: %s", id, parked[id], before[id])
		}
	}
	if left := marks(); !slices.Equal(left, wantMarks) {
		t.Fatalf("after the way back the marks %v are spent, want every mark still spent, %v", left, wantMarks)
	}
	if column := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'outbox' and column_name = 'first_attempt_at'`); len(column) != 0 {
		t.Fatalf("after the way back the outbox has the column %v, want it dropped", column)
	}
	if version := rowsAsText(t, st, `select version::text from schema_version where version = $1`, outboxFirstAttemptVersion); len(version) != 0 {
		t.Fatalf("after the way back schema_version records %v, want the first-attempt migration gone", version)
	}

	// Run again, the way back parks nothing; PostgreSQL's notice that the column is already gone is
	// all it says.
	again, err := conn.run(t, wayBackOf(t, outboxFirstAttemptVersion, outboxFirstAttemptRelease), "")
	if err != nil || slices.ContainsFunc(again, func(line string) bool { return strings.HasPrefix(line, "parked ") }) {
		t.Fatalf("the way back run again said %q (%v), want nothing parked and no error", again, err)
	}
	if left := rowsAsText(t, st, `select id::text from outbox order by id::text`); !slices.Equal(left, wantKept) {
		t.Fatalf("after the way back ran again the outbox holds the rows %v, want %v", left, wantKept)
	}
	if still := whole(parkedTaskEndsTable); len(still) != len(parked) {
		t.Fatalf("after the way back ran again the parking table holds %v, want %v", still, parked)
	}

	applyVersion(t, st, outboxFirstAttemptVersion)
	if still := whole(parkedTaskEndsTable); len(still) != len(wantParked) {
		t.Fatalf("the roll-forward alone left the parked rows %v, want every parked row still parked until the boot: the up migration writes no row", still)
	}
	restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), st.Pool())
	var restoredIDs []string
	for _, row := range restored {
		restoredIDs = append(restoredIDs, strconv.FormatInt(row.ID, 10))
	}
	if sorted := slices.Sorted(slices.Values(wantParked)); err != nil || !slices.Equal(slices.Sorted(slices.Values(restoredIDs)), sorted) {
		t.Fatalf("the boot after the roll-forward put back the rows %v (%v), want every parked row, %v", restoredIDs, err, sorted)
	}
	if again, err := RestoreParkedTaskEndsAtBoot(t.Context(), st.Pool()); err != nil || len(again) != 0 {
		t.Fatalf("a second boot put back %v (%v), want nothing: the first dropped the parking table", again, err)
	}
	after := whole("outbox")
	if len(after) != len(before) {
		t.Fatalf("after the roll-forward the outbox holds %v, want every row it held before the way back, %v", after, before)
	}
	for _, id := range wantParked {
		if after[id] != before[id] {
			t.Fatalf("the roll-forward put the row %s back as %q, want it as it was parked: %s", id, after[id], before[id])
		}
	}
	keptWhole("after the roll-forward", after, wantKept)
	if stamped := rowsAsText(t, st, `select coalesce(first_attempt_at::text, 'null') from outbox where id::text = any($1)`, wantKept); len(stamped) != len(wantKept) ||
		slices.ContainsFunc(stamped, func(at string) bool { return at != "null" }) {
		t.Fatalf("after the roll-forward the kept rows record their first attempts as %v, want the column back and null on every row it did not park", stamped)
	}
	if table := rowsAsText(t, st, `select coalesce(to_regclass($1)::text, '')`, parkedTaskEndsTable); len(table) != 1 || table[0] != "" {
		t.Fatalf("after the roll-forward the parking table is %v, want it dropped", table)
	}
	if left := marks(); !slices.Equal(left, wantMarks) {
		t.Fatalf("after the roll-forward the marks %v are spent, want every mark still spent, %v", left, wantMarks)
	}
	if now := sequence(); now != drawn {
		t.Fatalf("the way back and the roll-forward moved the outbox's sequence from %s to %s, want it left as it was", drawn, now)
	}
	if next := rowsAsText(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('linger_close', 'LEGION-1', '{"generation":2}', 0, now(), '') returning (id > $1::bigint)::text`, slices.Max(ids)); len(next) != 1 || next[0] != "true" {
		t.Fatalf("a row queued after the roll-forward drew an id above every row put back=%v, want true", next)
	}
}

// TestAWayBackOfTheFirstAttemptWithNoTaskEndQueuedLeavesTheSchemaOfTheReleaseBefore runs the way
// back of the first-attempt column over an outbox that holds no task end. The migration put the
// column on outbox and on the two tables that keep removed outbox rows, whose ways back the release
// before runs with every column outbox has. The way back parks nothing, creates no parking table and
// drops the column from all three, so the schema it leaves is the schema of the release before, as
// a store migrated only that far has it. The roll-forward adds the column again, and the boot after
// it finds no parking table, as after every roll-forward that follows no such way back, and changes
// nothing.
func TestAWayBackOfTheFirstAttemptWithNoTaskEndQueuedLeavesTheSchemaOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	st.Pool().UseProject("LEGION")
	migrateThrough(t, st, outboxFirstAttemptVersion)
	const firstAttemptColumns = `select table_name::text from information_schema.columns
		where table_schema = current_schema() and column_name = 'first_attempt_at' order by 1`
	if got, want := rowsAsText(t, st, firstAttemptColumns), []string{"daemon_task_writes_removed", "outbox", "task_branch_rows_removed"}; !slices.Equal(got, want) {
		t.Fatalf("the first-attempt migration put the column on %v, want it on %v", got, want)
	}
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-1', '{"kind":"phase-finished","role":"architect","reason":"Planning of LEGION-1 is done."}', 0, now(), '')`)
	before := emptyStore(t)
	migrateThrough(t, before, outboxFirstAttemptVersion-1)

	warned, err := openWayBackConn(t, st).run(t, wayBackOf(t, outboxFirstAttemptVersion, outboxFirstAttemptRelease), "")
	if err != nil || slices.ContainsFunc(warned, func(line string) bool { return strings.HasPrefix(line, "parked ") }) {
		t.Fatalf("the way back over no task end said %q (%v), want nothing parked and no error", warned, err)
	}
	if got, want := schemaShape(t, st), schemaShape(t, before); !slices.Equal(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back over no task end left a schema with %q beyond the release before's and without %q", extra, missing)
	}
	applyVersion(t, st, outboxFirstAttemptVersion)
	if restored, err := RestoreParkedTaskEndsAtBoot(t.Context(), st.Pool()); err != nil || len(restored) != 0 {
		t.Fatalf("the boot after a roll-forward over no parked task end put back %v (%v), want nothing", restored, err)
	}
	if got := rowsAsText(t, st, `select coalesce(first_attempt_at::text, 'null') || ' ' || coalesce(to_regclass($1)::text, 'none') from outbox`,
		parkedTaskEndsTable); !slices.Equal(got, []string{"null none"}) {
		t.Fatalf("after the roll-forward the outbox reads %v, want its one row with the column back and null, and no parking table", got)
	}
}
