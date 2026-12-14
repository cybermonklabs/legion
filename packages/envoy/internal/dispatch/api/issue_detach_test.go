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
			}
			allowed := []legionCredential{
				controller,
				rig.credential(t, legionBrowserSignIn),
				rig.credential(t, "a personal token holding person"),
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
