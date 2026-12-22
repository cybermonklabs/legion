package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPersonCanReopenAClosedChildAndItsParent(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	parent := rig.file(t, "Parent reopened by a person", "in_progress", "")
	child := rig.file(t, "Child reopened by a person", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")

	reopened := rig.send(t, ruleWrite{http.MethodPatch, "/api/v2/issues/" + child, map[string]any{"status": "todo"}})
	requireTaken(t, "reopen child as a person", reopened, http.StatusOK)
	requireReopenedRuleParent(t, rig, parent)
}

func TestAProjectControllerCanReopenAClosedChildAndItsParent(t *testing.T) {
	t.Parallel()
	rig, agent := newRuleControllerRig(t)
	issues := ruleRig{handler: rig.handler, database: rig.database}
	parent := issues.fileIn(t, brokerTestProject, "Parent reopened by the controller", "in_progress", "")
	child := issues.fileIn(t, brokerTestProject, "Child reopened by the controller", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")

	reopened := rig.serve(agent.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, ruleControllerToken, map[string]any{"status": "todo"}))
	requireTaken(t, "reopen child as controller", reopened, http.StatusOK)
	requireReopenedRuleParent(t, issues, parent)
}

func TestAReplacedProjectControllerCannotReopenAClosedChild(t *testing.T) {
	t.Parallel()
	rig, agent := newRuleControllerRig(t)
	issues := ruleRig{handler: rig.handler, database: rig.database}
	parent := issues.fileIn(t, brokerTestProject, "Open parent", "in_progress", "")
	child := issues.fileIn(t, brokerTestProject, "Closed child of a replaced controller", "done", parent)
	hold, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
	if _, err := hold.Exec(t.Context(), `update project_controllers set status_session = $1 where project_key = $2`,
		"replacement-controller", brokerTestProject); err != nil {
		t.Fatal(err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	request := agent.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, ruleControllerToken, map[string]any{"status": "todo"})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
		t.Fatalf("reopen answered %d before checking the unsettled controller binding: %s", response.Code, response.Body.String())
	}
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	refused := testwait.Receive(t, "the replaced controller's reopen to finish", answered)
	requireChildStatusRefusal(t, refused, "STATUS_WRITE_NOT_PERMITTED", "closed child")
	issues.requireIssue(t, child, "done", parent)
}

const ruleControllerToken = "the-project-controller"

func newRuleControllerRig(t *testing.T) (*brokerTokenRig, *brokerCaller) {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, documentClock: clocktest.Held()})
	createTestProject(t, rig.handler, brokerTestProject)
	agent := newBrokerCaller(t)
	controller := liveNamedToken(agent.jkt)
	rig.broker.Says(ruleControllerToken, controller)
	rig.broker.Says("publish-controller", liveDaemonToken(agent.jkt))
	published := rig.serve(agent.presenting(t, http.MethodPut, controllerAPIPath(brokerTestProject), "publish-controller", map[string]any{
		"session": controller.Session, "revision": 1,
	}))
	requireTaken(t, "publish controller", published, http.StatusOK)
	return rig, agent
}

func requireReopenedRuleParent(t *testing.T, rig ruleRig, parent string) {
	t.Helper()
	read := rig.send(t, ruleWrite{http.MethodGet, "/api/v1/issues/" + parent, nil})
	requireTaken(t, "read reopened parent", read, http.StatusOK)
	if issue := decodeBody[model.Issue](t, read); issue.Status != "in_progress" {
		t.Fatalf("reopened parent %s: %s, want in_progress", parent, issue.Status)
	}
}

