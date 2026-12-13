package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write that reads an access fact before its locks reads it again under them, and the second
// read decides (internal/dispatch/store/advisorystore/README.md names each one). Each test holds
// the lock the write takes before its second read, starts the write, sees it queue behind the lock
// (on a backend of the write's own, or, for a close, as a session of the close's that the test
// hooks name), makes the fact refuse the write in the holder's transaction, commits, and sees the
// write refused: a write that stood on its first read would have gone through.

// scopedRig is a test server with two projects, ALPHA and BETA, and a token that names BETA.
type scopedRig struct {
	*brokerTokenRig
	caller *brokerCaller
	token  string
}

func newScopedRig(t *testing.T) scopedRig {
	t.Helper()
	return newScopedRigOn(t, testServerOptions{})
}

// newScopedRigOn is newScopedRig on a server built from serving (newBrokerTokenRigOn).
func newScopedRigOn(t *testing.T, serving testServerOptions) scopedRig {
	t.Helper()
	rig := scopedRig{brokerTokenRig: newBrokerTokenRigOn(t, serving), caller: newBrokerCaller(t), token: "a-token-scoped-to-beta"}
	for _, project := range []string{"ALPHA", "BETA"} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	answer := liveNamedToken(rig.caller.jkt)
	answer.Projects = []string{"BETA"}
	rig.broker.Says(rig.token, answer)
	return rig
}

// asBeta sends a request with the token that names BETA from another goroutine (sendAlone), and
// answers its response on the channel it returns, with the backend process id the request runs
// on.
func (r scopedRig) asBeta(t *testing.T, method, path string, body any) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	return r.sendAlone(t, r.caller.presenting(t, method, path, r.token, body))
}

// asPersonAsync sends a request as the rig's person from another goroutine (sendAlone), and
// answers its response on the channel it returns, with the backend process id the request runs
// on.
func (r scopedRig) asPersonAsync(t *testing.T, method, path string, body any) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	return r.sendAlone(t, withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson))
}

// sendAlone serves request from another goroutine through the rig's routes on a store of one
// connection of its own (oneConnectionHandler), and answers its response on the channel it
// returns, with that connection's backend process id. The test watches that one backend queue
// behind the lock it holds (requireQueuedBehind): background work can satisfy a count of the
// database's waiters.
func (r scopedRig) sendAlone(t *testing.T, request *http.Request) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	handler, pid := oneConnectionHandler(t, r.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered, pid
}

// requireQueuedBehind waits for backend pid, the one the request what names runs on, to queue
// behind hold, directly or behind an earlier waiter (storetest.WaitForQueuedBehind). A request
// that answers first never waited for hold's lock, so no read under that lock decided its answer:
// the test fails with that answer, whatever its status.
func requireQueuedBehind(t *testing.T, hold *lockstep.Hold, pid uint32, answered <-chan *httptest.ResponseRecorder, what string) {
	t.Helper()
	if answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered); early {
		t.Fatalf("%s answered %d %s before it queued behind %s", what, answer.Code, answer.Body.String(), hold.Name)
	}
}

// requireSettlementOrPatchQueuedBehind waits for a session of either of two names to queue behind
// hold at an owner lock's take, directly or behind an earlier waiter (storetest.SessionsBehind,
// read through database and hold's own transaction): a settlement, which the document service's
// test hooks name docs.SettlementApplicationName, or an issue PATCH's transaction, which the API's
// test hooks name IssuePatchApplicationName. It reads both names on each round. A request that
// answers first never waited for hold's lock, so no read under that lock decided its answer: the
// test fails with that answer, whatever its status.
func requireSettlementOrPatchQueuedBehind(t *testing.T, database *store.Store, hold *lockstep.Hold, answered <-chan *httptest.ResponseRecorder, what string) {
	t.Helper()
	ctx := context.Background()
	var answer *httptest.ResponseRecorder
	testwait.Until(t, fmt.Sprintf("a settlement or the PATCH transaction of %s to queue behind %s, or %s to answer (the sessions queued, by name)", what, hold.Name, what), func() (map[string][]uint32, bool) {
		select {
		case answer = <-answered:
			return nil, true
		default:
		}
		queued := map[string][]uint32{}
		for _, name := range []string{docs.SettlementApplicationName, IssuePatchApplicationName} {
			pids, err := storetest.SessionsBehind(ctx, database, hold.Tx, name, storetest.OwnerLockStatement)
			if err != nil {
				t.Fatal(err)
			}
			if len(pids) > 0 {
				queued[name] = pids
			}
		}
		return queued, len(queued) > 0
	})
	if answer != nil {
		t.Fatalf("%s answered %d %s before a settlement or its PATCH transaction queued behind %s", what, answer.Code, answer.Body.String(), hold.Name)
	}
}

