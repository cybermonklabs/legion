package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const (
	engineArchitectToken = "engine-architect-token"
	engineWorkerToken    = "engine-worker-token"
	engineDaemonToken    = "engine-daemon-token"
	engineWorkerSession  = "ses_w0r1c2e3r4a5"
)

type engineRig struct {
	*brokerTokenRig
	caller *brokerCaller
	issue  string
}

func newEngineRig(t *testing.T, mode string) *engineRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	requireTaken(t, "create the project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": brokerTestProject, "name": brokerTestProject}), http.StatusCreated)
	if mode != "" {
		requireTaken(t, "set the project's default mode", rig.asPerson(t, http.MethodPatch, "/api/v2/projects/"+brokerTestProject,
			map[string]any{"default_mode": mode}), http.StatusOK)
	}
	issue := createdIssue(t, "create the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": brokerTestProject, "title": "Run one A2 issue", "force": true})).Key
	rig.broker.Says(engineArchitectToken, liveJobNamedToken(caller.jkt))
	worker := liveJobNamedToken(caller.jkt)
	worker.Session = engineWorkerSession
	rig.broker.Says(engineWorkerToken, worker)
	rig.broker.Says(engineDaemonToken, liveDaemonToken(caller.jkt))
	r := &engineRig{brokerTokenRig: rig, caller: caller, issue: issue}
	r.publish(t, issueRoleHolderSetEntry{Role: "architect", Session: brokerTestSession})
	return r
}

func (r *engineRig) publish(t *testing.T, holders ...issueRoleHolderSetEntry) {
	t.Helper()
	requireTaken(t, "publish the role holders", r.serve(r.caller.presenting(t, http.MethodPut,
		"/api/v2/issues/"+r.issue+"/role-holder-session-set", engineDaemonToken, map[string]any{"holders": holders})), http.StatusOK)
}

