package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The sessions of TestOnlyAPersonOrTheProjectsControllerDetachesWork: the architect of each
// parent, which the project's daemon publishes, and the project's controller, which it binds.
const (
	detachArchitect  = "ses-architect-of-the-parent"
	detachController = "ses-controller-of-the-project"
)

// detachWrite is one write that detaches a child from its parent: a status change of the parent
// with unlink_children, or a write of no parent on the child.
type detachWrite struct {
	name string
	// request is the write's method, path and body for parent and child.
	request func(parent, child string) (method, path string, body map[string]any)
	// closes is that the write also closes the parent.
	closes bool
	// dryRun is the same write as a dry run, nil for a write that has none.
	dryRun func(parent string) (method, path string, body map[string]any)
}

// detachWrites are the four write paths that detach work.
func detachWrites() []detachWrite {
	unlink := map[string]any{"status": "done", "unlink_children": true}
	return []detachWrite{
		{
			name: "POST /api/v1/issues/{key}/status-change with unlink_children",
			request: func(parent, _ string) (string, string, map[string]any) {
				return http.MethodPost, legionStatusChangePath(parent), unlink
			},
			closes: true,
			dryRun: func(parent string) (string, string, map[string]any) {
				return http.MethodPost, legionStatusChangePath(parent), withMembers(unlink, map[string]any{"dry_run": true})
			},
		},
		{
			name: "PATCH /api/v2/issues/{key} with unlink_children",
			request: func(parent, _ string) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v2/issues/" + parent, unlink
			},
			closes: true,
			dryRun: func(parent string) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v2/issues/" + parent, withMembers(unlink, map[string]any{"dry_run": true})
			},
		},
		{
			name: "PATCH /api/v1/issues/{key} with parent null",
			request: func(_, child string) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v1/issues/" + child, map[string]any{"parent": nil}
			},
		},
		{
			name: "PATCH /api/v2/issues/{key} with parent null",
			request: func(_, child string) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v2/issues/" + child, map[string]any{"parent": nil}
			},
		},
	}
}