func (r scopedRig) issueIn(t *testing.T, project, title string) string {
	t.Helper()
	return createdIssue(t, "create "+title, r.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": "# Spec", "force": true,
	})).Key
}

// makePrivate turns project private in tx and commits it.
func makePrivate(t *testing.T, tx pgx.Tx, project string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's visibility: %v", project, err)
	}
}

func requireRefusedAs(t *testing.T, what string, answer *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if answer.Code != status || decodeBody[refusalAnswer](t, answer).Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, answer.Code, answer.Body.String(), status, code)
	}
}

// A create's own project: a scoped caller's first read of its visibility is on the pool, and the
// read under the project's owner lock, which a change of visibility takes too
// (access.SetVisibility), refuses a project that turned private meanwhile with the 404 of the
// first read (createIssueFrom).
func TestACreateIsRefusedWhenItsProjectTurnsPrivateBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: "ALPHA's owner lock"}, store.ProjectOwner("ALPHA"))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ALPHA", "title": "Filed into a project that turns private", "spec": "# Spec", "force": true,
	})
	requireQueuedBehind(t, hold, backend, answered, "the create into ALPHA")
	makePrivate(t, hold.Tx, "ALPHA")
	if created := awaitAnswer(t, answered, "the create into ALPHA"); created.Code != http.StatusNotFound {
		t.Fatalf("a create into a project that turned private under its owner lock: status=%d body=%s, want 404", created.Code, created.Body.String())
	}
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from issues where project_key = 'ALPHA'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("ALPHA holds %d issues (%v), want none", count, err)
	}
}

