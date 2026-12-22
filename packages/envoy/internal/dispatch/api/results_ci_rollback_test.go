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
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: listener, writeCIAbsenceResults: true})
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
	if check := checkOf(t, readResults(t, handler, issue.Key), "fallback"); check.CI == nil || check.CI.State != "fail" {
		t.Fatalf("the real CI read did not supersede the fallback: %+v", check.CI)
	}
	pool := database.Pool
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
		  and result->>'commit_repo'=$4 and result->>'commit_sha'=$5 and retraction->>'reason'='Retained audit'),
		exists(select 1 from check_results where id=$2::uuid),
		(exists(select 1 from check_results where id=$1::uuid) or
		 exists(select 1 from check_result_retractions where result_id=$1::uuid)),
		exists(select 1 from check_states_owed where issue_key=$3)`, fallback, ordinary, issue.Key, repo, headCommit).
		Scan(&archived, &ordinaryLive, &fallbackLive, &owed); err != nil || !archived || !ordinaryLive || fallbackLive || !owed {
		t.Fatalf("quarantine: archived=%t ordinary live=%t fallback live=%t owed=%t err=%v", archived, ordinaryLive, fallbackLive, owed, err)
	}
	listener.set(settledBridgeFixture(""), true, nil)
	if response := recordResult(t, handler, issue.Key, resultBody("fallback", "pass", headCommit, nil)); response.Code == http.StatusCreated {
		t.Fatal("the quarantine no longer blocks new fallback rows before rollback")
	}
	wantRecorded("ordinary")
}
