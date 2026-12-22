package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const exitWakeWayBackSQL = "exit_wake_way_back.sql"

// The way back deletes a queued exit wake (record.SuperviseRequest.ExitWake) only for the project
// rolling back. The release before decodes a payload strictly and knows no `exitWake`, so it
// refuses that start at every attempt; after the way back no such start of the project is left.
// A wake start that carries no `exitWake` stays as it was, and an exit wake of another project
// stays for that project's daemon of this release. The second run deletes nothing and leaves both
// kept rows as they were.
func TestTheExitWakeWayBackLeavesNoStartTheReleaseBeforeRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	insert := func(issue string, exit bool) record.OutboxRow {
		t.Helper()
		start := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1,
			Task: "Your session ended on its own.", WakeKind: pods.WakeRoleMessage, WakeDetail: issue + " architect", ExitWake: exit}
		row, err := record.NewOutboxRow(issue, start, at)
		if err != nil {
			t.Fatalf("build start for %s: %v", issue, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, $2, $3, 0, $4, '', '') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&row.ID); err != nil {
			t.Fatalf("insert start for %s: %v", issue, err)
		}
		return row
	}
	exited := insert("LEGION-1", true)
	plain := insert("LEGION-2", false)
	other := insert("OTHER-1", true)

	read := func(row record.OutboxRow) (record.OutboxRow, bool) {
		t.Helper()
		err := st.Pool().QueryRow(ctx, `select kind, issue, payload from outbox where id = $1`, row.ID).
			Scan(&row.Kind, &row.Issue, &row.Payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return row, false
		}
		if err != nil {
			t.Fatalf("read start %d: %v", row.ID, err)
		}
		return row, true
	}
	// The release before differs for these starts only in that it knows no exitWake key, which
	// its strict decoder refuses as an unknown field.
	refusedBefore := func(row record.OutboxRow) bool {
		t.Helper()
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &keys); err != nil {
			t.Fatalf("read the payload of start %d: %v", row.ID, err)
		}
		_, unknown := keys["exitWake"]
		return unknown
	}
	if before, _ := read(exited); !refusedBefore(before) {
		t.Fatalf("the exit wake of %s before the way back = %s, want a payload the release before refuses", exited.Issue, before.Payload)
	}
	plainBefore, _ := read(plain)
	otherBefore, _ := read(other)

	statement := procedureSQL(t, exitWakeWayBackSQL, "LEGION")
	for i, wantChanges := range []int64{1, 0} {
		run := i + 1
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the exit wake way back: %v", run, err)
		}
		if tag.RowsAffected() != wantChanges {
			t.Errorf("run %d deleted %d rows, want %d", run, tag.RowsAffected(), wantChanges)
		}
		if row, found := read(exited); found {
			t.Errorf("run %d left the exit wake of %s: %s", run, exited.Issue, row.Payload)
		}
		for _, before := range []record.OutboxRow{plainBefore, otherBefore} {
			after, found := read(before)
			if !found || after.Kind != before.Kind || after.Issue != before.Issue || !bytes.Equal(after.Payload, before.Payload) {
				t.Errorf("run %d: the start for %s changed: before %s, after %s (found %t)", run, before.Issue, before.Payload, after.Payload, found)
			}
		}
	}
}
