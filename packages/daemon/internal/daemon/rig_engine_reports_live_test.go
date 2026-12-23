//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("reports", testEngineReports) }

func testEngineReports(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base)
	worker, daemon := r.token("worker", "LEGION"), r.token("daemon", "LEGION")
	session := r.caller(worker).Session
	request := uuid.NewString()
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err = db.Exec(t.Context(), `with work as (insert into work_records(issue_key,record_revision) values ($1,1)),
		 task as (insert into work_tasks(issue_key,task_id) values ($1,'original'))
		 insert into work_session_requests(request_id,issue_key,task_id,role,brief,checkout,inputs)
		 values ($2,$1,'original','tester','Test original work','{}','[]')`, key, request); err != nil {
		t.Fatal(err)
	}
	var revision int64
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1 and mode='a1'`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key
	send := func(method, route string, payload any, who func(*http.Request)) []byte {
		t.Helper()
		status, wire := dispatchAnswerWith(t, d.base, method, path+route, payload, who)
		if status != http.StatusOK {
			t.Fatalf("%s %s HTTP %d: %s", method, route, status, wire)
		}
		return wire
	}
	previous, current := uuid.NewString(), uuid.NewString()
	for _, attempt := range []string{previous, current} {
		fact := engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
			AuthorityEpoch: json.RawMessage("null"), RequestIDOfSession: &request, SessionAttempt: attempt, Role: "tester", State: "running", Cause: "running",
			SessionID: &session, AgentKey: new("fresh:" + attempt)}
		send(http.MethodPost, "/session-facts", fact, daemon)
	}
	for _, attempt := range []string{previous, current} {
		wire := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
			SessionRequestID: request, SessionAttempt: &attempt, WorkRound: 1, Outcome: "pass", Summary: "Original task tested", Attests: []string{}, FailedTasks: []string{},
			Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}}}
		first := send(http.MethodPost, "/work-record/reports", wire, worker)
		if retry := send(http.MethodPost, "/work-record/reports", wire, worker); !bytes.Equal(first, retry) {
			t.Fatalf("attempt %s received a different retry answer", attempt)
		}
	}
	var stored engineevent.EngineWorkRecord
	got := send(http.MethodGet, "/work-record", nil, signedInAsThePerson)
	if err := json.Unmarshal(got, &stored); err != nil || len(stored.Reports) != 2 || len(stored.Obligations) != 0 {
		t.Fatalf("A1 must retain both reports without any obligation: %s (%v)", got, err)
	}
	for i, attempt := range []string{previous, current} {
		if report := stored.Reports[i]; report.SessionAttempt == nil || *report.SessionAttempt != attempt || report.Late != (i == 0) ||
			report.Author.AgentKey != "fresh:"+attempt {
			t.Fatalf("attempt %s changed identity or credit: %+v", attempt, report)
		}
	}
	for _, report := range stored.Reports {
		var id string
		if err := db.QueryRow(t.Context(), `select engine_payload->>'event_id' from events where issue_key=$1 and type='work.report_recorded'
			and engine_payload->'payload'->>'session_attempt'=$2`, key, *report.SessionAttempt).Scan(&id); err != nil {
			t.Fatal(err)
		}
		event := tap.await("notifications.dispatch.engine.LEGION."+key+".work.report_recorded", id)
		var payload engineevent.WorkReportRecordedEngine
		if err := json.Unmarshal(event.Payload, &payload.Payload); err != nil || payload.Payload.Late != report.Late {
			t.Fatalf("wrong report fact: %s (%v)", event.Payload, err)
		}
	}
}
