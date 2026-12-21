package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAMovedControllerBindingRefusesAnOffListDeferral(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusController
	rig.broker.Says("moving-off-list-controller", token)

	hold, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(t.Context(), `update project_controllers set status_session = $1 where project_key = $2`,
		"replacement-controller", brokerTestProject); err != nil {
		t.Fatal(err)
	}
	handler, pid := oneConnectionHandler(t, rig.deps)
	request := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+root,
		"moving-off-list-controller", map[string]any{"status": "backlog"})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	if early, replied := storetest.WaitForQueuedBehind(t, hold, pid, answered); replied {
		t.Fatalf("backlog answered %d before rechecking the controller binding: %s", early.Code, early.Body.String())
	}
	before := childStatusSnapshotOf(t, rig, root)
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the old controller's off-list status write", answered)
	requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "controller role")
	requireChildStatusUnchanged(t, rig, before, root)
}

func TestOffListLegionStatusRefusalIncludesMarkedWrites(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	daemon := rig.credential(t, legionDaemonToken)
	for _, route := range childStatusRoutes {
		if !route.marked {
			continue
		}
		t.Run(route.version, func(t *testing.T) {
			child := rig.issue(t, nil, root, "todo")
			before := childStatusSnapshotOf(t, rig, root, child)
			for _, status := range []string{"done", "triage", "backlog", "icebox"} {
				requireChildStatusRefusal(t, route.write(t, rig, architect, child, status, false), "STATUS_WRITE_NOT_PERMITTED", status)
				requireChildStatusUnchanged(t, rig, before, root, child)
			}
			requireTaken(t, "the daemon may complete the child", route.write(t, rig, daemon, child, "done", false), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, child, "done", root)
		})
	}
}

func TestLegionDaemonAndStatusRepairCanMoveLegionChildren(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, false)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	destination := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "todo")
	stored := ruleRig{database: rig.database}
	path := "/api/v2/issues/" + child
	body := map[string]any{"parent": destination}
	before := childStatusSnapshotOf(t, rig, root, destination, child)
	forged := rig.credential(t, "the shared token naming the daemon's session")
	requireChildStatusRefusal(t, forged.send(t, http.MethodPatch, path, body), "TREE_MOVE_NOT_PERMITTED", "cannot detach")
	requireChildStatusUnchanged(t, rig, before, root, destination, child)

	daemon := rig.credential(t, legionDaemonToken)
	requireTaken(t, "the proven project daemon moves the child", daemon.send(t, http.MethodPatch, path, body), http.StatusOK)
	stored.requireIssue(t, child, "todo", destination)

	written, err := rig.served.writeIssue(t.Context(), issueWriteCall{
		writer: parentStatusRuleWriter(), key: child, fields: updateIssueInput{Parent: json.RawMessage("null")}, outliving: t.Context(),
	})
	if err != nil || !written.wrote {
		t.Fatalf("the status repair did not detach %s: wrote=%t err=%v", child, written.wrote, err)
	}
	stored.requireIssue(t, child, "todo", "")
}

func TestLegionRootMoveRefusalNamesWhoCanReparentIt(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	from := rig.issue(t, nil, "", "todo")
	to := rig.issue(t, nil, "", "todo")
	root := rig.issue(t, []string{"legion"}, from, "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	before := childStatusSnapshotOf(t, rig, from, root, to)
	response := architect.send(t, http.MethodPatch, "/api/v2/issues/"+root, map[string]any{"parent": to})
	requireChildStatusRefusal(t, response, "TREE_MOVE_NOT_PERMITTED", "a person or the project's controller")
	if strings.Contains(response.Body.String(), "both parent chains") {
		t.Errorf("the refusal offered a child-move permission to a Legion root: %s", response.Body.String())
	}
	requireChildStatusUnchanged(t, rig, before, from, root, to)
}

func TestLegionMoveAuthorityStopsAtTheProjectBoundary(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	createTestProject(t, rig.handler, legionOtherProject)
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": legionOtherProject, "title": "A foreign Legion root", "labels": []string{"legion"}, "force": true,
	})
	requireTaken(t, "file a foreign Legion root", created, http.StatusCreated)
	foreign := decodeBody[model.Issue](t, created).Key
	from := rig.issue(t, nil, foreign, "todo")
	to := rig.issue(t, nil, foreign, "todo")
	child := rig.issue(t, nil, from, "todo")
	writer := rig.provenSession(t, "ses-ordinary-issue-writer")
	path := "/api/v2/issues/" + child
	body := map[string]any{"parent": to}
	requireTaken(t, "a label above a project boundary does not control this move", writer.send(t, http.MethodPatch, path, body), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "todo", to)

	requireTaken(t, "a person moves the child back and labels its parent", rig.asPerson(t, http.MethodPatch,
		"/api/v2/issues/"+from, map[string]any{"labels": []string{"legion"}}), http.StatusOK)
	requireTaken(t, "a person moves the child into its own project's tree", rig.asPerson(t, http.MethodPatch,
		path, map[string]any{"parent": from}), http.StatusOK)
	before := childStatusSnapshotOf(t, rig, child, from, to, foreign)
	requireChildStatusRefusal(t, writer.send(t, http.MethodPatch, path, body), "TREE_MOVE_NOT_PERMITTED", "cannot detach")
	requireChildStatusUnchanged(t, rig, before, child, from, to, foreign)
}
