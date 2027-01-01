//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const SeededWriter = `{"kind":"user","id":"alice"}`

var (
	SeededProjectColumns = []string{"key", "name", "default_assignee", "next_number", "created_at"}
	SeededIssueColumns   = []string{
		"key", "project_key", "number", "title", "status", "parent_key", "created_by",
		"created_at", "updated_at", "closed_at", "rank", "last_seq",
	}
	SeededEventColumns = []string{"issue_key", "seq", "type", "actor", "payload", "notify", "created_at"}
	SeededNodeColumns  = []string{
		"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event",
	}
	SeededTupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

func CopySeededRows(t testing.TB, database *store.Store, table string, columns []string, rows [][]any) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	var landed int64
	if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
		var err error
		landed, err = tx.CopyFrom(context.Background(), pgx.Identifier{table}, columns, pgx.CopyFromRows(rows))
		return err
	}); err != nil {
		t.Fatalf("copy %d rows into %s: %v", len(rows), table, err)
	}
	if landed != int64(len(rows)) {
		t.Fatalf("%d of %d rows landed in %s", landed, len(rows), table)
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
	return []any{key, key + " project", "alice", issues + 1, at}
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
	attributes, err := json.Marshal(map[string]string{
		prioritystore.AttributeTitle:       title,
		prioritystore.AttributeDescription: description,
		prioritystore.AttributeOwner:       owner,
		prioritystore.AttributeRank:        rank,
	})
	if err != nil {
		t.Fatalf("encode the attributes of %s: %v", id, err)
	}
	return []any{
		prioritystore.KindPriority, id, prioritystore.KindPriority, prioritystore.VisibilityProject,
		prioritystore.StateLive, string(attributes), at, SeededWriter, prioritystore.NoEvent,
	}
}

func SeededAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return []any{
		prioritystore.KindIssue, issueKey, prioritystore.RelationAdvances,
		prioritystore.KindPriority, priority, at, SeededWriter, prioritystore.NoEvent, true,
	}
}

func SeededIssueKey(project string, number int) string {
	return fmt.Sprintf("%s-%d", project, number)
}

func SeededRank(index int) string {
	return fmt.Sprintf("%08d", index)
}
