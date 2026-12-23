package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// movedWriteCasesB are the cases of the census slice api-b: the api files named n through z, with
// owner.go, server.go, the project and settings routes and controller_rule.go, without the relay's.
var movedWriteCasesB = []movedWriteCase{
	{"api-b/1", nodeStateCheck},
	{"api-b/2", issuePlanCheck},
	{"api-b/3", issueStepCheck},
	{"api-b/4", resultRecordCheck},
	{"api-b/5", resultRetractionCheck},
	{"api-b/6", threadFollowerCheck},
	{"api-b/7", subscriptionCompletionCheck},
	{"api-b/8", unsubscribeCheck},
	{"api-b/9", userIssueStateCheck},
	{"api-b/10", userAgentStateCheck},
	{"api-b/11", issueMarkCheck},
	{"api-b/12", threadReadCheck},
	{"api-b/13", lensOnALensCheck},
	{"api-b/14", lensFindingCheck},
	{"api-b/15", riskCheck},
	{"api-b/16", pointerCheck},
	{"api-b/17", premortemConvertCheck},
	{"api-b/18", priorityCreateCheck},
	{"api-b/19", priorityPatchCheck},
	{"api-b/20", reviewCheck},
	{"api-b/21", approvalRequestCheck},
	{"api-b/22", planReviewCheck},
	{"api-b/23", statusChangePlanCheck},
	{"api-b/24", statusChangeStepCheck},
	{"api-b/25", statusChangeFinishCheck},
	{"api-b/26", projectControllerCheck},
	{"api-b/27", controllerDefaultAssigneeCheck},
	{"api-b/28", projectDefaultRepositoryCheck},
	{"api-b/29", projectGatedStepsCheck},
	{"api-b/30", controllerProvenSessionsCheck},
	{"api-b/31", controllerProjectPatchCheck},
	{"api-b/32", projectCreateCheck},
	{"api-b/33", legionSettingPutCheck},
	{"api-b/34", legionSettingDeleteCheck},
	{"api-b/37", carryCheck},
}

// sliceBProject is the project every case of this file files its issues in.
const sliceBProject = "SLB"

// sliceBServer is the server a case of this file seeds on, with an issue of sliceBProject that
// alice filed with a spec.
type sliceBServer struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	issue    string
	spec     string
}

func newSliceBServer(t *testing.T) sliceBServer {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, sliceBProject, "A moved write's check", "A spec.\n")
	return sliceBServer{handler: handler, database: database, deps: deps, served: served, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

// quiet waits out the writes the seeding left running: a document settlement or a detached run
// that queued behind the case's held lock would be a second waiter beside the write.
func (s sliceBServer) quiet(t *testing.T) {
	t.Helper()
	if s.served != nil {
		awaitBackgroundWrites(t, s.served)
	}
	waitOutOwedSettlements(t, s.database)
}

// write is a CheckCase.Write that serves request, built on the test's goroutine, on s's handler,
// and answers its status and refusal code, then each of left's reads of what the write left.
func (s sliceBServer) write(request *http.Request, left ...func(context.Context) string) func(context.Context) string {
	return func(ctx context.Context) string {
		response := httptest.NewRecorder()
		s.handler.ServeHTTP(response, request)
		return fmt.Sprintf("status=%d code=%s", response.Code, cmp.Or(refusalCode(response.Body.Bytes()), "none")) + reads(ctx, left)
	}
}

// reads answers each of left's reads, each after a space.
func reads(ctx context.Context, left []func(context.Context) string) string {
	answer := ""
	for _, read := range left {
		answer += " " + read(ctx)
	}
	return answer
}

// read answers name=<the one value statement reads> on s's pool, "none" for no row or a null, and
// the error in its place where the read fails.
func (s sliceBServer) read(name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var value *string
		err := s.database.Pool.QueryRow(ctx, statement, args...).Scan(&value)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || err == nil && value == nil:
			return name + "=none"
		case err != nil:
			return name + "=" + storetest.CheckErr(err)
		}
		return name + "=" + *value
	}
}

// count answers name=<how many rows statement reads> on s's pool, the error in its place where
// the read fails.
func (s sliceBServer) count(name, statement string, args ...any) func(context.Context) string {
	return func(ctx context.Context) string {
		var count int
		if err := s.database.Pool.QueryRow(ctx, `select count(*) from (`+statement+`) counted`, args...).Scan(&count); err != nil {
			return name + "=" + storetest.CheckErr(err)
		}
		return fmt.Sprintf("%s=%d", name, count)
	}
}

// now is the database's clock, which a read mark is held to.
func (s sliceBServer) now(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := s.database.Pool.QueryRow(context.Background(), `select now()`).Scan(&at); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return at.UTC().Truncate(time.Microsecond)
}

// invokeLens is the lens alice invokes of kind on the node on names, failing on anything but 201.
func (s sliceBServer) invokeLens(t *testing.T, on, kind string) lensInvoked {
	t.Helper()
	response := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/lenses",
		map[string]any{"on": on, "kind": kind}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("invoke a %s lens on %s: status=%d body=%s", kind, on, response.Code, response.Body.String())
	}
	return decodeBody[lensInvoked](t, response)
}

// bearerCheckRequest is the request bearerRequest serves, with the deployment's shared token,
// built for a case's write.
func bearerCheckRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// errorCodeOf is a direct call's error as a case's answer names it: an API refusal's code, else
// storetest.CheckErr's.
func errorCodeOf(err error) string {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return refusal.code.V1Name()
	}
	return storetest.CheckErr(err)
}

