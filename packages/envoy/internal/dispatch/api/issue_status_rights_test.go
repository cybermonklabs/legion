package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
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
	return childStatusRigOn(t, testServerOptions{})
}

func childStatusRigOn(t *testing.T, serving testServerOptions) *legionStatusRig {
	t.Helper()
	serving.parentStatusRuleProjects = []string{brokerTestProject}
	return provenSessionsRigOn(t, serving)
}

func provenSessionsRigOn(t *testing.T, serving testServerOptions) *legionStatusRig {
	t.Helper()
	serving.settle = time.Hour
	rig := newLegionStatusRigOn(t, serving)
	requireTaken(t, "bind the status controller without granting P0", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": nil, "status_session": childStatusController, "revision": 1}), http.StatusOK)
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
	cascade, marked, state        bool
}

var childStatusRoutes = []childStatusRoute{
	{name: "v1 patch", method: http.MethodPatch, version: "v1"},
	{name: "v2 patch", method: http.MethodPatch, version: "v2"},
	{name: "v1 cascade", method: http.MethodPost, version: "v1", suffix: "/status-change", cascade: true},
	{name: "v2 cascade", method: http.MethodPatch, version: "v2", cascade: true},
	{name: "v1 marked write", method: http.MethodPost, version: "v1", suffix: "/status-writes", marked: true},
	{name: "v2 marked write", method: http.MethodPost, version: "v2", suffix: "/status-writes", marked: true},
	{name: "v2 state", method: http.MethodPut, version: "v2", suffix: "/state", state: true},
	{name: "v2 state cascade", method: http.MethodPut, version: "v2", suffix: "/state", state: true, cascade: true},
}

func cascadingStatusRoutes() []childStatusRoute {
	return slices.DeleteFunc(slices.Clone(childStatusRoutes), func(route childStatusRoute) bool { return !route.cascade })
}

func (route childStatusRoute) write(t *testing.T, rig *legionStatusRig, as legionCredential, key, status string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"status": status}
	if route.state {
		body = map[string]any{"state": status}
	}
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
	if challenge := response.Header().Get("WWW-Authenticate"); challenge != "" {
		t.Errorf("%s is not a scope refusal; got WWW-Authenticate: %s", code, challenge)
	}
}

func TestTurningOnProvenSessionsRequiresDaemonPublishedArchitectsForChildTodo(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, settle: time.Hour})
	architect := rig.provenSession(t, childStatusArchitect)
	daemon := rig.credential(t, legionDaemonToken)
	shared := rig.credential(t, legionSharedToken)
	legacyRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	provenRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	holder := issueRoleHolderSetEntry{Role: "architect", Session: childStatusArchitect}
	legacyPath := "/api/v2/issues/" + legacyRoot + "/role-holder-session-set"
	requireTaken(t, "shared token publishes while proven sessions are off", shared.send(t, http.MethodPut, legacyPath, map[string]any{
		"actor": daemonSessionOf(brokerTestProject), "holders": []issueRoleHolderSetEntry{holder},
	}), http.StatusOK)
	requireTaken(t, "daemon proves both architects before the switch", daemon.send(t, http.MethodPut,
		"/api/v2/issues/"+provenRoot+"/role-holder-session-set", map[string]any{
			"holders": []issueRoleHolderSetEntry{holder, {Role: "architect", Session: "ses-z-other-architect"}},
		}), http.StatusOK)

	patch := childStatusRoutes[1]
	child := rig.issue(t, nil, legacyRoot, "triage")
	requireTaken(t, "shared-token row still qualifies while proven sessions are off",
		patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
	switchResponse := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+brokerTestProject+"/proven-sessions", map[string]any{})
	if !answeredProvenSessions(t, "turn proven sessions on", http.StatusOK, switchResponse) {
		t.Fatal("proven sessions stayed off")
	}

	t.Run("daemon-published architect still qualifies", func(t *testing.T) {
		child := rig.issue(t, nil, provenRoot, "triage")
		requireTaken(t, "daemon-published architect sets child to todo", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", provenRoot)
	})
	t.Run("shared-token row no longer grants authority", func(t *testing.T) {
		child := rig.issue(t, nil, legacyRoot, "triage")
		before := childStatusSnapshotOf(t, rig, child)
		requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "daemon must republish "+strings.ToLower(legacyRoot))
		requireChildStatusUnchanged(t, rig, before, child)
	})
	t.Run("identical daemon republication grants authority", func(t *testing.T) {
		before := childStatusSnapshotOf(t, rig, legacyRoot)
		requireTaken(t, "daemon proves the unchanged holder set", daemon.send(t, http.MethodPut, legacyPath, map[string]any{
			"holders": []issueRoleHolderSetEntry{holder},
		}), http.StatusOK)
		requireChildStatusUnchanged(t, rig, before, legacyRoot)
		child := rig.issue(t, nil, legacyRoot, "triage")
		requireTaken(t, "newly proven architect sets child to todo", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", legacyRoot)
	})
}

