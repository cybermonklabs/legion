package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// A write that reads an access fact before its locks reads it again under them, and the second
// read decides (dispatch://INFRA-7303/spec#b-r-order; .dispatch/architecture/dispatch-store.md
// names each one). Each test holds the lock the write takes before its second read, starts the
// write, sees it wait, makes the fact refuse the write in the holder's transaction, commits, and
// sees the write refused: a write that stood on its first read would have gone through.

// scopedRig is a test server with two projects, ALPHA and BETA, and a token that names BETA.
type scopedRig struct {
	*brokerTokenRig
	caller *brokerCaller
	token  string
}

func newScopedRig(t *testing.T) scopedRig {
	t.Helper()
	rig := scopedRig{brokerTokenRig: newBrokerTokenRig(t), caller: newBrokerCaller(t), token: "a-token-scoped-to-beta"}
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

// asBeta sends a request with the token that names BETA from another goroutine, and answers its
// response on the channel it returns.
func (r scopedRig) asBeta(t *testing.T, method, path string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.presenting(t, method, path, r.token, body)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- r.serve(request) }()
	return answered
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
	answered := rig.asBeta(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ALPHA", "title": "Filed into a project that turns private", "spec": "# Spec", "force": true,
	})
	awaitLockWaiters(t, rig.database, 1)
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
func TestADependencyWriteIsRefusedWhenItsTargetsProjectTurnsPrivateBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"parent", "blocked_by"} {
		code := map[string]string{"parent": "PARENT_INPUT", "blocked_by": "BLOCKED_BY_INPUT"}[field]
		for _, write := range []string{"create", "PATCH"} {
			t.Run(write+" "+field, func(t *testing.T) {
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
				tx, err := rig.database.Pool.Begin(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				if _, err := advisorystore.LockProjectIssueDependencies("ALPHA").Exec(context.Background(), tx); err != nil {
					t.Fatalf("hold ALPHA's dependency lock: %v", err)
				}
				answered := rig.asBeta(t, method, path, body)
				awaitLockWaiters(t, rig.database, 1)
				makePrivate(t, tx, "ALPHA")
				requireRefusedAs(t, "a "+write+" whose "+field+" target's project turned private under the dependency locks",
					awaitAnswer(t, answered, "the "+write), http.StatusBadRequest, code)
				if own == "" {
					return
				}
				issue := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+own, nil))
				if issue.Parent != nil || slices.Contains(issue.BlockedBy, target) {
					t.Fatalf("the refused PATCH left %s with parent %v and blocked_by %v", own, issue.Parent, issue.BlockedBy)
				}
			})
		}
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
	answered := rig.asBeta(t, http.MethodPost, "/api/v1/results/"+result.ID+"/retract", map[string]any{
		"reason": "The run was against the wrong commit.",
	})
	awaitLockWaiters(t, rig.database, 1)
	makePrivate(t, hold.Tx, "ALPHA")
	requireRefusedAs(t, "a retraction whose check's project turned private under its owner lock",
		awaitAnswer(t, answered, "the retraction of "+result.ID), http.StatusForbidden, "PROJECT_SCOPE")
	if _, held := storedRetraction(t, rig.database, result.ID); held {
		t.Fatalf("the refused retraction left a retraction of %s", result.ID)
	}
}
