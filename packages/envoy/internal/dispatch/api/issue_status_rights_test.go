package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The wire names of the two refusals these tests hold the server to, spelled here rather than read
// from apicode so the tests say what a client reads.
const (
	statusWriteNotPermitted = "STATUS_WRITE_NOT_PERMITTED"
	legionLabelNotPermitted = "LEGION_LABEL_NOT_PERMITTED"
)

// statusRightsWrite is one route that writes an issue's status: request is its method, path and
// body for the issue key, the status and the issue's last sequence, and dryRun the same write as a
// dry run, nil for a route that has none.
type statusRightsWrite struct {
	name    string
	request func(key, status string, sequence int) (method, path string, body map[string]any)
	dryRun  func(key, status string) (method, path string, body map[string]any)
}

// statusRightsWrites are the five routes that write an issue's status.
func statusRightsWrites() []statusRightsWrite {
	return []statusRightsWrite{
		{
			name: "PATCH /api/v1/issues/{key}",
			request: func(key, status string, _ int) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v1/issues/" + key, map[string]any{"status": status}
			},
		},
		{
			name: "PATCH /api/v2/issues/{key}",
			request: func(key, status string, _ int) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v2/issues/" + key, map[string]any{"status": status}
			},
		},
		{
			name: "POST /api/v2/issues/{key}/status-writes",
			request: func(key, status string, sequence int) (string, string, map[string]any) {
				return http.MethodPost, "/api/v2/issues/" + key + "/status-writes",
					map[string]any{"status": status, "expected_sequence": sequence, "write_id": uuid.NewString()}
			},
		},
		{
			name: "POST /api/v1/issues/{key}/status-change",
			request: func(key, status string, _ int) (string, string, map[string]any) {
				return http.MethodPost, legionStatusChangePath(key), map[string]any{"status": status}
			},
			dryRun: func(key, status string) (string, string, map[string]any) {
				return http.MethodPost, legionStatusChangePath(key), map[string]any{"status": status, "dry_run": true}
			},
		},
		{
			name: "PATCH /api/v2/issues/{key} as a status change",
			request: func(key, status string, _ int) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v2/issues/" + key, map[string]any{"status": status, "include_children": true}
			},
			dryRun: func(key, status string) (string, string, map[string]any) {
				return http.MethodPatch, "/api/v2/issues/" + key, map[string]any{"status": status, "dry_run": true}
			},
		},
	}
}

// requireStatusWriteRefused fails t unless response is 403 STATUS_WRITE_NOT_PERMITTED under a
// challenge for the person scope, whose message names who makes the write.
func requireStatusWriteRefused(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	requirePersonOrControllerRefusal(t, response, statusWriteNotPermitted)
}

// requirePersonOrControllerRefusal fails t unless response is a 403 with code under a challenge for
// the person scope, whose message names a person and the project's controller.
func requirePersonOrControllerRefusal(t *testing.T, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	requireRefused(t, response, http.StatusForbidden, code)
	if got, want := response.Header().Get("WWW-Authenticate"), insufficientScopeChallenge(model.ScopePerson); got != want {
		t.Errorf("the refusal's challenge = %q, want %q", got, want)
	}
	if _, message := refusalOf(t, response); !strings.Contains(message, "person") || !strings.Contains(message, "controller") {
		t.Errorf("the refusal's message %q names neither a person nor the project's controller", message)
	}
}

// sendStatusWrite sends write's request for key at status with credential, at key's last sequence.
func sendStatusWrite(t *testing.T, database *store.Store, credential legionCredential, write statusRightsWrite, key, status string) *httptest.ResponseRecorder {
	t.Helper()
	method, path, body := write.request(key, status, issueLastSeq(t, database, key))
	return credential.send(t, method, path, body)
}

// statusRightsRig is the legion rig with the project's controller bound and the architect of each
// tree it makes published, which the tests of the rights on a child's status share.
type statusRightsRig struct {
	*legionStatusRig
	architect, controller legionCredential
}