// running is a CheckCase.Change that runs statement in the holder's transaction.
func running(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// closingTheIssue is a Change that closes the issue key as a PATCH to done does.
func closingTheIssue(key string) func(context.Context, pgx.Tx) error {
	return running(`update issues set status = 'done', closed_at = now() where key = $1`, key)
}

// heldRow is the lock of the rows statement locks, a select ... for update, taken in the holder.
// The write waits for it in tries, so it names no hold statement.
func heldRow(statement string, args ...any) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{Take: running(statement, args...)}
}

// takingGone is a Change that takes the node target names to gone as the state route does
// (writeNodeState), with what stands under it, in the holder's transaction, which holds the
// issue's owner as that route's does.
func takingGone(issue string, target stateTarget) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		held, found, err := graphstore.ReadAnyNode(ctx, tx, target.end.kind, target.end.id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no node %s to take gone", target.address)
		}
		at, err := transactionNow(ctx, tx)
		if err != nil {
			return err
		}
		_, _, err = writeNodeState(ctx, tx, nodeStateWrite{
			issue: issue, target: target, state: graphstore.StateGone, who: held.MadeBy, at: at,
			allowed: func(graphstore.Node) error { return nil },
		})
		return err
	}
}

// nodeStateCheck: alice's move of a lens to overtaken waits for the issue's owner, whose holder, a
// person's gone of the lens, takes it gone meanwhile. The write finds the lens under the lock and
// refuses a gone node.
func nodeStateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	lens := s.invokeLens(t, "dispatch://"+s.issue+"/spec", "trade-off")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+nodePath("lens/"+lens.ID, "state"),
		map[string]any{"state": graphstore.StateOvertaken}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/1",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.read("state", `select state from graph_nodes where kind = $1 and id = $2`, graphstore.KindLens, lens.ID)),
		Change: takingGone(s.issue, lensTarget(lens)),
		Want:   "status=409 code=NODE_GONE state=gone",
	}
}

// issuePlanCheck: the daemon's plan of a run waits for the issue's owner, shared, whose holder, a
// daemon's plan of another issue, makes the plan's id part of that issue meanwhile. The store's
// write reads the node under the lock and refuses an id of another issue.
func issuePlanCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	other := createInteractionIssue(t, s.handler, sliceBProject, "Another run's issue", "A spec.\n")
	id := uuid.NewString()
	request := bearerCheckRequest(t, http.MethodPut, "/api/v1/issues/"+s.issue+"/plans/"+id, defaultPlanBody(daemonSessionOf(sliceBProject), 1))
	s.quiet(t)
	project, source, generation := sliceBProject, "default", int64(1)
	return s.database, storetest.CheckCase{
		Row:  "api-b/2",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldSharedStatement),
		Write: s.write(request, func(ctx context.Context) string {
			_, found, err := workflowstore.PlanOfIssue(ctx, s.database.Pool, s.issue, id)
			if err != nil {
				return "plan=" + storetest.CheckErr(err)
			}
			return fmt.Sprintf("plan=%t", found)
		}),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
				ID: id, Issue: other.Key, Project: &project, Source: &source, Generation: &generation,
				Tasks: []workflowstore.PlanTask{{ID: "default", Steps: defaultStepLine}},
			}, model.Actor{Kind: "session", ID: "legion-daemon:" + sliceBProject}, time.Now())
			return err
		},
		Want: "status=409 code=" + apicode.PlanOtherIssue.V1Name() + " plan=false",
	}
}

// issueStepCheck: the daemon's start of a step waits for the issue's owner, shared, whose holder,
// a daemon's record of another issue, makes the step's id part of that issue meanwhile. The
// store's write reads the node under the lock and refuses an id of another issue.
func issueStepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	other := createInteractionIssue(t, s.handler, sliceBProject, "Another run's issue", "A spec.\n")
	id := uuid.NewString()
	request := bearerCheckRequest(t, http.MethodPut, "/api/v1/issues/"+s.issue+"/steps/"+id, implementerStart(daemonSessionOf(sliceBProject)))
	s.quiet(t)
	project, task, kind, role, kindOfWork := sliceBProject, "default", "step", "implementer", "implementation"
	generation, place, started := int64(1), 2, stepStart
	return s.database, storetest.CheckCase{
		Row:  "api-b/3",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldSharedStatement),
		Write: s.write(request, func(ctx context.Context) string {
			steps, err := workflowstore.IssueSteps(ctx, s.database.Pool, s.issue)
			if err != nil {
				return "steps=" + storetest.CheckErr(err)
			}
			return fmt.Sprintf("steps=%d", len(steps))
		}),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
				ID: id, Issue: other.Key, Project: &project, Task: &task, Kind: &kind, Role: &role, Type: &kindOfWork,
				Generation: &generation, Place: &place, StartedAt: &started,
			}, model.Actor{Kind: "session", ID: "legion-daemon:" + sliceBProject}, time.Now())
			return err
		},
		Want: "status=409 code=" + apicode.StepOtherIssue.V1Name() + " steps=0",
	}
}

