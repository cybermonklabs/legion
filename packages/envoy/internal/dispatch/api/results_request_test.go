package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// INFRA-979 plan row 75: what asked for a check attempt (request_id) and an attempt that could not
// run (verdict could_not_run). The tests read the answers, the stored row and the event as JSON,
// and use only what main declares too, so the same file builds against the release before this
// one, where the first two fail: that run is their control. The third holds its own control.

// stepRequest is the request of a Legion step run: the record id the daemon writes the run under.
const stepRequest = "step/0ff864dd-db8d-5414-a33b-b9edaf2d05bd"

// notRunNotCounted is the not_counted a could_not_run result reads with, written out rather than
// taken from couldNotRunNotCounted so the file builds against the release before it.
const notRunNotCounted = "it records an attempt that could not run, which proves the check neither way"

// rawCheck is one check of GET /api/v1/issues/{key}/results as JSON: its block id, whether a pass
// of it stands, and each result as the read answered it.
type rawCheck struct {
	BlockID    string `json:"block_id"`
	PassStands struct {
		Answer string `json:"answer"`
		Reason string `json:"reason"`
	} `json:"pass_stands"`
	Results []map[string]any `json:"results"`
}

// rawChecks is the issue's checks as GET /api/v1/issues/{key}/results answers them.
func rawChecks(t *testing.T, handler http.Handler, issue string) map[string]rawCheck {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Checks []rawCheck `json:"checks"`
	}](t, response)
	checks := map[string]rawCheck{}
	for _, check := range read.Checks {
		checks[check.BlockID] = check
	}
	return checks
}

// rawResultOf is the result id of check as the read answered it.
func rawResultOf(t *testing.T, check rawCheck, id string) map[string]any {
	t.Helper()
	for _, result := range check.Results {
		if result["id"] == id {
			return result
		}
	}
	t.Fatalf("check %s holds no result %s: %v", check.BlockID, id, check.Results)
	return nil
}

// recordedRaw is a record's 201 answer as JSON: its result.
func recordedRaw(t *testing.T, response *httptest.ResponseRecorder, what string) map[string]any {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	answer := decodeBody[struct {
		Result map[string]any `json:"result"`
	}](t, response)
	return answer.Result
}

// resultEventPayload is the payload of the one result.recorded on key whose result_id is id.
func resultEventPayload(t *testing.T, handler http.Handler, key, id string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, event := range issueEventsOfType(t, handler, key, "result.recorded") {
		var payload map[string]any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode a result.recorded payload of %s: %v", key, err)
		}
		if payload["result_id"] == id {
			found = append(found, payload)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s holds %d result.recorded of result %s, want 1", key, len(found), id)
	}
	return found[0]
}

// storedRequestID is check_results.request_id of the result id.
func storedRequestID(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var request string
	if err := database.Pool.QueryRow(context.Background(),
		`select request_id from check_results where id = $1::uuid`, id).Scan(&request); err != nil {
		t.Fatalf("read the stored request_id of result %s: %v", id, err)
	}
	return request
}

