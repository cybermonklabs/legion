package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The scaffold every test of this package and of the external test package (record_test) takes:
// the stores a test runs on, its transaction, its fixture issue and the reads and comparisons the
// tests share. export_test.go exports each for record_test.

// emptyStore is a store on an empty, unmigrated database of its own, dropped when the test ends.
// The tests that apply part of the migration set by hand and count what Migrate then applies
// need one. The record has no in-memory implementation — its transaction and locking semantics
// are PostgreSQL's — so without LEGION_TEST_PG_DSN there is nothing to run against and the test
// is skipped (testdb.Database).
func emptyStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), testdb.Database(t, "legion_record_test"))
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// migratedStore is a store on a database carrying every migration, cloned from the package's
// template rather than migrated here. emptyStore stays an empty, unmigrated database: the tests
// that apply part of the migration set by hand and count what Migrate then applies need one.
func migratedStore(t *testing.T) *store.Store {
	t.Helper()
	return testpg.CloneStore(t, "legion_record_test")
}

func inTx(t *testing.T, st *store.Store, fn func(pgx.Tx)) {
	t.Helper()
	if err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		fn(tx)
		return nil
	}); err != nil {
		t.Fatalf("transaction: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func issueFixture(key string) Issue {
	parent := "LEGION-200"
	return Issue{
		Key:             key,
		Tree:            key,
		Project:         "LEGION",
		Title:           "Persist every workflow fact",
		Parent:          &parent,
		Phase:           phase.Implementing,
		Generation:      3,
		Status:          "in_progress",
		Rank:            "00042U",
		HandedOver:      true,
		LastDispatchSeq: 41,
		Repo:            "acme/widgets",
		DefaultBranch:   "release/v7.1",
		GitHubRepo:      "Acme/Widgets",
	}
}

// readIssue reads the record of key through records, failing where none stands: the read that both
// branch_started_test.go and claim_left_test.go run to watch one column of the issue across writes.
func readIssue(t *testing.T, st *store.Store, records *Postgres, key string) *Issue {
	t.Helper()
	var got *Issue
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		got, err = records.Issue(context.Background(), tx, key)
		must(t, err)
	})
	if got == nil {
		t.Fatalf("issue %s has no record", key)
	}
	return got
}

// written is got with the movement, the stored wait and the tree's run taken off, after holding it
// to what PutIssue promises of that column and of the merge: moved_at is not null and no write of
// the record names it (PutIssue's own carve-out, which keeps a stale copy from writing a movement
// away), so a row read back always carries the moment it was written, which no fixture can name;
// and the merge snapshot is no write of PutIssue's either, so a row PutIssue wrote reads none.
// close_wait is jsonb, so Postgres returns it with its keys reordered, not byte for byte as it was
// written: it is compared on its own, decoded, where a test writes one. So written checks moved_at
// and the merge here, once, and takes off only moved_at, close_wait and tree_generation: every
// comparison of a test is of the fields PutIssue writes on every write.
func written(t *testing.T, got *Issue) *Issue {
	t.Helper()
	if got == nil {
		return nil
	}
	if got.MovedAt.IsZero() {
		t.Fatalf("issue %s reads back carrying no movement: moved_at is not null and every row is stamped when it is written", got.Key)
	}
	if got.Merge.Merged() {
		t.Fatalf("issue %s reads back with the merge %+v, want none: PutIssue writes none", got.Key, got.Merge)
	}
	// tree_generation is written at the insert, from the record or its generation, and by an update
	// only where it moves the issue to another tree (TestAWholeTreeRerunRaisesTheTreeGeneration and
	// TestARootAHandOverMadeStartsItsTreeGenerationAtItsOwn hold it), so it is left out of the
	// comparisons of the fields PutIssue writes on every write.
	bare := *got
	bare.MovedAt, bare.TreeGeneration = time.Time{}, 0
	bare.CloseWait = nil
	return &bare
}