// resultRecordCheck: a child's implementer records a failed result against its parent's check and
// waits for both issues' owners, whose holder, a close of the child, closes it meanwhile. The
// record reads the issues under the locks and refuses a result of a check that runs before the
// merge on a closed issue.
func resultRecordCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	uploadDocument(t, s.handler, "/api/v1/issues/"+s.issue, "verification.md", twoChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sliceBProject, "title": "Child", "parent": s.issue, "force": true}, "alice"))
	holdRole(t, s.handler, child.Key, "implementer", "ses-implementer")
	body := resultBody("k1", "fail", headCommit, map[string]any{"failed": 2, "actor": map[string]any{"kind": "session", "id": "ses-implementer"}})
	request := bearerCheckRequest(t, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", body)
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/4",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(child.Key), store.OwnerHashHoldStatement),
		Write:  s.write(request, s.count("results", `select 1 from check_results where issue_key = $1`, child.Key)),
		Change: closingTheIssue(child.Key),
		Want:   "status=409 code=ISSUE_CLOSED results=0",
	}
}

// resultRetractionCheck: alice's retraction of a result waits for the check issue's owner, whose
// holder, another retraction, retracts the result meanwhile. The retraction reads the result's
// retractions under the lock and refuses a second one.
func resultRetractionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	uploadDocument(t, s.handler, "/api/v1/issues/"+s.issue, "verification.md", twoChecks)
	result := recordResultAsSession(t, s.handler, s.issue, "ses-recorder", resultBody("k1", "pass", headCommit, nil))
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/results/"+result.ID+"/retract",
		map[string]any{"reason": "The run used the wrong commit."}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/5",
		Form: "beginResultHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: s.write(request, s.read("reasons",
			`select string_agg(reason, '|') from check_result_retractions where result_id = $1`, result.ID)),
		Change: running(`insert into check_result_retractions (result_id, reason, session, actor)
			values ($1, 'Another session retracted it first.', 'ses-recorder', '{"kind":"session","id":"ses-recorder"}')`, result.ID),
		Want: "status=409 code=RESULT_RETRACTED reasons=Another session retracted it first.",
	}
}

// threadFollowerCheck: alice's follow of a comment's thread for session s3 waits for the comment's
// owner, whose holder, another follow, records s3 following the thread meanwhile. The follow reads
// s3's place in the thread under the lock, finds it following, and writes nothing.
func threadFollowerCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	root := createThreadComment(t, s.handler, s.issue, map[string]any{"body": "Who follows this thread?"}, "alice")
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/comments/"+root.ID+"/followers/s3", nil, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/6",
		Form: "beginCommentHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: s.write(request,
			s.count("follows", `select 1 from comment_thread_follows where comment_id = $1 and session_id = 's3'`, root.ID),
			s.count("added", `select 1 from events where issue_key = $1 and type = 'thread.follower_added'`, s.issue)),
		Change: running(`insert into comment_thread_follows (comment_id, session_id, follows, since)
			values ($1, 's3', true, clock_timestamp())`, root.ID),
		Want: "status=204 code=none follows=1 added=0",
	}
}

// subscriptionCompletionCheck: the completion of session s1's pending removal from the issue waits
// for the issue's owner, whose holder, another completion, answers the request meanwhile. The
// completion reads the request under the lock, finds it answered, and appends nothing.
func subscriptionCompletionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	ctx := context.Background()
	own, actor := issueOwner(s.issue), model.Actor{Kind: "user", ID: "alice"}
	topics := []string{"notifications.dispatch.issue." + s.issue}
	seed, err := s.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = seed.Rollback(ctx) }()
	request, err := s.served.appendEvent(ctx, seed, own.event("subscription.remove_requested", actor,
		subscriptionRemovedPayload{SessionID: "s1", By: actor, Topics: topics, Pending: true}))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	s.quiet(t)
	removed := s.count("removed", `select 1 from events where issue_key = $1 and type = 'subscription.removed'`, s.issue)
	return s.database, storetest.CheckCase{
		Row:  "api-b/7",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			event, err := s.served.completeSubscriptionRemoval(ctx, own, "s1", request.ID, actor)
			appended := "none"
			if event != nil {
				appended = event.Type
			}
			return fmt.Sprintf("err=%s event=%s %s", errorCodeOf(err), appended, removed(ctx))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := events.NewBroker().Append(ctx, tx, own.event("subscription.removed", actor,
				subscriptionRemovedPayload{SessionID: "s1", By: actor, Topics: topics, RequestEventID: request.ID}))
			return err
		},
		Want: "err=nil event=none removed=1",
	}
}

// unsubscribeCheck: alice's removal of session planner from the issue waits for the issue's owner,
// whose holder, another removal of the same session, appends its pending request meanwhile. The
// removal reads what is pending under the lock and takes that request as its own, so the issue
// holds one.
func unsubscribeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	topic := "notifications.dispatch.issue." + key + ".>"
	envoyURL, _ := newFakeListener(t, map[string][]string{"planner": {topic}}, nil)
	s := sliceBServer{handler: newSubscribersHandler(t, database, envoyURL), database: database}
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	s.quiet(t)
	actor := model.Actor{Kind: "user", ID: "alice"}
	return database, storetest.CheckCase{
		Row:  "api-b/8",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(key), store.OwnerHoldStatement),
		Write: s.write(request,
			s.count("requests", `select 1 from events where issue_key = $1 and type = 'subscription.remove_requested'`, key),
			s.count("removed", `select 1 from events where issue_key = $1 and type = 'subscription.removed'`, key)),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := events.NewBroker().Append(ctx, tx, issueOwner(key).event("subscription.remove_requested", actor,
				subscriptionRemovedPayload{SessionID: "planner", By: actor, Topics: []string{topic}, Pending: true}))
			return err
		},
		Want: "status=204 code=none requests=1 removed=1",
	}
}

