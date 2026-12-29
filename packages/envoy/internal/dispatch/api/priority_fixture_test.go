package api

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const seededWriter = speedcorpus.Writer

var (
	seededProjectColumns = speedcorpus.ProjectColumns
	seededIssueColumns   = []string{
		"key", "project_key", "number", "title", "status", "parent_key", "created_by",
		"created_at", "updated_at", "closed_at", "rank", "last_seq",
	}
	seededEventColumns = []string{"issue_key", "seq", "type", "actor", "payload", "notify", "published_at", "created_at"}
	seededNodeColumns  = speedcorpus.NodeColumns
	seededTupleColumns = speedcorpus.TupleColumns
)

func copySeededRows(t testing.TB, database *store.Store, table string, columns []string, rows [][]any) {
	t.Helper()
	if err := speedcorpus.CopyRows(context.Background(), database, table, columns, rows); err != nil {
		t.Fatal(err)
	}
}

func seededProject(key string, issues int, at time.Time) []any {
	return speedcorpus.Project(key, issues, at)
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
	node, err := speedcorpus.PriorityNode(id, title, description, owner, rank, at)
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func seededAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return speedcorpus.AdvancesTuple(issueKey, priority, at)
}

func retractedAdvancesTuple(issueKey, priority string, at time.Time) []any {
	return speedcorpus.RetractedAdvancesTuple(issueKey, priority, at)
}

func seededIssueKey(project string, number int) string {
	return speedcorpus.IssueKey(project, number)
}

func seededRank(index int) string {
	return speedcorpus.Rank(index)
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