// A parent or a blocked_by target of another project: its project is read before any lock
// (foreignDependencyTargets), and again under the dependency locks (readCreateParent,
// validateIssueParent, writeBlockedBy), so a create or a PATCH that names one whose project
// turned private meanwhile is refused as naming an issue that does not exist.
func runDependencyVisibilityRace(t *testing.T, write string) {
	t.Helper()
	for _, field := range []string{"parent", "blocked_by"} {
		code := map[string]string{"parent": "PARENT_INPUT", "blocked_by": "BLOCKED_BY_INPUT"}[field]
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			rig := newScopedRig(t)
			target := rig.issueIn(t, "ALPHA", "A target in another project")
			var value any = target
			if field == "blocked_by" {
				value = []string{target}
			}
			var own string
			body := map[string]any{field: value}
			method, path := http.MethodPatch, ""
			if write == "create" {
				method, path = http.MethodPost, "/api/v1/issues"
				body["project"], body["title"], body["spec"], body["force"] = "BETA", "Names a target that turns private", "# Spec", true
			} else {
				own = rig.issueIn(t, "BETA", "An issue of the token's own project")
				path = "/api/v1/issues/" + own
			}
			hold := holdDependencyLock(t, rig, "ALPHA")
			answered, backend := rig.asBeta(t, method, path, body)
			requireQueuedBehind(t, hold, backend, answered, "the "+write)
			makePrivate(t, hold.Tx, "ALPHA")
			requireRefusedAs(t, "a "+write+" whose "+field+" target's project turned private under the dependency locks",
				awaitAnswer(t, answered, "the "+write), http.StatusBadRequest, code)
			if own == "" {
				var count int
				if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from issues where project_key = 'BETA'`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("BETA holds %d issues (%v), want none", count, err)
				}
				return
			}
			issue := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+own, nil))
			if issue.Parent != nil || slices.Contains(issue.BlockedBy, target) {
				t.Fatalf("the refused PATCH left %s with parent %v and blocked_by %v", own, issue.Parent, issue.BlockedBy)
			}
		})
	}
}

// holdDependencyLock holds project's dependency lock, the lock a write that names a parent or a
// blocked_by target takes before it reads them again (lockIssueDependencyWrite), in a transaction
// of its own.
func holdDependencyLock(t *testing.T, rig scopedRig, project string) *lockstep.Hold {
	t.Helper()
	hold := &lockstep.Hold{Name: project + "'s dependency lock"}
	lockstep.Begin(t, rig.database, hold)
	if _, err := advisorystore.LockProjectIssueDependencies(project).Exec(context.Background(), hold.Tx); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

func TestACreateIsRefusedWhenItsParentsProjectTurnsPrivateBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	runDependencyVisibilityRace(t, "create")
}

func TestAPatchIsRefusedWhenItsTargetsProjectTurnsPrivateBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	runDependencyVisibilityRace(t, "PATCH")
}

// A create's inherited P0 check: a new issue with no priority under a parent is checked first on
// the pool and again under the dependency locks (refuseNewChildP0WithoutScope in createIssueFrom),
// so a parent whose priority becomes P0 meanwhile refuses a caller with no p0 scope.
func TestACreateIsRefusedWhenItsP0ScopeGoesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	parent := rig.issueIn(t, "BETA", "Parent that turns P0")

	hold := holdDependencyLock(t, rig, "BETA")
	patchAnswered, patchBackend := rig.asPersonAsync(t, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"priority": 0})
	requireQueuedBehind(t, hold, patchBackend, patchAnswered, "the person's P0 PATCH of "+parent)

	createAnswered, createBackend := rig.asBeta(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "title": "Child under parent that turns P0", "parent": parent, "spec": "# Spec", "force": true,
	})
	requireQueuedBehind(t, hold, createBackend, createAnswered, "the create under "+parent)
	hold.Release()

	patched := awaitAnswer(t, patchAnswered, "the person's P0 PATCH of "+parent)
	if patched.Code != http.StatusOK {
		t.Fatalf("PATCH %s to P0: status=%d body=%s", parent, patched.Code, patched.Body.String())
	}
	if got := decodeBody[model.Issue](t, patched); got.Priority == nil || *got.Priority != 0 {
		t.Fatalf("PATCH %s to P0 left priority %v, want 0", parent, got.Priority)
	}
	requireRefusedAs(t, "a create whose parent turned P0 under the dependency locks",
		awaitAnswer(t, createAnswered, "the create under "+parent), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from issues where parent_key = $1`, parent).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%s holds %d children (%v), want none", parent, count, err)
	}
}

// A PATCH close's spec-writer check: read on the pool before settlement
// (spareSettlementOfARefusedClose) and again under owner-lock/issue (refuseSpecWriterOfIssueWrite
// in writeIssue), so a session that loses its architect role meanwhile is refused the close. The
// close settles the issue's documents before its own transaction takes the owner lock, and that
// settlement runs on the document service's own connection, so a one-connection handler cannot
// carry the close; the close goes through the rig's own handler. The witness is either of the
// close's own two sessions queued behind the held lock, each named by a set of test hooks: its
// settlement (docs.SettlementApplicationName), or its own transaction (IssuePatchApplicationName),
// which queues there instead if a settlement of a document that owes nothing takes no owner lock;
// the test assumes neither case. Every settlement the database owes is drained before the lock is
// held (settlePendingDocuments), so no settlement of the issue's creation or role publish is left
// to queue there: any named session queued behind it is the close's own.
func TestACloseIsRefusedWhenItsSpecWriterRoleGoesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRigOn(t, testServerOptions{testHooks: true, documentTestHooks: true})
	issue := createdIssue(t, "create a Legion issue in BETA", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "title": "Legion issue whose architect role goes before close",
		"labels": []string{"legion"}, "spec": "# Spec", "force": true,
	})).Key
	published := putRoleHoldersAs(t, rig.handler, issue, map[string]any{
		"holders": []issueRoleHolder{{Role: specWriterArchitectRole, Session: brokerTestSession}},
		"actor":   daemonSessionOf("BETA"),
	})
	if published.Code != http.StatusOK {
		t.Fatalf("publish %s as architect on %s: status=%d body=%s", brokerTestSession, issue, published.Code, published.Body.String())
	}
	settlePendingDocuments(t, rig.database, rig.served)

	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	request := rig.caller.presenting(t, http.MethodPatch, "/api/v1/issues/"+issue, rig.token, map[string]any{"status": "done"})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(request) }()
	requireSettlementOrPatchQueuedBehind(t, rig.database, hold, answered, "the close of "+issue)
	if _, err := hold.Tx.Exec(context.Background(), `delete from issue_role_holders where issue_key = $1`, issue); err != nil {
		t.Fatalf("clear %s's role holders: %v", issue, err)
	}
	if err := hold.Tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's role-holder clear: %v", issue, err)
	}
	requireRefusedAs(t, "a close whose spec-writer architect role went under its owner lock",
		awaitAnswer(t, answered, "the close of "+issue), http.StatusForbidden, "DOCUMENT_WRITER_NOT_ARCHITECT")
	got := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil))
	if got.Status == "done" || got.ClosedAt != nil {
		t.Fatalf("the refused close left %s with status=%q closed_at=%v", issue, got.Status, got.ClosedAt)
	}
}

