package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

type scopedRig struct {
	*brokerTokenRig
	caller *brokerCaller
	token  string
}

func newScopedRig(t *testing.T) scopedRig {
	t.Helper()
	return newScopedRigOn(t, testServerOptions{})
}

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

func (r scopedRig) asBeta(t *testing.T, method, path string, body any) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	return sendAlone(t, r.deps, r.caller.presenting(t, method, path, r.token, body))
}

func (r scopedRig) asPersonAsync(t *testing.T, method, path string, body any) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	return sendAlone(t, r.deps, withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson))
}

func sendAlone(t *testing.T, deps Deps, request *http.Request) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	handler, pid := oneConnectionHandler(t, deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered, pid
}

func requireQueuedBehind(t *testing.T, hold *lockstep.Hold, pid uint32, answered <-chan *httptest.ResponseRecorder, what string) {
	t.Helper()
	if answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered); early {
		t.Fatalf("%s answered %d %s before it queued behind %s", what, answer.Code, answer.Body.String(), hold.Name)
	}
}

// requireAnsweredWhileHeld waits for the request sent on the backend of pid to answer while hold
// still holds its lock, and fails if it queues behind that lock instead.
func requireAnsweredWhileHeld(t *testing.T, hold *lockstep.Hold, pid uint32, answered <-chan *httptest.ResponseRecorder, what string) *httptest.ResponseRecorder {
	t.Helper()
	answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered)
	if !early {
		_ = hold.Tx.Rollback(context.Background())
		t.Fatalf("%s queued behind %s, want its answer at once", what, hold.Name)
	}
	return answer
}

func (r scopedRig) issueIn(t *testing.T, project, title string) string {
	t.Helper()
	return createdIssue(t, "create "+title, r.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": "# Spec", "force": true,
	})).Key
}

func makePrivate(t *testing.T, tx pgx.Tx, project string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's visibility: %v", project, err)
	}
}

func markDeletedIn(t *testing.T, tx pgx.Tx, artifactID string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)
	`, artifactID); err != nil {
		t.Fatalf("mark the document %s deleted: %v", artifactID, err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the delete of the document %s: %v", artifactID, err)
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

// A create's external ref: the create reads on the pool that no issue holds the ref, and a create
// of another project that imports the ref while the first waits for its project's owner lock wins
// the link (issue_external_links' unique url). The first is refused as a ref already linked to
// another project, as it would be had the import come first, and never answers the other
// project's issue (answerExistingExternalIssue).
func TestACreateWhoseExternalRefIsImportedIntoAnotherProjectWhileItWaitsIsRefused(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	const external = "owner/repo#4711"
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: "BETA's owner lock"}, store.ProjectOwner("BETA"))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "external": external, "title": "Imported into BETA", "spec": "# Spec", "force": true,
	})
	requireQueuedBehind(t, hold, backend, answered, "the import into BETA")
	imported := createdIssue(t, "import into ALPHA", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ALPHA", "external": external, "title": "Imported into ALPHA", "spec": "# Spec", "force": true,
	}))
	hold.Release()
	refused := awaitAnswer(t, answered, "the import into BETA")
	requireRefusedAs(t, "an import whose ref another project imported while it waited", refused, http.StatusBadRequest, "EXTERNAL_PROJECT_MISMATCH")
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from issues where project_key = 'BETA'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("BETA holds %d issues (%v), want none; %s holds the ref", count, err, imported.Key)
	}
}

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

// Results retraction: the check's issue's project is read at the request's admission, before the
// transaction (withinProjectScope, projectOfRetractedCheck), and again under the issue's owner lock
// (refuseRetractionOfUncoveredCheck after store.LockOwner), so a check whose project turned private
// while the retraction waited is refused as outside the token's project.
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

// A close that clears the issue's own priority: refuseP0BeforeSettlement reads what the close does
// to the issue's priority on the pool, before the close settles the issue's documents, and
// decidePatchP0 decides again under the dependency locks that every write of a priority or a parent
// takes first (writeIssue), so a parent that becomes P0 meanwhile refuses a caller with no p0
// scope. A close that names neither the priority nor the parent makes no first read, so this one
// clears the priority.
func TestACloseIsRefusedWhenItsP0ScopeGoesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	parent := rig.issueIn(t, "BETA", "Parent that turns P0")
	child := createdIssue(t, "create a child with a priority of its own", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "title": "Child closed with its priority cleared", "parent": parent, "priority": 2, "spec": "# Spec", "force": true,
	})).Key

	hold := holdDependencyLock(t, rig, "BETA")
	answered, backend := rig.asBeta(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "done", "priority": nil})
	requireQueuedBehind(t, hold, backend, answered, "the close of "+child)
	if _, err := hold.Tx.Exec(context.Background(), `update issues set priority = 0 where key = $1`, parent); err != nil {
		t.Fatalf("make %s P0: %v", parent, err)
	}
	if err := hold.Tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's priority: %v", parent, err)
	}
	requireRefusedAs(t, "a close whose clear makes the issue P0 under the dependency locks",
		awaitAnswer(t, answered, "the close of "+child), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	var status string
	var priority *int
	var parentKey *string
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, priority, parent_key from issues where key = $1`, child).Scan(&status, &priority, &parentKey); err != nil {
		t.Fatalf("read %s: %v", child, err)
	}
	if status == "done" || priority == nil || *priority != 2 || parentKey == nil || *parentKey != parent {
		t.Fatalf("the refused close left %s at status %s, priority %v, parent %v; want it open at priority 2 under %s", child, status, priority, parentKey, parent)
	}
}

