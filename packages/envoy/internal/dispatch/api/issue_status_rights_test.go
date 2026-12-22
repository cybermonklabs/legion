package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

// childStatusRigOn is childStatusRig on a server that also takes serving's other options.
func childStatusRigOn(t *testing.T, serving testServerOptions) *legionStatusRig {
	t.Helper()
	serving.parentStatusRuleProjects, serving.settle = []string{brokerTestProject}, time.Hour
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
	if challenge := response.Header().Get("WWW-Authenticate"); challenge != "" {
		t.Errorf("%s is not a scope refusal; got WWW-Authenticate: %s", code, challenge)
	}
}

func TestTheManagingArchitectCannotReopenAClosedChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.provenSession(t, childStatusArchitect)
	patch := childStatusRoutes[0]
	for _, parentStatus := range []string{"in_progress", "done"} {
		t.Run(parentStatus, func(t *testing.T) {
			root := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, root, architectOf(childStatusArchitect))
			child := rig.issue(t, nil, root, "triage")
			requireTaken(t, "the same architect starts the unstarted child", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
			setChildStatusAsPerson(t, rig, child, "done")
			if parentStatus == "done" {
				setChildStatusAsPerson(t, rig, root, "done")
			}

			before := childStatusSnapshotOf(t, rig, root, child)
			requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false),
				"STATUS_WRITE_NOT_PERMITTED", "closed child")
			requireChildStatusUnchanged(t, rig, before, root, child)
		})
	}
}

func TestManagingArchitectParksAndResumesItsChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	architect := rig.provenSession(t, childStatusArchitect)
	unrelated := rig.provenSession(t, "ses-architect-of-other-tree")
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	other := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, other, architectOf("ses-architect-of-other-tree"))
	for _, route := range childStatusRoutes {
		for _, move := range []struct{ before, after string }{
			{"in_progress", "backlog"}, {"backlog", "todo"}, {"icebox", "todo"},
		} {
			t.Run(route.name+"/"+move.before+" to "+move.after, func(t *testing.T) {
				child := rig.issue(t, nil, root, move.before)
				before := childStatusSnapshotOf(t, rig, root, child)
				requireChildStatusRefusal(t, route.write(t, rig, unrelated, child, move.after, false),
					"STATUS_WRITE_NOT_PERMITTED", move.after)
				requireChildStatusUnchanged(t, rig, before, root, child)

				requireTaken(t, "the managing architect sets "+move.after, route.write(t, rig, architect, child, move.after, false), http.StatusOK)
				(ruleRig{database: rig.database}).requireIssue(t, child, move.after, root)
				(ruleRig{database: rig.database}).requireIssue(t, root, "in_progress", "")
				// Dispatch appends child.status on the parent. That advances its event cursor
				// without moving the parent itself.
				if got := childStatusSnapshotOf(t, rig, root)[0].events; got != before[0].events+1 {
					t.Fatalf("%s has %d events after its child's move, want %d", root, got, before[0].events+1)
				}
				var parentEvent, childKey, from, to string
				if err := rig.database.Pool.QueryRow(t.Context(), `select type,
					coalesce(payload->>'child_key', ''), coalesce(payload->>'from', ''), coalesce(payload->>'to', '')
					from events where issue_key = $1 order by seq desc limit 1`, root).
					Scan(&parentEvent, &childKey, &from, &to); err != nil ||
					parentEvent != "child.status" || childKey != child || from != move.before || to != move.after {
					t.Fatalf("%s event = %q %q %q to %q, err %v; want only the child.status notification", root, parentEvent, childKey, from, to, err)
				}
				var status, statusRole string
				var rights bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'status',
					coalesce(payload->>'status_role', ''), coalesce((payload->>'status_rights')::boolean, false)
					from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).
					Scan(&status, &statusRole, &rights); err != nil || status != move.after || statusRole != "" || !rights {
					t.Fatalf("%s transition event: status %q, status role %q, rights %t, err %v; want authorized %q with no controller attribution",
						child, status, statusRole, rights, err, move.after)
				}
			})
		}
	}

	t.Run("the managing architect resumes the child it parked", func(t *testing.T) {
		child := rig.issue(t, nil, root, "in_progress")
		patch := childStatusRoutes[0]
		requireTaken(t, "the managing architect parks the child", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "backlog", root)
		requireTaken(t, "the managing architect resumes the child", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", root)
	})
}

