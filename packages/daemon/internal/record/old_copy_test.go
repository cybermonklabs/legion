package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func TestACopyOlderThanTheRowNeitherWritesTheIssueNorHoldsIt(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1"
	records, stands := NewStore(), PhaseCopy{Phase: phase.Implementing}
	saidAt := time.Date(2026, 9, 20, 15, 0, 0, 0, time.UTC)
	for name, change := range map[string]func(context.Context, pgx.Tx, Issue) error{
		"a write of the whole row": func(ctx context.Context, tx pgx.Tx, issue Issue) error {
			issue.Title = "Renamed"
			return records.PutStanding(ctx, tx, issue, stands)
		},
		"a confirmed priority": func(ctx context.Context, tx pgx.Tx, issue Issue) error {
			issue.PrioritySeq++
			if confirmed, err := records.ConfirmPriority(ctx, tx, issue); err != nil || !confirmed {
				return errors.Join(err, errors.New("the row confirmed no priority"))
			}
			return nil
		},
		"a forgotten move back to todo": func(ctx context.Context, tx pgx.Tx, _ Issue) error {
			return records.ForgetTodoMove(ctx, tx, key)
		},
		"a withdrawn answer that was shown": func(ctx context.Context, tx pgx.Tx, _ Issue) error {
			return records.ClearWaitShown(ctx, tx, key, StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: saidAt}}})
		},
		"a renamed repository of the merge": func(ctx context.Context, tx pgx.Tx, _ Issue) error {
			_, err := RenameIssueRepository(ctx, tx, key, "sjawhar/legion", "cybermonklabs/legion")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, ctx := migratedStore(t), context.Background()
			transact := func(write func(context.Context, pgx.Tx) error) error { return store.Transact(ctx, st.Pool(), write) }
			read := func() Issue { return issueRow(t, st, key) }
			issue := issueFixture(key)
			issue.Status, issue.DispatchStatus, issue.TodoMoveSeq = "todo", "todo", 4
			issue.CloseWait = []byte(`{"withdrawn":[{"id":1,"at":"2026-09-20T15:00:00Z"}]}`)
			must(t, transact(func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutStanding(ctx, tx, issue, stands); err != nil {
					return err
				}
				_, err := records.PutMergeSnapshot(ctx, tx, key, Merge{Number: 7, SHA: "merge-7", Repo: "sjawhar/legion"})
				return err
			}))
			old := read()
			must(t, transact(func(ctx context.Context, tx pgx.Tx) error { return change(ctx, tx, old) }))
			changed := read()
			if changed.RowVersion <= old.RowVersion {
				t.Fatalf("the row went from version %d to %d, want a higher one", old.RowVersion, changed.RowVersion)
			}

			for what, write := range map[string]func(context.Context, pgx.Tx, Issue) error{
				"the write of the whole row": func(ctx context.Context, tx pgx.Tx, copied Issue) error {
					return records.PutStanding(ctx, tx, copied, stands)
				},
				"a decision that writes no row": records.KeepIssue,
			} {
				var refused *treelock.IssueChangedError
				if err := transact(func(ctx context.Context, tx pgx.Tx) error { return write(ctx, tx, old) }); !errors.As(err, &refused) || refused.Issue != key {
					t.Errorf("%s from the older copy: %v, want a refusal that names %s", what, err, key)
				}
			}
			if after := read(); after.RowVersion != changed.RowVersion {
				t.Errorf("the refused writes left the row at version %d, want %d", after.RowVersion, changed.RowVersion)
			}
			must(t, transact(func(ctx context.Context, tx pgx.Tx) error {
				if locked, err := records.LockCurrentIssue(ctx, tx, old); err != nil || locked {
					t.Errorf("the lock of the row for the older copy = %t, %v, want false", locked, err)
				}
				if err := records.KeepIssue(ctx, tx, changed); err != nil {
					return err
				}
				if err := records.PutStanding(ctx, tx, changed, stands); err != nil {
					return err
				}
				return records.PutStanding(ctx, tx, changed, stands)
			}))
		})
	}
}

func TestARowThatAnotherTransactionHoldsIsNotLockedForACopy(t *testing.T) {
	t.Parallel()
	st, ctx, records := migratedStore(t), context.Background(), NewStore()
	inTx(t, st, func(tx pgx.Tx) { must(t, writeIssue(ctx, tx, records, issueFixture("LEGION-1"))) })
	copied := issueRow(t, st, "LEGION-1")
	lock := func() (locked bool) {
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			locked, err = records.LockCurrentIssue(ctx, tx, copied)
			must(t, err)
		})
		return locked
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.KeepIssue(ctx, tx, copied))
		if lock() {
			t.Error("a second transaction locked a row that the first one holds")
		}
	})
	if !lock() {
		t.Error("the row was not locked for its current copy once no transaction held it")
	}
}

func issueRow(t *testing.T, st *store.Store, key string) Issue {
	t.Helper()
	var row Issue
	inTx(t, st, func(tx pgx.Tx) {
		issue, err := NewStore().Issue(context.Background(), tx, key)
		must(t, err)
		row = *issue
	})
	return row
}
