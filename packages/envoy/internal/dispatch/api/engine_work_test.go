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
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	sharedAgentToken     = "agent-token"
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
	return newEngineRigOn(t, mode, testServerOptions{})
}

func newEngineRigReadingGitHub(t *testing.T, mode string) *engineRig {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	return newEngineRigOn(t, mode, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}),
	})
}

func newEngineRigOn(t *testing.T, mode string, options testServerOptions) *engineRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, options)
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

func verifiedCloseDecision(revision int64) engineevent.EngineWorkDecisionRequest {
	action, _ := json.Marshal(engineevent.EngineCloseAction{ActionID: uuid.NewString(), Kind: "close", Result: "verified"})
	return requestDecision(revision, action)
}

func (r *engineRig) approveVerification(t *testing.T) {
	t.Helper()
	uploaded := uploadVerification(t, r.handler, r.issue, "# Verification\n\nNo checks.\n")
	requireTaken(t, "upload the verification document", uploaded, http.StatusCreated)
	artifact := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded).Artifact.ID
	approveVersion(t, r.handler, artifact, "alice", 1)
}

func (r *engineRig) bindDeliverySet(t *testing.T, revision int64, delivers string, prs ...engineevent.EngineDeliveryPullRequest) {
	t.Helper()
	set := r.send(t, http.MethodPut, "/api/v2/issues/"+r.issue+"/work-record/delivery-set", engineArchitectToken, uuid.NewString(),
		engineevent.EngineDeliverySetRequest{RunEpoch: 1, ModeEpoch: 1, ExpectedRecordRevision: revision, VerificationVersion: 1,
			Delivers: delivers, PullRequests: nonNilList(prs)})
	requireTaken(t, "record the delivery set", set, http.StatusOK)
	if answer := decodeBody[engineevent.EngineRequestAnswer](t, set); answer.Answer != "committed" {
		t.Fatalf("the delivery set answered %s, want committed", engineAnswerText(answer))
	}
}

func (r *engineRig) mergePullRequest(t *testing.T, number int, base string) {
	t.Helper()
	ctx := context.Background()
	head := delivery.PullRequestHead{Repo: "acme/widgets", Number: number, HeadSHA: fmt.Sprintf("%040d", number),
		HeadRef: fmt.Sprintf("feature-%d", number), BaseRef: base, State: "merged", MergeCommitSHA: fmt.Sprintf("%039d9", number),
		IssueKey: &r.issue, AttributionSource: "link", AttributionReason: "a test link", AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)}
	if err := delivery.UpsertPullRequestHead(ctx, r.database.Pool, r.deps.Events, head); err != nil {
		t.Fatal(err)
	}
}

func (r *engineRig) unmet(t *testing.T) []engineevent.EngineCloseCondition {
	t.Helper()
	var unmet []engineevent.EngineCloseCondition
	if err := r.database.Pool.QueryRow(context.Background(), `select unmet from issue_close_basis where issue_key = $1`, r.issue).Scan(&unmet); err != nil {
		t.Fatal(err)
	}
	return unmet
}

func wantDeliveryCause(t *testing.T, unmet []engineevent.EngineCloseCondition, ref, cause string) {
	t.Helper()
	for _, condition := range unmet {
		if condition.Condition == "delivery" && condition.Ref == ref && condition.Cause != nil && *condition.Cause == cause {
			return
		}
	}
	t.Fatalf("the close basis is unmet on %+v, want delivery of %s unmet for %s", unmet, ref, cause)
}