func TestChildTodoRequiresTheCurrentManagingArchitect(t *testing.T) {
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
		{"", "in_progress", "started"},
		{"backlog", "triage", "paused"}, {"in_progress", "triage", "started"}, {"todo", "triage", "paused"},
	} {
		t.Run(row.prior+" to "+row.current, func(t *testing.T) {
			child := rig.issue(t, nil, root, row.prior)
			setChildStatusAsPerson(t, rig, child, row.current)
			before := childStatusSnapshotOf(t, rig, root, child)
			if row.current == "triage" {
				requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", row.reason)
				requireChildStatusUnchanged(t, rig, before, root, child)
			}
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

	t.Run("the controller and a person keep their child status authority", func(t *testing.T) {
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
			{"backlog", "true"}, {"todo", ""}, {"icebox", ""},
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
		requireChildStatusRefusal(t, patch.write(t, rig, architect, target, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
		requireChildStatusUnchanged(t, rig, before, target)
		requireTaken(t, "ordinary session writes a root status outside the rule", architect.send(t, http.MethodPatch,
			"/api/v1/issues/"+target, map[string]any{"status": "icebox", "status_role": "controller", "status_rights": true}), http.StatusOK)
		expectEvent(target, "icebox", "", "")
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

// TestAnIssueWriteRecordsAPersonScopedWriter: the issue event of a write records by_person where
// the writer's credential holds the person scope: a browser sign-in, a personal token holding
// person and a broker token scoped to a person, the two bearers of which record their actor as a
// session. A status move, a parent move and a create record it alike. A credential without that
// scope records none, and neither does a person's pod's token, which holds it and acts for its
// person but is never the person (model.Credential.IsPerson), nor the reopen that Dispatch's
// parent-status rule writes above a child a person reopens. So a person's todo on a Legion child,
// which Dispatch authorizes as it authorizes the managing architect's, is told apart from the
// architect's by this field alone. A pod's todo on that child is refused, since the pod is no person.
func TestAnIssueWriteRecordsAPersonScopedWriter(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	type writeEvent struct {
		kind, actorKind, actorID string
		byPerson, rights         bool
	}
	newest := func(t *testing.T, key string) writeEvent {
		t.Helper()
		var event writeEvent
		if err := rig.database.Pool.QueryRow(t.Context(), `select type, actor->>'kind', actor->>'id',
			coalesce(payload->'by_person' = 'true'::jsonb, false), coalesce(payload->'status_rights' = 'true'::jsonb, false)
			from events where issue_key = $1 and type in ('issue.created', 'issue.updated', 'issue.closed')
			order by seq desc limit 1`, key).Scan(&event.kind, &event.actorKind, &event.actorID, &event.byPerson, &event.rights); err != nil {
			t.Fatalf("read %s's newest issue event: %v", key, err)
		}
		return event
	}
	pod := rig.brokerCredential(t, "a person's pod's token", func(answer *ciphertoken.Introspection) {
		answer.ProjectScope, answer.Projects, answer.PersonPod = ciphertoken.ProjectScopePerson, nil, true
	})
	holdsPerson := map[string]bool{legionBrowserSignIn: true, "a personal token holding person": true, legionPersonScopedToken: true}
	for _, credential := range append(append([]legionCredential(nil), rig.credentials...), pod) {
		if credential.verdict == legionRefusedFirst {
			continue
		}
		t.Run(credential.name, func(t *testing.T) {
			key, parent := rig.issue(t, nil, "", ""), rig.issue(t, nil, "", "")
			for _, write := range []struct {
				name string
				body map[string]any
			}{
				{"moves an issue to todo", map[string]any{"status": "todo"}},
				{"moves an issue under a parent", map[string]any{"parent": parent}},
			} {
				requireTaken(t, credential.name+" "+write.name, credential.send(t, http.MethodPatch, "/api/v1/issues/"+key, write.body), http.StatusOK)
				if got := newest(t, key); got.kind != "issue.updated" || got.byPerson != holdsPerson[credential.name] {
					t.Errorf("%s %s: %s is an %s by %s:%s recording by_person %t, want issue.updated recording %t",
						credential.name, write.name, key, got.kind, got.actorKind, got.actorID, got.byPerson, holdsPerson[credential.name])
				}
			}
		})
	}

	t.Run("a create", func(t *testing.T) {
		for _, as := range []legionCredential{rig.credential(t, legionPersonScopedToken), rig.credential(t, legionSharedToken), pod} {
			name := as.name
			created := as.send(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": brokerTestProject, "title": rig.title(), "force": true})
			if created.Code != http.StatusCreated {
				t.Fatalf("%s creates an issue: status=%d body=%s", name, created.Code, created.Body.String())
			}
			key := decodeBody[model.Issue](t, created).Key
			if got := newest(t, key); got.kind != "issue.created" || got.byPerson != holdsPerson[name] {
				t.Errorf("the create of %s by %s is %+v, want issue.created recording by_person %t", key, name, got, holdsPerson[name])
			}
		}
	})

	t.Run("a person's todo on a Legion child against the managing architect's", func(t *testing.T) {
		root := rig.issue(t, []string{"legion"}, "", "in_progress")
		rig.publishRoles(t, root, architectOf(childStatusArchitect))
		for _, writer := range []struct {
			as       legionCredential
			byPerson bool
		}{
			{rig.provenSession(t, childStatusArchitect), false},
			{rig.credential(t, legionPersonScopedToken), true},
			{rig.credential(t, "a personal token holding person"), true},
		} {
			child := rig.issue(t, nil, root, "triage")
			requireTaken(t, writer.as.name+" sets the child todo", writer.as.send(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]any{"status": "todo"}), http.StatusOK)
			if got := newest(t, child); got.actorKind != "session" || !got.rights || got.byPerson != writer.byPerson {
				t.Errorf("the todo of %s on %s is %+v; want a session's authorized todo recording by_person %t", writer.as.name, child, got, writer.byPerson)
			}
		}
		child := rig.issue(t, nil, root, "triage")
		before := childStatusSnapshotOf(t, rig, child)
		requireChildStatusRefusal(t, pod.send(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}),
			"STATUS_WRITE_NOT_PERMITTED", "todo")
		requireChildStatusUnchanged(t, rig, before, child)
	})

	t.Run("the reopen above a child a person reopens", func(t *testing.T) {
		parent := rig.issue(t, nil, "", "in_progress")
		child := rig.issue(t, nil, parent, "in_progress")
		setChildStatusAsPerson(t, rig, child, "done")
		setChildStatusAsPerson(t, rig, parent, "done")
		requireTaken(t, "a person's token reopens the child", rig.credential(t, legionPersonScopedToken).send(t, http.MethodPatch, "/api/v1/issues/"+child,
			map[string]any{"status": "todo"}), http.StatusOK)
		if got := newest(t, child); !got.byPerson {
			t.Errorf("the person's reopen of %s records no by_person: %+v", child, got)
		}
		(ruleRig{database: rig.database}).requireIssue(t, parent, "in_progress", "")
		if got := newest(t, parent); got.actorKind != parentStatusRuleActor.Kind || got.actorID != parentStatusRuleActor.ID || got.byPerson {
			t.Errorf("the reopen of %s above %s is %+v; want Dispatch's system actor %s:%s and no by_person",
				parent, child, got, parentStatusRuleActor.Kind, parentStatusRuleActor.ID)
		}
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

func mergedWorkWaiting(t *testing.T, rig *legionStatusRig, parent string, at time.Time) string {
	t.Helper()
	var labels []string
	if parent == "" {
		labels = []string{"legion"}
	}
	key := rig.issue(t, labels, parent, "testing")
	seedLegionObservation(t, rig.database, brokerTestProject, key, "close_waits", "true", at)
	return key
}

func TestOnlyLegionsCompletionOrAPersonClosesMergedWorkThatWaits(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	controller := rig.provenSession(t, childStatusController)
	session := rig.provenSession(t, childStatusArchitect)
	person := rig.credential(t, "a personal token holding person")
	daemon := rig.credential(t, legionDaemonToken)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	patch := childStatusRoutes[0]
	now := time.Now()
	for _, tree := range []struct{ name, parent string }{{"child", root}, {"root", ""}} {
		t.Run(tree.name, func(t *testing.T) {
			for _, cleared := range []string{"null", "false"} {
				t.Run("cleared to "+cleared, func(t *testing.T) {
					passed := mergedWorkWaiting(t, rig, tree.parent, now)
					if cleared == "false" {
						seedLegionObservation(t, rig.database, brokerTestProject, passed, legion.FieldPhase, `"verifying"`, now)
					}
					seedLegionObservation(t, rig.database, brokerTestProject, passed, "close_waits", cleared, now.Add(time.Second))
					requireTaken(t, "the controller closes it once the daemon no longer reports that the close waits", patch.write(t, rig, controller, passed, "done", false), http.StatusOK)
					(ruleRig{database: rig.database}).requireIssue(t, passed, "done", tree.parent)
				})
			}

			refused := []legionCredential{controller}
			if tree.parent == "" {
				refused = append(refused, session)
			}
			for _, route := range childStatusRoutes {
				t.Run(route.name, func(t *testing.T) {
					waiting := mergedWorkWaiting(t, rig, tree.parent, now)
					before := childStatusSnapshotOf(t, rig, root, waiting)
					for _, as := range refused {
						if route.cascade {
							requireChildStatusRefusal(t, route.write(t, rig, as, waiting, "done", true), "STATUS_WRITE_NOT_PERMITTED", "close waits")
						}
						requireChildStatusRefusal(t, route.write(t, rig, as, waiting, "done", false), "STATUS_WRITE_NOT_PERMITTED", "close waits")
						requireChildStatusUnchanged(t, rig, before, root, waiting)
					}
				})
			}

			waiting := mergedWorkWaiting(t, rig, tree.parent, now)
			requireTaken(t, "a person closes merged work that waits", patch.write(t, rig, person, waiting, "done", false), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, waiting, "done", tree.parent)

			completed := mergedWorkWaiting(t, rig, tree.parent, now)
			requireTaken(t, "the daemon's completion", patch.write(t, rig, daemon, completed, "done", false), http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, completed, "done", tree.parent)
		})
	}
}

func TestAControllersRefusedCloseSettlesNoDocument(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	controller := rig.provenSession(t, childStatusController)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.personIssue(t, map[string]any{"parent": root, "spec": "Context\n"})
	setChildStatusAsPerson(t, rig, child.Key, "testing")
	if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, child.PrimaryArtifactID,
		"Context\n\n:::ask{#waiting-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
		model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	seedLegionObservation(t, rig.database, brokerTestProject, child.Key, "close_waits", "true", now)
	before := childStatusSnapshotOf(t, rig, root, child.Key)
	versions := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
	patch := childStatusRoutes[1]
	requireChildStatusRefusal(t, patch.write(t, rig, controller, child.Key, "done", false), "STATUS_WRITE_NOT_PERMITTED", "close waits")
	if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after != versions {
		t.Errorf("the refused close left %d document versions, want %d", after, versions)
	}
	requireChildStatusUnchanged(t, rig, before, root, child.Key)

	seedLegionObservation(t, rig.database, brokerTestProject, child.Key, "close_waits", "null", now.Add(time.Second))
	requireTaken(t, "the same close after the observation clears", patch.write(t, rig, controller, child.Key, "done", false), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child.Key, "done", root)
	if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after <= versions {
		t.Errorf("the accepted close left %d document versions, want more than %d: the pending edit did not settle", after, versions)
	}
}

func TestACloseThatWaitsInAnUnlistedProjectUnderAListedAncestor(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	createTestProject(t, rig.handler, ruleUnlistedProject)
	nameLegionDaemon(t, rig.handler, ruleUnlistedProject, "http://legion-other.example.invalid")
	agent := rig.brokerCredential(t, "agent of the unlisted project", func(answer *ciphertoken.Introspection) {
		answer.Projects = []string{ruleUnlistedProject}
	})
	issues := ruleRig{handler: rig.handler, database: rig.database}
	root := rig.issue(t, nil, "", "in_progress")
	parent := issues.fileIn(t, ruleUnlistedProject, "Unlisted parent below a listed issue", "in_progress", root)
	child := issues.fileIn(t, ruleUnlistedProject, "Unlisted child whose close waits", "testing", parent)
	now := time.Now()
	patch := childStatusRoutes[1]
	seedLegionObservation(t, rig.database, ruleUnlistedProject, child, "close_waits", "true", now)
	before := childStatusSnapshotOf(t, rig, root, parent, child)
	requireChildStatusRefusal(t, patch.write(t, rig, agent, child, "done", false), "STATUS_WRITE_NOT_PERMITTED", "close waits")
	requireChildStatusUnchanged(t, rig, before, root, parent, child)

	seedLegionObservation(t, rig.database, ruleUnlistedProject, child, "close_waits", "null", now.Add(time.Second))
	requireTaken(t, "close the same child after the observation clears", patch.write(t, rig, agent, child, "done", false), http.StatusOK)
	issues.requireIssue(t, child, "done", parent)

	otherParent := issues.fileIn(t, ruleUnlistedProject, "Parent with no listed ancestor", "in_progress", "")
	otherChild := issues.fileIn(t, ruleUnlistedProject, "Child with no listed ancestor", "testing", otherParent)
	seedLegionObservation(t, rig.database, ruleUnlistedProject, otherChild, "close_waits", "true", now)
	requireTaken(t, "close under only unlisted projects", patch.write(t, rig, agent, otherChild, "done", false), http.StatusOK)
	issues.requireIssue(t, otherChild, "done", otherParent)
}

func TestAControllersCascadeLeavesTheParentOpenWhenAChildsCloseWaits(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	controller := rig.provenSession(t, childStatusController)
	issues := ruleRig{database: rig.database}
	for _, route := range childStatusRoutes[2:4] {
		t.Run(route.name, func(t *testing.T) {
			parent := rig.issue(t, nil, "", "in_progress")
			child := rig.issue(t, []string{"legion"}, parent, "testing")
			now := time.Now()
			seedLegionObservation(t, rig.database, brokerTestProject, child, "close_waits", "true", now)
			before := childStatusSnapshotOf(t, rig, parent, child)
			requireChildStatusRefusal(t, route.write(t, rig, controller, parent, "done", false), "STATUS_WRITE_NOT_PERMITTED", "close waits")
			requireChildStatusUnchanged(t, rig, before, parent, child)

			seedLegionObservation(t, rig.database, brokerTestProject, child, "close_waits", "null", now.Add(time.Second))
			requireTaken(t, "cascade after the child no longer waits", route.write(t, rig, controller, parent, "done", false), http.StatusOK)
			issues.requireIssue(t, parent, "done", "")
			issues.requireIssue(t, child, "done", parent)
		})
	}
}

func TestDeletingTheDaemonSettingLeavesNoCloseRestriction(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	controller := rig.provenSession(t, childStatusController)
	root := rig.issue(t, nil, "", "in_progress")
	child := mergedWorkWaiting(t, rig, root, time.Now())
	patch := childStatusRoutes[1]
	before := childStatusSnapshotOf(t, rig, root, child)
	requireChildStatusRefusal(t, patch.write(t, rig, controller, child, "done", false), "STATUS_WRITE_NOT_PERMITTED", "close waits")
	requireChildStatusUnchanged(t, rig, before, root, child)

	requireTaken(t, "remove the daemon setting", rig.asPerson(t, http.MethodDelete,
		"/api/v2/projects/"+brokerTestProject+"/legion/daemon", nil), http.StatusNoContent)
	var stored string
	if err := rig.database.Pool.QueryRow(t.Context(), `select value::text from legion_current
		where project = $1 and issue_key = $2 and field = 'close_waits'`, brokerTestProject, child).Scan(&stored); err != nil || stored != "true" {
		t.Fatalf("leftover close_waits = %q, error %v; want true after removing the setting", stored, err)
	}
	requireTaken(t, "close with no configured daemon", patch.write(t, rig, controller, child, "done", false), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "done", root)
}

func TestOnlyThePersonWhoRequestedTheChangeCanCloseItWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://legion.example.invalid")
	person := rig.credential(t, legionBrowserSignIn)
	daemon := rig.credential(t, legionDaemonToken)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	for _, tc := range []struct {
		requester string
		writer    legionCredential
		want      int
	}{
		{requester: "other-person", writer: person, want: http.StatusForbidden},
		{requester: brokerTestPerson, writer: person, want: http.StatusOK},
		{requester: "other-person", writer: daemon, want: http.StatusOK},
		{writer: person, want: http.StatusOK},
	} {
		child := mergedWorkWaiting(t, rig, root, time.Now())
		if tc.requester != "" {
			seedLegionObservation(t, rig.database, brokerTestProject, child, "close_wait_requester", fmt.Sprintf("%q", tc.requester), time.Now())
		}
		before := childStatusSnapshotOf(t, rig, root, child)
		answer := childStatusRoutes[1].write(t, rig, tc.writer, child, "done", false)
		if tc.want == http.StatusForbidden {
			requireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", tc.requester)
			requireChildStatusUnchanged(t, rig, before, root, child)
		} else {
			requireTaken(t, "the requester, the daemon, or a person for an unnamed request can close", answer, http.StatusOK)
			(ruleRig{database: rig.database}).requireIssue(t, child, "done", root)
		}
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

// TestAMovedControllerBindingRefusesOnlyTheMovesItGranted: a controller's status write reads the
// status binding before its write phase and again under its row lock there. When the binding moves
// in between, a move only the binding allowed (a Legion root's backlog) is refused and changes
// nothing, and a move any agent may make (the root's icebox) commits and names no controller.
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
	}{{"icebox", false}, {"backlog", true}} {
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

// controllerBindingReads counts the reads of project_controllers a request marked with it sends.
type controllerBindingReads struct{ sent atomic.Int32 }

type controllerBindingReadsKey struct{}

func (reads *controllerBindingReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(controllerBindingReadsKey{}) != nil && strings.Contains(data.SQL, "from project_controllers") {
		reads.sent.Add(1)
	}
	return ctx
}

func (*controllerBindingReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAControllersReopenReadsItsBindingOnceAndRechecksIt: the controller's reopen of a closed Legion
// child is named status_role controller from the reopen gate's decision, which reads the status
// binding once before the write phase and once under its row lock there, and no third time.
func TestAControllersReopenReadsItsBindingOnceAndRechecksIt(t *testing.T) {
	t.Parallel()
	reads := &controllerBindingReads{}
	rig := childStatusRigOn(t, testServerOptions{tracer: reads})
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "done")
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusController
	rig.broker.Says("reopening-controller", token)
	reopen := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "reopening-controller", map[string]any{"status": "todo"})
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, reopen.WithContext(context.WithValue(reopen.Context(), controllerBindingReadsKey{}, true)))
	requireTaken(t, "the controller reopens the child", response, http.StatusOK)
	var status, role string
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'status', coalesce(payload->>'status_role', '')
		from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).Scan(&status, &role); err != nil {
		t.Fatal(err)
	}
	if status != "todo" || role != "controller" {
		t.Errorf("%s's reopen event: status %q, status_role %q; want todo by the controller", child, status, role)
	}
	if sent := reads.sent.Load(); sent != 2 {
		t.Errorf("the reopen read project_controllers %d times, want 2: the gate's decision and its recheck under the row lock", sent)
	}
}

// TestTheChildStatusRefusalsAreDeclaredOnTheirV2Routes: each code a v2 route answers an
// unrelated agent's status write or legion label removal with is listed, at the status it
// answered, in that operation's x-refusal-codes.
func TestTheChildStatusRefusalsAreDeclaredOnTheirV2Routes(t *testing.T) {
	t.Parallel()
	operations := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{deps: Deps{TestHooksEnabled: true}}).routes()) {
		operations[route.Method+" "+route.Pattern] = route
	}
	rig := childStatusRig(t)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	stranger := rig.provenSession(t, "ses-unrelated-agent")
	for _, refused := range []struct {
		name, operation string
		send            func() *httptest.ResponseRecorder
	}{
		{"a status write", "PATCH /api/v2/issues/{key}", func() *httptest.ResponseRecorder {
			return childStatusRoutes[1].write(t, rig, stranger, rig.issue(t, nil, root, "triage"), "backlog", false)
		}},
		{"a marked status write", "POST /api/v2/issues/{key}/status-writes", func() *httptest.ResponseRecorder {
			return childStatusRoutes[5].write(t, rig, stranger, rig.issue(t, nil, root, "triage"), "backlog", false)
		}},
		{"a legion label removal", "PATCH /api/v2/issues/{key}", func() *httptest.ResponseRecorder {
			return stranger.send(t, http.MethodPatch, "/api/v2/issues/"+root, map[string]any{"labels": []string{}})
		}},
	} {
		response := refused.send()
		code := decodeBody[refusalAnswer](t, response).Code
		if response.Code != http.StatusForbidden {
			t.Errorf("%s answered %d %s, want a 403 refusal", refused.name, response.Code, response.Body.String())
			continue
		}
		if listed := openAPIOperationCodes(operations[refused.operation])[code]; listed != any(response.Code) {
			t.Errorf("%s: %s answered %d %s, which its x-refusal-codes lists at %v", refused.name, refused.operation, response.Code, code, listed)
		}
	}
}

// TestAPersonsPodTokenHasNoPersonsStatusRights: a person's pod token holds the person scope but is
// never the person (personPodRequest), so its move of a Legion child to backlog and its removal of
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

func TestStatusEventsIdentifyAPersonsOwnBearerWrites(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	caller := newBrokerCaller(t)
	own := personScopedTokenAnswer(caller.jkt)
	own.Person = strings.ToUpper(brokerTestPerson)
	pod := own
	pod.PersonPod = true
	rig.broker.Says("person-token", own)
	rig.broker.Says("pod-token", pod)

	issue := rig.issue(t, nil, "", "triage")
	for _, tc := range []struct {
		name, token, status, typ string
		personMove, personClose  string
		expectPreviousStatus     string
	}{
		{"the person moves to todo", "person-token", "todo", "issue.updated", "true", "", ""},
		{"the person writes the same status", "person-token", "todo", "issue.updated", "", "", ""},
		{"the person's pod moves to in progress", "pod-token", "in_progress", "issue.updated", "", "", ""},
		{"the person closes", "person-token", "done", "issue.closed", "true", "true", "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireTaken(t, tc.name, rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, tc.token,
				map[string]any{"status": tc.status})), http.StatusOK)
			var kind, owner, personMove, personClose, previousStatus string
			if err := rig.database.Pool.QueryRow(t.Context(), `select actor->>'kind', actor->>'owner',
				coalesce((payload->'status_by_person')::text, ''), coalesce((payload->'closed_by_person')::text, ''),
				coalesce(payload->>'previous_status', '')
				from events where issue_key = $1 and type = $2 and seq = (select last_seq from issues where key = $1)`,
				issue, tc.typ).Scan(&kind, &owner, &personMove, &personClose, &previousStatus); err != nil {
				t.Fatalf("read %s's event: %v", issue, err)
			}
			if kind != "session" || owner != brokerTestPerson || personMove != tc.personMove || personClose != tc.personClose || previousStatus != tc.expectPreviousStatus {
				t.Errorf("event = %s owned by %q, status_by_person %q, closed_by_person %q, previous_status %q; want session owned by %q, %q, %q, %q",
					kind, owner, personMove, personClose, previousStatus, brokerTestPerson, tc.personMove, tc.personClose, tc.expectPreviousStatus)
			}
		})
	}
}