// userIssueStateCheck: alice's write of her state on an issue, naming seq 1, waits for the owner of
// the issue's project, whose holder, a write from her other tab, stores her row at seq 5
// meanwhile. The write reads the row under the lock and refuses its seq as stale.
func userIssueStateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/me/issues/"+s.issue+"/state",
		map[string]any{"seq": 1, "pinned": true}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/9",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.ProjectOwner(sliceBProject), store.OwnerHoldStatement),
		Write:  s.write(request, s.issueState()),
		Change: running(`insert into user_issue_state (login, issue_key, pinned, seq) values ('alice', $1, false, 5)`, s.issue),
		Want:   "status=409 code=STATE_STALE row=seq:5,pinned:false",
	}
}

// issueState reads alice's row of user_issue_state for s's issue.
func (s sliceBServer) issueState() func(context.Context) string {
	return s.read("row", `select format('seq:%s,pinned:%s', seq, pinned::text) from user_issue_state where login = 'alice' and issue_key = $1`, s.issue)
}

// userAgentStateCheck: alice's read mark of session s1's conversation waits for her marks lock,
// whose holder, a write from her other tab, marks the conversation read through a later time
// meanwhile. The write's upsert keeps the greater mark, so the mark does not move back.
func userAgentStateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	now := s.now(t)
	earlier, later := now.Add(-2*time.Hour), now.Add(-time.Hour)
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/me/agents/s1/state",
		map[string]any{"read_through": earlier.Format(time.RFC3339Nano)}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/10",
		Form:   "beginHolding",
		Lock:   storetest.HeldKey(store.PersonMarksKey("alice", false)),
		Write:  s.write(request, s.read("kept", `select (read_through = $1)::text from user_agent_read where login = 'alice' and session_id = 's1'`, later)),
		Change: running(`insert into user_agent_read (login, session_id, read_through) values ('alice', 's1', $1)`, later),
		Want:   "status=200 code=none kept=true",
	}
}

// issueMarkCheck: alice's v2 mark of an issue, naming seq 1, waits for her marks lock, whose
// holder, a write from her other tab, stores her row at seq 5 meanwhile. The mark's step reads the
// row and refuses its seq as stale.
func issueMarkCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPatch, "/api/v2/me/marks/issue/"+s.issue,
		map[string]any{"seq": 1, "pinned": true}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/11",
		Form:   "beginHolding",
		Lock:   storetest.HeldKey(store.PersonMarksKey("alice", false)),
		Write:  s.write(request, s.issueState()),
		Change: running(`insert into user_issue_state (login, issue_key, pinned, seq) values ('alice', $1, false, 5)`, s.issue),
		Want:   "status=409 code=STATE_STALE row=seq:5,pinned:false",
	}
}

// threadReadCheck: alice's read mark of a thread she wrote in waits for the thread's owner, whose
// holder, a mark from her other tab, moves the mark past hers meanwhile. The write reads under the
// lock whether its mark moves, finds it would move back, and writes nothing.
func threadReadCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	root := createThreadComment(t, s.handler, s.issue, map[string]any{"body": "Ship it on Friday?"}, "alice")
	sessionComment(t, s.handler, "/api/v1/issues/"+s.issue+"/comments", map[string]any{"body": "Friday works.", "reply_to": root.ID})
	now := s.now(t)
	earlier, later := now.Add(-2*time.Hour), now.Add(-time.Hour)
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/me/threads/"+root.ID+"/read",
		map[string]any{"read_through": earlier.Format(time.RFC3339Nano)}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/12",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: s.write(request,
			s.read("kept", `select (read_through = $1)::text from user_threads where login = 'alice' and thread_id = $2`, later, root.ID),
			s.count("marks", `select 1 from events where type = 'user_thread_state.updated'`)),
		Change: running(`update user_threads set read_through = $3 where login = $1 and thread_id = $2`, "alice", root.ID, later),
		Want:   "status=204 code=none kept=true marks=0",
	}
}

// lensOnALensCheck: alice's lens invoked on a lens waits for the issue's owner, whose holder, a
// person's gone of that lens, takes it gone meanwhile. The write reads its parent again under the
// lock and refuses a gone one.
func lensOnALensCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	parent := s.invokeLens(t, "dispatch://"+s.issue+"/spec", "trade-off")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+"/lenses",
		map[string]any{"on": parent.Address, "kind": "trade-off"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/13",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.count("lenses", `select 1 from graph_nodes where kind = $1`, graphstore.KindLens)),
		Change: takingGone(s.issue, lensTarget(parent)),
		Want:   "status=409 code=NODE_GONE lenses=1",
	}
}

// underLens counts the nodes that stand under lens by a part_of tuple.
func (s sliceBServer) underLens(lens lensInvoked) func(context.Context) string {
	return s.count("under", `select 1 from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3`,
		graphstore.TuplePartOf, graphstore.KindLens, lens.ID)
}

// lensFindingCheck: alice's finding under a lens waits for the issue's owner, whose holder, a
// person's gone of the lens, takes it gone meanwhile. The write reads the lens again under the lock
// and refuses a gone one.
func lensFindingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	lens := s.invokeLens(t, "dispatch://"+s.issue+"/spec", "trade-off")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+nodePath(lens.Address, "findings"),
		map[string]any{"text": "A finding written as its lens is taken out."}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/14",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.underLens(lens)),
		Change: takingGone(s.issue, lensTarget(lens)),
		Want:   "status=409 code=NODE_GONE under=0",
	}
}