// An agent's reopen of a closed child in a listed tree is refused through every door, and so is a
// person's pod's: its token holds the person scope, but its agent acts for its person and is not
// that person (model.Credential.IsPerson). The person's own credentials, a person-scoped broker
// token, the pod's token's twin but for PersonPod, and a personal token holding person, reopen the
// child in every tree.
func TestAnAgentsReopenOfAClosedChildIsRefused(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{ruleProject}, documentClock: clocktest.Held()})
	agent := newBrokerCaller(t)
	for _, project := range []string{ruleProject, ruleUnlistedProject} {
		createTestProject(t, rig.handler, project)
		token := liveNamedToken(agent.jkt)
		token.Projects = []string{project}
		rig.broker.Says(project, token)
	}
	const podToken, personToken = "person-pod-token", "person-scoped-token"
	pod := personScopedTokenAnswer(agent.jkt)
	pod.PersonPod = true
	rig.broker.Says(podToken, pod)
	rig.broker.Says(personToken, personScopedTokenAnswer(agent.jkt))
	personal := personalTokenHolding(t, rig.database, model.ScopePerson)
	presenting := func(token func(project string) string) func(t *testing.T, method, path, project string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path, project string, body map[string]any) *httptest.ResponseRecorder {
			return rig.serve(agent.presenting(t, method, path, token(project), body))
		}
	}
	writers := []struct {
		name string
		// person is a writer the rule takes as the person: its reopen is taken in every tree.
		person bool
		// plainPatchOnly writes through the two plain PATCH doors alone.
		plainPatchOnly bool
		serve          func(t *testing.T, method, path, project string, body map[string]any) *httptest.ResponseRecorder
	}{
		{name: "agent", serve: presenting(func(project string) string { return project })},
		{name: "person's pod", serve: presenting(func(string) string { return podToken })},
		{name: "person-scoped token", person: true, serve: presenting(func(string) string { return personToken })},
		{name: "personal token", person: true, plainPatchOnly: true, serve: func(t *testing.T, method, path, _ string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": "ses_reopen_personal"}
			return rig.serve(brokerRequest(t, method, path, body, "Bearer "+personal, ""))
		}},
	}
	issues := ruleRig{handler: rig.handler, database: rig.database}
	for _, tree := range []struct {
		name, parentProject, childProject, parentStatus string
		refused                                         bool
	}{
		{"listed child of an open parent", ruleProject, ruleProject, "in_progress", true},
		{"listed child of a closed parent", ruleProject, ruleProject, "done", true},
		{"unlisted child below a closed listed ancestor", ruleProject, ruleUnlistedProject, "done", true},
		{"entirely unlisted tree", ruleUnlistedProject, ruleUnlistedProject, "done", false},
	} {
		t.Run(tree.name, func(t *testing.T) {
			for _, door := range []struct {
				name, method, version, suffix string
				// includeChildren asks the v2 PATCH to cascade the status to the children.
				includeChildren bool
			}{
				{name: "v1 patch", method: http.MethodPatch, version: "v1"},
				{name: "v2 patch", method: http.MethodPatch, version: "v2"},
				{name: "v1 marked write", method: http.MethodPost, version: "v1", suffix: "/status-writes"},
				{name: "v2 marked write", method: http.MethodPost, version: "v2", suffix: "/status-writes"},
				{name: "v1 status change", method: http.MethodPost, version: "v1", suffix: "/status-change"},
				{name: "v2 cascade", method: http.MethodPatch, version: "v2", includeChildren: true},
			} {
				plainPatch := door.method == http.MethodPatch && door.suffix == "" && !door.includeChildren
				for _, writer := range writers {
					if writer.plainPatchOnly && !plainPatch {
						continue
					}
					t.Run(door.name+"/"+writer.name, func(t *testing.T) {
						label := door.name + " " + writer.name + " " + tree.name
						parent := issues.fileIn(t, tree.parentProject, label+" parent", "in_progress", "")
						under := parent
						if tree.parentProject != tree.childProject {
							under = issues.fileIn(t, tree.childProject, label+" middle", "in_progress", parent)
						}
						child := issues.fileIn(t, tree.childProject, label+" child", "done", under)
						if under != parent {
							setIssueStatus(t, rig.handler, under, "done")
						}
						if tree.parentStatus == "done" {
							setIssueStatus(t, rig.handler, parent, "done")
						}
						body := map[string]any{"status": "todo"}
						if door.suffix == "/status-writes" {
							body["write_id"] = uuid.NewString()
							body["expected_sequence"] = issueLastSeq(t, rig.database, child)
						}
						if door.includeChildren {
							body["include_children"] = true
						}
						path := "/api/" + door.version + "/issues/" + child + door.suffix
						got := writer.serve(t, door.method, path, tree.childProject, body)
						want := "todo"
						if tree.refused && !writer.person {
							want = "done"
							requireChildStatusRefusal(t, got, "STATUS_WRITE_NOT_PERMITTED", "closed child")
						} else {
							requireTaken(t, "reopen by the "+writer.name, got, http.StatusOK)
						}
						read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)
						requireTaken(t, "read child status", read, http.StatusOK)
						if status := decodeBody[model.Issue](t, read).Status; status != want {
							t.Errorf("child after %s by the %s: %s, want %s", door.name, writer.name, status, want)
						}
					})
				}
			}
		})
	}
}