// Results retraction: the check's issue's project is read in the transaction before the issue's
// owner lock, and again under it (refuseRetractionOfUncoveredCheck after store.LockOwner), so a
// check whose project turned private while the retraction waited is refused as outside the
// token's project.
func TestARetractionIsRefusedWhenItsCheckIsUncoveredBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	approved := rig.issueIn(t, "ALPHA", "Another project's approved issue")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+approved, "verification.md", twoChecks)
	under := createdIssue(t, "create a BETA issue under ALPHA's", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "title": "Records on another project's check", "parent": approved, "force": true,
	})).Key
	recorded := rig.serve(rig.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+under+"/results", rig.token,
		resultBody("k1", "pass", newHeadCommit, nil)))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a scoped result on another project's check: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result

	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: approved + "'s owner lock"}, store.IssueOwner(approved))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/results/"+result.ID+"/retract", map[string]any{
		"reason": "The run was against the wrong commit.",
	})
	requireQueuedBehind(t, hold, backend, answered, "the retraction of "+result.ID)
	makePrivate(t, hold.Tx, "ALPHA")
	requireRefusedAs(t, "a retraction whose check's project turned private under its owner lock",
		awaitAnswer(t, answered, "the retraction of "+result.ID), http.StatusForbidden, "PROJECT_SCOPE")
	if _, held := storedRetraction(t, rig.database, result.ID); held {
		t.Fatalf("the refused retraction left a retraction of %s", result.ID)
	}
}

// A closed-issue check on a suggestion comment that mentions someone: plain comments are accepted
// on a closed issue (takenWhenClosed), and only a suggestion is refused (refusedWhenClosed); its
// first read on the pool (refuseOwnerBeforeResolving) runs because the comment mentions someone,
// and the second read under owner-lock/issue (lockCommentOwner) refuses the suggestion when the
// issue closes meanwhile.
func TestACommentIsRefusedWhenItsIssueClosesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	issue := rig.issueIn(t, "BETA", "Open issue that closes during a suggestion")
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":       "Proposing an edit while the issue closes.",
		"suggestion": map[string]any{"replace_with": "after"},
		"mentions":   []map[string]any{{"target": "session:s1"}},
	})
	requireQueuedBehind(t, hold, backend, answered, "the suggestion comment on "+issue)
	if _, err := hold.Tx.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, issue); err != nil {
		t.Fatalf("close %s: %v", issue, err)
	}
	if err := hold.Tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's close: %v", issue, err)
	}
	requireRefusedAs(t, "a suggestion comment whose issue closed under its owner lock",
		awaitAnswer(t, answered, "the suggestion comment on "+issue), http.StatusConflict, "ISSUE_CLOSED")
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%s holds %d comments (%v), want none", issue, count, err)
	}
}
