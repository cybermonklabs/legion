package api

import (
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestTheCIRollbackArchivesTheEvidenceAndOwesCheckStates(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	listener := &listenerBridgeFixture{}
	listener.set(settledBridgeFixture(""), true, nil)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: listener, stagedCI: true})
	issue := issueInRepository(t, handler, "CIROLL", repo, "Roll back without losing check evidence")
	writeHead(t, database, repo, 70, headCommit, "open", issue.Key)
	const control = `negative_control="Make the fixture fail."`
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("ordinary", control)+ciCheckBlock("fallback", control+` ci_check="runme"`))
	wantRecorded := func(name string) string {
		t.Helper()
		resp := recordResult(t, handler, issue.Key, resultBody(name, "pass", headCommit, nil))
		if resp.Code != http.StatusCreated {
			t.Fatalf("record %s: %d %s", name, resp.Code, resp.Body.String())
		}
		return decodeBody[recordedResult](t, resp).Result.ID
	}
	ordinary, fallback := wantRecorded("ordinary"), wantRecorded("fallback")
	listener.set(settledBridgeFixture("failure"), true, nil)
	pool := database.Pool
	settler := checkStatesSettler{pool: pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: listener, stagedCI: true}
	if _, err := settler.compute(t.Context(), issue.Key); err != nil {
		t.Fatal(err)
	}
	var marker int16
	if err := pool.QueryRow(t.Context(), `select ci_superseded from check_results where id=$1::uuid`, fallback).Scan(&marker); err != nil || marker != int16(ciSupersededFailure) {
		t.Fatalf("settlement before quarantine: marker=%d err=%v; want the CI failure", marker, err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into check_result_retractions (result_id, reason, actor) values ($1::uuid, 'Retained audit', '{"kind":"user","id":"alice"}')`, fallback)
	exec(`delete from check_states_owed where issue_key=$1`, issue.Key)
	script, err := os.ReadFile(testcheckout.In(t, "../../../scripts/rollback-ci-absence-results.sql"))
	if err != nil {
		t.Fatal(err)
	}
	exec(string(script))
	var archived, ordinaryLive, fallbackLive, owed bool
	if err := pool.QueryRow(t.Context(), `select
		exists(select 1 from dispatch_ci_result_archive where id=$1::uuid and result->>'ci_superseded'='2'
		  and result->>'ci_superseding_run_id'='23'
		  and result->>'commit_repo'=$4 and result->>'commit_sha'=$5 and retraction->>'reason'='Retained audit'),
		exists(select 1 from check_results where id=$2::uuid),
		(exists(select 1 from check_results where id=$1::uuid) or
		 exists(select 1 from check_result_retractions where result_id=$1::uuid)),
		exists(select 1 from check_states_owed where issue_key=$3)`, fallback, ordinary, issue.Key, repo, headCommit).
		Scan(&archived, &ordinaryLive, &fallbackLive, &owed); err != nil || !archived || !ordinaryLive || fallbackLive || !owed {
		t.Fatalf("quarantine: archived=%t ordinary live=%t fallback live=%t owed=%t err=%v", archived, ordinaryLive, fallbackLive, owed, err)
	}
	listener.set(settledBridgeFixture(""), true, nil)
	response := recordResult(t, handler, issue.Key, resultBody("fallback", "pass", headCommit, nil))
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "CHECK_CI_UNDECIDED" {
		t.Fatalf("write during rollback quarantine: %d %s, want 503 CHECK_CI_UNDECIDED", response.Code, response.Body.String())
	}
	var anyFallback bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from check_results where issue_key = $1 and ci_absent)`, issue.Key).Scan(&anyFallback); err != nil || anyFallback {
		t.Fatalf("blocked write left a fallback row: exists=%t err=%v", anyFallback, err)
	}
	wantRecorded("ordinary")
}
