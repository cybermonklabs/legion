package store

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const outboxFirstAttemptVersion = 20261231013533

const outboxFirstAttemptRelease = "the release that counts a task end's bound from its first attempt"

// TestTheWayBackOfTheFirstAttemptLeavesOnlyRowsTheReleaseBeforeReads runs the way back of the
// first-attempt column over an outbox that holds task ends of every shape this release queues: a
// fresh one, one whose close its bound freed, a cancellation, a re-held copy and one that carries no
// mark. The release before cannot read any of them, so the way back deletes each, names it in a
// warning, and unspends the mark its end spent, so the roll-forward tells that end again. It keeps
// every other row, the notice of a kind that release knows among them, and every other mark: the
// mark of an end already delivered, whose row is gone, and a mark of another source under the same
// key. A second run changes nothing, and the roll-forward adds the column again, null on every row.
func TestTheWayBackOfTheFirstAttemptLeavesOnlyRowsTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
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
	insert := func(row seeded, attempts int) int64 {
		t.Helper()
		got := rowsAsText(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, first_attempt_at)
			values ($1, $2, $3::jsonb, $4, now(), '', case when $4 > 0 then now() end) returning id::text`, row.kind, row.issue, row.payload, attempts)
		id, err := strconv.ParseInt(got[0], 10, 64)
		if err != nil {
			t.Fatalf("read the id of the seeded %s row: %v", row.kind, err)
		}
		return id
	}
	for _, row := range rows {
		ids = append(ids, insert(row, 1))
	}
	// The copy names the row it copies and carries its end's mark, as the re-hold writes it.
	copied := seeded{kind: "notice", issue: "LEGION-1", end: "work ended done", mark: doneMark,
		payload: fmt.Sprintf(`{"kind":"task-finished","role":"architect","reason":"Task work of LEGION-1 is done.","resends":1,"resend_of":%d,"taskFinished":{"task":"work","generation":1,"ended":"done","mark":"%s"}}`, ids[0], doneMark)}
	rows = append(rows, copied)
	ids = append(ids, insert(copied, 0))
	execAll(t, st, `insert into processed_events (source, event_id) values
		('dispatch-task-finished', '`+doneMark+`'), ('dispatch-task-finished', '`+stoppedMark+`'),
		('dispatch-task-finished', '`+cancelledMark+`'), ('dispatch-task-finished', '`+deliveredMark+`'),
		('dispatch-task-other', '`+doneMark+`')`)

	conn := openWayBackConn(t, st)
	warned, err := conn.run(t, wayBackOf(t, outboxFirstAttemptVersion, outboxFirstAttemptRelease), "")
	if err != nil {
		t.Fatalf("run the way back of %s: %v", outboxFirstAttemptRelease, err)
	}
	var wantWarned, wantKept []string
	for i, row := range rows {
		if row.end == "" {
			wantKept = append(wantKept, strconv.FormatInt(ids[i], 10))
			continue
		}
		said := "; it carries no mark, so the roll-forward does not tell it again"
		if row.mark != "" {
			said = "; unspent its mark " + row.mark + ", so the roll-forward tells it again"
		}
		wantWarned = append(wantWarned, fmt.Sprintf("deleted task-finished notice row %d of %s: task %s, which the release before cannot read%s",
			ids[i], row.issue, row.end, said))
	}
	slices.Sort(wantKept)
	if len(warned) != len(wantWarned) {
		t.Fatalf("the way back warned %q, want one warning for each of the %d task ends it deletes", warned, len(wantWarned))
	}
	for _, want := range wantWarned {
		if !slices.ContainsFunc(warned, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Fatalf("the way back warned %q, want one that begins %q", warned, want)
		}
	}
	if left := rowsAsText(t, st, `select id::text from outbox order by id::text`); !slices.Equal(left, wantKept) {
		t.Fatalf("after the way back the outbox holds the rows %v, want the rows the release before reads, %v", left, wantKept)
	}
	wantMarks := []string{"dispatch-task-finished " + deliveredMark, "dispatch-task-other " + doneMark}
	if left := rowsAsText(t, st, `select source || ' ' || event_id from processed_events
		where source in ('dispatch-task-finished', 'dispatch-task-other') order by 1`); !slices.Equal(left, wantMarks) {
		t.Fatalf("after the way back the marks %v are spent, want only %v: the marks of the deleted ends unspent and every other kept", left, wantMarks)
	}
	if column := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'outbox' and column_name = 'first_attempt_at'`); len(column) != 0 {
		t.Fatalf("after the way back the outbox has the column %v, want it dropped", column)
	}
	if version := rowsAsText(t, st, `select version::text from schema_version where version = $1`, outboxFirstAttemptVersion); len(version) != 0 {
		t.Fatalf("after the way back schema_version records %v, want the first-attempt migration gone", version)
	}

	// Run again, the way back deletes nothing; PostgreSQL's notice that the column is already gone
	// is all it says.
	again, err := conn.run(t, wayBackOf(t, outboxFirstAttemptVersion, outboxFirstAttemptRelease), "")
	if err != nil || slices.ContainsFunc(again, func(line string) bool { return strings.HasPrefix(line, "deleted ") }) {
		t.Fatalf("the way back run again said %q (%v), want nothing deleted and no error", again, err)
	}
	if left := rowsAsText(t, st, `select id::text from outbox order by id::text`); !slices.Equal(left, wantKept) {
		t.Fatalf("after the way back ran again the outbox holds the rows %v, want %v", left, wantKept)
	}

	applyVersion(t, st, outboxFirstAttemptVersion)
	if stamped := rowsAsText(t, st, `select coalesce(first_attempt_at::text, 'null') from outbox order by id`); len(stamped) != len(wantKept) ||
		slices.ContainsFunc(stamped, func(at string) bool { return at != "null" }) {
		t.Fatalf("after the roll-forward the kept rows record their first attempts as %v, want the column back and null on every row", stamped)
	}
}
