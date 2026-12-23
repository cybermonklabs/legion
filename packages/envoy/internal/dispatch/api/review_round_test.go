package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestReviewRoundBindsTheRuntimeAndCreditsOnlyItsAssignedReport(t *testing.T) {
	t.Parallel()
	t.Run("different agent key", func(t *testing.T) { proveReviewRound(t, "implementer-agent", true) })
	t.Run("same agent key in another session", func(t *testing.T) { proveReviewRound(t, "reviewer-agent", false) })
}

func proveReviewRound(t *testing.T, implementer string, independent bool) {
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key
	head := strings.Repeat("a", 40)
	const repo = "example/project"
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 31, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open", IssueKey: &key,
		AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	set := engineevent.EngineDeliverySetRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		AuthorityEpoch: 1, VerificationVersion: 1, Delivers: "Original code", PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: 31, TaskID: "build", CarrierIssue: key}}}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "architect", set)), http.StatusOK)
	body := workLedgerBody(revision)
	body["expected_record_revision"] = 1
	body["actions"] = []engineevent.EngineSessionRequestAction{{ActionID: uuid.NewString(), Kind: "session_request", TaskID: "build", Role: "reviewer", Brief: "Review this head",
		Checkout: engineevent.EngineCheckout{Repo: repo, Commit: &head}, Inputs: []string{}}}
	started := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", body))
	requireWorkEngineStatus(t, started, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, started)
	var result engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(answer.Result, &result); err != nil || len(result.Actions) != 1 || result.Actions[0].RuntimeHandle == nil || result.Actions[0].RequestID == nil {
		t.Fatalf("no reviewer request: %s", started.Body)
	}
	request, handle := *result.Actions[0].RequestID, *result.Actions[0].RuntimeHandle
	credential := liveNamedToken(caller.jkt)
	credential.Session, credential.Scope, credential.Projects = "legion-runtime:WORK", "legion-runtime", []string{"WORK"}
	rig.broker.Says("runtime", credential)
	opened := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/runtime-handles/"+handle, "runtime", nil))
	requireWorkEngineStatus(t, opened, http.StatusOK)
	var pinned struct {
		Round *struct {
			ID           string                              `json:"round_id"`
			PullRequests []engineevent.EnginePullRequestHead `json:"pull_requests"`
		} `json:"review_round"`
	}
	if err := json.Unmarshal(opened.Body.Bytes(), &pinned); err != nil || pinned.Round == nil || len(pinned.Round.PullRequests) != 1 ||
		pinned.Round.PullRequests[0].Number != 31 || pinned.Round.PullRequests[0].Head != head {
		t.Fatalf("reviewer has no exact round: %s", opened.Body)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `with impl as (
		insert into work_session_requests(request_id,issue_key,task_id,role,session_id,state)
		values ($2,$1,'build','implementer','old-implementation-session','reported') returning request_id
	) insert into work_reports(issue_key,report_id,task_id,session_request_id,session_attempt,state,payload)
	select $1,$3,'build',request_id,$4,'credited',jsonb_build_object('author',jsonb_build_object('agent_key',$5::text,'session','old-implementation-session'))
	from impl`, key, uuid.NewString(), uuid.NewString(), uuid.NewString(), implementer); err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	fact := engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: json.RawMessage("null"),
		RequestIDOfSession: &request, SessionAttempt: attempt, SessionID: new("worker"), Role: "reviewer", AgentKey: new("reviewer-agent"), State: "running", Cause: "running"}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", "daemon", fact)), http.StatusOK)
	report := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, SessionRequestID: request,
		SessionAttempt: &attempt, WorkRound: 1, Outcome: "pass", RoundID: &pinned.Round.ID, Summary: "Approve", Attests: []string{}, FailedTasks: []string{},
		Evidence: engineevent.EngineReportEvidence{PullRequests: pinned.Round.PullRequests}}
	send := func(who string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/reports", who, report))
	}
	requireWorkWriterRefused(t, send("architect"))
	approved := send("worker")
	requireWorkEngineStatus(t, approved, http.StatusOK)
	requireSameWorkAnswer(t, approved, send("worker"))
	report.RequestID, report.Outcome = uuid.NewString(), "fail"
	refused := send("worker")
	requireWorkEngineStatus(t, refused, http.StatusConflict)
	if answer := decodeBody[engineevent.EngineHTTPAnswer](t, refused); answer.Reason == nil || *answer.Reason != "round_already_decided" {
		t.Fatalf("a conflicting verdict did not name the decided round: %s", refused.Body)
	}
	standing := rig.serve(caller.presenting(t, http.MethodGet, path+"/review-standing", "architect", nil))
	requireWorkEngineStatus(t, standing, http.StatusOK)
	got := decodeBody[[]engineevent.EngineReviewStanding](t, standing)
	if len(got) != 1 || got[0].RoundID != pinned.Round.ID || got[0].Verdict == nil || *got[0].Verdict != "approve" ||
		got[0].Independent == nil || *got[0].Independent != independent {
		t.Fatalf("independence want %t for the bound review: %s", independent, standing.Body)
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 32, HeadSHA: strings.Repeat("b", 40), HeadRef: "replacement", BaseRef: "main", State: "open",
		IssueKey: &key, AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update work_pr_bindings set number=32 where issue_key=$1 and repo=$2 and number=31`, key, repo); err != nil {
		t.Fatal(err)
	}
	settler := newCheckStatesSettler(Deps{Store: rig.database, Events: events.NewBroker()}, nil, checkStatesSchedule{}, checkStatesHooks{})
	var computed checkStatesComputed
	if err := settler.prepareEngineCheckStateHooks(t.Context(), key, &computed); err != nil {
		t.Fatal(err)
	}
	changed, err := settler.publish(t.Context(), key, nil, 0, computed)
	if err != nil || len(changed) != 3 {
		t.Fatalf("moved review emitted %d change events (%v), want superseded, stale and pending", len(changed), err)
	}
	standing = rig.serve(caller.presenting(t, http.MethodGet, path+"/review-standing", "architect", nil))
	requireWorkEngineStatus(t, standing, http.StatusOK)
	got = decodeBody[[]engineevent.EngineReviewStanding](t, standing)
	if len(got) != 2 || got[0].RoundState != "superseded" || got[0].Standing != "stale" ||
		got[1].RoundState != "pending" || len(got[1].Reviewed) != 1 || got[1].Reviewed[0].Number != 32 {
		t.Fatalf("the old round's evidence must not stand for the replacement: %s", standing.Body)
	}
}
