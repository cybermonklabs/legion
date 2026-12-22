package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const forwardMergeCarryWayBackSQL = "forward_merge_carry_way_back.sql"

// The way back deletes the queued Carry forward-merge reads of the project rolling back, which the
// release before refuses to decode: its strict decoder knows no carry field. A queued forward-merge
// read without carry stays, as does a Carry read of another project, whose newer daemon still runs
// it. The second run deletes nothing and leaves the other rows as they were.
func TestTheForwardMergeCarryWayBackLeavesRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	insert := func(issue string, carry bool) record.OutboxRow {
		t.Helper()
		read := record.ForwardMergeRead{ID: "read-" + issue, Generation: 1, Task: "a", Repo: "acme/widgets", Number: 7,
			BaseBranch: "main", From: "h1", Head: "h2", Carry: carry}
		row, err := record.NewOutboxRow(issue, read, at)
		if err != nil {
			t.Fatalf("build the forward-merge read of %s: %v", issue, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&row.ID); err != nil {
			t.Fatalf("insert the forward-merge read of %s: %v", issue, err)
		}
		return row
	}
	carried := insert("LEGION-1", true)
	merging := insert("LEGION-2", false)
	other := insert("OTHER-1", true)

	read := func(row record.OutboxRow) (record.OutboxRow, bool) {
		t.Helper()
		err := st.Pool().QueryRow(ctx, `select kind, issue, payload from outbox where id = $1`, row.ID).
			Scan(&row.Kind, &row.Issue, &row.Payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return row, false
		}
		if err != nil {
			t.Fatalf("read outbox row %d: %v", row.ID, err)
		}
		return row, true
	}
	// The release before decodes the payload strictly into a forward-merge read with no carry field.
	decodeBefore := func(row record.OutboxRow) error {
		var before struct {
			ID         string `json:"id"`
			Generation uint64 `json:"generation"`
			Task       string `json:"task"`
			Repo       string `json:"repo"`
			Number     int    `json:"number"`
			BaseBranch string `json:"baseBranch"`
			From       string `json:"from"`
			Head       string `json:"head"`
		}
		decoder := json.NewDecoder(bytes.NewReader(row.Payload))
		decoder.DisallowUnknownFields()
		return decoder.Decode(&before)
	}
	if row, _ := read(carried); decodeBefore(row) == nil {
		t.Fatal("the release before decodes a queued Carry read; the way back would have nothing to fix")
	}
	if row, _ := read(merging); decodeBefore(row) != nil {
		t.Fatalf("the release before refuses a queued forward-merge read without carry: %v", decodeBefore(row))
	}
	mergingBefore, _ := read(merging)
	otherBefore, _ := read(other)

	statement := procedureSQL(t, forwardMergeCarryWayBackSQL, "LEGION")
	for i, wantChanges := range []int64{1, 0} {
		run := i + 1
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the Carry-read way back: %v", run, err)
		}
		if tag.RowsAffected() != wantChanges {
			t.Errorf("run %d deleted %d rows, want %d", run, tag.RowsAffected(), wantChanges)
		}
		if _, ok := read(carried); ok {
			t.Errorf("run %d left the queued Carry read of %s", run, carried.Issue)
		}
		for _, before := range []record.OutboxRow{mergingBefore, otherBefore} {
			after, ok := read(before)
			if !ok || after.Kind != before.Kind || after.Issue != before.Issue || !bytes.Equal(after.Payload, before.Payload) {
				t.Errorf("run %d: the forward-merge read of %s changed or went: kept %t, before %s, after %s",
					run, before.Issue, ok, before.Payload, after.Payload)
			}
		}
	}
}