// A tester's result names the step run that asked for it in request_id, at /api/v1 and at /api/v2:
// the record's answer, the stored row, the results read and result.recorded each carry it. A
// person's result, recorded with a body an earlier client sends, names none: the answer, the read
// and the event leave the key out, as they did before the field, and the row holds "". A request
// in any other form is 400 RESULT_INPUT and records nothing.
func TestAResultCarriesTheRequestThatAskedForItToTheRowTheReadAndTheEvent(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "REQ", "acme/widgets", "Requested runs")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)

	asked := recordedRaw(t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{
		"role": "tester", "request_id": stepRequest,
	})), "a tester's result that names its step run")
	id, _ := asked["id"].(string)
	if asked["request_id"] != stepRequest {
		t.Fatalf("the record answered request_id %v, want %s: %v", asked["request_id"], stepRequest, asked)
	}
	if stored := storedRequestID(t, database, id); stored != stepRequest {
		t.Fatalf("the row holds request_id %q, want %s", stored, stepRequest)
	}
	if read := rawResultOf(t, rawChecks(t, handler, issue.Key)["k1"], id); read["request_id"] != stepRequest {
		t.Fatalf("the results read answered request_id %v, want %s", read["request_id"], stepRequest)
	}
	if payload := resultEventPayload(t, handler, issue.Key, id); payload["request_id"] != stepRequest {
		t.Fatalf("result.recorded carries request_id %v, want %s: %v", payload["request_id"], stepRequest, payload)
	}

	// The v2 record takes the same field.
	delivery := "delivery/outbox:42"
	v2Body := resultBody("k3", "fail", headCommit, map[string]any{"role": "", "request_id": delivery, "failed": 1})
	delete(v2Body, "role")
	v2 := recordedRaw(t, dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", v2Body, "alice"),
		"a v2 result that names a delivery")
	if v2["request_id"] != delivery || resultEventPayload(t, handler, issue.Key, v2["id"].(string))["request_id"] != delivery {
		t.Fatalf("the v2 record answered %v, want request_id %s on the answer and the event", v2, delivery)
	}

	// An earlier client's body names no request: nothing carries the key, and the row holds "".
	old := map[string]any{"check": "k1", "verdict": "fail", "commit": headCommit, "failed": 1, "observed": "One widget test failed."}
	plain := recordedRaw(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", old, "alice"),
		"a person's result from an earlier client")
	plainID, _ := plain["id"].(string)
	if _, named := plain["request_id"]; named {
		t.Fatalf("a result that names no request answered request_id: %v", plain)
	}
	if stored := storedRequestID(t, database, plainID); stored != "" {
		t.Fatalf("the row of a result that names no request holds %q, want \"\"", stored)
	}
	if _, named := rawResultOf(t, rawChecks(t, handler, issue.Key)["k1"], plainID)["request_id"]; named {
		t.Fatal("the results read answered request_id on a result that names none")
	}
	if _, named := resultEventPayload(t, handler, issue.Key, plainID)["request_id"]; named {
		t.Fatal("result.recorded of a result that names no request carries request_id")
	}

	before := resultEventsOn(t, database, issue.Key)
	for _, bad := range []string{"step/a b", "run/x", "step/", "Step/x", "step/a/b", "step/" + strings.Repeat("a", 129), " step/x"} {
		refused := recordResult(t, handler, issue.Key, resultBody("k1", "fail", headCommit, map[string]any{"request_id": bad, "failed": 1}))
		if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "RESULT_INPUT" || !strings.Contains(text, "request_id") {
			t.Errorf("request_id %q: status=%d body=%s, want 400 RESULT_INPUT naming request_id", bad, refused.Code, refused.Body.String())
		}
	}
	if after := resultEventsOn(t, database, issue.Key); after != before {
		t.Fatalf("the refused requests appended %d result.recorded, want none", after-before)
	}
}

