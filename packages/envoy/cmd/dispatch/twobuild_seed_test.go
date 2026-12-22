// The rows the two-build suite's lane database carries (laneDatabase): the earlier build writes
// them through its own API once its migrations have run, and this tree's migrations then run over
// them, as a rollout's migrations run over what production holds. Each row has the shape the
// earlier build's own code gives it, so a migration of this tree that cannot run over such rows,
// a column added NOT NULL with no default to a table that holds rows, fails the lane where over
// empty tables it would pass. Every row of the suite runs on a clone of that database, so every
// row runs over the seeded rows too.

package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seedProject is the project the seed writes under. No row of the suite makes it: each row makes
// a project of its own (uniqueProjectKey).
const seedProject = "UPGRADE"

// The sessions the seed writes as, on the shared agent bearer (dispatchTestAgentToken), which acts
// as the session its body names: the one that comments on an issue, the one that opens the ask,
// and the one that follows that ask.
const (
	seedCommenter = "twobuild-seed-commenter"
	seedAsker     = "twobuild-seed-asker"
	seedFollower  = "twobuild-seed-follower"
)

// seededTable is a table the seed's writes must add rows to on every earlier build the suite runs,
// and the write that adds them.
type seededTable struct {
	table, write string
}

// seededTables is every table seedThroughTheEarlierBuild fails without a row added to: each table
// that holds what one of its writes makes, beside that write, and that those writes fill on each
// earlier build the suite runs as the earlier side. Each such build also fills tables of its own
// bookkeeping, such as the search index, the related-item checks and, from the store on,
// graph_nodes and graph_tuples, which the seed logs and does not require, since a later release
// may keep that bookkeeping another way.
var seededTables = []seededTable{
	{"projects", "POST /api/v1/projects"},
	{"people", "the test's person, whom the earlier build records at its first request (header identity)"},
	{"issues", "POST /api/v1/issues, twice"},
	{"artifacts", "each issue's spec, and the project's own document (POST /api/v1/projects/{key}/artifacts)"},
	{"artifact_versions", "the first version of each of those documents"},
	{"document_blocks", "the blocks of each of those documents"},
	{"block_refs", "the blocks of one issue's spec that cite the other issue and its spec"},
	{"refs", "the references of one issue's spec to the other issue and its spec"},
	{"comments", "POST /api/v1/issues/{key}/comments as a person and as a session, and POST /api/v1/artifacts/{id}/comments"},
	{"asks", "POST /api/v1/issues/{key}/asks"},
	{"ask_followers", "the session that opens the ask, and PUT /api/v1/asks/{id}/followers/{session_id}"},
	{"events", "every write, the change of an issue's status (PATCH /api/v1/issues/{key}) among them"},
}

