package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const seededWriter = `{"kind":"user","id":"alice"}`

var (
	seededProjectColumns = []string{"key", "name", "default_assignee", "next_number", "created_at"}
	seededIssueColumns   = []string{
		"key", "project_key", "number", "title", "status", "parent_key", "created_by",
		"created_at", "updated_at", "closed_at", "rank", "last_seq",
	}
	seededEventColumns = []string{"issue_key", "seq", "type", "actor", "payload", "notify", "published_at", "created_at"}
	seededNodeColumns  = []string{
		"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event",
	}
	seededTupleColumns = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted"}
)

func copySeededRows(t testing.TB, database *store.Store, table string, columns []string, rows [][]any) {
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

func seededProject(key string, issues int, at time.Time) []any {
	return []any{key, key + " project", "alice", issues + 1, at}
}

type seededIssueRow struct {
	key      string
	project  string
	number   int
	title    string
	status   string
	parent   *string
	rank     string
	at       time.Time
	closedAt *time.Time
	lastSeq  int
}

func (r seededIssueRow) values() []any {
	return []any{
		r.key, r.project, r.number, r.title, r.status, r.parent, seededWriter,
		r.at, r.at, r.closedAt, r.rank, r.lastSeq,
	}
}

func seededEvent(issueKey string, seq int, kind, payload string, at time.Time) []any {
	return []any{issueKey, seq, kind, seededWriter, payload, false, at, at}
}

func seededIssuePayload(t testing.TB, status string, changed ...string) string {
	t.Helper()
	fields := map[string]any{"status": status}
	if len(changed) > 0 {
		fields["changed"] = changed
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode an issue event payload: %v", err)
	}
	return string(payload)
}

func seededPriorityNode(t testing.TB, id, title, description, owner, rank string, at time.Time) []any {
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
		prioritystore.StateLive, string(attributes), at, seededWriter, prioritystore.NoEvent,
	}
}

func seededAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return []any{
		prioritystore.KindIssue, issueKey, prioritystore.RelationAdvances,
		prioritystore.KindPriority, priority, at, seededWriter, prioritystore.NoEvent, true,
	}
}

func retractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	tuple := seededAdvancesTuple(issueKey, priority, at)
	tuple[slices.Index(seededTupleColumns, "asserted")] = false
	return tuple
}

func seededIssueKey(project string, number int) string {
	return fmt.Sprintf("%s-%d", project, number)
}

func seededRank(index int) string {
	return fmt.Sprintf("%08d", index)
}

const issuesLastEventAtFillMigration = "20261125144002_issues_last_event_at_backfill.up.sql"

func fillNewestEventPairs(t *testing.T, database *store.Store) {
	t.Helper()
	sql, err := os.ReadFile("../store/migrations/" + issuesLastEventAtFillMigration)
	if err != nil {
		t.Fatalf("read %s: %v", issuesLastEventAtFillMigration, err)
	}
	if _, err := database.Pool.Exec(context.Background(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", issuesLastEventAtFillMigration, err)
	}
}