// detachWritten is what a refused detach leaves as it was: the status, the parent and the
// last_seq of each issue of keys, and the events and comments of those issues.
func detachWritten(t *testing.T, database *store.Store, keys ...string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(key || ' ' || status || ' ' || coalesce(parent_key, '-') || ' ' || last_seq, ', ' order by key)
		                 from issues where key = any($1)), '')
		       || '; events ' || (select count(*) from events where issue_key = any($1))
		       || '; comments ' || (select count(*) from comments where issue_key = any($1))
	`, keys).Scan(&held); err != nil {
		t.Fatalf("read what a detach could write: %v", err)
	}
	return held
}

// requireDetachRefused fails t unless response is 403 DETACH_NOT_PERMITTED under a challenge for
// the person scope, whose message names who makes the write.
func requireDetachRefused(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefused(t, response, http.StatusForbidden, apicode.DetachNotPermitted.V1Name())
	if got, want := response.Header().Get("WWW-Authenticate"), insufficientScopeChallenge(model.ScopePerson); got != want {
		t.Errorf("the refusal's challenge = %q, want %q", got, want)
	}
	if _, message := refusalOf(t, response); !strings.Contains(message, "person") || !strings.Contains(message, "controller") {
		t.Errorf("the refusal's message %q names neither a person nor the project's controller", message)
	}
}

// TestOnlyAPersonOrTheProjectsControllerDetachesWork (R38): an agent session that is neither the
// project's controller, proven by its own broker credential, nor a credential that holds the
// person scope is refused each write that detaches work, with 403 DETACH_NOT_PERMITTED, and
// nothing is written: a status change with unlink_children, on its route and as PATCH
// /api/v2/issues/{key}, its dry run included, and a write of no parent on an issue that has one,
// on both PATCH routes. The parent's architect is one such session, and so are the controller's
// session named on the shared token, which proves no session, and a personal token that holds
// issue-create alone, whatever DISPATCH_ISSUE_CREATE_SCOPE says. A close that detaches settles no
// document before its refusal. The controller, a person at a browser and a personal token that
// holds person make each write, but the controller detaches no child of another project. The
// architect takes work in: its close with include_children writes.
func TestOnlyAPersonOrTheProjectsControllerDetachesWork(t *testing.T) {
	t.Parallel()
	for _, serving := range []testServerOptions{
		{settle: time.Hour},
		{settle: time.Hour, issueCreateScope: true, parentStatusRule: true},
	} {
		t.Run(fmt.Sprintf("issue-create enforcement %t", serving.issueCreateScope), func(t *testing.T) {
			t.Parallel()
			rig := newLegionStatusRigOn(t, serving)
			requireTaken(t, "the daemon binds the project's controller", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
				controllerAPIPath(brokerTestProject), map[string]any{"session": detachController, "revision": 1}), http.StatusOK)
			requireTaken(t, "create "+legionOtherProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": legionOtherProject, "name": legionOtherProject}), http.StatusCreated)
			architect, controller := rig.provenSession(t, detachArchitect), rig.provenSession(t, detachController)
			// family is a parent in work, a child in work under it, and the parent's architect.
			family := func(t *testing.T) (parent, child string) {
				t.Helper()
				parent = rig.issue(t, nil, "", "in_progress")
				child = rig.issue(t, nil, parent, "todo")
				rig.publishRoles(t, parent, architectOf(detachArchitect))
				return parent, child
			}
			refused := []legionCredential{
				architect,
				{name: "the controller's session named on the shared token", send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": detachController})},
				{name: "a personal token holding issue-create", send: rig.bearer(personalTokenHolding(t, rig.database, model.ScopeIssueCreate), sessionActor())},
				rig.credential(t, "a project's broker token"),
				rig.credential(t, "a job's named broker token"),
				rig.credential(t, "a job's public broker token"),
				rig.credential(t, "a pod's Kubernetes token"),
				rig.credential(t, legionDaemonToken),
			}
			allowed := []legionCredential{
				controller,
				rig.credential(t, legionBrowserSignIn),
				rig.credential(t, "a personal token holding person"),
				rig.credential(t, legionPersonScopedToken),
			}
			for _, write := range detachWrites() {
				t.Run(write.name, func(t *testing.T) {
					for _, credential := range refused {
						t.Run(credential.name, func(t *testing.T) {
							parent, child := family(t)
							before := detachWritten(t, rig.database, parent, child)
							if write.dryRun != nil {
								method, path, body := write.dryRun(parent)
								requireDetachRefused(t, credential.send(t, method, path, body))
							}
							method, path, body := write.request(parent, child)
							requireDetachRefused(t, credential.send(t, method, path, body))
							if after := detachWritten(t, rig.database, parent, child); after != before {
								t.Errorf("the refused detach changed %s to %s, want nothing written", before, after)
							}
						})
					}
					for _, credential := range allowed {
						t.Run(credential.name, func(t *testing.T) {
							parent, child := family(t)
							method, path, body := write.request(parent, child)
							requireTaken(t, write.name, credential.send(t, method, path, body), http.StatusOK)
							checker := ruleRig{database: rig.database}
							checker.requireIssue(t, child, "todo", "")
							if write.closes {
								checker.requireIssue(t, parent, "done", "")
							}
						})
					}
				})
			}

			t.Run("the architect's close with include_children", func(t *testing.T) {
				parent, child := family(t)
				requireTaken(t, "the close with include_children", architect.send(t, http.MethodPost, legionStatusChangePath(parent),
					map[string]any{"status": "done", "include_children": true}), http.StatusOK)
				checker := ruleRig{database: rig.database}
				checker.requireIssue(t, child, "done", parent)
				checker.requireIssue(t, parent, "done", "")
			})

			t.Run("the controller's detach of a child of another project", func(t *testing.T) {
				parent := rig.issue(t, nil, "", "in_progress")
				child := createdIssue(t, "file a child of another project", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": legionOtherProject, "title": rig.title(), "force": true, "parent": parent,
				})).Key
				requireTaken(t, "move the child into work", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}), http.StatusOK)
				before := detachWritten(t, rig.database, parent, child)
				for _, write := range detachWrites() {
					method, path, body := write.request(parent, child)
					requireDetachRefused(t, controller.send(t, method, path, body))
				}
				if after := detachWritten(t, rig.database, parent, child); after != before {
					t.Errorf("the refused detaches changed %s to %s, want nothing written", before, after)
				}
			})

			t.Run("the architect's close that detaches settles nothing", func(t *testing.T) {
				parent, _ := family(t)
				child := createdIssue(t, "file a child with a spec", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": brokerTestProject, "title": rig.title(), "force": true, "parent": parent, "spec": "Context\n",
				}))
				if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, child.PrimaryArtifactID,
					"Context\n\n:::ask{#detach-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
					model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
					t.Fatalf("edit the unsettled spec: %v", err)
				}
				versions := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
				before := detachWritten(t, rig.database, parent, child.Key)
				requireDetachRefused(t, architect.send(t, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "done", "parent": nil}))
				if after := detachWritten(t, rig.database, parent, child.Key); after != before {
					t.Errorf("the refused close changed %s to %s, want nothing written", before, after)
				}
				if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after != versions {
					t.Errorf("the refused close settled the spec: %d versions, want %d", after, versions)
				}
			})
		})
	}
}

func TestDetachReportsCommittedStepsWhenControllerBindingChanges(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, testServerOptions{parentStatusRule: true})
	daemon := rig.credential(t, legionDaemonToken)
	requireTaken(t, "bind controller", daemon.send(t, http.MethodPut, controllerAPIPath(brokerTestProject),
		map[string]any{"session": detachController, "revision": 1}), http.StatusOK)
	parent := rig.issue(t, nil, "", "in_progress")
	first := rig.issue(t, nil, parent, "todo")
	second := rig.issue(t, nil, parent, "todo")
	rig.served.statusChangeAfterStep = func(ctx context.Context, step int) {
		if step == 0 {
			requireTaken(t, "replace controller", daemon.send(t, http.MethodPut, controllerAPIPath(brokerTestProject),
				map[string]any{"session": "ses-replacement-controller", "revision": 2}), http.StatusOK)
		}
	}
	response := rig.provenSession(t, detachController).send(t, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "unlink_children": true})
	requireRefused(t, response, http.StatusForbidden, apicode.DetachNotPermitted.V1Name())
	answer := decodeBody[struct {
		Error   string              `json:"error"`
		Changed []statusChangeEntry `json:"changed"`
	}](t, response)
	if strings.Contains(answer.Error, "Nothing was written") {
		t.Errorf("the refusal claims no write after a child was unlinked: %s", answer.Error)
	}
	if len(answer.Changed) != 1 {
		t.Fatalf("changed = %+v, want the one committed unlink", answer.Changed)
	}
	unlinked, kept := first, second
	if answer.Changed[0].Key == second {
		unlinked, kept = second, first
	}
	checker := ruleRig{database: rig.database}
	checker.requireIssue(t, unlinked, "todo", "")
	checker.requireIssue(t, kept, "todo", parent)
	checker.requireIssue(t, parent, "in_progress", "")
}

func TestArchitectReparentTakesWorkInButCannotGiveItAway(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, testServerOptions{parentStatusRule: true})
	mine := rig.issue(t, nil, "", "in_progress")
	other := rig.issue(t, nil, "", "in_progress")
	acquired := rig.issue(t, nil, other, "todo")
	owned := rig.issue(t, nil, mine, "todo")
	rig.publishRoles(t, mine, architectOf(detachArchitect))
	architect := rig.provenSession(t, detachArchitect)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			child := owned
			if version == "v2" {
				child = rig.issue(t, nil, mine, "todo")
			}
			before := detachWritten(t, rig.database, mine, other, child)
			response := architect.send(t, http.MethodPatch, "/api/"+version+"/issues/"+child, map[string]any{"parent": other})
			requireDetachRefused(t, response)
			if after := detachWritten(t, rig.database, mine, other, child); after != before {
				t.Errorf("giving work away changed %s to %s", before, after)
			}
		})
	}
	t.Run("a body-supplied architect session is not proof of take-in", func(t *testing.T) {
		child := rig.issue(t, nil, other, "todo")
		before := detachWritten(t, rig.database, mine, other, child)
		unproven := rig.bearer("agent-token", map[string]any{"kind": "session", "id": detachArchitect})
		requireDetachRefused(t, unproven(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": mine}))
		if after := detachWritten(t, rig.database, mine, other, child); after != before {
			t.Errorf("unproven session's refused take-in changed %s to %s", before, after)
		}
	})
	t.Run("a give-away close settles nothing", func(t *testing.T) {
		child := createdIssue(t, "file child with a spec", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": rig.title(), "force": true, "parent": mine, "spec": "Context\n",
		}))
		if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, child.PrimaryArtifactID,
			"Context\n\n:::ask{#reparent-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
			t.Fatalf("edit the unsettled spec: %v", err)
		}
		versions := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
		before := detachWritten(t, rig.database, mine, other, child.Key)
		requireDetachRefused(t, architect.send(t, http.MethodPatch, "/api/v1/issues/"+child.Key,
			map[string]any{"status": "done", "parent": other}))
		if after := detachWritten(t, rig.database, mine, other, child.Key); after != before {
			t.Errorf("refused close changed %s to %s", before, after)
		}
		if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after != versions {
			t.Errorf("refused close settled the spec: %d versions, want %d", after, versions)
		}
	})
	t.Run("an architect cannot give its root away", func(t *testing.T) {
		before := detachWritten(t, rig.database, mine, other)
		requireDetachRefused(t, architect.send(t, http.MethodPatch, "/api/v1/issues/"+mine, map[string]any{"parent": other}))
		if after := detachWritten(t, rig.database, mine, other); after != before {
			t.Errorf("refused root give-away changed %s to %s", before, after)
		}
	})
	t.Run("an architect can take a root under a descendant", func(t *testing.T) {
		destination := rig.issue(t, nil, mine, "todo")
		root := rig.issue(t, nil, "", "todo")
		requireTaken(t, "take root into the architect's scope",
			architect.send(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"parent": destination}), http.StatusOK)
		checker := ruleRig{database: rig.database}
		checker.requireIssue(t, root, "todo", destination)
	})
	t.Run("person and controller retain reparent authority", func(t *testing.T) {
		requireTaken(t, "bind controller", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
			controllerAPIPath(brokerTestProject), map[string]any{"session": detachController, "revision": 1}), http.StatusOK)
		for _, credential := range []legionCredential{rig.credential(t, legionBrowserSignIn), rig.provenSession(t, detachController)} {
			t.Run(credential.name, func(t *testing.T) {
				child := rig.issue(t, nil, mine, "todo")
				requireTaken(t, "reparent by "+credential.name,
					credential.send(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": other}), http.StatusOK)
				checker := ruleRig{database: rig.database}
				checker.requireIssue(t, child, "todo", other)
			})
		}
	})
	requireTaken(t, "take work into the architect's own scope",
		architect.send(t, http.MethodPatch, "/api/v1/issues/"+acquired, map[string]any{"parent": mine}), http.StatusOK)
	checker := ruleRig{database: rig.database}
	checker.requireIssue(t, acquired, "todo", mine)
}

func TestCrossProjectDetachUsesTheChildControllersAuthorityOnEveryPath(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{parentStatusRule: true})
	childController := "ses-child-project-controller"
	parentController := "ses-parent-project-controller"
	rig.publishRevision(t, brokerTestProject, &parentController, 1)
	rig.publishRevision(t, otherControllerProject, &childController, 1)
	rig.saySession("parent-controller", brokerTestProject, parentController)
	rig.saySession("child-controller", otherControllerProject, childController)
	for _, write := range detachWrites() {
		t.Run(write.name, func(t *testing.T) {
			parent := rig.issue(t, brokerTestProject, "Cross-project parent", nil).Key
			child := rig.issue(t, otherControllerProject, "Cross-project child", map[string]any{"parent": parent}).Key
			requireTaken(t, "move parent to work", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent,
				map[string]any{"status": "in_progress"}), http.StatusOK)
			requireTaken(t, "move child to work", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]any{"status": "todo"}), http.StatusOK)
			method, path, body := write.request(parent, child)
			before := detachWritten(t, rig.database, parent, child)
			requireDetachRefused(t, rig.send(t, "parent-controller", method, path, body))
			if after := detachWritten(t, rig.database, parent, child); after != before {
				t.Errorf("parent controller's refusal changed %s to %s", before, after)
			}
			requireTaken(t, "child project's controller detaches", rig.send(t, "child-controller", method, path, body), http.StatusOK)
			checker := ruleRig{database: rig.database}
			checker.requireIssue(t, child, "todo", "")
		})
	}
}

func TestUnlinkRequiresAuthorityForEveryChild(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{parentStatusRule: true})
	const thirdProject = "THR"
	requireTaken(t, "create "+thirdProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": thirdProject, "name": thirdProject}), http.StatusCreated)
	controller := "ses-child-project-controller"
	rig.publishRevision(t, brokerTestProject, &controller, 1)
	rig.saySession("controller", brokerTestProject, controller)
	unlink := func(t *testing.T, parent string) *httptest.ResponseRecorder {
		return rig.send(t, "controller", http.MethodPost, legionStatusChangePath(parent),
			map[string]any{"status": "in_progress", "unlink_children": true})
	}
	checker := ruleRig{database: rig.database}

	t.Run("the caller controls only one child's project", func(t *testing.T) {
		parent := rig.issue(t, otherControllerProject, "Parent of two projects' children", nil).Key
		controlled := rig.issue(t, brokerTestProject, "Child the caller controls", map[string]any{"parent": parent}).Key
		uncontrolled := rig.issue(t, thirdProject, "Child the caller does not control", map[string]any{"parent": parent}).Key
		before := detachWritten(t, rig.database, parent, controlled, uncontrolled)
		requireDetachRefused(t, unlink(t, parent))
		if after := detachWritten(t, rig.database, parent, controlled, uncontrolled); after != before {
			t.Errorf("unlink without authority over both children changed %s to %s", before, after)
		}
	})

	t.Run("the caller controls every child's project", func(t *testing.T) {
		parent := rig.issue(t, otherControllerProject, "Parent of the caller's children", nil).Key
		first := rig.issue(t, brokerTestProject, "First child the caller controls", map[string]any{"parent": parent}).Key
		second := rig.issue(t, brokerTestProject, "Second child the caller controls", map[string]any{"parent": parent}).Key
		requireTaken(t, "unlink children of the caller's project", unlink(t, parent), http.StatusOK)
		for _, child := range []string{first, second} {
			if _, got := checker.issue(t, child); got != nil {
				t.Errorf("%s stays under %s, want it unlinked", child, *got)
			}
		}
	})
}

func TestUnlinkLeavesAnInaccessiblePrivateChildOutWithoutNamingIt(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{parentStatusRule: true})
	requireTaken(t, "create "+privateTestProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": privateTestProject, "name": privateTestProject}), http.StatusCreated)
	controller := "ses-child-project-controller"
	rig.publishRevision(t, brokerTestProject, &controller, 1)
	rig.saySession("controller", brokerTestProject, controller)
	parent := rig.issue(t, otherControllerProject, "Parent over a private child", nil).Key
	visible := rig.issue(t, brokerTestProject, "Child the caller controls", map[string]any{"parent": parent}).Key
	hidden := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": parent}).Key
	(&privateProjectRig{brokerTokenRig: rig.brokerTokenRig}).makePrivate(t)
	body := map[string]any{"status": "in_progress", "unlink_children": true}
	dryRun := rig.send(t, "controller", http.MethodPost, legionStatusChangePath(parent), withMembers(body, map[string]any{"dry_run": true}))
	requireTaken(t, "dry run of the unlink", dryRun, http.StatusOK)
	response := rig.send(t, "controller", http.MethodPost, legionStatusChangePath(parent), body)
	requireTaken(t, "unlink the visible child", response, http.StatusOK)
	for name, answer := range map[string]*httptest.ResponseRecorder{"dry run": dryRun, "call": response} {
		if strings.Contains(answer.Body.String(), hidden) {
			t.Errorf("the %s named the private child %s: %s", name, hidden, answer.Body.String())
		}
	}
	checker := ruleRig{database: rig.database}
	if _, got := checker.issue(t, visible); got != nil {
		t.Errorf("%s stays under %s, want it unlinked", visible, *got)
	}
	if _, got := checker.issue(t, hidden); got == nil || *got != parent {
		t.Errorf("private child %s parent = %v, want %s", hidden, got, parent)
	}
}

func TestAgentCannotRequestUnlinkWithoutChildren(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, testServerOptions{parentStatusRule: true})
	parent := rig.issue(t, nil, "", "in_progress")
	before := detachWritten(t, rig.database, parent)
	response := rig.provenSession(t, detachArchitect).send(t, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "unlink_children": true})
	requireDetachRefused(t, response)
	if after := detachWritten(t, rig.database, parent); after != before {
		t.Errorf("refused unlink with no children changed %s to %s", before, after)
	}
}