// writtenAll is written over a list of records.
func writtenAll(t *testing.T, got []Issue) []Issue {
	t.Helper()
	bare := make([]Issue, 0, len(got))
	for _, issue := range got {
		bare = append(bare, *written(t, &issue))
	}
	return bare
}

// sameInstant is whether two optional times are both absent or name the same instant.
func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}

// unrecorded is a key the record holds no issue of.
const unrecorded = "LEGION-999"

// sameProductionCheck is whether got is want, field by field, its times compared as instants.
func sameProductionCheck(got *ProductionCheck, want ProductionCheck) bool {
	return got != nil && got.Issue == want.Issue && got.Project == want.Project && got.Tree == want.Tree && got.Repo == want.Repo &&
		got.Number == want.Number && got.MergeSHA == want.MergeSHA && got.OpenedAt.Equal(want.OpenedAt) && got.BoundAt.Equal(want.BoundAt) &&
		got.Role == want.Role && got.Looks == want.Looks && got.LookOpen == want.LookOpen && sameInstant(got.LookWakeAt, want.LookWakeAt) &&
		got.LastWakeKind == want.LastWakeKind && got.LastWakeDetail == want.LastWakeDetail && sameInstant(got.LastWakeAt, want.LastWakeAt) &&
		sameInstant(got.WakeAt, want.WakeAt) && got.Last == want.Last &&
		sameInstant(got.ClosedAt, want.ClosedAt) && got.Outcome == want.Outcome && got.FailedLooks == want.FailedLooks &&
		got.LookID == want.LookID && got.LookIDLook == want.LookIDLook && got.LookIDOpenedAt.Equal(want.LookIDOpenedAt) &&
		got.OpenedGeneration == want.OpenedGeneration && got.RelookSeq == want.RelookSeq && got.Generation == want.Generation && got.Task == want.Task
}

// closedIssueFixture is the fixture issue key of project ACME closed at generation: done, its own
// tree's root, on acme/widgets.
func closedIssueFixture(key string, generation uint64) Issue {
	issue := issueFixture(key)
	issue.Project, issue.Tree, issue.Parent = "ACME", key, nil
	issue.Phase, issue.Status, issue.DispatchStatus, issue.Generation = phase.Done, "done", "done", generation
	issue.Repo, issue.GitHubRepo = "acme/widgets", "acme/widgets"
	return issue
}

// queryCountingTx counts each statement its caller sends, so a test of this package can hold a
// read to the one query it promises. record_test keeps its own (plan_test.go): each reads the
// count from the struct, which another package cannot.
type queryCountingTx struct {
	pgx.Tx
	statements int
}

func (tx *queryCountingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.statements++
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *queryCountingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.statements++
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *queryCountingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.statements++
	return tx.Tx.Exec(ctx, sql, args...)
}

// forgetNothing is the forget a clear of a generation is required to be handed (KeptForget),
// for a test whose issues keep no decision and queue no request: it has nothing to delete.
var forgetNothing KeptForget = func(context.Context, pgx.Tx, string, KeptDecisions, []QueuedChanges) error { return nil }

// outboxKeys names rows for comparison: `kind:issue`, with a supervise row's op or a status
// write's status after it.
func outboxKeys(rows []OutboxRow) []string {
	keys := []string{}
	for _, row := range rows {
		key := string(row.Kind) + ":" + row.Issue
		var payload struct {
			Op     string `json:"op"`
			Status string `json:"status"`
		}
		if json.Unmarshal(row.Payload, &payload) == nil {
			switch row.Kind {
			case OutboxKindSupervise:
				key += ":" + payload.Op
			case OutboxKindDispatchStatus:
				key += ":" + payload.Status
			}
		}
		keys = append(keys, key)
	}
	return keys
}

// rowsText is each row query answers in tx, as text, in the query's order.
func rowsText(t *testing.T, tx pgx.Tx, query string, args ...any) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), query, args...)
	must(t, err)
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	must(t, err)
	return all
}