// newStatusRightsRig builds the rig with the parent-status rule on, as each project's cutover lists
// it, and binds detachController as brokerTestProject's controller.
func newStatusRightsRig(t *testing.T) statusRightsRig {
	t.Helper()
	rig := newLegionStatusRigOn(t, testServerOptions{settle: time.Hour, parentStatusRule: true})
	requireTaken(t, "the daemon binds the project's controller", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": detachController, "revision": 1}), http.StatusOK)
	return statusRightsRig{legionStatusRig: rig, architect: rig.provenSession(t, detachArchitect), controller: rig.provenSession(t, detachController)}
}

// family is a parent in work that carries the legion label, whose architect is detachArchitect,
// and a child under it in status, which Legion runs by its parent's label.
func (rig statusRightsRig) family(t *testing.T, status string) (parent, child string) {
	t.Helper()
	parent = rig.issue(t, []string{"legion"}, "", "in_progress")
	child = rig.issue(t, nil, parent, status)
	rig.publishRoles(t, parent, architectOf(detachArchitect))
	return parent, child
}

// unprovenArchitect is the architect's session named in the body of the shared token, which proves
// no session.
func (rig statusRightsRig) unprovenArchitect() legionCredential {
	return legionCredential{name: "the architect's session named on the shared token",
		send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": detachArchitect})}
}

// TestOnlyAPersonOrTheControllerMovesAChildToAHeldStatusOrDone (design rows 14 and 31, plan v73's
// p-tree): a status write that moves a child Legion runs, one that carries the legion label or
// whose ancestor of its own project does, to backlog, icebox, triage or done is taken from a
// person, the project's controller on its own broker credential and the project's Legion daemon,
// and refused to every other agent session, the child's own architect among them, with 403
// STATUS_WRITE_NOT_PERMITTED on each route that writes a status, a dry run included, and nothing
// is written. A child Legion does not run is no one's to refuse, and neither is a child of a
// project the parent-status rule does not hold in, where the deployed architects end their
// children with their own status writes.
func TestOnlyAPersonOrTheControllerMovesAChildToAHeldStatusOrDone(t *testing.T) {
	t.Parallel()
	rig := newStatusRightsRig(t)
	refusedFrom := func(t *testing.T, credential legionCredential, write statusRightsWrite, status string) {
		t.Helper()
		parent, child := rig.family(t, "todo")
		before := detachWritten(t, rig.database, parent, child)
		if write.dryRun != nil {
			method, path, body := write.dryRun(child, status)
			requireStatusWriteRefused(t, credential.send(t, method, path, body))
		}
		requireStatusWriteRefused(t, sendStatusWrite(t, rig.database, credential, write, child, status))
		if after := detachWritten(t, rig.database, parent, child); after != before {
			t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
		}
	}
	takenFrom := func(t *testing.T, credential legionCredential, write statusRightsWrite, status string) {
		t.Helper()
		parent, child := rig.family(t, "todo")
		requireTaken(t, write.name, sendStatusWrite(t, rig.database, credential, write, child, status), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, status, parent)
	}

	t.Run("each route", func(t *testing.T) {
		for _, write := range statusRightsWrites() {
			t.Run(write.name, func(t *testing.T) {
				for _, status := range []string{"backlog", "done"} {
					t.Run(status, func(t *testing.T) {
						for _, credential := range []legionCredential{rig.architect, rig.unprovenArchitect()} {
							t.Run(credential.name, func(t *testing.T) { refusedFrom(t, credential, write, status) })
						}
						for _, credential := range []legionCredential{rig.controller, rig.credential(t, legionDaemonToken), rig.credential(t, legionBrowserSignIn)} {
							t.Run(credential.name, func(t *testing.T) { takenFrom(t, credential, write, status) })
						}
					})
				}
			})
		}
	})

	t.Run("each writer", func(t *testing.T) {
		write := statusRightsWrites()[0]
		refused := []legionCredential{
			rig.architect,
			rig.unprovenArchitect(),
			{name: "the controller's session named on the shared token", send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": detachController})},
			{name: "a personal token holding issue-create", send: rig.bearer(personalTokenHolding(t, rig.database, model.ScopeIssueCreate), sessionActor())},
			rig.credential(t, legionSharedToken),
			rig.credential(t, "a project's broker token"),
			rig.credential(t, "a job's named broker token"),
			rig.credential(t, "a pod's Kubernetes token"),
		}
		allowed := []legionCredential{
			rig.controller,
			rig.credential(t, legionDaemonToken),
			rig.credential(t, "the shared token naming the daemon's session"),
			rig.credential(t, legionBrowserSignIn),
			rig.credential(t, "a personal token holding person"),
			rig.credential(t, legionPersonScopedToken),
		}
		for _, status := range []string{"backlog", "icebox", "triage", "done"} {
			t.Run(status, func(t *testing.T) {
				for _, credential := range refused {
					t.Run(credential.name, func(t *testing.T) { refusedFrom(t, credential, write, status) })
				}
				for _, credential := range allowed {
					t.Run(credential.name, func(t *testing.T) { takenFrom(t, credential, write, status) })
				}
			})
		}
	})

	t.Run("a root is no child", func(t *testing.T) {
		root := rig.issue(t, nil, "", "todo")
		rig.publishRoles(t, root, architectOf(detachArchitect))
		requireTaken(t, "the architect parks its root", rig.architect.send(t, http.MethodPatch, "/api/v1/issues/"+root,
			map[string]any{"status": "backlog"}), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, root, "backlog", "")
	})

	t.Run("a child Legion does not run", func(t *testing.T) {
		for _, credential := range []legionCredential{rig.architect, rig.unprovenArchitect()} {
			t.Run(credential.name, func(t *testing.T) {
				parent := rig.issue(t, nil, "", "in_progress")
				rig.publishRoles(t, parent, architectOf(detachArchitect))
				child := rig.issue(t, nil, parent, "todo")
				for _, status := range []string{"backlog", "todo", "done"} {
					requireTaken(t, "the move of an unlabelled child to "+status, credential.send(t, http.MethodPatch, "/api/v1/issues/"+child,
						map[string]any{"status": status}), http.StatusOK)
					(ruleRig{database: rig.database}).requireIssue(t, child, status, parent)
				}
			})
		}
	})

	t.Run("a grandchild below the labelled root", func(t *testing.T) {
		root, middle := rig.family(t, "todo")
		grandchild := rig.issue(t, nil, middle, "todo")
		before := detachWritten(t, rig.database, root, middle, grandchild)
		requireStatusWriteRefused(t, rig.architect.send(t, http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]any{"status": "done"}))
		if after := detachWritten(t, rig.database, root, middle, grandchild); after != before {
			t.Errorf("the refused close changed %s to %s, want nothing written", before, after)
		}
	})

	t.Run("a project the parent-status rule does not hold in", func(t *testing.T) {
		off := newLegionStatusRigOn(t, testServerOptions{settle: time.Hour})
		parent := off.issue(t, []string{"legion"}, "", "in_progress")
		child := off.issue(t, nil, parent, "todo")
		off.publishRoles(t, parent, architectOf(detachArchitect))
		requireTaken(t, "the architect's close of its child", off.provenSession(t, detachArchitect).send(t, http.MethodPatch,
			"/api/v1/issues/"+child, map[string]any{"status": "done"}), http.StatusOK)
		(ruleRig{database: off.database}).requireIssue(t, child, "done", parent)
	})

	t.Run("the architect's close with include_children closes no child", func(t *testing.T) {
		parent, child := rig.family(t, "todo")
		before := detachWritten(t, rig.database, parent, child)
		requireStatusWriteRefused(t, rig.architect.send(t, http.MethodPost, legionStatusChangePath(parent),
			map[string]any{"status": "done", "include_children": true}))
		if after := detachWritten(t, rig.database, parent, child); after != before {
			t.Errorf("the refused close changed %s to %s, want nothing written", before, after)
		}
		requireTaken(t, "the controller's close with include_children", rig.controller.send(t, http.MethodPost,
			legionStatusChangePath(parent), map[string]any{"status": "done", "include_children": true}), http.StatusOK)
		checker := ruleRig{database: rig.database}
		checker.requireIssue(t, child, "done", parent)
		checker.requireIssue(t, parent, "done", "")
	})

	t.Run("the architect's refused close settles nothing", func(t *testing.T) {
		parent := rig.issue(t, []string{"legion"}, "", "in_progress")
		rig.publishRoles(t, parent, architectOf(detachArchitect))
		child := createdIssue(t, "file a child with a spec", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": rig.title(), "force": true, "parent": parent, "spec": "Context\n",
		}))
		if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, child.PrimaryArtifactID,
			"Context\n\n:::ask{#status-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
			t.Fatalf("edit the unsettled spec: %v", err)
		}
		versions := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
		before := detachWritten(t, rig.database, parent, child.Key)
		requireStatusWriteRefused(t, rig.architect.send(t, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "done"}))
		if after := detachWritten(t, rig.database, parent, child.Key); after != before {
			t.Errorf("the refused close changed %s to %s, want nothing written", before, after)
		}
		if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after != versions {
			t.Errorf("the refused close settled the spec: %d versions, want %d", after, versions)
		}
	})
}