// A result on another project's check: the check's project is read on the pool (resolveCheck,
// refuseUncoveredCheck in readResultRequest), and again under both issues' owner locks
// (recordResultUnderOwnerLocks), so a check whose project turned private while the record waited
// answers as a check that does not exist.
func TestAResultIsRefusedWhenItsCheckIsUncoveredBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	approved := rig.issueIn(t, "ALPHA", "Another project's approved issue")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+approved, "verification.md", twoChecks)
	under := createdIssue(t, "create a BETA issue under ALPHA's", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "title": "Records on another project's check", "parent": approved, "force": true,
	})).Key

	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: approved + "'s owner lock"}, store.IssueOwner(approved))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/issues/"+under+"/results", resultBody("k1", "pass", newHeadCommit, nil))
	requireQueuedBehind(t, hold, backend, answered, "the result on "+approved+"'s check")
	makePrivate(t, hold.Tx, "ALPHA")
	requireRefusedAs(t, "a result whose check's project turned private under its owner lock",
		awaitAnswer(t, answered, "the result on "+approved+"'s check"), http.StatusBadRequest, "UNKNOWN_CHECK")
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from check_results where check_issue_key = $1`, approved).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%s's checks hold %d results (%v), want none", approved, count, err)
	}
}

// A status change of another project's issue: the route's admission read (withinProjectScope)
// reads the issue's project on the pool, and the change reads it again under the issue's owner
// lock (planStatusChangeUnderLocks), so an issue whose project turned private while the change
// waited answers as an issue that does not exist.
func TestAStatusChangeIsRefusedWhenItsProjectTurnsPrivateBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	issue := rig.issueIn(t, "ALPHA", "Another project's issue whose status changes")
	var before string
	var seq int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, last_seq from issues where key = $1`, issue).Scan(&before, &seq); err != nil {
		t.Fatalf("read %s: %v", issue, err)
	}

	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/issues/"+issue+"/status-change", map[string]any{"status": "in_progress"})
	requireQueuedBehind(t, hold, backend, answered, "the status change of "+issue)
	makePrivate(t, hold.Tx, "ALPHA")
	requireRefusedAs(t, "a status change whose issue's project turned private under its owner lock",
		awaitAnswer(t, answered, "the status change of "+issue), http.StatusForbidden, "PROJECT_SCOPE")
	var after string
	var seqAfter int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, last_seq from issues where key = $1`, issue).Scan(&after, &seqAfter); err != nil {
		t.Fatalf("read %s: %v", issue, err)
	}
	if after != before || seqAfter != seq {
		t.Fatalf("the refused status change left %s at status %s and sequence %d, want %s and %d", issue, after, seqAfter, before, seq)
	}
}

// An upload to an issue: whether the issue is open is read on the pool before the body is read
// (refuseUploadToAClosedIssue, through refuseOwnerBeforeResolving), and again under the issue's
// owner lock (requireOpenOwnerStatus in storeArtifact), so an issue that closed while the upload
// waited refuses it.
func TestAnUploadIsRefusedWhenItsIssueClosesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	issue := rig.issueIn(t, "BETA", "Open issue that closes during an upload")
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: issue + "'s owner lock"}, store.IssueOwner(issue))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts", map[string]any{"name": "late.md", "content": "# Late"})
	requireQueuedBehind(t, hold, backend, answered, "the upload to "+issue)
	if _, err := hold.Tx.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, issue); err != nil {
		t.Fatalf("close %s: %v", issue, err)
	}
	if err := hold.Tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's close: %v", issue, err)
	}
	requireRefusedAs(t, "an upload whose issue closed under its owner lock",
		awaitAnswer(t, answered, "the upload to "+issue), http.StatusConflict, "ISSUE_CLOSED")
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = $1 and name = 'late.md'`, issue).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%s holds %d documents named late.md (%v), want none", issue, count, err)
	}
}

