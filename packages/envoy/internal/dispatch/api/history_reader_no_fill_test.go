package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const noFillTask = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"

func noFillVersionPaths(document string, version int) []string {
	return []string{
		fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true&task-identities=true", document, version),
		fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks&task-identities=true", document, version),
	}
}

func noFillHistorySQL(statements []string) bool {
	return slices.ContainsFunc(statements, func(statement string) bool {
		return strings.Contains(statement, "number between") && strings.Contains(statement, "artifact_version_text(")
	})
}

func noFillCheckIdentity(t *testing.T, handler http.Handler, trace *roundTrips, document, refKey string, version, start int, wantTextRead bool) {
	t.Helper()
	for _, path := range noFillVersionPaths(document, version) {
		reply := countedGet(t, handler, path)
		statements := trace.take()
		if reply.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", path, reply.Code, reply.Body)
		}
		answer := decodeBody[versionBlocksAnswer](t, reply)
		want := fmt.Sprintf("%s#review@%d", refKey, start)
		if answer.Blocks == nil || len(*answer.Blocks) != 1 || (*answer.Blocks)[0].BlockID != want {
			t.Fatalf("%s: expected one task at %q: %s", path, want, reply.Body)
		}
		if text := noFillHistorySQL(statements); len(statements) == 0 || text != wantTextRead {
			t.Errorf("%s: text history read=%t, expected %t: %v", path, text, wantTextRead, statements)
		}
		if slices.ContainsFunc(statements, func(sql string) bool { return strings.Contains(sql, "task_run_starts_fill_unreadable") }) {
			t.Errorf("%s called the global completion predicate", path)
		}
		t.Logf("%s returned %s, text history read=%t", path, want, wantTextRead)
	}
}

func noFillClearMaps(t *testing.T, database *store.Store, document string) {
	t.Helper()
	seedExec(t, database, "make every historical start missing", `
		update artifact_version_forms f set task_run_starts = null
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1`, document)
}

func noFillCheckMissing(t *testing.T, database *store.Store, document string, wantTotal, wantStamped int) {
	t.Helper()
	var total, missing, stamped int
	if err := database.Pool.QueryRow(testwait.Context(t), `select count(*), count(*) filter (where f.task_run_starts is null),
		count(*) filter (where v.renderer_version is not null and v.document_token is not null and f.schema_version is not null)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, document).
		Scan(&total, &missing, &stamped); err != nil || total != wantTotal || missing != total || stamped != wantStamped {
		t.Fatalf("%s: total=%d missing=%d stamped=%d, want %d all missing and %d stamped: %v", document, total, missing, stamped, wantTotal, wantStamped, err)
	}
}

func TestNoFillBothAPIsUseIndexOrTextWithEveryMapMissing(t *testing.T) {
	t.Parallel()
	trace := &roundTrips{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace})
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", noFillTask)
	editToVersion(t, handler, plan.ID, 2, map[string]any{"op": "replace", "find": "Review the draft.", "with": "Review the edit."})
	noFillClearMaps(t, database, plan.ID)
	noFillCheckMissing(t, database, plan.ID, 2, 2)
	var marks int
	if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from document_indexed_versions where artifact_id = $1`, plan.ID).
		Scan(&marks); err != nil || marks != 2 {
		t.Fatalf("stamped history lacks its complete index: marks=%d: %v", marks, err)
	}
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, false)
	seedExec(t, database, "leave only the current version indexed while keeping every stamp", `
		delete from document_indexed_versions where artifact_id = $1 and version < 2`, plan.ID)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, true)
	seedExec(t, database, "restore the first mark", `
		insert into document_indexed_versions (artifact_id, version) values ($1, 1)`, plan.ID)
	seedExec(t, database, "make the historical stamp ambiguous while retaining every index mark", `
		update artifact_versions set renderer_version = null, document_token = null where artifact_id = $1 and number = 1`, plan.ID)
	noFillCheckMissing(t, database, plan.ID, 2, 1)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, true)
	seedExec(t, database, "leave only the current version indexed", `
		delete from document_indexed_versions where artifact_id = $1 and version < 2`, plan.ID)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, true)
}