// could_not_run records an attempt that did not finish, with observed saying why: the row, the
// answer, the read and result.recorded each carry the verdict, and the read and the answer give it
// not_counted. It counts for nothing: a tester's pass at the same head still stands beside it, where
// a fail there makes the check pass_and_fail (the control, on a second issue), and alone on a check
// it leaves that check with no result, not failed. A could_not_run whose observed is missing, empty
// or whitespace is 400 RESULT_INPUT and records nothing.
func TestACouldNotRunResultIsRecordedWithItsReasonAndCountsForNothing(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "CNR", "acme/widgets", "Could not run")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)

	recordedRaw(t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{"role": "tester"})), "the tester's pass")
	why := "The staging cluster did not answer, so the check could not run."
	notRun := recordedRaw(t, recordResult(t, handler, issue.Key, resultBody("k1", "could_not_run", headCommit, map[string]any{
		"role": "reviewer", "observed": why, "request_id": stepRequest,
	})), "the reviewer's could_not_run")
	id, _ := notRun["id"].(string)
	if notRun["verdict"] != "could_not_run" || notRun["observed"] != why || notRun["not_counted"] != notRunNotCounted {
		t.Fatalf("the record answered %v, want verdict could_not_run, its observed and not_counted %q", notRun, notRunNotCounted)
	}
	// The row keeps a could_not_run as a fail whose outcome says could_not_run, so a release that
	// reads no outcome reads a fail (TestAReleaseThatReadsNoOutcomeReadsACouldNotRunAsAFail).
	var verdict, outcome string
	if err := database.Pool.QueryRow(context.Background(), `select verdict, outcome from check_results where id = $1::uuid`, id).Scan(&verdict, &outcome); err != nil ||
		verdict != "fail" || outcome != "could_not_run" {
		t.Fatalf("the row holds verdict %q and outcome %q (%v), want fail and could_not_run", verdict, outcome, err)
	}
	if payload := resultEventPayload(t, handler, issue.Key, id); payload["verdict"] != "could_not_run" {
		t.Fatalf("result.recorded carries verdict %v, want could_not_run: %v", payload["verdict"], payload)
	}
	checks := rawChecks(t, handler, issue.Key)
	if read := rawResultOf(t, checks["k1"], id); read["verdict"] != "could_not_run" || read["not_counted"] != notRunNotCounted {
		t.Fatalf("the read answered %v, want verdict could_not_run with not_counted", read)
	}
	if stands := checks["k1"].PassStands; stands.Answer != "yes" {
		t.Fatalf("k1, a pass and a could_not_run at the head, reads pass_stands %+v, want yes", stands)
	}

	// Alone on a check, a could_not_run leaves it with no result, not a fail.
	recordedRaw(t, recordResult(t, handler, issue.Key, resultBody("k3", "could_not_run", headCommit, map[string]any{
		"role": "tester", "observed": why,
	})), "a could_not_run alone on k3")
	if stands := rawChecks(t, handler, issue.Key)["k3"].PassStands; stands.Answer != "no" || stands.Reason == "fail" {
		t.Fatalf("k3 with a could_not_run alone reads pass_stands %+v, want no for no result, never fail", stands)
	}

	// The control: a fail where the could_not_run stood ends the pass.
	control := issueInRepository(t, handler, "CNF", "acme/widgets", "A fail beside a pass")
	uploadDocument(t, handler, "/api/v1/issues/"+control.Key, "verification.md", siblingChecks)
	writeHead(t, database, "acme/widgets", 8, headCommit, "open", control.Key)
	recordedRaw(t, recordResult(t, handler, control.Key, resultBody("k1", "pass", headCommit, map[string]any{"role": "tester"})), "the control's pass")
	recordedRaw(t, recordResult(t, handler, control.Key, resultBody("k1", "fail", headCommit, map[string]any{"role": "reviewer", "failed": 1})), "the control's fail")
	if stands := rawChecks(t, handler, control.Key)["k1"].PassStands; stands.Answer == "yes" {
		t.Fatalf("the control, a pass and a fail at the head, reads pass_stands %+v, want no pass standing", stands)
	}

	before := resultEventsOn(t, database, issue.Key)
	for name, observed := range map[string]any{"missing": nil, "empty": "", "whitespace": " \t\n"} {
		body := resultBody("k1", "could_not_run", headCommit, map[string]any{"role": "tester", "observed": observed})
		if observed == nil {
			delete(body, "observed")
		}
		refused := recordResult(t, handler, issue.Key, body)
		if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "RESULT_INPUT" || !strings.Contains(text, "observed") {
			t.Errorf("a could_not_run with %s observed: status=%d body=%s, want 400 RESULT_INPUT naming observed", name, refused.Code, refused.Body.String())
		}
	}
	if after := resultEventsOn(t, database, issue.Key); after != before {
		t.Fatalf("the refused could_not_run results appended %d result.recorded, want none", after-before)
	}
}