// A create that names priority 0 from its project's controller session: the binding that grants
// the session P0 is read on the pool (controllerRole in refuseP0WithoutScope), and again under
// the project's owner lock, which a write of the controller takes too (createIssueFrom), so a
// binding cleared while the create waited refuses it for the p0 scope its token does not hold.
func TestACreateIsRefusedWhenItsControllerBindingGoesBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	daemon := liveDaemonToken(rig.caller.jkt)
	daemon.Session, daemon.Projects = "legion-daemon:BETA", []string{"BETA"}
	rig.broker.Says("daemon-BETA", daemon)
	requireTaken(t, "bind BETA's controller to the token's session", rig.serve(rig.caller.presenting(t, http.MethodPut, controllerAPIPath("BETA"), "daemon-BETA",
		map[string]any{"session": brokerTestSession, "revision": 1})), http.StatusOK)

	const title = "Filed at P0 by a controller whose binding is cleared"
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: "BETA's owner lock"}, store.ProjectOwner("BETA"))
	answered, backend := rig.asBeta(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BETA", "title": title, "priority": 0, "spec": "# Spec", "force": true,
	})
	requireQueuedBehind(t, hold, backend, answered, "the controller's P0 create in BETA")
	if _, err := hold.Tx.Exec(context.Background(), `update project_controllers set session = null where project_key = 'BETA'`); err != nil {
		t.Fatalf("clear BETA's controller: %v", err)
	}
	if err := hold.Tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the clear of BETA's controller: %v", err)
	}
	requireP0Refusal(t, awaitAnswer(t, answered, "the controller's P0 create in BETA"))
	requireNoIssueTitled(t, rig.brokerTokenRig, title)
}

