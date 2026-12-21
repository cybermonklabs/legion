package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const childStatusArchitect = "ses-current-managing-architect"
const childStatusController = "ses-child-project-controller"

func childStatusRig(t *testing.T) *legionStatusRig {
	t.Helper()
	rig := newLegionStatusRigOn(t, testServerOptions{parentStatusRule: true, settle: time.Hour})
	requireTaken(t, "bind the controller", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": childStatusController, "revision": 1}), http.StatusOK)
	requireTaken(t, "require proven sessions", rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+brokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
	return rig
}

func setChildStatusAsPerson(t *testing.T, rig *legionStatusRig, key, status string) {
	t.Helper()
	requireTaken(t, "person sets status to "+status, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
}

type childStatusRoute struct {
	name, method, version, suffix string
	cascade, marked               bool
}

var childStatusRoutes = []childStatusRoute{
	{name: "v1 patch", method: http.MethodPatch, version: "v1"},
	{name: "v2 patch", method: http.MethodPatch, version: "v2"},
	{name: "v1 cascade", method: http.MethodPost, version: "v1", suffix: "/status-change", cascade: true},
	{name: "v2 cascade", method: http.MethodPatch, version: "v2", cascade: true},
	{name: "v1 marked write", method: http.MethodPost, version: "v1", suffix: "/status-writes", marked: true},
	{name: "v2 marked write", method: http.MethodPost, version: "v2", suffix: "/status-writes", marked: true},
}

func (route childStatusRoute) write(t *testing.T, rig *legionStatusRig, as legionCredential, key, status string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"status": status}
	if route.cascade {
		body["include_children"] = true
		if dryRun {
			body["dry_run"] = true
		}
	}
	if route.marked {
		body["expected_sequence"] = issueLastSeq(t, rig.database, key)
		body["write_id"] = uuid.NewString()
	}
	return as.send(t, route.method, "/api/"+route.version+"/issues/"+key+route.suffix, body)
}

type childStatusSnapshot struct {
	row    string
	events int
}

func childStatusSnapshotOf(t *testing.T, rig *legionStatusRig, keys ...string) []childStatusSnapshot {
	t.Helper()
	var snapshots []childStatusSnapshot
	for _, key := range keys {
		var snap childStatusSnapshot
		if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text,
			(select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).Scan(&snap.row, &snap.events); err != nil {
			t.Fatalf("read issue and event count for %s: %v", key, err)
		}
		snapshots = append(snapshots, snap)
	}
	return snapshots
}

func requireChildStatusUnchanged(t *testing.T, rig *legionStatusRig, before []childStatusSnapshot, keys ...string) {
	t.Helper()
	if after := childStatusSnapshotOf(t, rig, keys...); !reflect.DeepEqual(before, after) {
		t.Fatalf("the status request changed issues or events on %v: before %+v, after %+v", keys, before, after)
	}
}

func requireChildStatusRefusal(t *testing.T, response *httptest.ResponseRecorder, code, reason string) {
	t.Helper()
	refusal := decodeBody[refusalAnswer](t, response)
	if response.Code != http.StatusForbidden || refusal.Code != code || !strings.Contains(strings.ToLower(refusal.Error), reason) {
		t.Errorf("status=%d body=%s; want 403 %s naming %q", response.Code, response.Body.String(), code, reason)
	}
}

func TestChildTodoRequiresTheCurrentManagingArchitectAndAnUnstartedUnpausedChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.provenSession(t, childStatusArchitect)
	root := rig.issue(t, []string{"Legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	unrelated := rig.provenSession(t, "ses-architect-of-other-tree")
	other := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, other, architectOf("ses-architect-of-other-tree"))
	for _, route := range childStatusRoutes {
		t.Run(route.name, func(t *testing.T) {
			child := rig.issue(t, nil, root, "triage")
			before := childStatusSnapshotOf(t, rig, root, child)
			if route.cascade {
				requireChildStatusRefusal(t, route.write(t, rig, unrelated, child, "todo", true), "STATUS_WRITE_NOT_PERMITTED", "architect")
			}
			requireChildStatusRefusal(t, route.write(t, rig, unrelated, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
			requireChildStatusUnchanged(t, rig, before, root, child)
			requireTaken(t, "the managing architect sets todo", route.write(t, rig, architect, child, "todo", false), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, child, "todo", root)
			(ruleRig{database: rig.database}).requireIssue(t, root, "in_progress", "")
			var authorized bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(payload->'status_rights' = 'true'::jsonb, false) from events
				where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).Scan(&authorized); err != nil || !authorized {
				t.Errorf("%s todo lacks the status_rights event fact: %v", child, err)
			}
			if !route.marked {
				after := childStatusSnapshotOf(t, rig, root, child)
				requireTaken(t, "the same todo is a no-op", route.write(t, rig, architect, child, "todo", false), http.StatusOK)
				requireChildStatusUnchanged(t, rig, after, root, child)
			}
		})
	}

	patch := childStatusRoutes[0]
	for _, row := range []struct{ prior, current, reason string }{
		{"", "backlog", "paused"}, {"", "icebox", "paused"}, {"", "in_progress", "started"},
		{"backlog", "triage", "paused"}, {"in_progress", "triage", "started"}, {"todo", "triage", "paused"},
	} {
		t.Run(row.prior+" to "+row.current, func(t *testing.T) {
			child := rig.issue(t, nil, root, row.prior)
			setChildStatusAsPerson(t, rig, child, row.current)
			before := childStatusSnapshotOf(t, rig, root, child)
			requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", row.reason)
			requireChildStatusUnchanged(t, rig, before, root, child)
		})
	}

	t.Run("a denied child leaves even an allowed earlier cascade step untouched", func(t *testing.T) {
		target := rig.issue(t, []string{"legion"}, "", "triage")
		descendant := rig.issue(t, nil, target, "triage")
		for _, route := range childStatusRoutes[2:4] {
			before := childStatusSnapshotOf(t, rig, target, descendant)
			requireChildStatusRefusal(t, route.write(t, rig, unrelated, target, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
			requireChildStatusUnchanged(t, rig, before, target, descendant)
		}
	})

	t.Run("a refused direct close settles no pending document edit", func(t *testing.T) {
		child := rig.personIssue(t, map[string]any{"parent": root, "spec": "Context\n"})
		if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, child.PrimaryArtifactID,
			"Context\n\n:::ask{#child-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
			t.Fatal(err)
		}
		before := childStatusSnapshotOf(t, rig, root, child.Key)
		versions := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
		requireChildStatusRefusal(t, patch.write(t, rig, architect, child.Key, "done", false), "STATUS_WRITE_NOT_PERMITTED", "done")
		requireChildStatusUnchanged(t, rig, before, root, child.Key)
		if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after != versions {
			t.Errorf("the refused close left %d document versions, want %d", after, versions)
		}
	})

	t.Run("unbound grandchild under the Legion root", func(t *testing.T) {
		middle := rig.issue(t, nil, root, "todo")
		child := rig.issue(t, nil, middle, "triage")
		requireTaken(t, "the root's architect sets its grandchild todo", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", middle)
	})

	sibling := rig.issue(t, nil, root, "todo")
	rig.publishRoles(t, sibling, architectOf("ses-sibling-architect"))
	child := rig.issue(t, nil, root, "triage")
	forged := legionCredential{send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": childStatusArchitect, "proven": true})}
	otherProject := rig.brokerCredential(t, "another project with a matching session", func(answer *ciphertoken.Introspection) {
		answer.Session = childStatusArchitect
		answer.Projects = []string{legionOtherProject}
	})
	for _, as := range []legionCredential{rig.provenSession(t, "ses-sibling-architect"), forged, otherProject} {
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.write(t, rig, as, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
		requireChildStatusUnchanged(t, rig, before, root, child)
	}

	t.Run("the credential of another project's controller proves no authority here", func(t *testing.T) {
		foreignController := rig.brokerCredential(t, "controller of a different project", func(answer *ciphertoken.Introspection) {
			answer.Session = childStatusController
			answer.Projects = []string{legionOtherProject}
		})
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.write(t, rig, foreignController, child, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child)
	})

	t.Run("a mixed patch cannot leave the tree and change status", func(t *testing.T) {
		destination := rig.issue(t, nil, "", "in_progress")
		before := childStatusSnapshotOf(t, rig, root, child, destination)
		response := architect.send(t, http.MethodPatch, "/api/v2/issues/"+child,
			map[string]any{"status": "backlog", "parent": destination})
		requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child, destination)
	})

	t.Run("a cascade cannot use a root write to defer its children", func(t *testing.T) {
		for _, route := range childStatusRoutes[2:4] {
			for _, status := range []string{"backlog", "icebox", "triage", "done"} {
				target := rig.issue(t, []string{"legion"}, "", "in_progress")
				rig.publishRoles(t, target, architectOf(childStatusArchitect))
				descendant := rig.issue(t, nil, target, "todo")
				before := childStatusSnapshotOf(t, rig, target, descendant)
				requireChildStatusRefusal(t, route.write(t, rig, architect, target, status, false), "STATUS_WRITE_NOT_PERMITTED", status)
				requireChildStatusUnchanged(t, rig, before, target, descendant)
			}
		}
	})

	t.Run("only the controller or a person moves a paused child back to todo", func(t *testing.T) {
		controller := rig.provenSession(t, childStatusController)
		person := rig.credential(t, "a personal token holding person")
		for _, as := range []legionCredential{controller, person} {
			child := rig.issue(t, nil, root, "todo")
			for _, status := range []string{"backlog", "todo", "icebox", "triage", "done"} {
				requireTaken(t, "an authorized writer moves the child to "+status, patch.write(t, rig, as, child, status, false), http.StatusOK)
				(ruleRig{database: rig.database}).requireIssue(t, child, status, root)
			}
		}
	})

	t.Run("the daemon's completion is not a pause", func(t *testing.T) {
		child := rig.issue(t, nil, root, "in_progress")
		daemon := rig.credential(t, legionDaemonToken)
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.write(t, rig, daemon, child, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child)
		requireTaken(t, "daemon completion", patch.write(t, rig, daemon, child, "done", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "done", root)
	})

	t.Run("the issue read explains why the child has no start record", func(t *testing.T) {
		child := rig.issue(t, nil, root, "triage")
		requireTaken(t, "set todo", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		expectStartWait := func(want string) {
			t.Helper()
			response := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+child+"?include=legion", nil)
			requireTaken(t, "read the issue", response, http.StatusOK)
			got := decodeBody[struct {
				Status string `json:"status"`
				Legion struct {
					StartWait string `json:"start_wait"`
				} `json:"legion"`
			}](t, response)
			if got.Status != "todo" || got.Legion.StartWait != want {
				t.Errorf("read of %s: status=%s start_wait=%q, want todo and %q; %s", child, got.Status, got.Legion.StartWait, want, response.Body.String())
			}
		}
		expectStartWait("daemon_not_configured")
		nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
		expectStartWait("awaiting_daemon")
		now := time.Now()
		seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":1,"active":[%q],"waiting":[%q]}`, root, child), now)
		expectStartWait("capacity")
		seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"blocked":[{"issue":%q,"blockedBy":[%q]}]}`, child, other), now.Add(time.Second))
		expectStartWait("dependency")
		seedLegionObservation(t, rig.database, brokerTestProject, child, legion.FieldPhase, `"planning"`, now)
		expectStartWait("")
	})
}

func TestOnlyAPersonOrTheControllerRemovesTheLegionLabel(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.provenSession(t, childStatusArchitect)
	controller := rig.provenSession(t, childStatusController)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			issue := rig.issue(t, []string{"Legion", "keep"}, "", "todo")
			rig.publishRoles(t, issue, architectOf(childStatusArchitect))
			path := "/api/" + version + "/issues/" + issue
			replace := map[string]any{"labels": []string{"keep"}, "title": "Also change this"}
			before := childStatusSnapshotOf(t, rig, issue)
			for _, as := range []legionCredential{
				architect, rig.credential(t, legionDaemonToken),
				{send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": childStatusController})},
			} {
				requireChildStatusRefusal(t, as.send(t, http.MethodPatch, path, replace), "LEGION_LABEL_NOT_PERMITTED", "legion")
				requireChildStatusUnchanged(t, rig, before, issue)
			}
			requireTaken(t, "an architect can add a label", architect.send(t, http.MethodPatch, path,
				map[string]any{"labels_add": []string{"more"}}), http.StatusOK)
			for _, as := range []legionCredential{controller, rig.credential(t, "a personal token holding person")} {
				requireTaken(t, "an authorized writer removes Legion", as.send(t, http.MethodPatch, path, replace), http.StatusOK)
				if labels := issueLabels(t, rig.database, issue); !reflect.DeepEqual(labels, []string{"keep"}) {
					t.Errorf("labels = %v, want [keep]", labels)
				}
				requireTaken(t, "restore Legion", rig.asPerson(t, http.MethodPatch, path, map[string]any{"labels_add": []string{"LEGION"}}), http.StatusOK)
			}
		})
	}
}

func TestAReplacedManagersStatusWriteCommitsNothing(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	child := rig.issue(t, nil, "", "triage")
	parent := rig.issue(t, nil, "", "triage")
	// The waiting writer must queue on the child before it can lock the parent.
	var order int
	if err := rig.database.Pool.QueryRow(t.Context(), `select sign(hashtext($1)::bigint - hashtext($2)::bigint)::integer`,
		store.IssueOwner(child).LockKey(), store.IssueOwner(parent).LockKey()).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if order == 0 {
		t.Fatal("the fixture's two issue owners share one lock")
	}
	if order > 0 {
		child, parent = parent, child
	}
	requireTaken(t, "label the managing issue", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"labels": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
	path := "/api/v2/issues/" + child
	requireTaken(t, "attach the unstarted child", rig.asPerson(t, http.MethodPatch, path, map[string]any{"parent": parent}), http.StatusOK)
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusArchitect
	rig.broker.Says("old-manager", token)
	proposal := caller.presenting(t, http.MethodPatch, path, "old-manager", map[string]any{"status": "todo"})
	requestHandler, pid := oneConnectionHandler(t, rig.deps)
	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		requestHandler.ServeHTTP(response, proposal)
		answered <- response
	}()
	if early, replied := storetest.WaitForQueuedBehind(t, holder, pid, answered); replied {
		t.Fatalf("old manager answered without waiting for the child lock: %s", early.Body.String())
	}
	const successor = "ses-new-managing-architect"
	rig.publishRoles(t, parent, architectOf(successor))
	before := childStatusSnapshotOf(t, rig, parent, child)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireChildStatusRefusal(t, testwait.Receive(t, "the replaced manager's status response", answered), "STATUS_WRITE_NOT_PERMITTED", "architect")
	requireChildStatusUnchanged(t, rig, before, parent, child)
	fresh := rig.provenSession(t, successor)
	requireTaken(t, "the new manager moves the same child", childStatusRoutes[1].write(t, rig, fresh, child, "todo", false), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "todo", parent)
}