// riskCheck: alice's risk under a pre-mortem waits for the issue's owner, whose holder, a person's
// gone of the pre-mortem, takes it gone meanwhile. The write reads the lens again under the lock
// and refuses a gone one.
func riskCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	premortem := s.invokeLens(t, "dispatch://"+s.issue+"/spec", graphstore.LensKindPreMortem)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+"/risks", map[string]any{
		"lens": premortem.Address, "heading": "A risk written as its lens is taken out",
		"early_warning": "The lens reads gone", "prevention": "The write reads its lens again",
	}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/15",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.underLens(premortem)),
		Change: takingGone(s.issue, lensTarget(premortem)),
		Want:   "status=409 code=NODE_GONE under=0",
	}
}

// pointerCheck: alice's retarget of a lens's kind waits for the issue's owner, whose holder, a
// person's gone of the lens, takes it gone meanwhile. The write finds the lens under the lock and
// refuses a gone node.
func pointerCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	lens := s.invokeLens(t, "dispatch://"+s.issue+"/spec", "trade-off")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+nodePath("lens/"+lens.ID, "pointers"), map[string]any{
		"kind": graphstore.TupleHasKind, "action": pointerRetarget, "from": "trade-off", "to": "botec",
	}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/16",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.read("state", `select state from graph_nodes where kind = $1 and id = $2`, graphstore.KindLens, lens.ID)),
		Change: takingGone(s.issue, lensTarget(lens)),
		Want:   "status=409 code=NODE_GONE state=gone",
	}
}

// premortemConvertCheck: alice's conversion of a pre-mortem document waits for the issue's owner,
// whose holder retires the document meanwhile. The conversion reads the document under the lock
// and refuses a retired one that no conversion moved.
func premortemConvertCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	capture := readPremortemCapture(t)
	document := uploadDocument(t, s.handler, "/api/v1/issues/"+s.issue, "wait-premortem.md", capture.Document.Markdown)
	entries := make([]PremortemEntry, len(capture.Risks))
	for index, risk := range capture.Risks {
		entries[index] = PremortemEntry{Risk: risk.Index, Checks: []string{}, Reason: "No check covers this risk."}
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+"/artifacts/"+document.Artifact.Slug+"/premortem-convert",
		map[string]any{"prevented_by": entries}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/17",
		Form:   "beginHoldingAndLock",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.count("lenses", `select 1 from graph_nodes where kind = $1`, graphstore.KindLens)),
		Change: running(`insert into artifact_retirements (artifact_id) values ($1::uuid)`, document.Artifact.ID),
		Want:   "status=400 code=ARTIFACT_INPUT lenses=0",
	}
}

// priorityPlace answers place=<where priority id stands in the one order beside other>.
func (s sliceBServer) priorityPlace(id, other string) func(context.Context) string {
	return s.read("place", `
		select case when mine.key > theirs.key then 'after' when mine.key = theirs.key then 'same' else 'before' end
		from (select attributes->>'rank' collate "C" as key from priority_nodes where id = $1) mine,
			(select attributes->>'rank' collate "C" as key from priority_nodes where id = $2) theirs`, id, other)
}

// priorityCreateCheck: alice's new priority waits for the order's allocation lock, whose holder,
// another create, writes a priority last in the order meanwhile. The create reads the last key
// under the lock and takes the place after it.
func priorityCreateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "fresh-priority", "title": "Fresh priority"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:   "api-b/18",
		Form:  "beginHolding",
		Lock:  storetest.HeldKey(prioritystore.RankAllocationKey()),
		Write: s.write(request, s.priorityPlace("fresh-priority", "held-priority")),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			order, err := prioritystore.RankAt(ctx, tx, "held-priority")
			if err != nil {
				return err
			}
			return prioritystore.Create(ctx, tx, "held-priority", prioritystore.Attributes{Title: "Held priority", Rank: order},
				model.Actor{Kind: "user", ID: "bob"}, time.Now().UTC())
		},
		Want: "status=201 code=none place=after",
	}
}

// priorityPatchCheck: alice's rename and move of a priority, naming the title her edit began from,
// tries the order's allocation lock, finds it held by another move, and waits for it before her
// next attempt; that holder renames the priority meanwhile. The attempt reads the priority under
// its row lock and refuses a title her edit did not begin from.
func priorityPatchCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	for _, priority := range []map[string]any{{"id": "alpha", "title": "Alpha"}, {"id": "beta", "title": "Beta"}} {
		if created := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/priorities", priority, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create priority %v: status=%d body=%s", priority["id"], created.Code, created.Body.String())
		}
	}
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/priorities/alpha", map[string]any{
		"title": "Alpha renamed", "expected": map[string]any{"title": "Alpha"}, "rank": map[string]any{"after": "beta"},
	}, "alice")
	s.quiet(t)
	renamed := "Alpha as bob named it"
	return s.database, storetest.CheckCase{
		Row:   "api-b/19",
		Form:  "beginHolding",
		Lock:  storetest.HeldKey(prioritystore.RankAllocationKey()),
		Write: s.write(request, s.read("title", `select attributes->>'title' from priority_nodes where id = 'alpha'`)),
		Change: func(ctx context.Context, tx pgx.Tx) error {
			return prioritystore.SetAttributes(ctx, tx, "alpha", prioritystore.AttributesPatch{Title: &renamed},
				model.Actor{Kind: "user", ID: "bob"}, time.Now().UTC())
		},
		Want: "status=409 code=PRIORITY_CHANGED title=" + renamed,
	}
}