// seedThroughTheEarlierBuild writes the lane's rows through p, a process of the earlier build
// serving alone on the database url names: a project, two issues whose specs are documents of
// several blocks, one block of which cites the other issue and one its spec, a comment on an issue
// by a person and one by a session, an ask a session opens and a second session follows, a
// document of the project's own with a person's comment on it, and a change of an issue's status.
// Each route is one the first-rollout build, the previous release and this tree all serve, as does
// legion-envoy-v30.11.0, the oldest build build-dispatch-build.sh builds. No write mentions a
// session or replies to one, so the rows leave no delivery owed. The earlier build publishes every
// event the writes append before this returns, on the NATS server of the lane's boots (laneBoots),
// so no process of a row publishes one onto that row's stream. The seed reads the row count of
// every logical table of the public schema before and after, logs how many rows each table gained, and
// fails when a table of seededTables gained none.
func seedThroughTheEarlierBuild(t *testing.T, p *dispatchProcess, url string) {
	t.Helper()
	ctx := context.Background()
	config, err := store.ConnConfig(url)
	if err != nil {
		t.Fatalf("read the lane database's URL: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the lane database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	before := tableRowCounts(t, conn)

	p.createProject(t, seedProject, "The rows the upgrade runs over")
	cited, _ := p.createIssueIn(t, seedProject, "The issue the other issue's spec cites",
		"# Cited\n\nThe document a block of the other issue cites.\n\n## Scope\n\nA second block of this document.\n")
	issue, _ := p.createIssueIn(t, seedProject, "The issue whose spec cites the other",
		"# Spec\n\nThe first block of this document.\n\n## A nested heading\n\nA block that cites "+cited+
			", so the document holds a reference to that issue.\n\nA block that cites dispatch://"+cited+
			"/spec, the other issue's document.\n\n- a list item\n- another item\n")
	p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		jsonBody(t, map[string]string{"body": "A comment a person wrote, which cites " + cited + "."}), http.StatusCreated)
	seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A comment a session wrote.", "actor": seedSession(seedCommenter),
	}, http.StatusCreated)
	// The session that opens the ask follows it, and a second session follows it through the
	// follower route, as its own act.
	ask := seededID(t, "the session's ask", seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Do the rows the earlier build wrote survive the upgrade?",
		"options":  []map[string]string{{"label": "They do"}, {"label": "They do not"}},
		"actor":    seedSession(seedAsker),
	}, http.StatusCreated))
	seedAgentCall(t, p, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+seedFollower, map[string]any{
		"actor": seedSession(seedFollower),
	}, http.StatusNoContent)
	notes := seedProjectDocument(t, p, "upgrade-notes.md", "# Notes\n\nA document of the project's own, which no issue holds.\n")
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+notes+"/comments",
		jsonBody(t, map[string]string{"body": "A comment a person wrote on the project's own document."}), http.StatusCreated)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"todo"}`, http.StatusOK)

	// The predicate is waitForEveryEventPublished's, the outbox's own: a pending subscription
	// command is never published. The reading is the count still unpublished, or the count's
	// error, then the earlier build's output.
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the earlier build to publish every event the seed's writes appended", func() (withOutput[string], bool) {
		var unpublished int
		if err := conn.QueryRow(reading, `
			select count(*) from events
			where published_at is null and (payload ->> 'pending') is distinct from 'true'
		`).Scan(&unpublished); err != nil {
			return readWith("count the lane database's unpublished events: "+err.Error(), p.Output), false
		}
		return readWith(strconv.Itoa(unpublished)+" unpublished", p.Output), unpublished == 0
	})

	after := tableRowCounts(t, conn)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if added := after[table] - before[table]; added > 0 {
			t.Logf("seeded rows: %s %d", table, added)
		}
	}
	if empty := seededTablesWithoutGrowth(before, after); len(empty) > 0 {
		t.Fatalf("the earlier build's writes added no row to %s, each a table seededTables names as one the seed fills", strings.Join(empty, ", "))
	}
}

func seededTablesWithoutGrowth(before, after map[string]int64) []string {
	var empty []string
	for _, seeded := range seededTables {
		if after[seeded.table] <= before[seeded.table] {
			empty = append(empty, seeded.table+" ("+seeded.write+")")
		}
	}
	return empty
}

// tableRowCounts counts logical public tables, including rows reached through partitioned parents.
// Display-tree retention can detach and drop its physical tables between the list and the count.
// Exclude those names even after detach, when PostgreSQL no longer marks them as partitions.
func tableRowCounts(t *testing.T, conn *pgx.Conn) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	rows, err := conn.Query(ctx, `
		select c.relname
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition
		  and c.relname <> 'text_trees_legacy' and c.relname !~ '^text_trees_v[0-9]+$'
	`)
	if err != nil {
		t.Fatalf("list the lane database's tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the lane database's tables: %v", err)
	}
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}

// seedSession is the actor a write on the shared agent bearer names to act as the session id.
func seedSession(id string) map[string]string {
	return map[string]string{"kind": "session", "id": id}
}

// seedAgentCall sends body to p on the shared agent bearer and fails unless p answers status.
func seedAgentCall(t *testing.T, p *dispatchProcess, method, path string, body any, status int) []byte {
	t.Helper()
	answer := p.send(t, method, path, jsonBody(t, body), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if answer.status != status {
		t.Fatalf("%s %s: %s, want %d", method, path, answer, status)
	}
	return answer.body
}

// seedProjectDocument uploads markdown as the document name of seedProject, which no issue holds,
// as the test's person, and answers its id.
func seedProjectDocument(t *testing.T, p *dispatchProcess, name, markdown string) string {
	t.Helper()
	answer := p.call(t, http.MethodPost, "/api/v1/projects/"+seedProject+"/artifacts",
		jsonBody(t, map[string]string{"name": name, "content": markdown}), http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("read the upload of %s back: %v: %s", name, err, answer)
	}
	return uploaded.Artifact.ID
}

// seededID is the id member of what a create answered.
func seededID(t *testing.T, what string, answer []byte) string {
	t.Helper()
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &created); err != nil || created.ID == "" {
		t.Fatalf("read %s back: %v: %s", what, err, answer)
	}
	return created.ID
}
