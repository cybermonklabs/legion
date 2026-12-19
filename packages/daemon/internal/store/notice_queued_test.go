package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each path that inserts an outbox row of kind notice writes one Info line `outbox notice queued`,
// with the row's id, the notice's kind and the issue, to its transaction's pool's log once that
// transaction commits. A transaction that rolls back writes no such line, and neither does a row of
// another outbox kind, here the controller's copy of the same notice, whose payload is the notice's.
// Enqueue's path dates its row, so its insert is the one that passes a created_at, which the row
// keeps; EnqueueID's path passes none.
func TestEachNoticeTheOutboxQueuesIsLoggedOnceItsTransactionCommits(t *testing.T) {
	t.Parallel()
	const (
		project = "LEGION"
		issue   = "LEGION-1"
		queued  = "outbox notice queued"
	)
	notice := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
		Reason: "The daemon keeps the pod of LEGION-1 (pod pod-a) for its disk."}
	at := time.Now().UTC().Truncate(time.Millisecond)
	told, err := record.NewOutboxRow(issue, notice, at)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := record.NewOutboxRow(issue, record.ControllerNotice(notice), at)
	if err != nil {
		t.Fatal(err)
	}
	errAfterInsert := errors.New("the write fails after its insert")

	// rowsOf is how many outbox rows of the issue st holds committed.
	rowsOf := func(t *testing.T, st *Store) int {
		t.Helper()
		var n int
		if err := st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1`, issue).Scan(&n); err != nil {
			t.Fatalf("count the outbox rows of %s: %v", issue, err)
		}
		return n
	}

	for _, path := range []struct {
		name   string
		insert func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error)
	}{
		{"Enqueue", func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
			row.CreatedAt = at
			if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
				return 0, err
			}
			// Enqueue answers no id, so the row's id is read in the same transaction: the newest
			// row of its kind and issue, which only this transaction writes. Its created_at is read
			// beside it, and is the row's own, not the transaction's now().
			var id int64
			var createdAt time.Time
			if err := tx.QueryRow(ctx, `select id, created_at from outbox
				where id = (select max(id) from outbox where kind = $1 and issue = $2)`,
				string(row.Kind), row.Issue).Scan(&id, &createdAt); err != nil {
				return 0, err
			}
			if !createdAt.Equal(row.CreatedAt) {
				return 0, fmt.Errorf("outbox row %d's created_at reads %s, want %s, the one it was queued with", id, createdAt, row.CreatedAt)
			}
			return id, nil
		}},
		{"EnqueueID", func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
			return record.NewStore().EnqueueID(ctx, tx, row)
		}},
		{"insertOutboxRow", func(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
			return insertOutboxRow(ctx, tx, project, row.Issue, IdleReleaseRow{Kind: string(row.Kind), Lane: string(record.LaneOf(row.Kind)), Payload: row.Payload})
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			t.Run("committed", func(t *testing.T) {
				t.Parallel()
				st := migratedStore(t)
				log := captureLog(t, st.pool)
				var id int64
				if err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					id, err = path.insert(ctx, tx, told)
					return err
				}); err != nil {
					t.Fatalf("queue the notice: %v", err)
				}
				if n := logged(log, queued); n != 1 {
					t.Fatalf("the log holds %d lines %q, want one for the committed row", n, queued)
				}
				// The row's field ends at the space before the next field, so row=1 does not match row=12.
				fields := []string{"level=INFO", "row=" + strconv.FormatInt(id, 10) + " ", "kind=" + string(notice.Kind), "issue=" + issue}
				if logged(log, `msg="`+queued+`"`, fields...) != 1 {
					t.Fatalf("the line %q does not carry each of %q", queued, fields)
				}
			})
			t.Run("rolled back", func(t *testing.T) {
				t.Parallel()
				st := migratedStore(t)
				log := captureLog(t, st.pool)
				err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := path.insert(ctx, tx, told); err != nil {
						return err
					}
					return errAfterInsert
				})
				if !errors.Is(err, errAfterInsert) {
					t.Fatalf("Transact answered %v, want the write's own error %v", err, errAfterInsert)
				}
				if n := logged(log, queued); n != 0 {
					t.Errorf("the log holds %d lines %q, want none: nothing committed", n, queued)
				}
				if n := rowsOf(t, st); n != 0 {
					t.Errorf("the outbox holds %d rows of %s after the rollback, want none", n, issue)
				}
			})
			t.Run("another outbox kind", func(t *testing.T) {
				t.Parallel()
				st := migratedStore(t)
				log := captureLog(t, st.pool)
				if err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := path.insert(ctx, tx, copied)
					return err
				}); err != nil {
					t.Fatalf("queue the controller's copy of the notice: %v", err)
				}
				if n := logged(log, queued); n != 0 {
					t.Errorf("the log holds %d lines %q, want none for a %s row", n, queued, copied.Kind)
				}
				// The row committed, so the line's absence is the kind's and not a write's that failed.
				if n := rowsOf(t, st); n != 1 {
					t.Errorf("the outbox holds %d rows of %s, want the one %s row", n, issue, copied.Kind)
				}
			})
		})
	}
}

// A decline queues its message in the cancel's own transaction, so a decline whose message is a
// notice writes its line `outbox notice queued` only once that transaction commits: a decline
// whose cancel fails, here because the resume could not be built, writes none, and the decline
// that commits writes exactly one, to the pool's log, with no line saying the notice was queued
// outside a commit scope.
func TestADeclinesNoticeIsLoggedOnlyOnceItsCancelCommits(t *testing.T) {
	t.Parallel()
	const (
		first, boundary, last = 18, 20, 22
		queued                = "outbox notice queued"
	)
	st := migratedStore(t)
	log := captureLog(t, st.pool)
	openRunningTree(t, st)
	markRelease(t, st, first, boundary, last, 0, claim.RoleArchitect)
	releasedClaim(t, st, claim.RoleArchitect)
	at := time.Now().UTC().Truncate(time.Millisecond)
	m, err := record.NewOutboxRow(rootIssue, record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
		Reason: "The daemon keeps the pod of " + rootIssue + " (pod pod-a) for its disk."}, at)
	if err != nil {
		t.Fatal(err)
	}
	decline := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineUnpushedWork,
		Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, Message: &IdleReleaseRow{Kind: string(m.Kind), Lane: string(record.LaneOf(m.Kind)), Payload: m.Payload}}

	refused := errors.New("the resume could not be encoded")
	if _, err := st.DeclineIssueRelease(context.Background(), "legion", rootIssue, decline, func(claim.Token, claim.Role, IssueRun, DroppedWake) (IdleReleaseRow, error) {
		return IdleReleaseRow{}, refused
	}, record.OutOfWorkflow, ReleaseCancelPause{At: at}); !errors.Is(err, refused) {
		t.Fatalf("a decline whose resume could not be built = %v, want %v", err, refused)
	}
	if n := logged(log, queued); n != 0 {
		t.Fatalf("after a decline whose cancel rolled back the log holds %d lines %q, want none: nothing committed", n, queued)
	}

	declined, err := st.DeclineIssueRelease(context.Background(), "legion", rootIssue, decline, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: at})
	if err != nil || !declined.Declined {
		t.Fatalf("decline the release = %+v, %v; want it declined", declined, err)
	}
	fields := []string{"kind=" + string(record.WorkspaceKeptNotice), "issue=" + rootIssue}
	if n := logged(log, `msg="`+queued+`"`, fields...); n != 1 {
		t.Fatalf("after the decline that committed the log holds %d lines %q carrying each of %q, want one", n, queued, fields)
	}
	if n := logged(log, "outside a commit scope"); n != 0 {
		t.Fatalf("the log holds %d lines of a notice queued outside a commit scope, want none: the decline queues on its transaction's context", n)
	}
}