// TestOnlyTheManagingArchitectSetsAnUnstartedChildToTodo (design row 14, plan v73's p-tree): an
// agent session sets a child Legion runs to todo only as the architect of an issue above it, proven by its own
// broker credential, and only while the child is in triage: not started, and not parked by a person
// or the controller. Any other agent session, an architect of another tree and the managing
// architect's session named on the shared token among them, and the managing architect's todo on a
// parked or started child, are 403 STATUS_WRITE_NOT_PERMITTED with nothing written. A person, the
// controller and the project's daemon set a parked child to todo.
func TestOnlyTheManagingArchitectSetsAnUnstartedChildToTodo(t *testing.T) {
	t.Parallel()
	rig := newStatusRightsRig(t)
	checker := ruleRig{database: rig.database}

	t.Run("the managing architect on each route", func(t *testing.T) {
		for _, write := range statusRightsWrites() {
			t.Run(write.name, func(t *testing.T) {
				parent, child := rig.family(t, "triage")
				requireTaken(t, write.name, sendStatusWrite(t, rig.database, rig.architect, write, child, "todo"), http.StatusOK)
				checker.requireIssue(t, child, "todo", parent)
			})
		}
	})

	t.Run("the architect of the tree's root on a grandchild", func(t *testing.T) {
		root, middle := rig.family(t, "todo")
		grandchild := rig.issue(t, nil, middle, "triage")
		requireTaken(t, "the root's architect sets its grandchild to todo", rig.architect.send(t, http.MethodPatch,
			"/api/v1/issues/"+grandchild, map[string]any{"status": "todo"}), http.StatusOK)
		checker.requireIssue(t, grandchild, "todo", middle)
		checker.requireIssue(t, middle, "todo", root)
	})

	refusedTodo := func(t *testing.T, credential legionCredential, status string) {
		t.Helper()
		for _, write := range statusRightsWrites() {
			t.Run(write.name, func(t *testing.T) {
				parent, child := rig.family(t, status)
				before := detachWritten(t, rig.database, parent, child)
				if write.dryRun != nil {
					method, path, body := write.dryRun(child, "todo")
					requireStatusWriteRefused(t, credential.send(t, method, path, body))
				}
				requireStatusWriteRefused(t, sendStatusWrite(t, rig.database, credential, write, child, "todo"))
				if after := detachWritten(t, rig.database, parent, child); after != before {
					t.Errorf("the refused todo changed %s to %s, want nothing written", before, after)
				}
			})
		}
	}

	t.Run("an architect of another tree", func(t *testing.T) {
		other := rig.issue(t, nil, "", "in_progress")
		rig.publishRoles(t, other, architectOf("ses-architect-of-another-tree"))
		refusedTodo(t, rig.provenSession(t, "ses-architect-of-another-tree"), "triage")
	})
	t.Run("the managing architect's session named on the shared token", func(t *testing.T) {
		refusedTodo(t, rig.unprovenArchitect(), "triage")
	})
	t.Run("a proven session that holds no role", func(t *testing.T) {
		refusedTodo(t, rig.provenSession(t, "ses-holding-no-role"), "triage")
	})
	t.Run("a personal token holding issue-create", func(t *testing.T) {
		refusedTodo(t, legionCredential{name: "a personal token holding issue-create",
			send: rig.bearer(personalTokenHolding(t, rig.database, model.ScopeIssueCreate), sessionActor())}, "triage")
	})
	for _, status := range []string{"backlog", "icebox"} {
		t.Run("the managing architect on a child a person parked in "+status, func(t *testing.T) {
			refusedTodo(t, rig.architect, status)
		})
	}
	for _, status := range []string{"in_progress", "testing"} {
		t.Run("the managing architect on a started child in "+status, func(t *testing.T) {
			refusedTodo(t, rig.architect, status)
		})
	}

	t.Run("a person, the controller and the daemon on a parked child", func(t *testing.T) {
		for _, credential := range []legionCredential{rig.credential(t, legionBrowserSignIn), rig.controller, rig.credential(t, legionDaemonToken)} {
			t.Run(credential.name, func(t *testing.T) {
				parent, child := rig.family(t, "backlog")
				requireTaken(t, "todo on a parked child", credential.send(t, http.MethodPatch, "/api/v1/issues/"+child,
					map[string]any{"status": "todo"}), http.StatusOK)
				checker.requireIssue(t, child, "todo", parent)
			})
		}
	})
}