func TestNoFillBothAPIsRefuseMalformedMaplessHistory(t *testing.T) {
	t.Parallel()
	trace := &roundTrips{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace})
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "malformed.md", noFillTask)
	seedExec(t, database, "seed a malformed historical body and a readable selected body", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 2, $2), ($1, 3, $3)`, plan.ID, ":::unknown\nThe plan_task history cannot be parsed.\n:::\n", noFillTask)
	noFillClearMaps(t, database, plan.ID)
	noFillCheckMissing(t, database, plan.ID, 3, 1)
	for _, path := range noFillVersionPaths(plan.ID, 3) {
		reply := countedGet(t, handler, path)
		if got := responseCode(t, reply); reply.Code != http.StatusConflict || got != "DOC_SCHEMA" {
			t.Fatalf("%s: expected 409 DOC_SCHEMA: HTTP %d %s", path, reply.Code, reply.Body)
		}
		if !noFillHistorySQL(trace.take()) {
			t.Errorf("%s did not read the malformed predecessor text", path)
		}
		t.Logf("%s preserved HTTP 409 DOC_SCHEMA", path)
	}
}

func TestNoFillBothAPIsPreserveTaskRecreationAcrossMissingEmptyAndStoredMaps(t *testing.T) {
	t.Parallel()
	trace := &roundTrips{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace})
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "recreated.md", noFillTask)
	seedExec(t, database, "seed a task removal and a mapless recreation", `
		with removed as (
			insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, '# No task here') returning id
		)
		insert into artifact_version_forms (version_id, task_run_starts) select id, '{}'::jsonb from removed`, plan.ID)
	seedExec(t, database, "seed the next plan version with no form row", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, $2)`, plan.ID, noFillTask)
	var populated, empty, missing int
	if err := database.Pool.QueryRow(testwait.Context(t), `select
		count(*) filter (where v.number = 1 and f.task_run_starts ->> 'review' = '1'),
		count(*) filter (where v.number = 2 and f.task_run_starts = '{}'::jsonb),
		count(*) filter (where v.number = 3 and f.task_run_starts is null)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, plan.ID).
		Scan(&populated, &empty, &missing); err != nil || populated != 1 || empty != 1 || missing != 1 {
		t.Fatalf("expected one stored, one empty, and one missing value at versions 1, 2 and 3: %d %d %d: %v", populated, empty, missing, err)
	}
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 3, 3, true)
}

func TestVersionAPIsServeAFormerFileWithTaskIdentitiesRequested(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createArtifactIssue(t, handler)
	const body = "The plan before conversion to a document.\n"
	id := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "plan.md", "file", "text/plain", []byte(body))
	seedExec(t, database, "store a second file version before the role changes kind", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select artifact_id, 2, content, mime, size, sha256, authors
		from artifact_versions where artifact_id=$1 and number=1`, id)
	target := "/api/v1/issues/" + issue.Key + "/artifacts"
	converted := dispatchRequest(t, handler, http.MethodPost, target, map[string]string{
		"name": "plan.md", "content": "# Plan\n\n" + noFillTask,
	}, "alice")
	if converted.Code != http.StatusCreated {
		t.Fatalf("convert the file to a document: HTTP %d: %s", converted.Code, converted.Body)
	}
	for _, path := range noFillVersionPaths(id, 2) {
		plain, _, _ := strings.Cut(path, "?")
		ordinary := countedGet(t, handler, plain)
		if ordinary.Code != http.StatusOK || ordinary.Body.String() != body {
			t.Fatalf("%s cannot read the former file: HTTP %d: %s", plain, ordinary.Code, ordinary.Body)
		}
		withTasks := countedGet(t, handler, path)
		if withTasks.Code != http.StatusOK || withTasks.Body.String() != body || withTasks.Header().Get("Content-Type") != "text/plain" {
			t.Errorf("%s should serve the former file: HTTP %d: %s", path, withTasks.Code, withTasks.Body)
		}
	}
}
