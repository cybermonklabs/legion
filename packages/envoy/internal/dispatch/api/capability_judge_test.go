package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// stubJudge is a route's judge that answers what a case sets and counts its calls. Where reads is
// set it reads on its queryer first, as a judge whose first rule reads the row, and answers that
// read's failure.
type stubJudge struct {
	calls   int
	last    ruleStep
	atCall  *ruleAtCall
	refusal error
	reads   bool
}

func (judge *stubJudge) judge(_ *server, ctx context.Context, q queryer, _ ruleCaller, step ruleStep) (*ruleAtCall, error) {
	judge.calls++
	judge.last = step
	if judge.reads {
		var one int
		if err := q.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
			return nil, err
		}
	}
	return judge.atCall, judge.refusal
}

// TestJudgeStepRunsTheChecksInTheCallsOrder: judgeStep holds a planned step to the checks its call
// meets, in the order the call meets them, on one read-only transaction: a refusal of an earlier
// check is the step's denial however the target stands, a target the caller cannot read is at-call
// TARGET_NOT_READABLE alike whether it is missing, unreadable, closed or deleted, and the route's
// judge runs only for a step every earlier check passes. Where the call reads such a target only
// inside its handler (an existing row of a project the caller does not read, a document its handler
// reads by its id), the judge runs on a queryer that reads nothing: a refusal it makes before its
// first read is the step's denial, as the handler makes it first, and one after a read is the
// target's verdict. A path id that is no id costs the transaction no failed statement.
func TestJudgeStepRunsTheChecksInTheCallsOrder(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const readOnly = "a-read-only-token"
	rig.broker.Says(readOnly, readOnlyToken(rig.caller.jkt))
	open := rig.issue(t, brokerTestProject, "An open issue", nil)
	private := rig.issue(t, privateTestProject, "A private issue", nil)
	closed := rig.issue(t, privateTestProject, "A closed private issue", nil)
	deleted := emptyDocument(t, rig.handler, private, "Deleted notes").ID
	markDeleted(t, rig.database, deleted, 1)
	closeIssue(t, rig.handler, closed)
	rig.makePrivate(t)

	routes := map[string]*apiRoute{}
	for _, route := range rig.served.routes() {
		routes[route.Method+" "+route.Pattern] = &route
	}
	planned := func(name string, values stepPath, body string) plannedStep {
		route, mounted := routes[name]
		if !mounted {
			t.Fatalf("the table mounts no %s", name)
		}
		return plannedStep{route: route, path: route.Pattern, values: values, body: []byte(body)}
	}

	ctx := context.Background()
	var capability *http.Request
	withAPIVersion(apiV2, func(_ http.ResponseWriter, r *http.Request) { capability = r })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v2/me/capability-checks", nil))
	tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the check's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	callerOf := func(name string, request *http.Request) ruleCaller {
		caller, err := rig.served.callerOf(request)
		if err != nil {
			t.Fatalf("resolve %s: %v", name, err)
		}
		if caller, err = caller.withViewer(ctx, tx); err != nil {
			t.Fatalf("read the projects %s reads: %v", name, err)
		}
		return caller
	}
	const path = "/api/v2/me/capability-checks"
	readOnlyCaller := callerOf("the read-only token", rig.caller.presenting(t, http.MethodPost, path, readOnly, nil))
	scoped := callerOf("the token that names its own project", rig.caller.presenting(t, http.MethodPost, path, scopedToken, nil))
	outsider := callerOf("a person who does not read the private project", withPerson(brokerRequest(t, http.MethodPost, path, nil, "", ""), "bob"))
	owner := callerOf("the private project's owner", withPerson(brokerRequest(t, http.MethodPost, path, nil, "", ""), brokerTestPerson))

	judge := &stubJudge{}
	verdictOf := func(what string, caller ruleCaller, step plannedStep) capabilityStepAnswer {
		t.Helper()
		verdict, err := rig.served.judgeStep(ctx, tx, capability, caller, step, judge.judge)
		if err != nil {
			t.Fatalf("%s: judgeStep failed: %v", what, err)
		}
		return verdict
	}
	expect := func(what string, got, want capabilityStepAnswer) {
		t.Helper()
		if got != want {
			t.Errorf("%s: the step is %+v, want %+v", what, got, want)
		}
	}
	const patch, upload, edits, commentEdit = "PATCH /api/v2/issues/{key}", "POST /api/v2/issues/{key}/artifacts", "POST /api/v2/artifacts/{id}/edits", "PATCH /api/v2/comments/{id}"
	title := `{"title":"A new title"}`
	outsideScope := deniedStep(handlerRefusal{code: apicode.ProjectScope.Name(),
		message: fmt.Sprintf("this request's credential names project %s, and this write resolves to no project", brokerTestProject)})

	expect("a read-only token about a missing issue",
		verdictOf("read-only", readOnlyCaller, planned(patch, stepPath{"key": missingIssue}, title)),
		deniedStep(handlerRefusal{code: apicode.ReadOnlyToken.Name(), message: theReadOnlyRefusal}))
	expect("a token that names its own project about a missing issue",
		verdictOf("scoped", scoped, planned(patch, stepPath{"key": missingIssue}, title)), outsideScope)
	expect("a person about a missing issue",
		verdictOf("missing", outsider, planned(patch, stepPath{"key": missingIssue}, title)), unreadableTargetStep())
	expect("a person about an issue of a project they do not read",
		verdictOf("unreadable", outsider, planned(patch, stepPath{"key": private}, title)), unreadableTargetStep())
	if judge.calls != 1 {
		t.Errorf("the route's judge ran %d times, want once: for the issue of a project the caller does not read, which its call reads inside its handler, and for no step an earlier check ended", judge.calls)
	}

	refusedBody := `{"title":5}`
	expect("a body the decoder refuses, on a target outside the token's project",
		verdictOf("scoped refused body", scoped, planned(patch, stepPath{"key": private}, refusedBody)), outsideScope)
	if got := verdictOf("refused body", scoped, planned(patch, stepPath{"key": open}, refusedBody)); got.Verdict != verdictAtCall ||
		got.Reason != reasonInputRefused || got.Input != "title" || got.Code != apicode.InvalidJSON.Name() || got.Message == "" {
		t.Errorf("a body the decoder refuses, within the token's project: the step is %+v, want at-call INPUT_REFUSED %s naming title",
			got, apicode.InvalidJSON.Name())
	}

	uploadBody := `{"name":"more.md","content":"# More"}`
	missingUpload := verdictOf("upload to a missing issue", outsider, planned(upload, stepPath{"key": missingIssue}, uploadBody))
	expect("an upload to a missing issue", missingUpload, unreadableTargetStep())
	expect("an upload to a closed issue of a project the caller does not read",
		verdictOf("upload closed", outsider, planned(upload, stepPath{"key": closed}, uploadBody)), missingUpload)
	expect("an upload to an open issue of a project the caller does not read",
		verdictOf("upload open", outsider, planned(upload, stepPath{"key": private}, uploadBody)), missingUpload)
	expect("an upload to a closed issue of a project the caller reads",
		verdictOf("upload closed owner", owner, planned(upload, stepPath{"key": closed}, uploadBody)),
		deniedStep(handlerRefusal{code: apicode.IssueClosed.Name(), message: "issue is closed"}))
	if judge.calls != 1 {
		t.Errorf("the route's judge ran %d times, want only the once above: an upload's issue is read at its layer", judge.calls)
	}

	edit := `{"ops":[]}`
	expect("a path id that is no id",
		verdictOf("no id", outsider, planned(edits, stepPath{"id": "not-a-uuid"}, edit)), unreadableTargetStep())
	expect("a path id that is no id, from a token that names its own project",
		verdictOf("scoped no id", scoped, planned(commentEdit, stepPath{"id": "not-a-uuid"}, `{"body":"Edited."}`)), outsideScope)
	var one int
	if err := tx.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
		t.Fatalf("the check's transaction after a path id that is no id: %v, want it usable", err)
	}
	missingDocument := verdictOf("missing document", outsider, planned(edits, stepPath{"id": "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"}, edit))
	expect("a document no row holds", missingDocument, unreadableTargetStep())
	expect("a deleted document of a project the caller does not read",
		verdictOf("deleted document", outsider, planned(edits, stepPath{"id": deleted}, edit)), missingDocument)
	if judge.calls != 4 {
		t.Errorf("the route's judge ran %d times, want 4: the three documents above, which the edit's handler reads by its id, as well", judge.calls)
	}

	judge.calls, judge.refusal = 0, errorf(apicode.ActorSessionMismatch, "the actor names another session")
	expect("a refusal the route's judge makes before its first read, on an issue the caller does not read",
		verdictOf("judge refuses before reading", outsider, planned(patch, stepPath{"key": private}, title)),
		deniedStep(handlerRefusal{code: apicode.ActorSessionMismatch.Name(), message: "the actor names another session"}))
	expect("that refusal on a missing issue, which its call answers before its handler's rules",
		verdictOf("judge refuses, missing issue", outsider, planned(patch, stepPath{"key": missingIssue}, title)), unreadableTargetStep())
	judge.reads = true
	expect("a refusal the route's judge makes after a read, on an issue the caller does not read",
		verdictOf("judge reads first", outsider, planned(patch, stepPath{"key": private}, title)), unreadableTargetStep())
	if judge.calls != 2 {
		t.Errorf("the route's judge ran %d times, want twice: for the unreadable issue alone", judge.calls)
	}
	judge.calls, judge.refusal, judge.reads = 0, nil, false

	judge.refusal = errorf(apicode.IssueClosed, "issue is closed")
	expect("a refusal of the route's judge",
		verdictOf("judge refuses", owner, planned(patch, stepPath{"key": open}, title)),
		deniedStep(handlerRefusal{code: apicode.IssueClosed.Name(), message: "issue is closed"}))
	if judge.calls != 1 || judge.last.path.PathValue("key") != open || judge.last.decoded == nil || !judge.last.decoded.bodyRead {
		t.Errorf("the route's judge ran %d times, last on %+v, want once, on the step's key and decoded body", judge.calls, judge.last)
	}
	judge.refusal, judge.atCall = nil, ruleAtCallOf(apicode.PreconditionFailed, "the document's text moved", refuseClosed)
	expect("a rule the judge cannot judge",
		verdictOf("judge at call", owner, planned(patch, stepPath{"key": open}, title)),
		atCallStep(ruleAtCallOf(apicode.PreconditionFailed, "the document's text moved", refuseClosed)))
	judge.atCall = nil
	expect("a step no check refuses", verdictOf("allowed", owner, planned(patch, stepPath{"key": open}, title)), allowedStep())
	judge.refusal = errorf(apicode.InternalError, "the judge failed")
	if verdict, err := rig.served.judgeStep(ctx, tx, capability, owner, planned(patch, stepPath{"key": open}, title), judge.judge); err == nil {
		t.Errorf("a judge that failed: the step is %+v, want the check's own failure", verdict)
	}
}
