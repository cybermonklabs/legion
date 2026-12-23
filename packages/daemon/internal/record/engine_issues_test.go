package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineIssueProjectionRejectsOlderRevisions(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := pg.InClass(t.Context(), pg.ClassFacts)
	row := EngineIssue{IssueKey: "TEST-215", Project: "TEST", Status: "todo", Revision: 10, RunEpoch: 2, Mode: "a2", ModeEpoch: 1, Legion: true, AppliedEventSeq: 9}
	write := func(row EngineIssue) bool {
		t.Helper()
		var applied bool
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			applied, err = PutEngineIssue(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return applied
	}
	if !write(row) {
		t.Fatal("a current issue event was not applied")
	}
	older := row
	older.Status, older.Revision, older.RunEpoch, older.Mode, older.Legion, older.AppliedEventSeq = "backlog", 9, 1, "a1", false, 11
	if write(older) {
		t.Fatal("a later delivery with an older revision changed the issue")
	}
	got, found, err := ReadEngineIssue(ctx, st.Pool(), row.IssueKey)
	if err != nil || !found || got != row {
		t.Fatalf("projected issue = %#v, found %t, error %v; want %#v", got, found, err, row)
	}
	row.Status, row.Revision, row.AppliedEventSeq = "in_progress", 11, 12
	if !write(row) {
		t.Fatal("a newer issue event was not applied")
	}
	got, found, err = ReadEngineIssue(ctx, st.Pool(), row.IssueKey)
	if err != nil || !found || got != row {
		t.Fatalf("projected issue after the current event = %#v, found %t, error %v; want %#v", got, found, err, row)
	}
}
