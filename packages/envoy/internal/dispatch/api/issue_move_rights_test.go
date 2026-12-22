package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	foreign := foreignMoveRoot(t, rig, []string{"legion"})
	from := rig.issue(t, nil, foreign, "triage")
	to := rig.issue(t, nil, foreign, "todo")
	writer := rig.provenSession(t, "ses-ordinary-issue-writer")

	for _, route := range childStatusRoutes[:4] {
		t.Run(route.name, func(t *testing.T) {
			if route.cascade {
				child := rig.issue(t, nil, from, "todo")
				keys := []string{child, from, foreign}
				before := childStatusSnapshotOf(t, rig, keys...)
				response := writer.send(t, route.method, "/api/"+route.version+"/issues/"+from+route.suffix,
					map[string]any{"status": "todo", "unlink_children": true})
				requireChildStatusRefusal(t, response, "TREE_MOVE_NOT_PERMITTED", "cannot detach")
				requireChildStatusUnchanged(t, rig, before, keys...)
				return
			}
			for _, move := range []struct {
				name  string
				to    any
				words string
			}{
				{"detach", nil, "cannot detach"},
				{"move inside the foreign tree", to, "architect of both parent chains"},
			} {
				t.Run(move.name, func(t *testing.T) {
					child := rig.issue(t, nil, from, "todo")
					keys := []string{child, from, to, foreign}
					before := childStatusSnapshotOf(t, rig, keys...)
					response := writer.send(t, route.method, "/api/"+route.version+"/issues/"+child,
						map[string]any{"parent": move.to})
					requireChildStatusRefusal(t, response, "TREE_MOVE_NOT_PERMITTED", move.words)
					requireChildStatusUnchanged(t, rig, before, keys...)
				})
			}
		})
	}

	child := rig.issue(t, nil, from, "todo")
	path := "/api/v2/issues/" + child
	requireTaken(t, "a person can move the child within the foreign tree", rig.asPerson(t, http.MethodPatch,
		path, map[string]any{"parent": to}), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "todo", to)
	requireTaken(t, "a person can detach the child from the foreign tree", rig.asPerson(t, http.MethodPatch,
		path, map[string]any{"parent": nil}), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "todo", "")
}

func TestLegionParentChangeLocksForeignAncestors(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, false)
	createTestProject(t, rig.handler, legionOtherProject)
	caller := newBrokerCaller(t)
	const token = "foreign-ancestor-move-writer"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	for _, test := range []struct {
		name, words string
		old, unlink bool
	}{
		{name: "old chain", words: "cannot detach", old: true},
		{name: "new chain", words: "take_in"},
		{name: "unlink preflight", words: "cannot detach", old: true, unlink: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			foreign := foreignMoveRoot(t, rig, nil)
			parent := rig.issue(t, nil, foreign, "triage")
			if test.unlink {
				parent = rig.issue(t, nil, parent, "triage")
			}
			oldParent := ""
			var newParent any = parent
			if test.old {
				oldParent, newParent = parent, nil
			}
			child := rig.issue(t, nil, oldParent, "todo")
			named, body := child, map[string]any{"parent": newParent}
			if test.unlink {
				named, body = parent, map[string]any{"status": "todo", "unlink_children": true, "dry_run": true}
			}
			before := childStatusSnapshotOf(t, rig, child, parent)
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(foreign)); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(t.Context(), `update issues set labels = array['legion'] where key = $1`, foreign); err != nil {
				t.Fatal(err)
			}
			handler, pid := oneConnectionHandler(t, rig.deps)
			request := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+named, token, body)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			if early, replied := storetest.WaitForQueuedBehind(t, holder, pid, answered); replied {
				t.Fatalf("the move did not wait for foreign ancestor %s: %d %s", foreign, early.Code, early.Body)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the move after the foreign ancestor changed", answered)
			requireChildStatusRefusal(t, response, "TREE_MOVE_NOT_PERMITTED", test.words)
			requireChildStatusUnchanged(t, rig, before, child, parent)
		})
	}
}

func foreignMoveRoot(t *testing.T, rig *legionStatusRig, labels []string) string {
	t.Helper()
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": legionOtherProject, "title": rig.title(), "labels": labels, "force": true,
	})
	requireTaken(t, "file the foreign root", created, http.StatusCreated)
	return decodeBody[model.Issue](t, created).Key
}