// A pod of the release before this one serves beside it during a rolling deploy, and after a
// rollback, and reads check_results with its own scanner (previousScanCheckResult, main's
// scanCheckResult at 5bf0225938b, renamed only): the columns it knows, no outcome, and no
// not_counted. Its reading of a live production or graph check counts every verdict but fail as a
// pass (liveResultStands, unchanged here from main), so a row whose verdict column said
// could_not_run would read there as a pass. A could_not_run recorded through this release is kept
// as a fail whose outcome says could_not_run (verdictColumns): that scanner, given the stored row,
// reads a result that makes no pass stand on a before-merge head (subjectState), a live check or a
// branch check, each function as main has it. The control is Review11983's reproduction on #11983:
// the same scanner given a row whose verdict column says could_not_run, as the first version of
// this change stored it, reads a pass on the live check.
func TestAReleaseThatReadsNoOutcomeReadsACouldNotRunAsAFail(t *testing.T) {
	t.Parallel()
	handler, database := resultsGitHub(t, map[string]bool{"acme/widgets": true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "OLD", "acme/widgets", "Read by the release before")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	notRun := recordedRaw(t, recordResult(t, handler, issue.Key, resultBody("k1", "could_not_run", headCommit, map[string]any{
		"role": "tester", "observed": "The production cluster did not answer.",
	})), "a tester's could_not_run")

	// The stored row, read by the release before's own column list and scanner.
	old, err := previousScanCheckResult(database.Pool.QueryRow(context.Background(),
		`select `+previousCheckResultColumns+` from check_results where id = $1::uuid`, notRun["id"]))
	if err != nil {
		t.Fatalf("read the row as the release before reads it: %v", err)
	}
	stands := func(result displaymodel.CheckResult) (before, live, branch displaymodel.CheckPassStands) {
		moved := false
		result.CheckWordsMoved = &moved
		result.CommitStands = &model.ResultCommitStands{Answer: model.CommitAtBasis}
		head := displaymodel.CheckBlock{BlockID: "k1", When: docs.CheckWhenBeforeMerge, Results: []displaymodel.CheckResult{result}}
		before = displaymodel.CheckPassStands{Answer: subjectState(head, model.CheckBasis{Commit: result.CommitSHA}, nil, nil).Answer}
		check := displaymodel.CheckBlock{BlockID: "k1", When: checkWhenAfterMerge, Results: []displaymodel.CheckResult{result}}
		deploy := &displaymodel.CheckDeploy{Program: "widgets", Commit: result.CommitSHA, DeployedAt: result.CreatedAt.Add(-time.Minute)}
		live = liveResultStands(check, comparison{live: true, deploy: deploy, deployHolds: model.ResultCommitStands{Answer: model.CommitAtBasis}})
		return before, live, newestResultStands(check, comparison{})
	}
	before, live, branch := stands(old)
	t.Logf("the release before reads the stored could_not_run as verdict %q, not_counted %q: before-merge %s, live %s (%s), branch %s (%s)",
		old.Verdict, old.NotCounted, before.Answer, live.Answer, live.Reason, branch.Answer, branch.Reason)
	if before.Answer == model.PassStandsYes || live.Answer == model.PassStandsYes || branch.Answer == model.PassStandsYes {
		t.Fatal("the release before reads a pass from a could_not_run recorded through this release")
	}
	control := old
	control.Verdict = "could_not_run"
	if _, live, _ := stands(control); live.Answer != model.PassStandsYes {
		t.Fatalf("control: a row whose verdict column says could_not_run reads %s on a live check, want yes, the hazard this storage avoids", live.Answer)
	}
}

// previousCheckResultColumns is checkResultColumns as main has it at 5bf0225938b, the release
// before this one: no request_id and no outcome.
const previousCheckResultColumns = `id::text, issue_key, check_issue_key, check_artifact_id::text, check_block_id,
	check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, created_at, event_seq, commit_repo`

// previousScanCheckResult is scanCheckResult as main has it at 5bf0225938b, renamed only, the
// scanner Review11983's reproduction on #11983 copied: it sets no not_counted.
func previousScanCheckResult(row pgx.Row) (displaymodel.CheckResult, error) {
	var result displaymodel.CheckResult
	var actorJSON []byte
	if err := row.Scan(
		&result.ID, &result.IssueKey, &result.CheckIssueKey, &result.CheckArtifactID, &result.CheckBlockID,
		&result.CheckVersion, &result.CheckSHA256, &result.Role, &result.Surface, &result.Run,
		&result.Observed, &result.CommitSHA, &result.NegativeControl, &result.Failed, &result.Skipped,
		&result.Excluded, &result.Verdict, &result.Screenshots, &result.Session, &actorJSON,
		&result.CreatedAt, &result.EventSeq, &result.CommitRepo,
	); err != nil {
		return displaymodel.CheckResult{}, err
	}
	if err := json.Unmarshal(actorJSON, &result.Actor); err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("decode a result's actor: %w", err)
	}
	return result, nil
}