func TestADaemonCanOnlyUndoItsOwnFencedAcceptanceClose(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, documentClock: clocktest.Held()})
	agent := newBrokerCaller(t)
	daemon := liveDaemonToken(agent.jkt)
	claimed := liveNamedToken(agent.jkt)
	claimed.Session = daemon.Session
	const ownDaemon, unscopedSession, otherDaemon, personAgent, personPod = "proven-daemon", "session-without-daemon-scope", "other-project-daemon", "person-scoped-token", "person-pod-token"
	rig.broker.Says(ownDaemon, daemon)
	rig.broker.Says(unscopedSession, claimed)
	rig.broker.Says(otherDaemon, liveDaemonTokenOf(agent.jkt, ruleUnlistedProject))
	rig.broker.Says(personAgent, personScopedTokenAnswer(agent.jkt))
	pod := personScopedTokenAnswer(agent.jkt)
	pod.PersonPod = true
	rig.broker.Says(personPod, pod)
	createTestProject(t, rig.handler, brokerTestProject, ruleUnlistedProject)
	issues := ruleRig{handler: rig.handler, database: rig.database}
	parent := issues.fileIn(t, brokerTestProject, "Tree containing closed issues", "in_progress", "")
	requireTaken(t, "make the children Legion-managed", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"labels_add": []string{"legion"}}), http.StatusOK)
	fenced := func(t *testing.T, key, status string) map[string]any {
		t.Helper()
		return map[string]any{"status": status, "expected_sequence": issueLastSeq(t, rig.database, key)}
	}
	write := func(t *testing.T, key, token string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(agent.presenting(t, http.MethodPatch, "/api/v1/issues/"+key, token, body))
	}
	refuse := func(t *testing.T, key, token string, body map[string]any, code string) {
		t.Helper()
		response := write(t, key, token, body)
		if code == "STATUS_WRITE_NOT_PERMITTED" {
			requireChildStatusRefusal(t, response, code, "closed child")
		} else {
			requireRefused(t, response, http.StatusConflict, code)
		}
		issues.requireIssue(t, key, "done", parent)
	}
	accept := func(t *testing.T, title string) (string, int) {
		t.Helper()
		key := issues.fileIn(t, brokerTestProject, title, "in_progress", parent)
		beforeClose := issueLastSeq(t, rig.database, key)
		body := map[string]any{"status": "done", "expected_sequence": beforeClose, "refuse_open_foreign_children": true}
		requireTaken(t, "write the daemon's acceptance", write(t, key, ownDaemon, body), http.StatusOK)
		return key, beforeClose
	}
	undo := func(t *testing.T, key string) {
		t.Helper()
		requireTaken(t, "restore the daemon's accepted status", write(t, key, ownDaemon, fenced(t, key, "in_progress")), http.StatusOK)
		issues.requireIssue(t, key, "in_progress", parent)
	}

	t.Run("person-closed", func(t *testing.T) {
		key := issues.fileIn(t, brokerTestProject, "Filed and closed by a person", "done", parent)
		refuse(t, key, ownDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("ordinary-completion", func(t *testing.T) {
		key := issues.fileIn(t, brokerTestProject, "Workflow completion close", "in_progress", parent)
		requireTaken(t, "write an ordinary completion", write(t, key, ownDaemon, fenced(t, key, "done")), http.StatusOK)
		refuse(t, key, ownDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("without-daemon-scope", func(t *testing.T) {
		key, _ := accept(t, "Acceptance without daemon scope")
		refuse(t, key, unscopedSession, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("another-projects-daemon", func(t *testing.T) {
		key, _ := accept(t, "Acceptance of another project's daemon")
		refuse(t, key, otherDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("stale-fence", func(t *testing.T) {
		key, beforeClose := accept(t, "Acceptance with a stale undo fence")
		refuse(t, key, ownDaemon, map[string]any{"status": "in_progress", "expected_sequence": beforeClose}, "ISSUE_CHANGED")
	})
	t.Run("missing-fence", func(t *testing.T) {
		key, _ := accept(t, "Acceptance without an undo fence")
		refuse(t, key, ownDaemon, map[string]any{"status": "in_progress"}, "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("different-status", func(t *testing.T) {
		key, _ := accept(t, "Acceptance with a different undo status")
		refuse(t, key, ownDaemon, fenced(t, key, "todo"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("mixed-with-external-links", func(t *testing.T) {
		key, _ := accept(t, "Acceptance with links in the undo")
		body := fenced(t, key, "in_progress")
		body["external_links"] = []any{}
		refuse(t, key, ownDaemon, body, "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("mixed-with-title", func(t *testing.T) {
		const title = "Acceptance with a title in the undo"
		key, _ := accept(t, title)
		body := fenced(t, key, "in_progress")
		body["title"] = "A renamed acceptance"
		refuse(t, key, ownDaemon, body, "ISSUE_CLOSED")
		read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
		requireTaken(t, "read the acceptance", read, http.StatusOK)
		if issue := decodeBody[model.Issue](t, read); issue.Title != title {
			t.Errorf("refused reopen changed the title to %q, want %q", issue.Title, title)
		}
	})
	t.Run("own-fenced-acceptance", func(t *testing.T) {
		key, _ := accept(t, "Acceptance to be undone")
		undo(t, key)
	})
	t.Run("person-closed-after-undo", func(t *testing.T) {
		key, _ := accept(t, "Acceptance before a person's close")
		undo(t, key)
		setIssueStatus(t, rig.handler, key, "done")
		refuse(t, key, ownDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	// A person's pod's token holds the person scope, but its agent acts for its person and is not
	// that person (model.Credential.PersonPod): its close of an ancestor after the acceptance close
	// is no person's close, so the daemon's undo is taken, and its reopen repairs the ancestor. The
	// person-scoped broker token and the personal token below, which are the person's own, keep
	// the undo as it stands.
	t.Run("an-ancestor-closed-by-a-persons-pod", func(t *testing.T) {
		ancestor := issues.fileIn(t, brokerTestProject, "Ancestor a person's pod closes", "in_progress", "")
		key := issues.fileIn(t, brokerTestProject, "Acceptance below the pod's close", "in_progress", ancestor)
		body := map[string]any{"status": "done", "expected_sequence": issueLastSeq(t, rig.database, key), "refuse_open_foreign_children": true}
		requireTaken(t, "write the daemon's acceptance", write(t, key, ownDaemon, body), http.StatusOK)
		requireTaken(t, "the pod's close of the ancestor", write(t, ancestor, personPod, map[string]any{"status": "done"}), http.StatusOK)
		requireTaken(t, "the daemon's undo", write(t, key, ownDaemon, fenced(t, key, "in_progress")), http.StatusOK)
		issues.requireIssue(t, key, "in_progress", ancestor)
		issues.requireIssue(t, ancestor, "in_progress", "")
	})
	// A person's close of an ancestor after the acceptance close supersedes the daemon's undo,
	// whatever credential the person writes with: a cookie records a user actor, and both bearers
	// record a session actor that closed_by_person marks. The undo, through either PATCH version,
	// is an accepted no-change: 200 with the child as it stands, done, and no event on the child or
	// the ancestor, so nothing that reads them starts work again. A person's reopen of the child
	// afterwards is a fresh reopen, which repairs the closed ancestor to in_progress.
	t.Run("superseded-by-a-persons-later-close", func(t *testing.T) {
		personal := personalTokenHolding(t, rig.database, model.ScopePerson)
		closers := []struct {
			name  string
			close func(t *testing.T, key string) *httptest.ResponseRecorder
		}{
			{"cookie", func(t *testing.T, key string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, "alice")
			}},
			{"person-scoped broker token", func(t *testing.T, key string) *httptest.ResponseRecorder {
				return write(t, key, personAgent, map[string]any{"status": "done"})
			}},
			{"personal token holding person", func(t *testing.T, key string) *httptest.ResponseRecorder {
				body := map[string]any{"status": "done", "actor": map[string]any{"kind": "session", "id": "ses_undo_personal"}}
				return rig.serve(brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+key, body, "Bearer "+personal, ""))
			}},
		}
		for _, version := range []string{"v1", "v2"} {
			for _, closer := range closers {
				t.Run(version+"/"+closer.name, func(t *testing.T) {
					ancestor := issues.fileIn(t, brokerTestProject, "Ancestor a person closes, "+version+", "+closer.name, "in_progress", "")
					key := issues.fileIn(t, brokerTestProject, "Acceptance below it, "+version+", "+closer.name, "in_progress", ancestor)
					body := map[string]any{"status": "done", "expected_sequence": issueLastSeq(t, rig.database, key), "refuse_open_foreign_children": true}
					requireTaken(t, "write the daemon's acceptance", write(t, key, ownDaemon, body), http.StatusOK)
					requireTaken(t, "the person's close of the ancestor", closer.close(t, ancestor), http.StatusOK)
					before := issueLastSeqs(t, rig.database, key, ancestor)

					undone := rig.serve(agent.presenting(t, http.MethodPatch, "/api/"+version+"/issues/"+key, ownDaemon, fenced(t, key, "in_progress")))
					requireTaken(t, "the superseded undo", undone, http.StatusOK)
					if answered := decodeBody[model.Issue](t, undone); answered.Status != "done" || answered.LastSeq != before[key] {
						t.Errorf("the superseded undo answered %s at sequence %d, want the child as it stands: done at %d", answered.Status, answered.LastSeq, before[key])
					}
					if after := issueLastSeqs(t, rig.database, key, ancestor); !maps.Equal(after, before) {
						t.Errorf("the superseded undo moved the sequences %v to %v, want no event on the child or the ancestor", before, after)
					}
					issues.requireIssue(t, key, "done", ancestor)
					issues.requireIssue(t, ancestor, "done", "")

					reopened := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]string{"status": "todo"}, "alice")
					requireTaken(t, "a person's fresh reopen of the child", reopened, http.StatusOK)
					issues.requireIssue(t, key, "todo", ancestor)
					issues.requireIssue(t, ancestor, "in_progress", "")
				})
			}
		}
	})
}

func TestADaemonCanUndoAnAgentsCloseThatLandedBeforeItsObservation(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	controller := rig.provenSession(t, childStatusController)
	daemon := rig.credential(t, legionDaemonToken)
	person := rig.credential(t, "a personal token holding person")
	browser := rig.credential(t, legionBrowserSignIn)
	issues := ruleRig{database: rig.database}
	patch := childStatusRoutes[0]
	for _, row := range []struct {
		name, observation, wantStatus string
		requester, wantCloseOwner     string
		closer, undoer                legionCredential
		withoutFence, staleFence      bool
		unknownPerson                 bool
		legacy, staleHistory          bool
		withSidecar, personReclose    bool
		personAncestor                bool
		want                          int
	}{
		{name: "no observation", closer: controller, undoer: daemon, want: http.StatusForbidden},
		{name: "cleared observation", observation: "null", closer: controller, undoer: daemon, want: http.StatusForbidden},
		{name: "person token closes the issue", observation: "true", closer: person, undoer: daemon, want: http.StatusForbidden},
		{name: "newest close is by a person", observation: "true", closer: controller, undoer: daemon, personReclose: true, want: http.StatusForbidden},
		{name: "daemon closes the issue", observation: "true", closer: daemon, undoer: daemon, want: http.StatusForbidden},
		{name: "wrong prior status", observation: "true", closer: controller, undoer: daemon, wantStatus: "todo", want: http.StatusForbidden},
		{name: "no fence", observation: "true", closer: controller, undoer: daemon, withoutFence: true, want: http.StatusForbidden},
		{name: "stale fence", observation: "true", closer: controller, undoer: daemon, staleFence: true, want: http.StatusConflict},
		{name: "not a status-only patch", observation: "true", closer: controller, undoer: daemon, withSidecar: true, want: http.StatusForbidden},
		{name: "not the daemon", observation: "true", closer: controller, undoer: rig.provenSession(t, "ses-not-the-daemon"), want: http.StatusForbidden},
		{name: "person later closes the ancestor", observation: "true", closer: controller, undoer: daemon, personAncestor: true, want: http.StatusOK},
		{name: "restore the prior status", observation: "true", closer: controller, undoer: daemon, want: http.StatusOK},
		{name: "the close's prior status overrides older history", observation: "true", closer: controller, undoer: daemon, staleHistory: true, want: http.StatusOK},
		{name: "a legacy close still restores its prior status", observation: "true", closer: controller, undoer: daemon, legacy: true, want: http.StatusOK},
		{name: "a legacy close cannot restore an older status", observation: "true", closer: controller, undoer: daemon, legacy: true, wantStatus: "todo", want: http.StatusForbidden},
		{name: "a different known person closed before publication", observation: "true", requester: "other-person", closer: browser, undoer: daemon, want: http.StatusOK},
		{name: "a different known person closed through a personal bearer", observation: "true", requester: "other-person", closer: person, undoer: daemon, wantCloseOwner: brokerTestPerson, want: http.StatusOK},
		{name: "the requester closed before publication", observation: "true", requester: brokerTestPerson, closer: browser, undoer: daemon, want: http.StatusForbidden},
		{name: "unprovable author of a person's close", observation: "true", requester: "other-person", closer: person, undoer: daemon, unknownPerson: true, want: http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			child := rig.issue(t, nil, parent, "todo")
			setChildStatusAsPerson(t, rig, child, "testing")
			beforeClose := issueLastSeq(t, rig.database, child)
			requireTaken(t, "close before Dispatch observes the wait", patch.write(t, rig, row.closer, child, "done", false), http.StatusOK)
			if row.wantCloseOwner != "" {
				var kind, owner, stamp string
				err := rig.database.Pool.QueryRow(t.Context(), `select actor->>'kind', actor->>'owner', payload->>'closed_by_person'
					from events where issue_key = $1 and type = 'issue.closed'`, child).Scan(&kind, &owner, &stamp)
				if err != nil || kind != "session" || owner != row.wantCloseOwner || stamp != "true" {
					t.Fatalf("close actor %s owned by %q, closed_by_person %q (%v); want a stamped session owned by %q", kind, owner, stamp, err, row.wantCloseOwner)
				}
			}
			if row.staleHistory {
				var prior string
				if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'previous_status', '')
					from events where issue_key = $1 and type = 'issue.closed'`, child).Scan(&prior); err != nil || prior != "testing" {
					t.Errorf("the close carries prior status %q (%v), want testing", prior, err)
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `update events
					set payload = jsonb_set(payload, '{status}', '"todo"')
					where issue_key = $1 and seq = $2`, child, beforeClose); err != nil {
					t.Fatal(err)
				}
			}
			if row.legacy {
				var hasPreviousStatus bool
				err := rig.database.Pool.QueryRow(t.Context(), `update events set payload = payload - 'previous_status'
					where issue_key = $1 and type = 'issue.closed' and payload ? 'previous_status'
					returning payload ? 'previous_status'`, child).Scan(&hasPreviousStatus)
				if err != nil || hasPreviousStatus {
					t.Fatalf("remove previous_status from the close: field remains %t, error %v", hasPreviousStatus, err)
				}
			}
			if row.unknownPerson {
				if _, err := rig.database.Pool.Exec(t.Context(), `update events set actor = actor - 'owner'
					where issue_key = $1 and type = 'issue.closed'`, child); err != nil {
					t.Fatal(err)
				}
			}
			if row.personReclose {
				setChildStatusAsPerson(t, rig, child, "testing")
				setChildStatusAsPerson(t, rig, child, "done")
			}
			if row.personAncestor {
				setChildStatusAsPerson(t, rig, parent, "done")
			}
			if row.observation != "" {
				seedLegionObservation(t, rig.database, brokerTestProject, child, "close_waits", row.observation, time.Now())
			}
			if row.requester != "" {
				seedLegionObservation(t, rig.database, brokerTestProject, child, "close_wait_requester", fmt.Sprintf("%q", row.requester), time.Now())
			}
			target := row.wantStatus
			if target == "" {
				target = "testing"
			}
			fence := issueLastSeq(t, rig.database, child)
			body := map[string]any{"status": target}
			if row.staleFence {
				body["expected_sequence"] = beforeClose
			} else if !row.withoutFence {
				body["expected_sequence"] = fence
			}
			if row.withSidecar {
				body["external_links"] = []any{}
			}
			before := childStatusSnapshotOf(t, rig, child, parent)
			answer := row.undoer.send(t, http.MethodPatch, "/api/v2/issues/"+child, body)
			switch {
			case row.want == http.StatusConflict:
				requireRefused(t, answer, http.StatusConflict, "ISSUE_CHANGED")
				requireChildStatusUnchanged(t, rig, before, child, parent)
			case row.want == http.StatusForbidden:
				requireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", "closed child")
				requireChildStatusUnchanged(t, rig, before, child, parent)
			case row.personAncestor:
				requireTaken(t, "settle the undo without moving the issue", answer, http.StatusOK)
				if issue := decodeBody[model.Issue](t, answer); issue.Status != "done" || issue.LastSeq != fence {
					t.Errorf("undo answered %s at sequence %d, want done at %d", issue.Status, issue.LastSeq, fence)
				}
				requireChildStatusUnchanged(t, rig, before, child, parent)
			default:
				requireTaken(t, "restore the status before the close", answer, http.StatusOK)
				issues.requireIssue(t, child, "testing", parent)
				issues.requireIssue(t, parent, "in_progress", "")
			}
		})
	}
}
