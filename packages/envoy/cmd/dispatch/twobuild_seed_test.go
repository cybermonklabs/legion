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

const seedProject = "UPGRADE"

const (
	seedCommenter = "twobuild-seed-commenter"
	seedAsker     = "twobuild-seed-asker"
	seedFollower  = "twobuild-seed-follower"
	seedAnswerer  = "twobuild-seed-answerer"
)

type seededTable struct {
	table, write string
}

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
	{"broadcasts", "POST /api/v1/broadcasts"},
	{"comment_deliveries", "POST /api/v1/agents/{session_id}/comments"},
	{"asks", "POST /api/v1/issues/{key}/asks"},
	{"ask_followers", "the session that opens the ask, and PUT /api/v1/asks/{id}/followers/{session_id}"},
	{"events", "every write, the change of an issue's status (PATCH /api/v1/issues/{key}) among them"},
}

func seedThroughTheEarlierBuild(t *testing.T, p *dispatchProcess, url string) (issue, document string) {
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
	issue, document = p.createIssueIn(t, seedProject, "The issue whose spec cites the other",
		"# Spec\n\nThe first block of this document.\n\n## A nested heading\n\nA block that cites "+cited+
			", so the document holds a reference to that issue.\n\nA block that cites dispatch://"+cited+
			"/spec, the other issue's document.\n\n- a list item\n- another item\n")
	p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		jsonBody(t, map[string]string{"body": "A comment a person wrote, which cites " + cited + "."}), http.StatusCreated)
	seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A comment a session wrote.", "actor": seedSession(seedCommenter),
	}, http.StatusCreated)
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
	post := seededID(t, "the person's post to an agent", p.call(t, http.MethodPost, "/api/v1/agents/"+seedAnswerer+"/comments",
		jsonBody(t, map[string]string{"body": "A post to an agent.", "delivery": "btw"}), http.StatusCreated))
	seedAgentCall(t, p, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies", map[string]any{
		"attempt": 1, "body": "The agent's answer.", "actor": seedSession(seedAnswerer),
	}, http.StatusCreated)
	p.call(t, http.MethodPost, "/api/v1/broadcasts",
		jsonBody(t, map[string]any{"body": "A broadcast to an agent.", "delivery": "steer", "session_ids": []string{seedAnswerer}}), http.StatusCreated)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"todo"}`, http.StatusOK)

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
	return issue, document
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

func seedSession(id string) map[string]string {
	return map[string]string{"kind": "session", "id": id}
}

func seedAgentCall(t *testing.T, p *dispatchProcess, method, path string, body any, status int) []byte {
	t.Helper()
	answer := p.send(t, method, path, jsonBody(t, body), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if answer.status != status {
		t.Fatalf("%s %s: %s, want %d", method, path, answer, status)
	}
	return answer.body
}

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
