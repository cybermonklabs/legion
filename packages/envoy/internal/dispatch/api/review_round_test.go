package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestReviewRoundBindsTheRuntimeAndCreditsOnlyItsAssignedReport(t *testing.T) {
	t.Parallel()
	t.Run("different agent key", func(t *testing.T) { proveReviewRound(t, "implementer-agent", true, "current") })
	t.Run("same agent key in another session", func(t *testing.T) { proveReviewRound(t, "reviewer-agent", false, "current") })
	t.Run("superseded verdict remains historical", func(t *testing.T) { proveReviewRound(t, "implementer-agent", true, "superseded") })
	t.Run("report after a head move queues carry settlement", func(t *testing.T) { proveReviewRound(t, "implementer-agent", true, "moved") })
	t.Run("superseded held report still finishes the current request", func(t *testing.T) { proveReviewRound(t, "implementer-agent", true, "held") })
	t.Run("formerly current commit still requests review", func(t *testing.T) { proveReviewRound(t, "implementer-agent", true, "former") })
	t.Run("unknown checkout cannot approve the current head", func(t *testing.T) {
		proveReviewRound(t, "implementer-agent", true, "unknown")
	})
}

func proveReviewRound(t *testing.T, implementer string, independent bool, scenario string) {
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
	if scenario == "former" {
		pushHead(t, rig.database, repo, 31, head, strings.Repeat("b", 40), key, time.Now())
	}
	if scenario == "unknown" {
		head = strings.Repeat("e", 40)
	}
	set := engineevent.EngineDeliverySetRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		AuthorityEpoch: 1, VerificationVersion: 1, Delivers: "repository", PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: 31, TaskID: "build", CarrierIssue: key}}}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "architect", set)), http.StatusOK)
	body := workLedgerBody(revision)
	body["expected_record_revision"] = 1
	body["actions"] = []engineevent.EngineSessionRequestAction{{ActionID: uuid.NewString(), Kind: "session_request", TaskID: "build", Role: "reviewer", Brief: "Review this head",
		Checkout: engineevent.EngineCheckout{Repo: repo, Ref: "work", Commit: &head}, Inputs: []string{}}}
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
		pinned.Round.PullRequests[0].Number != 31 {
		t.Fatalf("reviewer has no exact round: %s", opened.Body)
	}
	if pinned.Round.PullRequests[0].Head != head {
		t.Errorf("round pins %s while reviewer checks out %s", pinned.Round.PullRequests[0].Head, head)
	}
	if scenario == "former" {
		return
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
	postFact := func(fact engineevent.EngineSessionFactRequest) {
		t.Helper()
		requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", "daemon", fact)), http.StatusOK)
	}
	if scenario == "held" {
		starting := fact
		starting.RequestID, starting.State, starting.Cause = uuid.NewString(), "starting", "starting"
		postFact(starting)
	} else {
		postFact(fact)
	}
	report := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, SessionRequestID: request,
		SessionAttempt: &attempt, WorkRound: 1, Outcome: "pass", RoundID: &pinned.Round.ID, Summary: "Approve", Attests: []string{}, FailedTasks: []string{},
		Evidence: engineevent.EngineReportEvidence{PullRequests: pinned.Round.PullRequests}}
	send := func(who string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/reports", who, report))
	}
	requireWorkWriterRefused(t, send("architect"))
	if scenario == "unknown" {
		requireWorkEngineStatus(t, send("worker"), http.StatusOK)
		standing := rig.serve(caller.presenting(t, http.MethodGet, path+"/review-standing", "architect", nil))
		requireWorkEngineStatus(t, standing, http.StatusOK)
		got := decodeBody[[]engineevent.EngineReviewStanding](t, standing)
		if len(got) != 1 || got[0].RoundID != pinned.Round.ID || got[0].Standing != "unread" {
			t.Fatalf("a pass from the unknown checkout must not hold for the current head: %s", standing.Body)
		}
		return
	}
	if scenario == "superseded" || scenario == "held" {
		if _, err := rig.database.Pool.Exec(t.Context(), `update work_review_rounds set state='superseded' where request_id=$1`, request); err != nil {
			t.Fatal(err)
		}
		requireWorkEngineStatus(t, send("worker"), http.StatusOK)
		if scenario == "held" {
			postFact(fact)
		}
		var state string
		var requestState string
		var obligation bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select r.state,w.state,r.payload->>'obligation_id' is not null
			from work_reports r join work_review_rounds v on v.round_id=r.review_round_id
			join work_session_requests w on w.request_id=v.request_id
			where v.request_id=$1 and r.report_id=$2 and v.report_id is null`, request, report.RequestID).
			Scan(&state, &requestState, &obligation); err != nil || state != "credited" || requestState != "reported" || !obligation {
			t.Fatalf("uncounted review lost its report or request: %s %s %t (%v)", state, requestState, obligation, err)
		}
		return
	}
	if scenario == "moved" {
		if _, err := rig.database.Pool.Exec(t.Context(), `update pull_request_heads set head_sha=$3 where repo=$2 and issue_key=$1`,
			key, repo, strings.Repeat("c", 40)); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `delete from check_states_owed where issue_key=$1`, key); err != nil {
			t.Fatal(err)
		}
		requireWorkEngineStatus(t, send("worker"), http.StatusOK)
		var standing, verdict string
		var owed bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select v.standing,v.verdict,exists(select 1 from check_states_owed where issue_key=$1)
			from work_review_rounds v where v.request_id=$2 and v.report_id=$3`, key, request, report.RequestID).
			Scan(&standing, &verdict, &owed); err != nil || standing != "unread" || verdict != "approve" || !owed {
			t.Fatalf("moved head receipt must wait for the carry read: %q %q owed=%t (%v)", standing, verdict, owed, err)
		}
		return
	}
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
	settler := newCheckStatesSettler(&server{deps: Deps{Store: rig.database, Events: events.NewBroker()}}, nil, checkStatesSchedule{}, checkStatesHooks{})
	var computed checkStatesComputed
	if err := settler.prepareEngineCheckStateHooks(t.Context(), key, &computed); err != nil {
		t.Fatal(err)
	}
	changed, err := settler.publish(t.Context(), key, nil, 0, computed)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int)
	for _, event := range changed {
		counts[event.Type]++
	}
	if len(changed) != 6 || counts[engineevent.EngineEventReviewReadyChanged] != 2 ||
		counts[engineevent.EngineEventEvidenceStandingChanged] != 1 ||
		counts[engineevent.EngineEventPullRequestIndependentPassChanged] != 2 ||
		counts[engineevent.EngineEventWorkObligationOpened] != 1 {
		t.Fatalf("moved review events: got %v; want two review transitions, one evidence transition, two independent-pass transitions and one unbound obligation", counts)
	}
	standing = rig.serve(caller.presenting(t, http.MethodGet, path+"/review-standing", "architect", nil))
	requireWorkEngineStatus(t, standing, http.StatusOK)
	got = decodeBody[[]engineevent.EngineReviewStanding](t, standing)
	if len(got) != 2 || got[0].RoundState != "superseded" || got[0].Standing != "stale" ||
		got[1].RoundState != "pending" || len(got[1].Reviewed) != 1 || got[1].Reviewed[0].Number != 32 {
		t.Fatalf("the old round's evidence must not stand for the replacement: %s", standing.Body)
	}
}