func (r *engineRig) status(t *testing.T) string {
	t.Helper()
	var status string
	if err := r.database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, r.issue).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestAVerifiedCloseCommitsOnlyWhileTheBasisHolds(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	refused := rig.decide(t, uuid.NewString(), verifiedCloseDecision(0))
	if refused.Reason == nil || *refused.Reason != refusedCloseBasisUnmet {
		t.Fatalf("a close with no delivery set answered %s, want close_basis_unmet", engineAnswerText(refused))
	}
	if count := rig.countEvents(t, engineevent.EventIssueCloseBasis); count != 1 {
		t.Fatalf("%d issue.close_basis events after the refused close, want 1", count)
	}
	rig.approveVerification(t)
	rig.bindDeliverySet(t, 0, "no_repository_change")
	if answer := rig.decide(t, uuid.NewString(), verifiedCloseDecision(1)); answer.Reason == nil || *answer.Reason != refusedCloseBasisUnmet {
		t.Fatalf("a close of a delivery set with no repository change answered %s, want close_basis_unmet", engineAnswerText(answer))
	}
	wantDeliveryCause(t, rig.unmet(t), rig.issue, causeNoRepositoryChange)
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set repo = 'acme/widgets' where key = $1`, rig.issue); err != nil {
		t.Fatal(err)
	}
	rig.bindDeliverySet(t, 1, "repository", engineevent.EngineDeliveryPullRequest{Repo: "acme/widgets", Number: 7, TaskID: "t1"})
	if answer := rig.decide(t, uuid.NewString(), verifiedCloseDecision(2)); answer.Reason == nil || *answer.Reason != refusedCloseBasisUnmet {
		t.Fatalf("a close before the pull request merged answered %s, want close_basis_unmet", engineAnswerText(answer))
	}
	wantDeliveryCause(t, rig.unmet(t), "acme/widgets#7", causeNotMerged)
	rig.mergePullRequest(t, 7, "main")
	if answer := rig.decide(t, uuid.NewString(), verifiedCloseDecision(2)); answer.Reason == nil || *answer.Reason != refusedCloseBasisUnmet {
		t.Fatalf("a close of a merge into a base of a repository Dispatch cannot read answered %s, want close_basis_unmet", engineAnswerText(answer))
	}
	wantDeliveryCause(t, rig.unmet(t), "acme/widgets#7", causeRepositoryUnreadable)
	requireTaken(t, "set the protected bases", rig.asPerson(t, http.MethodPut, "/api/v2/repositories/acme/widgets/protected-bases",
		map[string]any{"base_refs": []string{"main"}}), http.StatusOK)
	if closed := rig.decide(t, uuid.NewString(), verifiedCloseDecision(2)); closed.Answer != "committed" {
		t.Fatalf("a close whose basis holds answered %s, want committed", engineAnswerText(closed))
	}
	if status := rig.status(t); status != "done" {
		t.Fatalf("the issue is %q after the committed close, want done", status)
	}
}

func TestTheDefaultBranchOfARepositoryDispatchReadsIsItsProtectedBase(t *testing.T) {
	t.Parallel()
	rig := newEngineRigReadingGitHub(t, "a2")
	rig.approveVerification(t)
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set repo = 'acme/widgets' where key = $1`, rig.issue); err != nil {
		t.Fatal(err)
	}
	rig.bindDeliverySet(t, 0, "repository",
		engineevent.EngineDeliveryPullRequest{Repo: "acme/widgets", Number: 7, TaskID: "t1"},
		engineevent.EngineDeliveryPullRequest{Repo: "acme/widgets", Number: 8, TaskID: "t2"})
	rig.mergePullRequest(t, 7, "main")
	rig.mergePullRequest(t, 8, "release")
	if answer := rig.decide(t, uuid.NewString(), verifiedCloseDecision(1)); answer.Reason == nil || *answer.Reason != refusedCloseBasisUnmet {
		t.Fatalf("a close with a merge into a branch that is not protected answered %s, want close_basis_unmet", engineAnswerText(answer))
	}
	unmet := rig.unmet(t)
	wantDeliveryCause(t, unmet, "acme/widgets#8", causeBaseNotProtected)
	for _, condition := range unmet {
		if condition.Ref == "acme/widgets#7" {
			t.Fatalf("the merge into the default branch the repository read names is unmet: %+v", condition)
		}
	}
}

func TestAnA2IssueClosesOnlyThroughItsArchitectsVerifiedClose(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	closing := rig.send(t, http.MethodPatch, "/api/v2/issues/"+rig.issue, engineArchitectToken, uuid.NewString(), map[string]any{"status": "done"})
	if code, _ := refusalOf(t, closing); closing.Code != http.StatusForbidden || code != apicode.StatusWriteNotPermitted.Name() {
		t.Fatalf("a session's plain close of an A2 issue: status=%d body=%s, want 403 %s", closing.Code, closing.Body.String(), apicode.StatusWriteNotPermitted.Name())
	}
	if status := rig.status(t); status == "done" {
		t.Fatal("the session's plain close closed the A2 issue")
	}
	a1 := newEngineRig(t, "")
	closed := a1.send(t, http.MethodPatch, "/api/v2/issues/"+a1.issue, engineArchitectToken, uuid.NewString(), map[string]any{"status": "done"})
	if closed.Code != http.StatusOK {
		t.Fatalf("the same session's plain close of an A1 issue: status=%d body=%s, want 200", closed.Code, closed.Body.String())
	}
}

func TestOnlyARequestThatCanChangeTheDeliveryObsoletesTheSet(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	rig.approveVerification(t)
	rig.bindDeliverySet(t, 0, "repository", engineevent.EngineDeliveryPullRequest{Repo: "acme/widgets", Number: 7, TaskID: "t1"})
	rig.decide(t, uuid.NewString(), requestDecision(1, sessionRequestAction(uuid.NewString(), "t1", "retro"),
		sessionRequestAction(uuid.NewString(), "t1", "merger")))
	if set := rig.record(t).DeliverySet; set == nil || set.Obsolete {
		t.Fatalf("the delivery set reads %+v after a retro and a merger request, want it current", set)
	}
	rig.decide(t, uuid.NewString(), requestDecision(2, sessionRequestAction(uuid.NewString(), "t1", "implementer")))
	if set := rig.record(t).DeliverySet; set == nil || !set.Obsolete {
		t.Fatalf("the delivery set reads %+v after an implementer request for its task, want it obsolete", set)
	}
}

