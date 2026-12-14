//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTwoBuildsReadAndRetractArchivedResults(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "ARC")
	previous.createProject(t, project, "Archived result compatibility")
	issue, _ := previous.createIssueIn(t, project, "A result shared by both builds", "A specification.")
	uploaded := current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, map[string]any{
		"name":    "verification.md",
		"content": "# Verification\n\n:::check{#kept surface=\"cli\" run=\"Run the archived-result case.\" negative_control=\"Remove its stored evidence.\"}\nThe original evidence remains readable.\n:::\n",
	}), http.StatusCreated)
	var artifact struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded, &artifact); err != nil || artifact.Artifact.ID == "" {
		t.Fatalf("decode the uploaded verification.md %s: %v", uploaded, err)
	}
	artifactID := artifact.Artifact.ID
	ctx := context.Background()
	ids := make([]string, 2)
	for i := range ids {
		if err := builds.database.Pool.QueryRow(ctx, `
			insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
				failed, skipped, excluded, verdict, screenshots, session, actor, check_subject, check_program)
			values (gen_random_uuid(), $1, $1, $2::uuid, 'kept', 1, $3, 'implementer', 'cli',
				'archive compatibility --literal-evidence', 'Literal evidence: one failed, two skipped, three excluded.',
				$4, 'Removing the evidence fails the read.', 1, 2, 3, 'fail',
				array['https://example.com/archive-proof.png'], 'recording-session',
				'{"kind":"session","id":"recording-session"}', '', '')
			returning id::text`, issue, artifactID, strings.Repeat("a", 64), strings.Repeat("b", 40)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	var cut time.Time
	if err := builds.database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/issues/" + issue + "/results"
	cutPath := path + "?as_of=" + url.QueryEscape(cut.UTC().Format(time.RFC3339Nano))
	type answers struct {
		present, past []map[string]any
	}
	read := func(process *dispatchProcess) answers {
		t.Helper()
		return answers{archivedResultsFromHTTP(t, process, path, ids), archivedResultsFromHTTP(t, process, cutPath, ids)}
	}
	beforePrevious, beforeCurrent := read(previous), read(current)
	tx, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	var moved int
	if err := tx.QueryRow(ctx, `select archive_check_results($1::uuid[])`, ids).Scan(&moved); err != nil || moved != len(ids) {
		t.Fatalf("archive results: moved=%d error=%v", moved, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := read(previous); !reflect.DeepEqual(got, beforePrevious) {
		t.Fatalf("the earlier build changed its present/past result evidence after archival: before=%v after=%v", beforePrevious, got)
	}
	if got := read(current); !reflect.DeepEqual(got, beforeCurrent) {
		t.Fatalf("the current build changed its present/past result evidence after archival: before=%v after=%v", beforeCurrent, got)
	}
	coldResultRows(t, builds.database, ids[0], 1)
	previous.call(t, http.MethodPost, "/api/v1/results/"+ids[0]+"/retract",
		jsonBody(t, map[string]any{"reason": "The earlier build retracts a cold result."}), http.StatusCreated)
	coldResultRows(t, builds.database, ids[0], 0)
	for index, process := range []*dispatchProcess{previous, current} {
		got := archivedResultsFromHTTP(t, process, path, ids)
		if retracted, ok := got[0]["retracted"].(map[string]any); !ok || retracted["reason"] != "The earlier build retracts a cold result." {
			t.Fatalf("build did not read the earlier build's retraction: %v", got[0])
		}
		want := []answers{beforePrevious, beforeCurrent}[index].past
		if got := archivedResultsFromHTTP(t, process, cutPath, ids); !reflect.DeepEqual(got, want) {
			t.Fatalf("a later retraction changed the past-cut evidence: before=%v after=%v", want, got)
		}
	}
	// Restore needs the database still: a running build settles the uploaded document meanwhile.
	stop(t, previous)
	stop(t, current)
	restored := storetest.Restore(t, builds.database)
	oldRestored := builds.build.executable().start(t, databaseURLOf(t, restored), builds.options(nil))
	waitTwoBuildHealthy(t, oldRestored)
	coldResultRows(t, restored, ids[1], 1)
	if got := archivedResultsFromHTTP(t, oldRestored, cutPath, ids); !reflect.DeepEqual(got, beforePrevious.past) {
		t.Fatalf("the restored earlier build changed past-cut evidence: before=%v after=%v", beforePrevious.past, got)
	}
	oldRestored.call(t, http.MethodPost, "/api/v1/results/"+ids[1]+"/retract",
		jsonBody(t, map[string]any{"reason": "The earlier build retracts after restoration."}), http.StatusCreated)
	coldResultRows(t, restored, ids[1], 0)
	got := archivedResultsFromHTTP(t, oldRestored, path, ids)
	if retracted, ok := got[1]["retracted"].(map[string]any); !ok || retracted["reason"] != "The earlier build retracts after restoration." {
		t.Fatalf("the restored earlier build did not read its new retraction: %v", got[1])
	}
}

func archivedResultsFromHTTP(t *testing.T, process *dispatchProcess, path string, ids []string) []map[string]any {
	t.Helper()
	body := process.call(t, http.MethodGet, path, "", http.StatusOK)
	var answer struct {
		Checks []struct {
			Results []map[string]any `json:"results"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	results := make([]map[string]any, len(ids))
	for i, id := range ids {
		for _, check := range answer.Checks {
			for _, result := range check.Results {
				if result["id"] == id {
					results[i] = result
				}
			}
		}
		if results[i] == nil {
			t.Fatalf("%s omitted result %s: %s", path, id, body)
		}
	}
	return results
}

func coldResultRows(t *testing.T, database *store.Store, id string, want int) {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from only check_results_cold where id = $1`, id).Scan(&rows); err != nil || rows != want {
		t.Fatalf("cold result %s: rows=%d error=%v, want %d", id, rows, err, want)
	}
}
