//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const SeededWriter = speedcorpus.Writer

var (
	SeededProjectColumns = speedcorpus.ProjectColumns
	SeededIssueColumns   = []string{
		"key", "project_key", "number", "title", "status", "parent_key", "created_by",
		"created_at", "updated_at", "closed_at", "rank", "last_seq",
	}
	SeededEventColumns = []string{"issue_key", "seq", "type", "actor", "payload", "notify", "created_at"}
	SeededNodeColumns  = speedcorpus.NodeColumns
	SeededTupleColumns = speedcorpus.TupleColumns
)

func CopySeededRows(t testing.TB, database *store.Store, table string, columns []string, rows [][]any) {
	t.Helper()
	if err := speedcorpus.CopyRows(context.Background(), database, table, columns, rows); err != nil {
		t.Fatal(err)
	}
}

// CopySeededEvents writes rows, each the SeededEventColumns of an event that was published at its creation.
func CopySeededEvents(t testing.TB, database *store.Store, rows [][]any) {
	t.Helper()
	var delivered int64
	if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
		var before int64
		if err := tx.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(context.Background(), pgx.Identifier{"events"}, SeededEventColumns, pgx.CopyFromRows(rows)); err != nil {
			return err
		}
		states, err := tx.Exec(context.Background(), `
			insert into event_delivery_state (id, published_at) select id, created_at from events where id > $1
			on conflict (id) do update set published_at = excluded.published_at`, before)
		delivered = states.RowsAffected()
		return err
	}); err != nil {
		t.Fatalf("copy %d published events: %v", len(rows), err)
	}
	if delivered != int64(len(rows)) {
		t.Fatalf("%d of %d events landed as published", delivered, len(rows))
	}
}

func SeededProject(key string, issues int, at time.Time) []any {
	return speedcorpus.Project(key, issues, at)
}

type SeededIssueRow struct {
	Key      string
	Project  string
	Number   int
	Title    string
	Status   string
	Parent   *string
	Rank     string
	At       time.Time
	closedAt *time.Time
	LastSeq  int
}

func (r SeededIssueRow) Values() []any {
	return []any{
		r.Key, r.Project, r.Number, r.Title, r.Status, r.Parent, SeededWriter,
		r.At, r.At, r.closedAt, r.Rank, r.LastSeq,
	}
}

func SeededEvent(issueKey string, seq int, kind, payload string, at time.Time) []any {
	return []any{issueKey, seq, kind, SeededWriter, payload, false, at}
}

func SeededPriorityNode(t testing.TB, id, title, description, owner, rank string, at time.Time) []any {
	t.Helper()
	node, err := speedcorpus.PriorityNode(id, title, description, owner, rank, at)
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func SeededAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return speedcorpus.AdvancesTuple(issueKey, priority, at)
}

func SeededIssueKey(project string, number int) string {
	return speedcorpus.IssueKey(project, number)
}

func SeededRank(index int) string {
	return speedcorpus.Rank(index)
}