func TestAReportIsCreditedOnlyToTheSessionItsCredentialProves(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	action := uuid.NewString()
	rig.decide(t, uuid.NewString(), requestDecision(0, sessionRequestAction(action, "t1", "implementer")))
	attempt, running := "claim-implementer:1", "running"
	rig.publish(t, issueRoleHolderSetEntry{Role: "architect", Session: brokerTestSession},
		issueRoleHolderSetEntry{Role: "implementer", Session: engineWorkerSession, RequestID: &action, Attempt: &attempt, State: &running})
	report := func(token string, actor any) map[string]any {
		t.Helper()
		body := map[string]any{"phase": "implement", "body": `{"summary":"done"}`, "session_request_id": action, "attempt": attempt,
			"outcome": "done", "evidence": map[string]any{"start_commit": nil, "end_commit": nil, "link": nil, "pull_requests": []any{}}}
		if actor != nil {
			body["actor"] = actor
		}
		request := rig.caller.presenting(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/handoffs", token, body)
		if token == sharedAgentToken {
			request = brokerRequest(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/handoffs", body, "Bearer "+sharedAgentToken, "")
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := rig.serve(request)
		requireTaken(t, "record the report", response, http.StatusCreated)
		return decodeBody[map[string]any](t, response)
	}
	if named := report(sharedAgentToken, map[string]any{"kind": "session", "id": engineWorkerSession}); named["credit"] != reportLate {
		t.Fatalf("a report naming the worker's session from a credential that proves none answered %v, want credit late", named)
	}
	if own := report(engineWorkerToken, nil); own["credit"] != reportCredited {
		t.Fatalf("the worker's own report answered %v, want credit credited", own)
	}
}

func TestACloseWhoseKeyARetryTookOverCommitsNothing(t *testing.T) {
	t.Parallel()
	rig := newEngineRig(t, "a2")
	ctx := context.Background()
	rig.approveVerification(t)
	if _, err := rig.database.Pool.Exec(ctx, `update issues set repo = 'acme/widgets' where key = $1`, rig.issue); err != nil {
		t.Fatal(err)
	}
	rig.bindDeliverySet(t, 0, "repository", engineevent.EngineDeliveryPullRequest{Repo: "acme/widgets", Number: 7, TaskID: "t1"})
	rig.mergePullRequest(t, 7, "main")
	requireTaken(t, "set the protected bases", rig.asPerson(t, http.MethodPut, "/api/v2/repositories/acme/widgets/protected-bases",
		map[string]any{"base_refs": []string{"main"}}), http.StatusOK)
	key := uuid.NewString()
	if _, err := rig.database.Pool.Exec(ctx, fmt.Sprintf(`
		create function take_over_the_close() returns trigger language plpgsql as $$
		begin
			update request_keys set attempt = attempt + 1 where idempotency_key = %q;
			return new;
		end $$;
		create trigger take_over_the_close after insert or update on issue_close_basis
			for each row execute function take_over_the_close();`, key)); err != nil {
		t.Fatal(err)
	}
	response := rig.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/work-record/decisions", engineArchitectToken, key, verifiedCloseDecision(1))
	if response.Code == http.StatusOK {
		t.Fatalf("a close whose key a retry took over answered %s, want no committed answer", response.Body.String())
	}
	if status := rig.status(t); status == "done" {
		t.Fatal("a close whose key a retry took over closed the issue")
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

func TestEachEngineRoutePublishesTheSchemaItsBodyIsHeldTo(t *testing.T) {
	t.Parallel()
	files, err := RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	for _, file := range files {
		if file.Version == int(apiV2) {
			if err := json.Unmarshal(file.Bytes, &document); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range []string{"EngineWorkDecisionRequest", "EngineDeliverySetRequest", "EngineProtectedBasesRequest"} {
		definition, err := engineevent.Definition(name)
		if err != nil {
			t.Fatal(err)
		}
		published, ok := document.Components.Schemas[name]
		if !ok {
			t.Fatalf("the v2 document publishes no %s", name)
		}
		want, err := json.Marshal(definition)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(comparableResult(t, published), comparableResult(t, want)) {
			t.Errorf("the v2 document publishes %s as %s, not the definition its body is held to, %s", name, published, want)
		}
	}
}
