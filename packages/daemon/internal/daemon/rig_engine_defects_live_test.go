//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("defects", testEngineDefects) }

func testEngineDefects(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	tap := r.startTap(true)
	issue := createScratchDispatchIssue(t, d.base)
	path := "/api/v2/issues/" + issue
	architect, worker, daemon := r.token("architect", "LEGION"), r.token("worker", "LEGION"), r.token("daemon", "LEGION")
	architectID, workerID := r.caller(architect).Session, r.caller(worker).Session
	send := func(method, route string, body any, who func(*http.Request), want int) []byte {
		t.Helper()
		status, response := dispatchAnswerWith(t, d.base, method, route, body, who)
		if status != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, route, status, want, response)
		}
		return response
	}
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set mode='a2', status='in_progress' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPut, path+"/claim", map[string]any{"actor": map[string]string{"kind": "session", "id": architectID, "title": "Architect"}}, architect, http.StatusOK)
	var revision int64
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, issue).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	action, err := json.Marshal(engineevent.EngineSessionRequestAction{ActionID: uuid.NewString(), Kind: "session_request", TaskID: "ship", Role: "retro",
		WorkLabel: "Inspect delivered work", Brief: "Check the result of delivery.", Inputs: []string{},
		Checkout: engineevent.EngineCheckout{Repo: "example/repo", Ref: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	decision := engineevent.EngineWorkDecisionRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: new(int64(1)),
		ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{}, Actions: []json.RawMessage{action}}
	var reply engineevent.EngineHTTPAnswer
	wire := send(http.MethodPost, path+"/work-record/decisions", decision, architect, http.StatusOK)
	var answer engineevent.EngineRequestWorkDecisionResult
	if json.Unmarshal(wire, &reply) != nil || json.Unmarshal(reply.Result, &answer) != nil || len(answer.Actions) != 1 || answer.Actions[0].RequestID == nil {
		t.Fatalf("role request: %s", wire)
	}
	request := answer.Actions[0].RequestID
	var verification struct {
		Artifact struct{ ID string }    `json:"artifact"`
		Version  struct{ Number int64 } `json:"version"`
	}
	wire = send(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]string{"name": "verification.md", "content": "Delivery is confirmed by the protected merge.\n"}, signedInAsThePerson, http.StatusCreated)
	if err := json.Unmarshal(wire, &verification); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "/api/v1/artifacts/"+verification.Artifact.ID+"/reviews",
		map[string]string{"state": "approved"}, signedInAsThePerson, http.StatusCreated)
	send(http.MethodPut, path+"/work-record/delivery-set", engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, AuthorityEpoch: 1, ExpectedRecordRevision: 1,
		VerificationVersion: verification.Version.Number, Delivers: "repository",
		PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: "example/repo", Number: 21, TaskID: "ship", CarrierIssue: issue}},
	}, architect, http.StatusOK)
	if _, err := db.Exec(t.Context(), `insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
		values ($1,'example/repo',21,'ship','merged',repeat('a',40),'main',true)`, issue); err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	defect := engineevent.EngineDefectRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		TaskID: new("ship"), CheckID: new("delivery"), Summary: "A delivered file is missing.", EvidenceLink: "https://example.com/evidence/21", SessionRequestID: request}
	send(http.MethodPost, path+"/defects", defect, worker, http.StatusForbidden)
	for _, state := range []string{"starting", "running"} {
		send(http.MethodPost, path+"/session-facts", engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
			SessionAttempt: attempt, RequestIDOfSession: request, Role: "retro", State: state, Cause: state, SessionID: &workerID, AgentKey: new("rig-retro")}, daemon, http.StatusOK)
	}
	file := filepath.Join(t.TempDir(), "defect.json")
	content, err := json.Marshal(defect)
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, file, string(content))
	cli := engineArchitectCLI(r, workerID)
	var recorded engineevent.EngineRequestDefectResult
	wire = cli(0, "defect", "report", "--issue", issue, "--file", file)
	if json.Unmarshal(wire, &reply) != nil || json.Unmarshal(reply.Result, &recorded) != nil || recorded.DefectID == "" || recorded.ObligationID == nil {
		t.Fatalf("defect report: %s", wire)
	}
	fact := tap.await("notifications.dispatch.engine.LEGION."+issue+".work.obligation_opened", "")
	var obligation engineevent.WorkObligationOpenedEngine
	if err := json.Unmarshal(fact.Payload, &obligation.Payload); err != nil || obligation.Payload.ObligationID != *recorded.ObligationID {
		t.Fatalf("defect obligation event: %s (%v)", fact.Payload, err)
	}
	var reportSession string
	if err := db.QueryRow(t.Context(), `select payload->'payload'->'reporter'->>'session' from events where issue_key=$1 and type='defect.recorded'`, issue).Scan(&reportSession); err != nil || reportSession != workerID {
		t.Fatalf("architect defect record names %q, want %q: %v", reportSession, workerID, err)
	}
	closeCLI := engineArchitectCLI(r, architectID)
	wire = closeCLI(1, "work", "close", "--issue", issue, "--result", "verified")
	var unmet engineevent.EngineRequestCloseBasisUnmetResult
	if json.Unmarshal(wire, &reply) != nil || json.Unmarshal(reply.Result, &unmet) != nil {
		t.Fatalf("close with open defect: %s", wire)
	}
	if len(unmet.Unmet) != 1 || unmet.Unmet[0].Condition != "defect" || unmet.Unmet[0].Ref != recorded.DefectID {
		t.Fatalf("close did not name only the open defect: %s", wire)
	}
	cli(0, "defect", "withdraw", "--issue", issue, "--defect", recorded.DefectID, "--reason", "fixed")
	var state string
	if err := db.QueryRow(t.Context(), `select state from issue_defects where defect_id=$1`, recorded.DefectID).Scan(&state); err != nil || state != "withdrawn" {
		t.Fatalf("withdrawn defect state %q: %v", state, err)
	}
	wire = closeCLI(0, "work", "close", "--issue", issue, "--result", "verified")
	if json.Unmarshal(wire, &reply) != nil || reply.Answer != "committed" {
		t.Fatalf("close after withdrawal: %s", wire)
	}
}