// reviews counts the reviews of the document id.
func (s sliceBServer) reviews(id string) func(context.Context) string {
	return s.count("reviews", `select 1 from artifact_reviews where artifact_id = $1`, id)
}

// reviewCheck: alice's approval of the spec waits for the issue's owner, whose holder closes the
// issue meanwhile. The review reads the issue under the lock and refuses a closed one.
func reviewCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+s.spec+"/reviews", map[string]any{"state": "approved"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/20",
		Form:   "beginArtifactHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.reviews(s.spec)),
		Change: closingTheIssue(s.issue),
		Want:   "status=409 code=ISSUE_CLOSED reviews=0",
	}
}

// approvalRequestCheck: a session's approval request of the spec waits for the issue's owner, whose
// holder closes the issue meanwhile. The request reads the issue under the lock and refuses a
// closed one.
func approvalRequestCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := bearerCheckRequest(t, http.MethodPost, "/api/v1/artifacts/"+s.spec+"/approval-requests",
		map[string]any{"summary": "Caps retries at three attempts.", "actor": sessionActor()})
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/21",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.count("asks", `select 1 from asks where issue_key = $1`, s.issue)),
		Change: closingTheIssue(s.issue),
		Want:   "status=409 code=ISSUE_CLOSED asks=0",
	}
}

// planReviewCheck: a session's plan review of the issue's plan waits for the issue's owner, whose
// holder closes the issue meanwhile. The review reads the issue under the lock and refuses a closed
// one.
func planReviewCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	plan := uploadDocument(t, s.handler, "/api/v1/issues/"+s.issue, "plan.md", "# Plan\n\nOne task.\n")
	request := bearerCheckRequest(t, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
		map[string]any{"actor": sessionActor(), "version": plan.Version.Number})
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/22",
		Form:   "beginArtifactHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request, s.reviews(plan.Artifact.ID)),
		Change: closingTheIssue(s.issue),
		Want:   "status=409 code=ISSUE_CLOSED reviews=0",
	}
}

// statusChangePlanCheck: alice's dry run of a status change to done waits for the issue's owner,
// whose holder closes the issue meanwhile. The plan reads the issue under the lock and refuses done
// on a closed issue. The dry run answers the plan its locked read made, which a write would then
// run, so no step's own check of the issue stands between the plan's check and the answer.
func statusChangePlanCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+s.issue+"/status-change",
		map[string]any{"status": "done", "dry_run": true}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/23",
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write:  s.write(request),
		Change: closingTheIssue(s.issue),
		Want:   "status=409 code=ISSUE_CLOSED",
	}
}

// statusChangeStepCheck: the step of a status change that sent expected_sequence, planned once the
// plan's locked read found the issue at that sequence, waits for the issue's owner, whose holder,
// another writer of the issue, appends an event on it meanwhile. The step reads the issue's events
// under the lock and refuses a call whose issue changed.
func statusChangeStepCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	ctx := context.Background()
	var sequence int64
	var status string
	if err := s.database.Pool.QueryRow(ctx, `select last_seq, status from issues where key = $1`, s.issue).Scan(&sequence, &status); err != nil {
		t.Fatal(err)
	}
	change := statusChange{status: "backlog", expectedSeq: &sequence}
	writer := parentStatusRuleWriter()
	plan, err := s.served.planStatusChange(ctx, s.issue, change, writer, nil)
	if err != nil {
		t.Fatalf("plan the status change: %v", err)
	}
	run := &statusChangeRun{server: s.served, key: s.issue, change: change, writer: writer, callerName: "Dispatch", outliving: ctx}
	s.quiet(t)
	stands := s.read("status", `select status from issues where key = $1`, s.issue)
	actor := model.Actor{Kind: "user", ID: "bob"}
	return s.database, storetest.CheckCase{
		Row:  "api-b/24",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			ran, err := run.steps(ctx, plan.steps)
			return fmt.Sprintf("err=%s ran=%d %s", errorCodeOf(err), len(ran), stands(ctx))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := events.NewBroker().Append(ctx, tx, issueOwner(s.issue).event("subscription.remove_requested", actor,
				subscriptionRemovedPayload{SessionID: "s1", By: actor, Topics: []string{"notifications.dispatch.issue." + s.issue}, Pending: true}))
			return err
		},
		Want: "err=ISSUE_CHANGED ran=0 status=" + status,
	}
}