func TestTheLegacyRoleHolderMirrorDoesNotProveAChangedRole(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, issueRoleHolder{Role: "reviewer", Session: childStatusArchitect})
	tag, err := rig.database.Pool.Exec(t.Context(), `update issue_role_holders set role = 'architect', daemon_proven = true
		where issue_key = $1 and session = $2 and role = 'reviewer'`, root, childStatusArchitect)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the legacy holder's role: rows=%d err=%v", tag.RowsAffected(), err)
	}
	mirrored := readRoleHolderSessionSet(t, rig.handler, root).Holders
	if len(mirrored) != 1 || mirrored[0].Session != childStatusArchitect || mirrored[0].Role != "architect" {
		t.Fatalf("the legacy update mirrored %+v; want the same session as architect", mirrored)
	}
	child := rig.issue(t, nil, root, "triage")
	architect := rig.provenSession(t, childStatusArchitect)
	requireChildStatusRefusal(t, childStatusRoutes[1].write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "daemon must republish "+strings.ToLower(root))
}

func TestAnArchitectCanRequestBlockedWorkBeforeAPersonStopsTheChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	person := rig.credential(t, legionBrowserSignIn)
	blocker := rig.issue(t, nil, "", "todo")
	child := rig.issue(t, []string{"legion"}, parent, "triage")
	path := "/api/v2/issues/" + child
	patch := childStatusRoutes[1]
	requireTaken(t, "the person places the child with an open dependency in backlog", person.send(t, http.MethodPatch, path,
		map[string]any{"status": "backlog", "blocked_by": []string{blocker}}), http.StatusOK)

	requireHeld := func(status string) {
		t.Helper()
		response := person.send(t, http.MethodGet, path+"/workflow", nil)
		requireTaken(t, "read the child's admission hold", response, http.StatusOK)
		got := decodeBody[rule7Snapshot](t, response)
		if got.Status != status || got.Labeled == nil || !*got.Labeled || got.Admission == nil ||
			got.Admission.Eligible || !reflect.DeepEqual(got.Admission.BlockedBy, []string{blocker}) {
			t.Fatalf("%s in %s reads status %q, labeled %v and admission %+v, want the open blocker %s",
				child, status, got.Status, got.Labeled, got.Admission, blocker)
		}
	}
	requireHeld("backlog")
	requireTaken(t, "the managing architect first requests work on the blocked child",
		patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
	requireHeld("todo")

	sequence := issueLastSeq(t, rig.database, child)
	blocked := rig.credential(t, legionDaemonToken).send(t, http.MethodPatch, path, map[string]any{
		"status": "in_progress", "expected_sequence": sequence, "check_admission": true,
	})
	refusal := decodeBody[refusalAnswer](t, blocked)
	if blocked.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" || !strings.Contains(refusal.Error, "no longer qualifies for admission") {
		t.Fatalf("the daemon's checked admission of %s answered %d %s, want a conflict naming the admission check",
			child, blocked.Code, blocked.Body.String())
	}
	var attempts, launches int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_attempts where issue_key = $1),
		(select count(*) from workflow_run_launches where issue_key = $1)`, child).Scan(&attempts, &launches); err != nil {
		t.Fatalf("read the attempts and launches for %s: %v", child, err)
	}
	if attempts != 0 || launches != 0 {
		t.Fatalf("the blocked child %s has %d attempts and %d launches, want none", child, attempts, launches)
	}

	requireTaken(t, "the person later stops the same child", patch.write(t, rig, person, child, "backlog", false), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "backlog", parent)
	var stopRecorded bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (
		select from events where issue_key = $1 and seq > $2 and type = 'issue.updated'
			and actor->>'kind' = 'user' and actor->>'id' = $3 and payload->>'status' = 'backlog'
			and payload->'changed' ? 'status' and payload->>'status_role' = 'person'
	)`, child, sequence, brokerTestPerson).Scan(&stopRecorded); err != nil || !stopRecorded {
		t.Fatalf("read the person's backlog stop for %s after sequence %d: recorded=%t err=%v", child, sequence, stopRecorded, err)
	}
	before := childStatusSnapshotOf(t, rig, child, parent, blocker)
	requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false),
		"STATUS_WRITE_NOT_PERMITTED", "a person stopped this child")
	requireChildStatusUnchanged(t, rig, before, child, parent, blocker)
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
		{"", "icebox", "paused"}, {"", "in_progress", "started"},
		{"in_progress", "triage", "started"}, {"todo", "triage", "paused"}, {"todo", "backlog", "paused"},
	} {
		t.Run(row.prior+" to "+row.current, func(t *testing.T) {
			child := rig.issue(t, nil, root, row.prior)
			setChildStatusAsPerson(t, rig, child, row.current)
			before := childStatusSnapshotOf(t, rig, root, child)
			requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", row.reason)
			requireChildStatusUnchanged(t, rig, before, root, child)
		})
	}

	t.Run("a child a person put in backlog before anyone asked for its work", func(t *testing.T) {
		for _, route := range childStatusRoutes {
			child := rig.issue(t, nil, root, "backlog")
			(ruleRig{database: rig.database}).requireIssue(t, child, "backlog", root)
			requireTaken(t, route.name+": the managing architect sets a never-run child in initial backlog to todo",
				route.write(t, rig, architect, child, "todo", false), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, child, "todo", root)
		}
		child := rig.issue(t, nil, root, "backlog")
		setChildStatusAsPerson(t, rig, child, "triage")
		requireTaken(t, "the managing architect sets a never-run child a person moved back to triage to todo",
			patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", root)
	})

	t.Run("a child the controller put in backlog before anyone asked for its work", func(t *testing.T) {
		controller := rig.provenSession(t, childStatusController)
		child := rig.issue(t, nil, root, "triage")
		requireTaken(t, "the controller puts the never-run child in backlog",
			patch.write(t, rig, controller, child, "backlog", false), http.StatusOK)
		requireTaken(t, "the managing architect sets it to todo",
			patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", root)
	})

	for _, editor := range []struct {
		name string
		as   legionCredential
	}{
		{"person", rig.credential(t, legionBrowserSignIn)},
		{"controller", rig.provenSession(t, childStatusController)},
	} {
		t.Run("first admission after a title edit by the "+editor.name, func(t *testing.T) {
			child := rig.issue(t, nil, root, "backlog")
			const title = "Renamed before first admission"
			edited := editor.as.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"title": title})
			requireTaken(t, "edit the title of the backlogged child", edited, http.StatusOK)
			if got := decodeBody[model.Issue](t, edited).Title; got != title {
				t.Fatalf("edited title = %q, want %q", got, title)
			}
			stored := ruleRig{database: rig.database}
			stored.requireIssue(t, child, "backlog", root)
			requireTaken(t, "the managing architect sets the edited child to todo",
				childStatusRoutes[1].write(t, rig, architect, child, "todo", false), http.StatusOK)
			stored.requireIssue(t, child, "todo", root)
		})
	}

	for _, remover := range managingStopWriters(t, rig) {
		t.Run("a never-run child loses its Legion label to the "+remover.name, func(t *testing.T) {
			child := rig.issue(t, []string{"legion", "keep"}, root, "backlog")
			edited := remover.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"labels": []string{"keep"}})
			requireTaken(t, "remove the child's own Legion label", edited, http.StatusOK)
			if got := decodeBody[model.Issue](t, edited).Labels; len(got) != 1 || got[0] != "keep" {
				t.Fatalf("edited labels = %v, want [keep]", got)
			}
			stored := ruleRig{database: rig.database}
			stored.requireIssue(t, child, "backlog", root)
			before := childStatusSnapshotOf(t, rig, child, root)
			v2 := childStatusRoutes[1]
			requireChildStatusRefusal(t, v2.write(t, rig, architect, child, "todo", false),
				"STATUS_WRITE_NOT_PERMITTED", "legion label was removed")
			requireChildStatusUnchanged(t, rig, before, child, root)
			requireTaken(t, "the "+remover.name+" follows the refusal's remedy",
				v2.write(t, rig, remover, child, "todo", false), http.StatusOK)
			stored.requireIssue(t, child, "todo", root)
		})
	}

	t.Run("a child the controller stopped in backlog stays stopped", func(t *testing.T) {
		controller := rig.provenSession(t, childStatusController)
		for _, prior := range []string{"todo", "in_progress"} {
			child := rig.issue(t, nil, root, prior)
			requireTaken(t, "the controller stops the child", patch.write(t, rig, controller, child, "backlog", false), http.StatusOK)
			before := childStatusSnapshotOf(t, rig, root, child)
			requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED",
				"only a person or the project's controller")
			requireChildStatusUnchanged(t, rig, before, root, child)
		}
	})

	t.Run("a denied child leaves even an allowed earlier cascade step untouched", func(t *testing.T) {
		target := rig.issue(t, []string{"legion"}, "", "triage")
		descendant := rig.issue(t, nil, target, "triage")
		for _, route := range cascadingStatusRoutes() {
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
		for _, route := range cascadingStatusRoutes() {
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

	t.Run("controller attribution and the protected root backlog marker", func(t *testing.T) {
		target := rig.issue(t, []string{"legion"}, "", "in_progress")
		controller := rig.provenSession(t, childStatusController)
		expectEvent := func(key, status, role, rights string) {
			t.Helper()
			var gotStatus, gotRole, gotRights string
			if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'status',
				coalesce(payload->>'status_role', ''), coalesce((payload->'status_rights')::text, '')
				from events where issue_key = $1 and type in ('issue.updated', 'issue.closed')
				order by seq desc limit 1`, key).Scan(&gotStatus, &gotRole, &gotRights); err != nil {
				t.Fatalf("read %s's status event: %v", key, err)
			}
			if gotStatus != status || gotRole != role || gotRights != rights {
				t.Errorf("%s status, role, rights = %q, %q, %q; want %q, %q, %q", key, gotStatus, gotRole, gotRights, status, role, rights)
			}
		}
		for _, move := range []struct{ status, rights string }{
			{"backlog", "true"}, {"todo", ""}, {"icebox", "true"},
		} {
			requireTaken(t, "controller sets root to "+move.status, patch.write(t, rig, controller, target, move.status, false), http.StatusOK)
			expectEvent(target, move.status, "controller", move.rights)
		}

		child := rig.issue(t, nil, target, "triage")
		requireTaken(t, "controller sets child to todo", childStatusRoutes[1].write(t, rig, controller, child, "todo", false), http.StatusOK)
		expectEvent(child, "todo", "controller", "true")

		person := legionCredential{send: rig.bearer(personalTokenHolding(t, rig.database, model.ScopePerson),
			map[string]any{"kind": "session", "id": childStatusController})}
		requireTaken(t, "person names the controller session without taking its role", patch.write(t, rig, person, target, "todo", false), http.StatusOK)
		expectEvent(target, "todo", "", "")
		requireTaken(t, "person parks the root", patch.write(t, rig, person, target, "backlog", false), http.StatusOK)
		expectEvent(target, "backlog", "", "true")
		requireTaken(t, "person starts the root again", patch.write(t, rig, person, target, "todo", false), http.StatusOK)
		requireTaken(t, "publish priority authority without status authority", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
			controllerAPIPath(brokerTestProject), map[string]any{"session": childStatusArchitect, "status_session": nil, "revision": 2}), http.StatusOK)
		before := childStatusSnapshotOf(t, rig, target)
		for _, status := range []string{"backlog", "icebox"} {
			requireChildStatusRefusal(t, patch.write(t, rig, architect, target, status, false), "STATUS_WRITE_NOT_PERMITTED", status)
			requireChildStatusUnchanged(t, rig, before, target)
		}
		requireTaken(t, "ordinary session writes a root status outside the rule", architect.send(t, http.MethodPatch,
			"/api/v1/issues/"+target, map[string]any{"status": "in_progress", "status_role": "controller", "status_rights": true}), http.StatusOK)
		expectEvent(target, "in_progress", "", "")
	})

	t.Run("the daemon's completion is not a pause", func(t *testing.T) {
		child := rig.issue(t, nil, root, "in_progress")
		daemon := rig.credential(t, legionDaemonToken)
		before := childStatusSnapshotOf(t, rig, root, child)
		requireChildStatusRefusal(t, patch.write(t, rig, daemon, child, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, root, child)
		requireTaken(t, "daemon completion", patch.write(t, rig, daemon, child, "done", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "done", root)
		for _, status := range []string{"backlog", "icebox", "triage"} {
			waiting := rig.issue(t, nil, root, status)
			before := childStatusSnapshotOf(t, rig, root, waiting)
			requireChildStatusRefusal(t, patch.write(t, rig, daemon, waiting, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "architect")
			requireChildStatusUnchanged(t, rig, before, root, waiting)
		}
	})

	t.Run("the issue read explains why the child has no start record", func(t *testing.T) {
		child := rig.issue(t, nil, root, "triage")
		requireTaken(t, "set todo", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		expectStartWait := func(want, reason string) {
			t.Helper()
			response := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+child+"?include=legion", nil)
			requireTaken(t, "read the issue", response, http.StatusOK)
			got := decodeBody[struct {
				Status          string `json:"status"`
				StartWait       string `json:"start_wait"`
				StartHoldReason string `json:"start_hold_reason"`
			}](t, response)
			if got.Status != "todo" || got.StartWait != want || got.StartHoldReason != reason {
				t.Errorf("read of %s: %s, want todo with start_wait %q and start_hold_reason %q", child, response.Body, want, reason)
			}
		}
		expectStartWait("daemon_not_configured", "")
		nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
		expectStartWait("awaiting_daemon", "")
		now := time.Now()
		seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":1,"active":[%q],"waiting":[%q]}`, root, child), now)
		expectStartWait("capacity", "")
		seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"blocked":[{"issue":%q,"blockedBy":[%q]}]}`, child, other), now.Add(time.Second))
		expectStartWait("dependency", "")
		recordAdmission := func(value string, at time.Time) {
			t.Helper()
			var state legion.State
			if err := json.Unmarshal([]byte(`{"admission":`+value+`}`), &state); err != nil {
				t.Fatal(err)
			}
			for _, observed := range state.Observations() {
				if observed.Field == legion.FieldAdmission {
					seedLegionObservation(t, rig.database, brokerTestProject, observed.IssueKey, observed.Field, string(observed.Value), at)
					return
				}
			}
			t.Fatal("the daemon's admission block made no observation")
		}
		recordAdmission(fmt.Sprintf(`{"held":[{"issue":%q,"reason":"design_gate","heldBy":[%q]}]}`, child, root), now.Add(2*time.Second))
		expectStartWait("approval", "design_gate")
		seedLegionObservation(t, rig.database, brokerTestProject, child, legion.FieldPhase, `"held"`, now)
		expectStartWait("approval", "design_gate")
		recordAdmission(fmt.Sprintf(`{"held":[{"issue":%q,"reason":"tree_parked"}]}`, child), now.Add(3*time.Second))
		expectStartWait("held", "tree_parked")
		seedLegionObservation(t, rig.database, brokerTestProject, child, legion.FieldPhase, `"planning"`, now.Add(time.Second))
		expectStartWait("", "")
	})
}

func TestOnlyAPersonOrTheControllerRemovesTheLegionLabel(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.provenSession(t, childStatusArchitect)
	controller := rig.provenSession(t, childStatusController)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			issue := rig.issue(t, []string{"Legion", "keep"}, "", "in_progress")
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
			for _, tc := range []struct {
				as         legionCredential
				controller bool
			}{
				{as: controller, controller: true},
				{as: rig.credential(t, "a personal token holding person")},
			} {
				requireTaken(t, "an authorized writer removes Legion", tc.as.send(t, http.MethodPatch, path, replace), http.StatusOK)
				if labels := issueLabels(t, rig.database, issue); !reflect.DeepEqual(labels, []string{"keep"}) {
					t.Errorf("labels = %v, want [keep]", labels)
				}
				var actor, role string
				var statusChanged bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select actor->>'id', coalesce(payload->>'status_role', ''),
					coalesce(payload->'changed' ? 'status', false)
					from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, issue).
					Scan(&actor, &role, &statusChanged); err != nil {
					t.Fatal(err)
				}
				wantRole := ""
				if tc.controller {
					wantRole = "controller"
				}
				if role != wantRole || statusChanged || (actor == childStatusController) != tc.controller {
					t.Errorf("label-only PATCH event: actor=%q role=%q changed status=%t; want role=%q and no status change",
						actor, role, statusChanged, wantRole)
				}
				requireTaken(t, "restore Legion", rig.asPerson(t, http.MethodPatch, path, map[string]any{"labels_add": []string{"LEGION"}}), http.StatusOK)
			}
			openChild := rig.issue(t, nil, issue, "todo")
			before = childStatusSnapshotOf(t, rig, issue, openChild)
			requireParentStatusConflict(t, "controller label removal plus parent close",
				controller.send(t, http.MethodPatch, path, map[string]any{"labels": []string{"keep"}, "status": "done"}), openChild)
			requireChildStatusUnchanged(t, rig, before, issue, openChild)
		})
	}
}

func TestAReplacedManagersStatusWriteCommitsNothing(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	child := rig.issue(t, nil, "", "triage")
	parent := rig.issue(t, nil, "", "triage")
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

// TestAMovedControllerBindingRefusesOnlyTheMovesItGranted: a controller's status write reads the
// status binding before its write phase and again under its row lock there. When the binding moves
// in between, a move only the binding allowed (a Legion root's backlog or icebox) is refused and
// changes nothing, and a move any agent may make (the root's todo) commits and names no controller.
func TestAMovedControllerBindingRefusesOnlyTheMovesItGranted(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusController
	rig.broker.Says("moving-controller", token)
	for _, move := range []struct {
		status  string
		granted bool
	}{{"todo", false}, {"icebox", true}, {"backlog", true}} {
		t.Run(move.status, func(t *testing.T) {
			root := rig.issue(t, []string{"legion"}, "", "in_progress")
			if _, err := rig.database.Pool.Exec(t.Context(), `update project_controllers set status_session = $1 where project_key = $2`,
				childStatusController, brokerTestProject); err != nil {
				t.Fatal(err)
			}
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
			request := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+root, "moving-controller", map[string]any{"status": move.status})
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			if early, replied := storetest.WaitForQueuedBehind(t, hold, pid, answered); replied {
				t.Fatalf("the controller's %s answered %d before it rechecked the binding: %s", move.status, early.Code, early.Body.String())
			}
			before := childStatusSnapshotOf(t, rig, root)
			if err := hold.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the controller's "+move.status, answered)
			if move.granted {
				requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "controller role")
				requireChildStatusUnchanged(t, rig, before, root)
				return
			}
			requireTaken(t, "the controller's unprotected "+move.status, response, http.StatusOK)
			var status, role string
			if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'status', coalesce(payload->>'status_role', '')
				from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, root).Scan(&status, &role); err != nil {
				t.Fatal(err)
			}
			if status != move.status || role != "" {
				t.Errorf("%s's event: status %q, status_role %q; want %s with no status_role", root, status, role, move.status)
			}
		})
	}
}

// TestAChildsStatusAuthorityLocksNoAncestorOfAnotherProject: a Legion child's authority rests on
// its chain within its own project, so the architect's todo, alone or naming the same parent, waits
// on no owner lock of an issue above that chain in another project.
func TestAChildsStatusAuthorityLocksNoAncestorOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": legionOtherProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", legionOtherProject, created.Code, created.Body.String())
	}
	made := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": legionOtherProject, "title": rig.title(), "force": true})
	if made.Code != http.StatusCreated {
		t.Fatalf("make the foreign ancestor: status=%d body=%s", made.Code, made.Body.String())
	}
	foreign := decodeBody[model.Issue](t, made).Key
	root := rig.issue(t, []string{"legion"}, foreign, "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusArchitect
	rig.broker.Says("architect", token)
	for name, body := range map[string]map[string]any{
		"status alone":           {"status": "todo"},
		"status beside a parent": {"status": "todo", "parent": root},
	} {
		t.Run(name, func(t *testing.T) {
			child := rig.issue(t, nil, root, "triage")
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(t.Context(), holder, store.IssueOwner(foreign)); err != nil {
				t.Fatal(err)
			}
			handler, pid := oneConnectionHandler(t, rig.deps)
			request := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "architect", body)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			response, replied := storetest.WaitForQueuedBehind(t, holder, pid, answered)
			if !replied {
				_ = holder.Rollback(t.Context())
				response = testwait.Receive(t, "the architect's todo", answered)
				t.Errorf("the architect's todo of %s waited on the owner lock of %s, an ancestor in another project", child, foreign)
			}
			requireTaken(t, "the architect's todo", response, http.StatusOK)
		})
	}
}

// TestAControllersReopenReadsItsBindingOnceAndRechecksIt: the controller's reopen of a closed Legion
// child is named status_role controller from the reopen gate's decision.
func TestAControllersReopenReadsItsBindingOnceAndRechecksIt(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "done")
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusController
	rig.broker.Says("reopening-controller", token)
	reopen := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "reopening-controller", map[string]any{"status": "todo"})
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, reopen)
	requireTaken(t, "the controller reopens the child", response, http.StatusOK)
	var status, role string
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'status', coalesce(payload->>'status_role', '')
		from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).Scan(&status, &role); err != nil {
		t.Fatal(err)
	}
	if status != "todo" || role != "controller" {
		t.Errorf("%s's reopen event: status %q, status_role %q; want todo by the controller", child, status, role)
	}
}

// TestAPersonsPodTokenHasNoPersonsStatusRights: a person's pod token holds the person scope but is
// never the person (model.Credential.IsPerson), so its move of a Legion child to backlog and its removal of
// the legion label are refused as any agent's are and change nothing; the same person's own token
// takes the move.
func TestAPersonsPodTokenHasNoPersonsStatusRights(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "in_progress")
	caller := newBrokerCaller(t)
	own := personScopedTokenAnswer(caller.jkt)
	pod := own
	pod.PersonPod = true
	rig.broker.Says("pod-token", pod)
	rig.broker.Says("person-token", own)
	before := childStatusSnapshotOf(t, rig, root, child)
	requireChildStatusRefusal(t, rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "pod-token",
		map[string]any{"status": "backlog"})), "STATUS_WRITE_NOT_PERMITTED", "backlog")
	requireChildStatusRefusal(t, rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+root, "pod-token",
		map[string]any{"labels": []string{}})), "LEGION_LABEL_NOT_PERMITTED", "legion label")
	requireChildStatusUnchanged(t, rig, before, root, child)
	requireTaken(t, "the person's own token parks the child", rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "person-token",
		map[string]any{"status": "backlog"})), http.StatusOK)
}

func TestIssueLabelWriteRecordsOnlyAnActualLegionTransition(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	issue := rig.issue(t, []string{"legion"}, "", "in_progress")
	caller := newBrokerCaller(t)
	person := personScopedTokenAnswer(caller.jkt)
	rig.broker.Says("person-token", person)

	for _, tc := range []struct {
		labels []string
		change string
	}{
		{labels: []string{"legion", "docs"}},
		{labels: []string{"docs"}, change: "removed"},
		{labels: []string{"docs", "testing"}},
		{labels: []string{"docs", "Legion"}, change: "added"},
		{labels: []string{"legion"}},
	} {
		request := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, "person-token",
			map[string]any{"labels": tc.labels})
		requireTaken(t, "the person changes labels", rig.serve(request), http.StatusOK)
		var change, actor string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select coalesce(payload->>'legion_label_change', ''), actor->>'id'
			from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'labels'
			order by seq desc limit 1`, issue).Scan(&change, &actor); err != nil {
			t.Fatal(err)
		}
		if change != tc.change || actor != person.Session {
			t.Errorf("labels %v produced %q by actor %q, want %q by %s", tc.labels, change, actor, tc.change, person.Session)
		}
	}
}
