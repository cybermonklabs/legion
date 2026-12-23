//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("work-record", testEngineWorkRecord) }

func testEngineWorkRecord(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_LOSE_ANSWER_KINDS=work_decision",
		"DISPATCH_TEST_HOLD_PUBLISH_TYPES=work.session_requested")
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base)
	architect, worker := r.token("architect", "LEGION"), r.token("worker", "LEGION")
	daemon, runtime := r.token("daemon", "LEGION"), r.token("runtime", "LEGION")
	architectID, workerID := r.caller(architect).Session, r.caller(worker).Session
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	// The daemon's admission is outside this case; the architect still takes custody itself.
	if _, err := db.Exec(t.Context(), `update issues set mode='a2', status='in_progress' where key=$1`, key); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key
	send := func(method, route string, body any, who func(*http.Request), want int) []byte {
		t.Helper()
		code, got := dispatchAnswerWith(t, d.base, method, route, body, who)
		if code != want {
			t.Fatalf("%s %s returned HTTP %d: %s; want %d", method, route, code, got, want)
		}
		return got
	}
	send(http.MethodGet, path+"/work-record", nil, architect, http.StatusForbidden)
	send(http.MethodPut, path+"/claim", map[string]any{
		"actor": map[string]string{"kind": "session", "id": architectID, "title": "Architect"},
	}, architect, http.StatusOK)
	send(http.MethodGet, path+"/work-record", nil, architect, http.StatusOK)
	var revision int64
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	decode := func(wire []byte, into any) {
		t.Helper()
		if err := json.Unmarshal(wire, into); err != nil {
			t.Fatalf("decode %s: %v", wire, err)
		}
	}
	decisionID, actionID, attempt := uuid.NewString(), uuid.NewString(), uuid.NewString()
	const brief = "Task instructions stay out of the daemon's event payload."
	action, err := json.Marshal(engineevent.EngineSessionRequestAction{ActionID: actionID, Kind: "session_request", TaskID: "build", Role: "implementer",
		WorkLabel: "private label", AgentKey: new("engine-implementer"), Brief: brief,
		Checkout: engineevent.EngineCheckout{Repo: "sjawhar/legion-smoke", Ref: "main", CopyKey: new("copy-shared"), PodKey: new("pod-shared")}, Inputs: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	decision := engineevent.EngineWorkDecisionRequest{RequestID: decisionID, RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: new(int64(1)),
		ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{}, Actions: []json.RawMessage{action}}
	decisions := path + "/work-record/decisions"
	wire, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	lost, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+decisions, bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	lost.Header.Set("Content-Type", "application/json")
	architect(lost)
	if response, err := scratchDispatchClient.Do(lost); err == nil {
		response.Body.Close()
		t.Fatalf("lost-answer control returned HTTP %d instead of cutting the connection", response.StatusCode)
	} else if !errors.Is(err, io.EOF) {
		t.Fatalf("lost-answer control returned %v, want EOF after commit", err)
	}
	first := send(http.MethodPost, decisions, decision, architect, http.StatusOK)
	retry := send(http.MethodPost, decisions, decision, architect, http.StatusOK)
	if !bytes.Equal(first, retry) {
		t.Fatalf("replayed decision changed: %s / %s", first, retry)
	}
	wrongHolder := decision
	wrongHolder.RequestID = uuid.NewString()
	send(http.MethodPost, decisions, wrongHolder, worker, http.StatusForbidden)
	var answer engineevent.EngineHTTPAnswer
	decode(first, &answer)
	var recorded engineevent.EngineRequestWorkDecisionResult
	decode(answer.Result, &recorded)
	if len(recorded.Actions) != 1 || recorded.Actions[0].ActionID != actionID || recorded.Actions[0].RequestID == nil || recorded.Actions[0].RuntimeHandle == nil {
		t.Fatalf("decision did not produce exactly its action: %s", first)
	}
	request := recorded.Actions[0]
	send(http.MethodGet, path+"/work-record", nil, daemon, http.StatusForbidden)
	send(http.MethodGet, path+"/work-record", nil, runtime, http.StatusOK)
	var handle engineevent.EngineRuntimeHandle
	decode(send(http.MethodGet, "/api/v2/runtime-handles/"+*request.RuntimeHandle, nil, runtime, http.StatusOK), &handle)
	if handle.Brief == nil || *handle.Brief != brief || handle.Checkout == nil || handle.Checkout.CopyKey == nil || *handle.Checkout.CopyKey != "copy-shared" {
		t.Fatalf("runtime handle lost its private instructions or checkout: %+v", handle)
	}
	fact := engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		SessionAttempt: attempt, RequestIDOfSession: request.RequestID, Role: "implementer", State: "running",
		Cause: "running", SessionID: &workerID, AgentKey: new("engine-implementer")}
	send(http.MethodPost, path+"/session-facts", fact, worker, http.StatusForbidden)
	send(http.MethodPost, path+"/session-facts", fact, daemon, http.StatusOK)
	report := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		SessionRequestID: *request.RequestID, SessionAttempt: &attempt, Outcome: "pass", WorkRound: 1,
		Summary: "The isolated run completed.", Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}}, Attests: []string{}, FailedTasks: []string{}}
	reports := path + "/work-record/reports"
	send(http.MethodPost, reports, report, architect, http.StatusForbidden)
	posted := send(http.MethodPost, reports, report, worker, http.StatusOK)
	if !bytes.Equal(posted, send(http.MethodPost, reports, report, worker, http.StatusOK)) {
		t.Fatal("replayed report has a different answer")
	}
	var record engineevent.EngineWorkRecord
	decode(send(http.MethodGet, path+"/work-record", nil, runtime, http.StatusOK), &record)
	if len(record.Reports) != 1 || len(record.Obligations) != 1 || record.Reports[0].ObligationID == nil || *record.Reports[0].ObligationID != record.Obligations[0].ObligationID {
		t.Fatalf("the report and obligation did not commit once together: %+v", record)
	}
	r.restartDispatch()
	for _, kind := range []string{"work.session_requested", "work.report_recorded", "work.obligation_opened"} {
		subject := "notifications.dispatch.engine.LEGION." + key + "." + kind
		observed := tap.await(subject, "")
		if tap.count(subject, observed.EventID) != 1 || slices.Contains(observed.PayloadKeys, "brief") || slices.Contains(observed.PayloadKeys, "evidence") {
			t.Fatalf("bad engine projection for %s: %+v", kind, observed)
		}
	}
	var answers int
	if err := db.QueryRow(t.Context(), `select count(*) from events where issue_key=$1 and type='request.answered'
		and engine_payload->'payload'->>'request_id'=$2`, key, decisionID).Scan(&answers); err != nil || answers != 1 {
		t.Fatalf("decision produced %d durable answers (%v); want one", answers, err)
	}
	send(http.MethodPatch, path, map[string]string{"status": "backlog"}, signedInAsThePerson, http.StatusOK)
	decode(send(http.MethodGet, "/api/v2/runtime-handles/"+*request.RuntimeHandle, nil, runtime, http.StatusOK), &handle)
	if handle.State != "stale" || handle.RequestID != *request.RequestID {
		t.Fatalf("the old run still resolves an actionable handle: %+v", handle)
	}
}