// A comment on a project document: whether the document is deleted is read on the pool
// (documentOwnerForHandler in createArtifactComment), and again under the document's owner lock
// (lockOwnerForWrite, through lockCommentOwner), the read every writer of a document's own rows
// decides on, so a document deleted while the comment waited refuses it.
func TestADocumentWriteIsRefusedWhenItsDocumentIsDeletedBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newScopedRig(t)
	document := createProjectDocument(t, rig.handler, "BETA", "Runbook", "# Runbook\n")
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: "the runbook's owner lock"}, store.ArtifactOwner(document.ID))
	answered, backend := rig.asPersonAsync(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "A comment on a document that is deleted while the comment waits.",
	})
	requireQueuedBehind(t, hold, backend, answered, "the comment on the runbook")
	markDeletedIn(t, hold.Tx, document.ID)
	requireRefusedAs(t, "a comment whose document was deleted under its owner lock",
		awaitAnswer(t, answered, "the comment on the runbook"), http.StatusGone, "ARTIFACT_DELETED")
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from comments where artifact_id = $1`, document.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the runbook holds %d comments (%v), want none", count, err)
	}
}

// A person's rebuild of a document whose history cannot load: whether the document is deleted is
// read on the pool (loadArtifactForRequest in rebuildDocument), and again in the statement after
// the document's owner lock (lockArtifactOwner in docs.RebuildDocument), so a document deleted
// while the rebuild waited is refused. The rebuild supplies markdown, so one that went through
// would write a version.
func TestARebuildIsRefusedWhenItsDocumentIsDeletedBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	var broken *invalidLoadOnceStore
	rig := newScopedRigOn(t, testServerOptions{settle: time.Hour, persistence: func(database *store.Store) docs.VersionedStore {
		broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
		return broken
	}})
	document := createProjectDocument(t, rig.handler, "BETA", "Unloadable", "# Before\n")
	broken.failNextLoad(document.ID)
	const versions = `select count(*) from artifact_versions where artifact_id = $1`
	before := countRows(t, rig.database, versions, document.ID)

	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: "the document's owner lock"}, store.ArtifactOwner(document.ID))
	answered, backend := rig.asPersonAsync(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/rebuild", map[string]any{"markdown": "# Rebuilt\n"})
	requireQueuedBehind(t, hold, backend, answered, "the rebuild of the document")
	markDeletedIn(t, hold.Tx, document.ID)
	requireRefusedAs(t, "a rebuild whose document was deleted under its owner lock",
		awaitAnswer(t, answered, "the rebuild of the document"), http.StatusGone, "ARTIFACT_DELETED")
	if after := countRows(t, rig.database, versions, document.ID); after != before {
		t.Fatalf("the refused rebuild left the document %d versions, want the %d it had", after, before)
	}
}

// A parent approval: the child's parent is read in the approval's transaction before any lock
// (lockParentApprover), and again under both issues' owner locks (store.LockOwnersAndRead), which
// a PATCH of the child's parent takes too (writeIssue), so a child moved under another issue while
// the approval waited refuses its former parent's architect.
func TestAParentApprovalIsRefusedWhenItsChildIsReparentedBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	verification := f.verification(t, child.Key, f.check("new-check", parentApprovalReadCheck))
	newParent := asOfIssue(t, f.rig.handler, map[string]any{"project": brokerTestProject, "title": "Report the archive location"})
	before := len(issueEvents(t, f.rig.handler, child.Key))

	hold := lockstep.HoldOwner(t, f.rig.database, &lockstep.Hold{Name: child.Key + "'s owner lock"}, store.IssueOwner(child.Key))
	answered, backend := sendAlone(t, f.rig.deps, f.caller.presenting(t, http.MethodPost, "/api/v2/issues/"+child.Key+"/parent-approvals",
		parentApprovalOwnerToken, map[string]any{
			"spec_version": 1, "verification_version": 1,
			"divides": map[string]string{"read-title": f.parentRequirementRef()},
		}))
	requireQueuedBehind(t, hold, backend, answered, "the parent approval of "+child.Key)
	if _, err := hold.Tx.Exec(context.Background(), `update issues set parent_key = $2 where key = $1`, child.Key, newParent.Key); err != nil {
		t.Fatalf("move %s under %s: %v", child.Key, newParent.Key, err)
	}
	if err := hold.Tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s's new parent: %v", child.Key, err)
	}
	requireRefusedAs(t, "a parent approval whose child moved under another issue under its owner lock",
		awaitAnswer(t, answered, "the parent approval of "+child.Key), http.StatusForbidden, "PARENT_APPROVER_REQUIRED")
	for _, artifactID := range []string{child.PrimaryArtifactID, verification.Artifact.ID} {
		if reviews := listReviews(t, f.rig.handler, artifactID); len(reviews) != 0 {
			t.Errorf("the refused approval left reviews of %s: %+v", artifactID, reviews)
		}
	}
	if after := len(issueEvents(t, f.rig.handler, child.Key)); after != before {
		t.Errorf("the refused approval changed %s's event count from %d to %d", child.Key, before, after)
	}
}

// A write of a project's access, PUT /api/v2/projects/{key}/access or the PUT or DELETE of a person
// on its list: whether its caller may make it is decided on the project's owner as read on the
// pool (projectAccessWriter), and again on the owner read under the project's owner lock
// (access.LockForAccessWrite in writeProjectAccess), which a change of owner takes too
// (access.SetOwner), so an owner who gave the project away while the write waited is refused.
func TestAnAccessWriteIsRefusedWhenItsCallerStopsOwningTheProjectBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	const project = "OWNED"
	listed := "/api/v2/projects/" + project + "/access/persons/" + accessRestricted
	for _, write := range []struct {
		name, method, path string
		body               any
		listedFirst        bool
	}{
		{"owner", http.MethodPut, "/api/v2/projects/" + project + "/access", map[string]any{"owner": accessAdmin}, false},
		{"person added", http.MethodPut, listed, nil, false},
		{"person removed", http.MethodDelete, listed, nil, true},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			f := newAccessFixture(t, testServerOptions{})
			f.project(t, project)
			if write.listedFirst {
				if answer := f.send(t, http.MethodPut, listed, nil, accessOwner); answer.Code != http.StatusOK {
					t.Fatalf("the owner lists %s: %d %s", accessRestricted, answer.Code, answer.Body.String())
				}
			}
			const list = `select coalesce(array_agg(principal_kind || ':' || principal order by principal_kind, principal), '{}') from project_access where project_key = $1`
			var before []string
			if err := f.database.Pool.QueryRow(context.Background(), list, project).Scan(&before); err != nil {
				t.Fatalf("read %s's list: %v", project, err)
			}
			changes := f.accessChangers(t, project)

			hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: project + "'s owner lock"}, store.ProjectOwner(project))
			answered, backend := sendAlone(t, f.deps, newDispatchRequest(t, write.method, write.path, write.body, accessOwner))
			requireQueuedBehind(t, hold, backend, answered, "the "+write.name+" write")
			if _, err := hold.Tx.Exec(context.Background(), `update projects set owner = $2 where key = $1`, project, accessFull); err != nil {
				t.Fatalf("give %s to %s: %v", project, accessFull, err)
			}
			if err := hold.Tx.Commit(context.Background()); err != nil {
				t.Fatalf("commit %s's new owner: %v", project, err)
			}
			requireRefusedAs(t, "an access write whose caller stopped owning the project under its owner lock",
				awaitAnswer(t, answered, "the "+write.name+" write"), http.StatusForbidden, "PROJECT_OWNER_REQUIRED")

			var after []string
			if err := f.database.Pool.QueryRow(context.Background(), list, project).Scan(&after); err != nil {
				t.Fatalf("read %s's list: %v", project, err)
			}
			owner, err := access.ReadOwner(context.Background(), f.database.Pool, project)
			if err != nil || owner == nil || *owner != accessFull || !slices.Equal(after, before) || !slices.Equal(f.accessChangers(t, project), changes) {
				t.Fatalf("the refused write left %s owned by %v (%v) with list %v and changes by %v, want %s, %v and %v",
					project, owner, err, after, f.accessChangers(t, project), accessFull, before, changes)
			}
		})
	}
}