func (r *engineRig) send(t *testing.T, method, path, token, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.presenting(t, method, path, token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return r.serve(request)
}

func (r *engineRig) decide(t *testing.T, key string, body engineevent.EngineWorkDecisionRequest) engineevent.EngineRequestAnswer {
	t.Helper()
	response := r.send(t, http.MethodPost, "/api/v2/issues/"+r.issue+"/work-record/decisions", engineArchitectToken, key, body)
	requireTaken(t, "send the decision", response, http.StatusOK)
	return decodeBody[engineevent.EngineRequestAnswer](t, response)
}

func (r *engineRig) record(t *testing.T) engineevent.EngineWorkRecord {
	t.Helper()
	response := r.send(t, http.MethodGet, "/api/v2/issues/"+r.issue+"/work-record", engineArchitectToken, "", nil)
	requireTaken(t, "read the work record", response, http.StatusOK)
	return decodeBody[engineevent.EngineWorkRecord](t, response)
}

func (r *engineRig) countEvents(t *testing.T, eventType string) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1 and type = $2`,
		r.issue, eventType).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func engineAnswerText(answer engineevent.EngineRequestAnswer) string {
	reason := "-"
	if answer.Reason != nil {
		reason = *answer.Reason
	}
	return fmt.Sprintf("%s (reason %s, result %s, revision %d, record %d)", answer.Answer, reason, answer.Result, answer.CurrentRevision, answer.RecordRevision)
}

func sameAnswer(t *testing.T, got, want engineevent.EngineRequestAnswer) bool {
	t.Helper()
	gotResult, wantResult := comparableResult(t, got.Result), comparableResult(t, want.Result)
	got.Result, want.Result = nil, nil
	return reflect.DeepEqual(got, want) && reflect.DeepEqual(gotResult, wantResult)
}

func comparableResult(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("read an answer's result %s: %v", raw, err)
	}
	return value
}

func sessionRequestAction(id, task, role string) json.RawMessage {
	action, _ := json.Marshal(engineevent.EngineSessionRequestAction{
		ActionID: id, Kind: "session_request", TaskID: task, Role: role, WorkLabel: "Implement", Brief: "Implement the change.",
		Checkout: engineevent.EngineCheckout{Repo: "acme/widgets", Ref: "main"}, Inputs: []string{},
	})
	return action
}

func requestDecision(revision int64, actions ...json.RawMessage) engineevent.EngineWorkDecisionRequest {
	return engineevent.EngineWorkDecisionRequest{RunEpoch: 1, ModeEpoch: 1, ExpectedRecordRevision: revision, ObligationIDs: []string{}, Actions: actions}
}

func TestANewIssueTakesItsProjectsDefaultModeAtEpochOne(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	read := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+rig.issue, nil)
	requireTaken(t, "read the issue", read, http.StatusOK)
	issue := decodeBody[struct {
		Mode      string `json:"mode"`
		RunEpoch  int64  `json:"run_epoch"`
		ModeEpoch int64  `json:"mode_epoch"`
	}](t, read)
	if issue.Mode != "a2" || issue.RunEpoch != 1 || issue.ModeEpoch != 1 {
		t.Fatalf("the new issue reads mode %q at run epoch %d and mode epoch %d, want a2, 1, 1", issue.Mode, issue.RunEpoch, issue.ModeEpoch)
	}
	projects := decodeBody[[]struct {
		Key         string `json:"key"`
		DefaultMode string `json:"default_mode"`
	}](t, rig.asPerson(t, http.MethodGet, "/api/v1/projects", nil))
	if !slices.ContainsFunc(projects, func(p struct {
		Key         string `json:"key"`
		DefaultMode string `json:"default_mode"`
	}) bool {
		return p.Key == brokerTestProject && p.DefaultMode == "a2"
	}) {
		t.Fatalf("the projects read %+v, want %s with default_mode a2", projects, brokerTestProject)
	}
	plain := newEngineRig(t, "")
	if mode := decodeBody[struct {
		Mode string `json:"mode"`
	}](t, plain.asPerson(t, http.MethodGet, "/api/v2/issues/"+plain.issue, nil)).Mode; mode != "a1" {
		t.Fatalf("an issue of a project with no default mode reads mode %q, want a1", mode)
	}
}

func TestASessionRequestCommitsOnceWithItsEvent(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	key, action := uuid.NewString(), uuid.NewString()
	body := requestDecision(0, sessionRequestAction(action, "t1", "implementer"))
	first := rig.decide(t, key, body)
	if first.Answer != "committed" || first.RequestID != key || first.RecordRevision != 1 {
		t.Fatalf("the decision answered %s, want committed at record revision 1 under its request id", engineAnswerText(first))
	}
	again := rig.decide(t, key, body)
	if !sameAnswer(t, again, first) {
		t.Fatalf("the retry answered %s, want the first answer %s", engineAnswerText(again), engineAnswerText(first))
	}
	if count := rig.countEvents(t, engineevent.EventWorkSessionRequested); count != 1 {
		t.Fatalf("%d work.session_requested events, want 1", count)
	}
	record := rig.record(t)
	if len(record.SessionRequests) != 1 || record.SessionRequests[0].RequestID != action || record.SessionRequests[0].RuntimeHandle == "" {
		t.Fatalf("the work record holds %+v, want the one session request %s with its runtime handle", record.SessionRequests, action)
	}
	handle := record.SessionRequests[0].RuntimeHandle
	resolved := rig.send(t, http.MethodGet, "/api/v2/runtime-handles/"+handle, engineDaemonToken, "", nil)
	requireTaken(t, "the daemon resolves the handle", resolved, http.StatusOK)
	if got := decodeBody[engineevent.EngineRuntimeHandle](t, resolved); got.RequestID != action || got.Brief != "Implement the change." {
		t.Fatalf("the handle resolved to %+v, want the request's brief", got)
	}
	requireTaken(t, "a handle Dispatch does not hold",
		rig.send(t, http.MethodGet, "/api/v2/runtime-handles/rh_"+uuid.NewString(), engineDaemonToken, "", nil), http.StatusNotFound)
}

func TestAnEngineRequestIsRefusedByItsFences(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	stale := requestDecision(0, sessionRequestAction(uuid.NewString(), "t1", "implementer"))
	stale.RunEpoch = 2
	if answer := rig.decide(t, uuid.NewString(), stale); answer.Reason == nil || *answer.Reason != refusedRunEpochStale {
		t.Fatalf("a stale run epoch answered %s, want run_epoch_stale", engineAnswerText(answer))
	}
	stale = requestDecision(0, sessionRequestAction(uuid.NewString(), "t1", "implementer"))
	stale.ModeEpoch = 2
	if answer := rig.decide(t, uuid.NewString(), stale); answer.Reason == nil || *answer.Reason != refusedModeEpochStale {
		t.Fatalf("a stale mode epoch answered %s, want mode_epoch_stale", engineAnswerText(answer))
	}
	if answer := rig.decide(t, uuid.NewString(), requestDecision(3, sessionRequestAction(uuid.NewString(), "t1", "implementer"))); answer.Reason == nil || *answer.Reason != refusedRecordRevisionMove {
		t.Fatalf("a stale record revision answered %s, want record_revision_stale", engineAnswerText(answer))
	}
	other := rig.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/work-record/decisions", engineWorkerToken, uuid.NewString(),
		requestDecision(0, sessionRequestAction(uuid.NewString(), "t1", "implementer")))
	if answer := decodeBody[engineevent.EngineRequestAnswer](t, other); answer.Reason == nil || *answer.Reason != refusedNotCustodian {
		t.Fatalf("a session that is not the architect got %s, want not_custodian", engineAnswerText(answer))
	}
	if count := rig.countEvents(t, engineevent.EventWorkSessionRequested); count != 0 {
		t.Fatalf("%d work.session_requested events after refusals, want 0", count)
	}
	a1 := newEngineRig(t, "")
	if answer := a1.decide(t, uuid.NewString(), requestDecision(0, sessionRequestAction(uuid.NewString(), "t1", "implementer"))); answer.Reason == nil || *answer.Reason != refusedModeNotA2 {
		t.Fatalf("a session request on an A1 issue answered %s, want mode_not_a2", engineAnswerText(answer))
	}
	missing := rig.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/work-record/decisions", engineArchitectToken, "",
		requestDecision(0, sessionRequestAction(uuid.NewString(), "t1", "implementer")))
	if code, _ := refusalOf(t, missing); missing.Code != http.StatusBadRequest || code != contracts.IdempotencyKeyInvalid {
		t.Fatalf("a decision with no request id: status=%d body=%s, want 400 %s", missing.Code, missing.Body.String(), contracts.IdempotencyKeyInvalid)
	}
}

func TestACommittedAnswerOutlivesALostReplyAndTheKeySweep(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	key := uuid.NewString()
	body := requestDecision(0, sessionRequestAction(uuid.NewString(), "t1", "implementer"))
	first := rig.decide(t, key, body)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `update request_keys set status = null, headers = null, response = null, leased_at = null
		where idempotency_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	if again := rig.decide(t, key, body); !sameAnswer(t, again, first) {
		t.Fatalf("a retry after the lost reply answered %s, want the stored answer %s", engineAnswerText(again), engineAnswerText(first))
	}
	if _, err := rig.database.Pool.Exec(ctx, `update request_keys set created_at = now() - interval '2 days' where idempotency_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	if err := sweepRequestKeys(ctx, rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	if again := rig.decide(t, key, body); !sameAnswer(t, again, first) {
		t.Fatalf("a retry after the key sweep answered %s, want the stored answer %s", engineAnswerText(again), engineAnswerText(first))
	}
	if count := rig.countEvents(t, engineevent.EventWorkSessionRequested); count != 1 {
		t.Fatalf("%d work.session_requested events, want 1", count)
	}
}

func (r *engineRig) report(t *testing.T, request, attempt string) map[string]any {
	t.Helper()
	response := r.send(t, http.MethodPost, "/api/v2/issues/"+r.issue+"/handoffs", engineWorkerToken, uuid.NewString(), map[string]any{
		"phase": "implement", "body": `{"summary":"done"}`, "session_request_id": request, "attempt": attempt, "outcome": "done",
		"evidence": map[string]any{"start_commit": nil, "end_commit": nil, "link": nil, "pull_requests": []any{}},
	})
	requireTaken(t, "record the report", response, http.StatusCreated)
	return decodeBody[map[string]any](t, response)
}

func TestAReportIsCreditedOnlyToTheRunningAttemptOfAnOpenRequest(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	action := uuid.NewString()
	rig.decide(t, uuid.NewString(), requestDecision(0, sessionRequestAction(action, "t1", "implementer")))
	architect := issueRoleHolderSetEntry{Role: "architect", Session: brokerTestSession}
	attempt := "claim-implementer:1"
	starting, running := "starting", "running"
	rig.publish(t, architect, issueRoleHolderSetEntry{Role: "implementer", Session: engineWorkerSession, RequestID: &action, Attempt: &attempt, State: &starting})
	if wrong := rig.report(t, action, "claim-implementer:9"); wrong["credit"] != reportLate {
		t.Fatalf("a report of another attempt answered %v, want credit late", wrong)
	}
	if held := rig.report(t, action, attempt); held["credit"] != reportHeld {
		t.Fatalf("a report of the starting attempt answered %v, want credit held", held)
	}
	if count := rig.countEvents(t, engineevent.EventWorkObligationOpened); count != 0 {
		t.Fatalf("%d obligations opened before the attempt runs, want 0", count)
	}
	rig.publish(t, architect, issueRoleHolderSetEntry{Role: "implementer", Session: engineWorkerSession, RequestID: &action, Attempt: &attempt, State: &running})
	if count := rig.countEvents(t, engineevent.EventWorkObligationOpened); count != 1 {
		t.Fatalf("%d obligations opened once the attempt runs, want the held report's 1", count)
	}
	if late := rig.report(t, action, attempt); late["credit"] != reportLate {
		t.Fatalf("a second report of a reported request answered %v, want credit late", late)
	}
	record := rig.record(t)
	if len(record.SessionRequests) != 1 || !record.SessionRequests[0].Reported || record.SessionRequests[0].Holder == nil ||
		record.SessionRequests[0].Holder.State != running {
		t.Fatalf("the work record holds %+v, want the request reported by its running attempt", record.SessionRequests)
	}
	if len(record.Obligations) != 1 || record.Obligations[0].Kind != "report" || record.Obligations[0].State != "open" {
		t.Fatalf("the work record holds obligations %+v, want one open report obligation", record.Obligations)
	}
}

func TestAVerifiedCloseCommitsOnlyWhileTheBasisHolds(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	closing := func(revision int64) engineevent.EngineWorkDecisionRequest {
		action, _ := json.Marshal(engineevent.EngineCloseAction{ActionID: uuid.NewString(), Kind: "close", Result: "verified"})
		return requestDecision(revision, action)
	}
	refused := rig.decide(t, uuid.NewString(), closing(0))
	if refused.Reason == nil || *refused.Reason != refusedCloseBasisUnmet {
		t.Fatalf("a close with no delivery set answered %s, want close_basis_unmet", engineAnswerText(refused))
	}
	if count := rig.countEvents(t, engineevent.EventIssueCloseBasis); count != 1 {
		t.Fatalf("%d issue.close_basis events after the refused close, want 1", count)
	}
	uploaded := uploadVerification(t, rig.handler, rig.issue, "# Verification\n\nNo checks.\n")
	requireTaken(t, "upload the verification document", uploaded, http.StatusCreated)
	artifact := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded).Artifact.ID
	approveVersion(t, rig.handler, artifact, "alice", 1)
	set := rig.send(t, http.MethodPut, "/api/v2/issues/"+rig.issue+"/work-record/delivery-set", engineArchitectToken, uuid.NewString(),
		engineevent.EngineDeliverySetRequest{RunEpoch: 1, ModeEpoch: 1, ExpectedRecordRevision: 0, VerificationVersion: 1,
			Delivers: "no_repository_change", PullRequests: []engineevent.EngineDeliveryPullRequest{}})
	requireTaken(t, "record the delivery set", set, http.StatusOK)
	if answer := decodeBody[engineevent.EngineRequestAnswer](t, set); answer.Answer != "committed" {
		t.Fatalf("the delivery set answered %s, want committed", engineAnswerText(answer))
	}
	closed := rig.decide(t, uuid.NewString(), closing(1))
	if closed.Answer != "committed" {
		t.Fatalf("a close whose basis holds answered %s, want committed", engineAnswerText(closed))
	}
	var status string
	if err := rig.database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, rig.issue).Scan(&status); err != nil || status != "done" {
		t.Fatalf("the issue is %q (%v) after the committed close, want done", status, err)
	}
}

func TestAFinalizedPullRequestOfAnA2IssueOpensOneObligation(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	requireTaken(t, "set the protected bases", rig.asPerson(t, http.MethodPut, "/api/v2/repositories/acme/widgets/protected-bases",
		map[string]any{"base_refs": []string{"main"}}), http.StatusForbidden)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `update issues set repo = 'acme/widgets' where key = $1`, rig.issue); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "set the protected bases", rig.asPerson(t, http.MethodPut, "/api/v2/repositories/acme/widgets/protected-bases",
		map[string]any{"base_refs": []string{"main"}}), http.StatusOK)
	head := delivery.PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "1111111111111111111111111111111111111111",
		HeadRef: "feature", BaseRef: "main", State: "open", IssueKey: &rig.issue, AttributionSource: "link", AttributionReason: "a test link",
		AttributionComplete: true, URL: "https://github.com/acme/widgets/pull/7"}
	if err := delivery.UpsertPullRequestHead(ctx, rig.database.Pool, rig.deps.Events, head); err != nil {
		t.Fatal(err)
	}
	if count := rig.countEvents(t, engineevent.EventPullRequestFinalized); count != 0 {
		t.Fatalf("%d pull_request.finalized events for an open pull request, want 0", count)
	}
	head.State, head.MergeCommitSHA = "merged", "2222222222222222222222222222222222222222"
	for range 2 {
		if err := delivery.UpsertPullRequestHead(ctx, rig.database.Pool, rig.deps.Events, head); err != nil {
			t.Fatal(err)
		}
	}
	if count := rig.countEvents(t, engineevent.EventPullRequestFinalized); count != 1 {
		t.Fatalf("%d pull_request.finalized events, want 1", count)
	}
	record := rig.record(t)
	if len(record.Finalized) != 1 || record.Finalized[0].Outcome != "merged" || !record.Finalized[0].ProtectedBase || record.Finalized[0].ObligationID == nil {
		t.Fatalf("the work record holds finalized %+v, want one merge into the protected base with its obligation", record.Finalized)
	}
	if len(record.Obligations) != 1 || record.Obligations[0].Kind != "pull_request_finalized" {
		t.Fatalf("the work record holds obligations %+v, want one pull_request_finalized obligation", record.Obligations)
	}
}