// TestOnlyAPersonOrTheControllerRemovesTheLegionLabel (design row 31, plan v73's p-tree): a write
// of labels that leaves out the legion label an issue holds, in any case it was typed in, is taken
// from a person and the project's controller on its own broker credential, and refused to every
// other agent session, the issue's architect and the project's Legion daemon among them, with 403
// LEGION_LABEL_NOT_PERMITTED on both PATCH routes, and nothing is written. An agent session still
// writes labels that keep it, and adds labels.
func TestOnlyAPersonOrTheControllerRemovesTheLegionLabel(t *testing.T) {
	t.Parallel()
	rig := newStatusRightsRig(t)
	labelled := func(t *testing.T, legion string) string {
		t.Helper()
		key := rig.issue(t, []string{legion, "keep"}, "", "todo")
		rig.publishRoles(t, key, architectOf(detachArchitect))
		return key
	}
	refused := []legionCredential{
		rig.architect,
		rig.unprovenArchitect(),
		rig.credential(t, legionDaemonToken),
		rig.credential(t, "the shared token naming the daemon's session"),
		{name: "a personal token holding issue-create", send: rig.bearer(personalTokenHolding(t, rig.database, model.ScopeIssueCreate), sessionActor())},
		rig.credential(t, "a project's broker token"),
	}
	allowed := []legionCredential{
		rig.controller,
		rig.credential(t, legionBrowserSignIn),
		rig.credential(t, "a personal token holding person"),
		rig.credential(t, legionPersonScopedToken),
	}
	for _, version := range []string{"v1", "v2"} {
		for _, legion := range []string{"legion", "Legion"} {
			t.Run(version+" "+legion, func(t *testing.T) {
				for _, credential := range refused {
					t.Run(credential.name, func(t *testing.T) {
						key := labelled(t, legion)
						labels, lastSeq := issueLabels(t, rig.database, key), issueLastSeq(t, rig.database, key)
						for _, body := range []map[string]any{{"labels": []string{"keep"}}, {"labels": []string{}}} {
							requirePersonOrControllerRefusal(t, credential.send(t, http.MethodPatch, "/api/"+version+"/issues/"+key, body), legionLabelNotPermitted)
						}
						if after, afterSeq := issueLabels(t, rig.database, key), issueLastSeq(t, rig.database, key); strings.Join(after, ",") != strings.Join(labels, ",") || afterSeq != lastSeq {
							t.Errorf("the refused write left labels %v at %d, want %v at %d", after, afterSeq, labels, lastSeq)
						}
					})
				}
				for _, credential := range allowed {
					t.Run(credential.name, func(t *testing.T) {
						key := labelled(t, legion)
						requireTaken(t, "remove the legion label", credential.send(t, http.MethodPatch, "/api/"+version+"/issues/"+key,
							map[string]any{"labels": []string{"keep"}}), http.StatusOK)
						if after := issueLabels(t, rig.database, key); strings.Join(after, ",") != "keep" {
							t.Errorf("labels after the removal = %v, want [keep]", after)
						}
					})
				}
			})
		}
	}

	t.Run("an agent session keeps the label and adds labels", func(t *testing.T) {
		key := labelled(t, "legion")
		requireTaken(t, "the architect's labels that keep legion", rig.architect.send(t, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"labels": []string{"legion", "other"}}), http.StatusOK)
		requireTaken(t, "the architect's labels_add", rig.architect.send(t, http.MethodPatch, "/api/v2/issues/"+key,
			map[string]any{"labels_add": []string{"more"}}), http.StatusOK)
		if after := issueLabels(t, rig.database, key); strings.Join(after, ",") != "legion,other,more" {
			t.Errorf("labels = %v, want [legion other more]", after)
		}
	})
}
