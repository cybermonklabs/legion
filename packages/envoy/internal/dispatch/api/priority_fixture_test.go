// priority_fixture_test.go writes, in bulk, the rows the priority reads are read and measured
// over: projects, issues, their events, the priority nodes and the `advances` tuples that relate
// the two. Every write here is one COPY into the database storetest.Open cloned from the
// server's migrated template, because these corpora are thousands of rows and a route per row
// would spend the measurement's own minutes writing them.
//
// No row it writes is one a route would not: an issue carries the columns issue_create.go
// writes, an event the columns the broker appends under its owner (events/broker.go), and a node
// and a tuple the columns prioritystore.Write writes
// (store/migrations/20261112024320_priority_nodes.up.sql). Each issue row carries its own
// `last_seq`, the highest seq of the events written beside it, and each project its
// `next_number`, so a route writing to a seeded issue or project afterwards continues the
// numbering rather than colliding with it. What is left out is what the triggers do on every
// other write — the search vector, the title lexemes and the embedding queue row — which no read
// here touches.
package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	seededIssueColumns = []string{
		"key", "project_key", "number", "title", "status", "parent_key", "created_by",
		"created_at", "updated_at", "closed_at", "rank", "last_seq",
	}
	seededEventColumns = []string{"issue_key", "seq", "type", "actor", "payload", "notify", "published_at", "created_at"}
)

func copySeededRows(t testing.TB, database *store.Store, table string, columns []string, rows [][]any) {
	t.Helper()
	if err := copyCorpusRows(context.Background(), database, table, columns, rows); err != nil {
		t.Fatal(err)
	}
}

// seededIssueRow is one issue of a bulk corpus, in the shape the columns above take. A closed
// issue carries its closing moment and every other carries nil, which is what `open=true` and
// the counts of work in flight read.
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

// seededEvent is one event under an issue, as the broker appends one: published, so a server
// with NATS publishes no backlog of a seeded log, and numbered under its own owner.
func seededEvent(issueKey string, seq int, kind, payload string, at time.Time) []any {
	return []any{issueKey, seq, kind, seededWriter, payload, false, at, at}
}

// seededIssuePayload is the payload of an issue event: the status the issue stands in after it,
// and the fields the write changed, where it names any. A status write's `issue.updated` names
// `status` in `changed`, which is what the second fault's lateral reads to say when an issue was
// moved into `backlog` or `icebox` and by whom (backlogMoveLateral).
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
	row, err := priorityCorpusNode(id, title, description, owner, rank, at)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// issuesLastEventAtFillMigration is the migration that fills each issue's newest-event pair
// (last_event_at, last_event_at_seq) from its event of last_seq, skipping each row another
// transaction holds.
const issuesLastEventAtFillMigration = "20261125144002_issues_last_event_at_backfill.up.sql"

// fillNewestEventPairs runs that migration's file on database as the runner applies it
// (applyStoreMigration), so a test runs the fill as a deployment does rather than a copy of it. A
// corpus written by COPY holds the pair null, as a deployment's rows do before the migration
// runs; a corpus that runs this stands as a deployment does after it.
func fillNewestEventPairs(t *testing.T, database *store.Store) {
	t.Helper()
	applyStoreMigration(t, database, issuesLastEventAtFillMigration)
}