// statusChangeFinishCheck: the finish of a keyed status change, which writes the comment on the
// issue and the call's finished mark, waits for the issue's owner, whose holder, a repeat of the
// request past its lease, takes the request key over meanwhile. The finish's mark is scoped to its
// own attempt, so it refuses, and the comment rolls back with it.
func statusChangeFinishCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	if _, err := s.database.Pool.Exec(context.Background(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ('alice', 'finish-key', 'digest', 'POST', '/api/v1/issues/' || $1 || '/status-change')`, s.issue); err != nil {
		t.Fatal(err)
	}
	run := &statusChangeRun{server: s.served, key: s.issue, writer: parentStatusRuleWriter(), callerName: "Dispatch", outliving: context.Background(), pointed: true}
	s.quiet(t)
	left := []func(context.Context) string{
		s.count("comments", `select 1 from comments where issue_key = $1 and author->>'id' = $2`, s.issue, parentStatusRuleActor.ID),
		s.read("finished", `select recovery->>'finished' from request_keys where login = 'alice' and idempotency_key = 'finish-key'`),
	}
	return s.database, storetest.CheckCase{
		Row:  "api-b/25",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(s.issue), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			keyed := context.WithValue(ctx, requestKeyClaimKey{}, requestKeyClaim{login: "alice", key: "finish-key", attempt: 1})
			err := run.finishOnce(keyed, model.Issue{Key: s.issue}, "Dispatch changed the issues below.")
			return "err=" + errorCodeOf(err) + reads(ctx, left)
		},
		Change: running(`update request_keys set attempt = 2, leased_at = now() where login = 'alice' and idempotency_key = 'finish-key'`),
		Want:   "err=" + apicode.KeyInFlight.V1Name() + " comments=0 finished=none",
	}
}

// projectControllerCheck: alice's clear of the project's controller waits for the project's owner,
// whose holder, another clear, clears the binding meanwhile. The clear reads the binding under the
// lock, finds it as asked, and writes nothing.
func projectControllerCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	if _, err := s.database.Pool.Exec(context.Background(), `
		insert into project_controllers (project_key, session, status_session, written_at, publication_revision, published_session, published_status_session)
		values ($1, 'ses-controller', 'ses-controller', now(), 1, 'ses-controller', 'ses-controller')`, sliceBProject); err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodPut, controllerAPIPath(sliceBProject), map[string]any{"session": nil}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/26",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.ProjectOwner(sliceBProject), store.OwnerHoldStatement),
		Write: s.write(request,
			s.read("session", `select session from project_controllers where project_key = $1`, sliceBProject),
			s.count("changes", `select 1 from events where project_key = $1 and type = $2`, sliceBProject, projectControllerChanged)),
		Change: running(`update project_controllers set session = null, status_session = null where project_key = $1`, sliceBProject),
		Want:   "status=200 code=none session=none changes=0",
	}
}

// controllerSettingCheck: the project's registered controller's write of a setting of its own
// project, which the controller rule admitted, waits for the project's owner, whose holder, the
// daemon's publication of another controller, replaces the binding meanwhile. The write reads the
// binding again before it commits (recheckAdmittedController) and refuses it. setting reads the
// value the write would change, which stands as it was.
func controllerSettingCheck(t *testing.T, row, method, path string, body any, setting string) (*store.Store, storetest.CheckCase) {
	rig := newControllerAPIRig(t, testServerOptions{})
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), 1)
	s := sliceBServer{handler: rig.handler, database: rig.database, served: rig.served}
	request := rig.caller.presenting(t, method, path, "controller", body)
	s.quiet(t)
	stands := s.read("setting", `select `+setting+`::text from projects where key = $1`, brokerTestProject)
	return rig.database, storetest.CheckCase{
		Row:    row,
		Form:   "beginHolding",
		Lock:   storetest.HeldOwner(store.ProjectOwner(brokerTestProject), store.OwnerHoldStatement),
		Write:  s.write(request, stands),
		Change: running(`update project_controllers set session = 'replacement-controller-session' where project_key = $1`, brokerTestProject),
		Want:   "status=403 code=OAUTH_SCOPE_REQUIRED " + stands(context.Background()),
	}
}

func controllerDefaultAssigneeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	return controllerSettingCheck(t, "api-b/27", http.MethodPut, "/api/v1/projects/"+brokerTestProject+"/default-assignee",
		map[string]any{"assignee": brokerTestPerson}, "default_assignee")
}

func controllerProvenSessionsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	return controllerSettingCheck(t, "api-b/30", http.MethodPut, "/api/v1/projects/"+brokerTestProject+"/proven-sessions", nil, "proven_sessions")
}

func controllerProjectPatchCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	return controllerSettingCheck(t, "api-b/31", http.MethodPatch, "/api/v2/projects/"+brokerTestProject,
		map[string]any{"default_assignee": brokerTestPerson}, "default_assignee")
}

// projectDefaultRepositoryCheck: alice's write of the project's default repository waits for the
// project's owner, whose holder, another person's write, stores the same repository meanwhile.
// The write's update names `default_repo is distinct from` the value, so it changes nothing and
// appends no event.
func projectDefaultRepositoryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/projects/"+sliceBProject+"/default-repository",
		map[string]any{"repo": "acme/widgets"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/28",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.ProjectOwner(sliceBProject), store.OwnerHoldStatement),
		Write: s.write(request,
			s.read("repo", `select default_repo from projects where key = $1`, sliceBProject),
			s.projectUpdates()),
		Change: running(`update projects set default_repo = 'acme/widgets' where key = $1`, sliceBProject),
		Want:   "status=200 code=none repo=acme/widgets updates=0",
	}
}

// projectUpdates counts sliceBProject's project.updated events.
func (s sliceBServer) projectUpdates() func(context.Context) string {
	return s.count("updates", `select 1 from events where project_key = $1 and type = 'project.updated'`, sliceBProject)
}

// projectGatedStepsCheck: the deployment's publish of the project's gated steps waits for the
// project's owner, whose holder, another publish, stores the same list meanwhile. The publish
// reads the project under the lock, and its update names `gated_steps is distinct from` the list,
// so it changes nothing and appends no event.
func projectGatedStepsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := bearerCheckRequest(t, http.MethodPut, "/api/v1/projects/"+sliceBProject+"/gated-steps",
		map[string]any{"steps": []string{"spec"}, "actor": sessionActor()})
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/29",
		Form: "beginHolding",
		Lock: storetest.HeldOwner(store.ProjectOwner(sliceBProject), store.OwnerHoldStatement),
		Write: s.write(request,
			s.read("steps", `select array_to_string(gated_steps, ',') from projects where key = $1`, sliceBProject),
			s.projectUpdates()),
		Change: running(`update projects set gated_steps = array['spec'] where key = $1`, sliceBProject),
		Want:   "status=200 code=none steps=spec updates=0",
	}
}

// projectCreateCheck: alice's create of project NEWP finds project_rank_orders held, as the
// delivery-rank cutover holds it, and waits for the table outside its transaction; the cutover
// stores a row for NEWP meanwhile. The next attempt reads the key under the table's lock and
// refuses it as held.
func projectCreateCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s := newSliceBServer(t)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "NEWP", "name": "NEWP"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/32",
		Form:   "RunHolding",
		Lock:   heldRow(`lock table project_rank_orders in access exclusive mode`),
		Write:  s.write(request, s.count("projects", `select 1 from projects where key = 'NEWP'`)),
		Change: running(`insert into project_rank_orders (project_key) values ('NEWP')`),
		Want:   "status=409 code=PROJECT_EXISTS projects=0",
	}
}

// legionSetting is a server whose project holds bob's Legion setting, and the row lock a write of
// it waits for, held as another write of the setting holds it.
func legionSetting(t *testing.T) (sliceBServer, storetest.HeldWaitLock) {
	s := newSliceBServer(t)
	if _, err := legion.PutSettings(context.Background(), s.database.Pool, sliceBProject, "http://daemon-a.example:8080",
		model.Actor{Kind: "user", ID: "bob"}); err != nil {
		t.Fatal(err)
	}
	return s, heldRow(`select 1 from legion_settings where project = $1 for update`, sliceBProject)
}

// legionSettingPutCheck: alice's write of the project's Legion daemon finds the setting's row held
// by a delete of the setting, and waits for the row outside her transaction; the delete commits
// meanwhile. Her next attempt reads the setting under its row lock, finds none, and writes the
// first setting in her name.
func legionSettingPutCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s, lock := legionSetting(t)
	request := newDispatchRequest(t, http.MethodPut, "/api/v1/projects/"+sliceBProject+"/legion/daemon",
		map[string]any{"state_url": "http://daemon-b.example:8080"}, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:  "api-b/33",
		Form: "writeSettingRows",
		Lock: lock,
		Write: s.write(request,
			s.read("setting", `select state_url from legion_settings where project = $1`, sliceBProject),
			s.read("by", `select created_by->>'id' from legion_settings where project = $1`, sliceBProject)),
		Change: running(`delete from legion_settings where project = $1`, sliceBProject),
		Want:   "status=200 code=none setting=http://daemon-b.example:8080 by=alice",
	}
}

// legionSettingDeleteCheck: alice's delete of the project's Legion daemon finds the setting's row
// held by another delete, and waits for the row outside her transaction; the other delete commits
// meanwhile. Her next attempt reads the setting under its row lock, finds none, and answers so.
func legionSettingDeleteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	s, lock := legionSetting(t)
	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/projects/"+sliceBProject+"/legion/daemon", nil, "alice")
	s.quiet(t)
	return s.database, storetest.CheckCase{
		Row:    "api-b/34",
		Form:   "writeSettingRows",
		Lock:   lock,
		Write:  s.write(request, s.read("setting", `select state_url from legion_settings where project = $1`, sliceBProject)),
		Change: running(`delete from legion_settings where project = $1`, sliceBProject),
		Want:   "status=404 code=NOT_FOUND setting=none",
	}
}

// carryCheck: the agent's edit that puts X's approved text back, which the carry would approve in
// the person's name, waits for the lock of the list of terms of the root X stands under, the last
// step of its live write's hold; the holder moves Y out of the root meanwhile. Y's definition of
// zephyr, which the list kept before X's, then leaves the list, so the gate (carryBreaksForm),
// which reads the list under the lock, finds no second definition in X's version, and the carry
// approves it.
func carryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{specRoots: "ACME-1", settle: 20 * time.Millisecond})
	tree := seedSpecFormTree(t, handler, database, deps)
	y := createFormIssue(t, handler, tree.root, "Defines zephyr", specWithTerms(termLine("zephyr", "The west wind of one valley.")))
	approveFormDocument(t, handler, y.PrimaryArtifactID)
	x := createFormIssue(t, handler, tree.outside, "Approved first", specWithTerms(termLine("zephyr", "The warm wind of one harbour.")))
	reviewDocument(t, handler, x.PrimaryArtifactID, "alice", "approved", "")
	reparentFormIssue(t, handler, x.Key, tree.root)
	agentEdit(t, handler, x.PrimaryArtifactID, 2, replaceOp("one harbour", "a harbour"))
	request := bearerCheckRequest(t, http.MethodPost, "/api/v1/artifacts/"+x.PrimaryArtifactID+"/edits",
		map[string]any{"actor": sessionActor(), "ops": []map[string]string{replaceOp("a harbour", "one harbour")}})
	s := sliceBServer{handler: handler, database: database, served: served}
	s.quiet(t)
	return database, storetest.CheckCase{
		Row:  "api-b/37",
		Form: "LiveWriteReservation",
		Lock: storetest.HeldKey(specTermsKey(tree.root)),
		Write: s.write(request, s.read("approved",
			`select string_agg(version::text, ',' order by version) from artifact_reviews where artifact_id = $1 and state = 'approved'`, x.PrimaryArtifactID)),
		Change: running(`update issues set parent_key = null where key = $1`, y.Key),
		Want:   "status=200 code=none approved=1,3",
	}
}
