package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const oldTakeInArchitect = "ses-replaced-architect"
const foreignTakeInArchitect = "ses-other-tree-architect"

func init() { addTourSteps("issue transfers", issueTransferTourSteps) }

func issueTransferTourSteps() []tourStep {
	return []tourStep{issueTransferTourStep(issueTakeInPattern, func(root string) map[string]any {
		return issueTakeInTestBody(root, nil, root, tourSession, false)
	}), issueTransferTourStep(issueTakeoverPattern, func(root string) map[string]any {
		return issueTakeoverTestBody(root, root, tourSession, false, 0)
	})}
}

func issueTransferTourStep(pattern string, body func(root string) map[string]any) tourStep {
	return tourStep{
		Method: http.MethodPost, Pattern: pattern, Status: http.StatusOK,
		Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound, As: &tourCaller{Login: "alice"}}},
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			project := tour.projectOf(t, issue)
			root := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": "Receiving tree", "labels": []string{"legion"}, "force": true,
				"spec": "# Receiving tree\n",
			}, "alice")
			requireTaken(t, "file the receiving tree", root, http.StatusCreated)
			receiving := decodeBody[tourIssue](t, root)
			awaitSettled(t, tour.database, receiving.Document)
			parent := receiving.Key
			caller, token := newBrokerCaller(t), "tour-take-in-"+project
			tour.brokerTokens.Says(token, liveDaemonTokenOf(caller.jkt, project))
			request := caller.presenting(t, http.MethodPut, "/api/v1/issues/"+parent+"/role-holders", token, map[string]any{
				"holders": []issueRoleHolder{architectOf(tourSession)},
			})
			publication := httptest.NewRecorder()
			tour.handler.ServeHTTP(publication, request)
			requireTaken(t, "publish the receiving architect", publication, http.StatusOK)
			return tourRequest{
				Path: map[string]string{"key": issue.Key}, Body: body(parent),
				As: tourCaller{Token: token, Broker: caller},
			}
		},
	}
}

func newIssueTakeInRig(t *testing.T, listed, createScope bool) *legionStatusRig {
	t.Helper()
	options := testServerOptions{issueCreateScope: createScope, settle: time.Hour}
	if listed {
		options.parentStatusRuleProjects = []string{brokerTestProject}
	}
	rig := newLegionStatusRigOn(t, options)
	requireTaken(t, "bind the status controller", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": nil, "status_session": childStatusController, "revision": 1}), http.StatusOK)
	requireTaken(t, "require proven sessions", rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+brokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
	return rig
}

func TestArchitectTakeInChecksProvenAssignmentOnEveryIssueWrite(t *testing.T) {
	t.Parallel()
	for _, listed := range []bool{true, false} {
		for _, createScope := range []bool{true, false} {
			t.Run(fmt.Sprintf("parent rule %t and create scope %t", listed, createScope), func(t *testing.T) {
				rig := newIssueTakeInRig(t, listed, createScope)
				root := rig.issue(t, []string{"Legion"}, "", "in_progress")
				other := rig.issue(t, []string{"legion"}, "", "in_progress")
				branch := rig.issue(t, nil, root, "todo")
				rig.publishRoles(t, root, architectOf(oldTakeInArchitect))
				stale := rig.provenSession(t, oldTakeInArchitect)
				rig.publishRoles(t, root, architectOf(childStatusArchitect))
				rig.publishRoles(t, other, architectOf(foreignTakeInArchitect))
				const branchSession = "ses-branch-architect"
				rig.publishRoles(t, branch, architectOf(branchSession))
				branchArchitect := rig.provenSession(t, branchSession)
				architect := rig.provenSession(t, childStatusArchitect)
				foreign := rig.provenSession(t, foreignTakeInArchitect)
				forged := legionCredential{send: rig.bearer("agent-token", map[string]any{"kind": "session", "id": childStatusArchitect, "proven": true})}
				controller := rig.provenSession(t, childStatusController)
				person := rig.credential(t, "a personal token holding person")
				callers := []struct {
					name string
					as   legionCredential
				}{{"foreign", foreign}, {"stale", stale}, {"forged", forged}, {"managing", architect}}
				stored := ruleRig{database: rig.database}

				for _, route := range childStatusRoutes[:4] {
					send := func(t *testing.T, as legionCredential, key string, body map[string]any) *httptest.ResponseRecorder {
						return as.send(t, route.method, "/api/"+route.version+"/issues/"+key+route.suffix, body)
					}
					t.Run(route.name, func(t *testing.T) {
						for _, caller := range callers {
							t.Run(caller.name, func(t *testing.T) {
								if route.cascade {
									parent := rig.issue(t, nil, root, "triage")
									child := rig.issue(t, nil, parent, "triage")
									keys := []string{root, parent, child}
									before := childStatusSnapshotOf(t, rig, keys...)
									requireChildStatusRefusal(t, send(t, caller.as, parent, map[string]any{"status": "todo", "unlink_children": true}),
										"TREE_MOVE_NOT_PERMITTED", "cannot detach")
									requireChildStatusUnchanged(t, rig, before, keys...)
									return
								}
								for _, move := range []struct {
									name, from string
									to         any
									reason     string
								}{
									{"detach", root, nil, "cannot detach"},
									{"give away", root, other, "cannot detach"},
									{"attach", "", root, "take_in"},
									{"move inside", root, branch, "architect"},
								} {
									t.Run(move.name, func(t *testing.T) {
										child := rig.issue(t, nil, move.from, "triage")
										keys := []string{child, root, other, branch}
										before := childStatusSnapshotOf(t, rig, keys...)
										response := send(t, caller.as, child, map[string]any{"parent": move.to})
										if move.name == "move inside" && caller.name == "managing" {
											requireTaken(t, "move inside the same tree", response, http.StatusOK)
											stored.requireIssue(t, child, "triage", branch)
											return
										}
										requireChildStatusRefusal(t, response, "TREE_MOVE_NOT_PERMITTED", move.reason)
										requireChildStatusUnchanged(t, rig, before, keys...)
									})
								}
							})
						}
						if !route.cascade {
							for _, parents := range [][2]string{{branch, root}, {root, branch}} {
								child := rig.issue(t, nil, parents[0], "triage")
								before := childStatusSnapshotOf(t, rig, root, branch, child)
								requireChildStatusRefusal(t, send(t, branchArchitect, child, map[string]any{"parent": parents[1]}),
									"TREE_MOVE_NOT_PERMITTED", "both parent chains")
								requireChildStatusUnchanged(t, rig, before, root, branch, child)
							}
						}

						for _, as := range []legionCredential{person, controller} {
							t.Run(as.name, func(t *testing.T) {
								parent := rig.issue(t, nil, root, "triage")
								child := rig.issue(t, nil, parent, "triage")
								if route.cascade {
									requireTaken(t, "unlink children", send(t, as, parent, map[string]any{"status": "todo", "unlink_children": true}), http.StatusOK)
									stored.requireIssue(t, parent, "todo", root)
									stored.requireIssue(t, child, "triage", "")
									return
								}
								requireTaken(t, "move to another tree", send(t, as, child, map[string]any{"parent": other}), http.StatusOK)
								stored.requireIssue(t, child, "triage", other)
								requireTaken(t, "detach", send(t, as, child, map[string]any{"parent": nil}), http.StatusOK)
								stored.requireIssue(t, child, "triage", "")
							})
						}

						if route.cascade {
							parent := rig.issue(t, nil, root, "triage")
							child := rig.issue(t, nil, parent, "triage")
							requireTaken(t, "include unstarted children", route.write(t, rig, architect, parent, "todo", false), http.StatusOK)
							stored.requireIssue(t, parent, "todo", root)
							stored.requireIssue(t, child, "todo", parent)
						}
						for _, status := range []string{"done", "triage", "backlog", "icebox"} {
							child := rig.issue(t, nil, root, "todo")
							before := childStatusSnapshotOf(t, rig, root, child)
							requireChildStatusRefusal(t, route.write(t, rig, architect, child, status, false), "STATUS_WRITE_NOT_PERMITTED", status)
							requireChildStatusUnchanged(t, rig, before, root, child)
						}
						if !listed {
							target := rig.issue(t, []string{"legion"}, "", "todo")
							before := childStatusSnapshotOf(t, rig, target)
							requireChildStatusRefusal(t, route.write(t, rig, architect, target, "backlog", false), "STATUS_WRITE_NOT_PERMITTED", "backlog")
							requireChildStatusUnchanged(t, rig, before, target)
							requireTaken(t, "an unproven caller is not subject to the status rule in an unlisted project",
								route.write(t, rig, forged, target, "backlog", false), http.StatusOK)
							stored.requireIssue(t, target, "backlog", "")
						}
					})
				}

				t.Run("take-in door", func(t *testing.T) {
					issue := rig.issue(t, []string{"legion"}, "", "todo")
					child := rig.issue(t, nil, issue, "triage")
					keys := []string{root, branch, other, issue, child}
					path := "/api/v2/issues/" + issue + "/take-ins"
					daemon := rig.credential(t, legionDaemonToken)
					for _, row := range []struct {
						name, session, reason string
						as                    legionCredential
					}{
						{"foreign architect", foreignTakeInArchitect, "architect", daemon},
						{"stale architect", oldTakeInArchitect, "architect", daemon},
						{"forged", childStatusArchitect, "daemon", forged},
						{"proven but not daemon", childStatusArchitect, "daemon", architect},
						{"different project daemon", childStatusArchitect, "daemon", rig.brokerCredential(t, "other daemon", func(answer *ciphertoken.Introspection) {
							answer.Session, answer.Scope = legionDaemonSessionPrefix+legionOtherProject, ciphertoken.ScopeLegionStatus
							answer.Projects = []string{legionOtherProject}
						})},
					} {
						t.Run(row.name, func(t *testing.T) {
							before := childStatusSnapshotOf(t, rig, keys...)
							body := issueTakeInTestBody(branch, nil, root, row.session, true)
							requireChildStatusRefusal(t, row.as.send(t, http.MethodPost, path, body), "TAKE_IN_NOT_PERMITTED", row.reason)
							requireChildStatusUnchanged(t, rig, before, keys...)
						})
					}
					t.Run("no Legion tree", func(t *testing.T) {
						destination := rig.issue(t, nil, "", "todo")
						keys := append([]string{destination}, keys...)
						before := childStatusSnapshotOf(t, rig, keys...)
						requireChildStatusRefusal(t, daemon.send(t, http.MethodPost, path,
							issueTakeInTestBody(destination, nil, root, childStatusArchitect, true)), "TAKE_IN_NOT_PERMITTED", "legion tree")
						requireChildStatusUnchanged(t, rig, before, keys...)
					})
					t.Run("parent of another project", func(t *testing.T) {
						createTestProject(t, rig.handler, legionOtherProject)
						created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
							"project": legionOtherProject, "title": "A tree in another project", "labels": []string{"legion"}, "force": true,
							"priority": 0,
						})
						requireTaken(t, "file a foreign tree", created, http.StatusCreated)
						destination := decodeBody[tourIssue](t, created).Key
						keys := append([]string{destination}, keys...)
						before := childStatusSnapshotOf(t, rig, keys...)
						requireChildStatusRefusal(t, daemon.send(t, http.MethodPost, path,
							issueTakeInTestBody(destination, nil, root, childStatusArchitect, true)), "TAKE_IN_NOT_PERMITTED", "another project")
						requireChildStatusUnchanged(t, rig, before, keys...)
					})
					t.Run("closed issue", func(t *testing.T) {
						closed := rig.issue(t, nil, "", "done")
						before := childStatusSnapshotOf(t, rig, closed, root, branch)
						requireRefused(t, daemon.send(t, http.MethodPost, "/api/v2/issues/"+closed+"/take-ins",
							issueTakeInTestBody(branch, nil, root, childStatusArchitect, false)), http.StatusConflict, "ISSUE_CLOSED")
						requireChildStatusUnchanged(t, rig, before, closed, root, branch)
					})
					t.Run("closed receiving tree", func(t *testing.T) {
						closed := rig.issue(t, []string{"legion"}, "", "in_progress")
						rig.publishRoles(t, closed, architectOf(childStatusArchitect))
						setChildStatusAsPerson(t, rig, closed, "done")
						keys := []string{issue, child, closed}
						before := childStatusSnapshotOf(t, rig, keys...)
						response := daemon.send(t, http.MethodPost, path,
							issueTakeInTestBody(closed, nil, closed, childStatusArchitect, true))
						requireRefused(t, response, http.StatusConflict, "ISSUE_CLOSED")
						if !strings.Contains(response.Body.String(), closed) {
							t.Errorf("the refusal does not name the closed tree %s: %s", closed, response.Body.String())
						}
						requireChildStatusUnchanged(t, rig, before, keys...)
					})
					before := childStatusSnapshotOf(t, rig, keys...)
					response := daemon.send(t, http.MethodPost, path, issueTakeInTestBody(branch, root, root, childStatusArchitect, true))
					requireRefused(t, response, http.StatusConflict, "ISSUE_CHANGED")
					requireChildStatusUnchanged(t, rig, before, keys...)
					response = daemon.send(t, http.MethodPost, path, issueTakeInTestBody(branch, nil, root, childStatusArchitect, false))
					requireRefused(t, response, http.StatusConflict, "TAKE_IN_CHILDREN")
					if !strings.Contains(response.Body.String(), child) {
						t.Errorf("open descendant %s missing from refusal: %s", child, response.Body.String())
					}
					requireChildStatusUnchanged(t, rig, before, keys...)

					const holder = "ses-silent-holder"
					for _, held := range []string{issue, child} {
						t.Run("holder on "+held, func(t *testing.T) {
							rig.publishRoles(t, held, issueRoleHolder{Role: "implementer", Session: holder})
							before := childStatusSnapshotOf(t, rig, keys...)
							response := daemon.send(t, http.MethodPost, path, issueTakeInTestBody(branch, nil, root, childStatusArchitect, true))
							requireRefused(t, response, http.StatusConflict, "TAKE_IN_HELD")
							for _, named := range []string{held, "implementer", holder} {
								if !strings.Contains(response.Body.String(), named) {
									t.Errorf("holder detail %q missing from refusal: %s", named, response.Body.String())
								}
							}
							requireChildStatusUnchanged(t, rig, before, keys...)
							rig.publishRoles(t, held)
						})
					}
					t.Run("holder on old tree", func(t *testing.T) {
						member := rig.issue(t, nil, other, "triage")
						keys := []string{root, branch, other, member}
						before := childStatusSnapshotOf(t, rig, keys...)
						response := daemon.send(t, http.MethodPost, "/api/v2/issues/"+member+"/take-ins",
							issueTakeInTestBody(branch, other, root, childStatusArchitect, true))
						requireRefused(t, response, http.StatusConflict, "TAKE_IN_HELD")
						if !strings.Contains(response.Body.String(), foreignTakeInArchitect) || !strings.Contains(response.Body.String(), other) {
							t.Errorf("old tree holder missing from refusal: %s", response.Body.String())
						}
						requireChildStatusUnchanged(t, rig, before, keys...)
					})
					t.Run("ancestor holder without a Legion label", func(t *testing.T) {
						oldParent := rig.issue(t, nil, "", "in_progress")
						member := rig.issue(t, nil, oldParent, "triage")
						rig.publishRoles(t, oldParent, architectOf(foreignTakeInArchitect))
						keys := []string{root, branch, oldParent, member}
						before := childStatusSnapshotOf(t, rig, keys...)
						response := daemon.send(t, http.MethodPost, "/api/v2/issues/"+member+"/take-ins",
							issueTakeInTestBody(branch, oldParent, root, childStatusArchitect, true))
						requireRefused(t, response, http.StatusConflict, "TAKE_IN_HELD")
						if !strings.Contains(response.Body.String(), foreignTakeInArchitect) || !strings.Contains(response.Body.String(), oldParent) {
							t.Errorf("ancestor holder missing from refusal: %s", response.Body.String())
						}
						requireChildStatusUnchanged(t, rig, before, keys...)
					})

					send := issueTakeInKeyedDaemon(t, rig)
					body := issueTakeInTestBody(branch, nil, root, childStatusArchitect, true)
					first := send(t, path, body)
					requireTaken(t, "take an issue and its open child", first, http.StatusOK)
					assertIssueTakeInAnswer(t, first, issue, branch, root, body, true)
					stored.requireIssue(t, issue, "todo", branch)
					stored.requireIssue(t, child, "triage", issue)
					assertIssueTakeInEvent(t, rig, first, issue, branch)
					after := childStatusSnapshotOf(t, rig, keys...)
					replayCaller := newBrokerCaller(t)
					const replayToken = "same-owner-take-in-session"
					replayCredential := liveNamedToken(replayCaller.jkt)
					replayCredential.Session = childStatusArchitect
					rig.broker.Says(replayToken, replayCredential)
					request := replayCaller.presenting(t, http.MethodPost, path, replayToken, body)
					request.Header.Set("Idempotency-Key", body["operation"].(string))
					requireChildStatusRefusal(t, rig.serve(request), "TAKE_IN_NOT_PERMITTED", "daemon")
					requireChildStatusUnchanged(t, rig, after, keys...)
					again := send(t, path, body)
					if !replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() {
						t.Fatalf("repeat did not replay the stored %d %s: %d %s", first.Code, first.Body.String(), again.Code, again.Body.String())
					}
					requireChildStatusUnchanged(t, rig, after, keys...)
					loseAnswer(t, rig.database, body["operation"].(string))
					recovered := send(t, path, body)
					requireTaken(t, "recover the receipt after the answer was lost", recovered, http.StatusOK)
					if !replayed(recovered) {
						t.Fatalf("recovered receipt is not marked as a replay: %s", recovered.Body.String())
					}
					assertIssueTakeInAnswer(t, recovered, issue, branch, root, body, true)
					requireChildStatusUnchanged(t, rig, after, keys...)
					body = issueTakeInTestBody(branch, nil, root, childStatusArchitect, true)
					noChange := send(t, path, body)
					requireTaken(t, "take an issue already under the parent", noChange, http.StatusOK)
					assertIssueTakeInAnswer(t, noChange, issue, branch, root, body, false)
					requireChildStatusUnchanged(t, rig, after, keys...)
				})
			})
		}
	}
}

func TestIssueTakeInLeavesItsAgreedChecksOwed(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	oldParent := rig.issue(t, nil, "", "todo")
	issue := rig.issue(t, nil, oldParent, "todo")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md",
		":::check{#owed surface=\"cli\" run=\"go test ./...\"}\nRun the original tests.\n:::\n")
	before := checkOf(t, readResults(t, rig.handler, issue), "owed")
	send := issueTakeInKeyedDaemon(t, rig)
	response := send(t, "/api/v2/issues/"+issue+"/take-ins", issueTakeInTestBody(root, oldParent, root, childStatusArchitect, false))
	requireTaken(t, "take the issue with a check", response, http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, issue, "todo", root)
	if count := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'child.removed' and payload->>'child_key' = $2`, oldParent, issue); count != 1 {
		t.Fatalf("old parent has %d child.removed events for %s, want one", count, issue)
	}
	after := checkOf(t, readResults(t, rig.handler, issue), "owed")
	if after.IssueKey != issue || after.Ref != before.Ref || after.SHA256 != before.SHA256 || after.Version != before.Version ||
		len(before.Results) != 0 || len(after.Results) != 0 || after.PassStands.Answer == "yes" {
		t.Fatalf("take-in changed or discharged the original check: before=%+v after=%+v", before, after)
	}
}

func TestIssueTakeInRefusesWhenTheReceivingRootChanged(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, true)
	outer := rig.issue(t, []string{"legion"}, "", "in_progress")
	reserved := rig.issue(t, []string{"legion"}, "", "in_progress")
	parent := rig.issue(t, nil, reserved, "todo")
	rig.publishRoles(t, reserved, architectOf(childStatusArchitect))
	requireTaken(t, "person reparents the reserved tree", rig.asPerson(t, http.MethodPatch,
		"/api/v1/issues/"+reserved, map[string]any{"parent": outer}), http.StatusOK)

	issue := rig.issue(t, nil, "", "todo")
	path := "/api/v2/issues/" + issue + "/take-ins"
	keys := []string{issue, parent, reserved, outer}
	before := childStatusSnapshotOf(t, rig, keys...)
	send := issueTakeInKeyedDaemon(t, rig)
	body := issueTakeInTestBody(parent, nil, reserved, childStatusArchitect, false)
	response := send(t, path, body)
	requireChildStatusRefusal(t, response, "TAKE_IN_NOT_PERMITTED", strings.ToLower(reserved))
	if !strings.Contains(response.Body.String(), outer) {
		t.Errorf("the refusal did not name the receiving root %s: %s", outer, response.Body.String())
	}
	requireChildStatusUnchanged(t, rig, before, keys...)

	body = issueTakeInTestBody(parent, nil, outer, childStatusArchitect, false)
	delete(body, "tree")
	requireRefused(t, send(t, path, body), http.StatusBadRequest, "INVALID_ISSUE")
	requireChildStatusUnchanged(t, rig, before, keys...)
}

func TestIssueTakeInRefusesClaimsPlacedAfterTheDaemonRead(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	daemon := rig.credential(t, legionDaemonToken)
	const holder = "ses-dispatch-claim-holder"
	claimant := rig.provenSession(t, holder)
	send := issueTakeInKeyedDaemon(t, rig)
	for _, name := range []string{"issue", "open descendant"} {
		t.Run(name, func(t *testing.T) {
			issue := rig.issue(t, nil, "", "todo")
			held := issue
			keys := []string{root, issue}
			if name == "open descendant" {
				child := rig.issue(t, nil, issue, "todo")
				held = rig.issue(t, nil, child, "todo")
				keys = append(keys, child, held)
			}
			read := daemon.send(t, http.MethodGet, "/api/v1/issues/"+held, nil)
			requireTaken(t, "read the issue before the claim", read, http.StatusOK)
			if issue := decodeBody[model.Issue](t, read); issue.Key != held || issue.Claim != nil {
				t.Fatalf("initial read of %s: %s, want the unclaimed issue", held, read.Body.String())
			}
			body := issueTakeInTestBody(root, nil, root, childStatusArchitect, true)
			claim := claimant.send(t, http.MethodPost, "/api/v1/issues/"+held+"/claim", map[string]any{})
			requireTaken(t, "claim the issue after the daemon's read", claim, http.StatusOK)
			before := childStatusSnapshotOf(t, rig, keys...)

			response := send(t, "/api/v2/issues/"+issue+"/take-ins", body)
			requireRefused(t, response, http.StatusConflict, "TAKE_IN_HELD")
			refusal := decodeBody[refusalAnswer](t, response)
			if !strings.Contains(refusal.Error, holder) || !strings.Contains(refusal.Error, held) {
				t.Errorf("take-in refusal must name the issue %s and its holder %s: %s", held, holder, response.Body.String())
			}
			requireChildStatusUnchanged(t, rig, before, keys...)
		})
	}
}

func TestIssueTakeInAlreadyUnderTheParentAnswersAfterArchitectReplacement(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, false, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(oldTakeInArchitect))
	issue := rig.issue(t, nil, "", "todo")
	path := "/api/v2/issues/" + issue + "/take-ins"
	send := issueTakeInKeyedDaemon(t, rig)
	body := issueTakeInTestBody(root, nil, root, oldTakeInArchitect, false)
	first := send(t, path, body)
	requireTaken(t, "first take-in", first, http.StatusOK)
	assertIssueTakeInAnswer(t, first, issue, root, root, body, true)

	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	before := childStatusSnapshotOf(t, rig, root, issue)
	fresh := issueTakeInTestBody(root, nil, root, oldTakeInArchitect, false)
	response := send(t, path, fresh)
	requireTaken(t, "read the no-op receipt after the architect changed", response, http.StatusOK)
	assertIssueTakeInAnswer(t, response, issue, root, root, fresh, false)
	requireChildStatusUnchanged(t, rig, before, root, issue)
}

func TestIssueTakeoverReplaysItsReceiptAfterTheRequestKeyExpires(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		transfer string
	}{
		{name: "receiving architect replaced"},
		{name: "descendant transferred separately", transfer: "child"},
		{name: "selected issue transferred again", transfer: "issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIssueTakeInRig(t, true, true)
			root := rig.issue(t, []string{"legion"}, "", "in_progress")
			issue := rig.issue(t, nil, "", "in_progress")
			child := rig.issue(t, nil, issue, "triage")
			rig.publishRoles(t, root, architectOf(childStatusArchitect))
			send := issueTakeInKeyedDaemon(t, rig)
			path := "/api/v2/issues/" + issue + "/takeovers"
			body := issueTakeoverTestBody(root, root, childStatusArchitect, true, 0)
			first := send(t, path, body)
			requireTaken(t, "commit a parent-changing takeover", first, http.StatusOK)
			raw := decodeBody[map[string]json.RawMessage](t, first)
			firstAnswer := decodeBody[issueTakeoverAnswer](t, first)
			if !slices.Equal(firstAnswer.TakenOver.Issues, []string{issue, child}) {
				t.Fatalf("the original receipt names %v, want the selected issue %s and its child %s",
					firstAnswer.TakenOver.Issues, issue, child)
			}

			rig.publishRoles(t, root, architectOf(foreignTakeInArchitect))
			keys := []string{issue, child, root}
			if tc.transfer != "" {
				nextRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
				rig.publishRoles(t, nextRoot, architectOf(childStatusArchitect))
				subject := issue
				if tc.transfer == "child" {
					subject = child
				}
				next := issueTakeoverTestBody(nextRoot, nextRoot, childStatusArchitect, subject == issue, 1, foreignTakeInArchitect)
				requireTaken(t, "commit a later takeover", send(t, "/api/v2/issues/"+subject+"/takeovers", next), http.StatusOK)
				requireIssueManager(t, rig, subject, nextRoot, nextRoot, 2, next["operation"].(string))
				keys = append(keys, nextRoot)
			}

			if tag, err := rig.database.Pool.Exec(t.Context(), `update request_keys set created_at = now() - interval '2 days'
				where idempotency_key = $1`, body["operation"]); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("age the committed request key: %v; %v", tag, err)
			}
			if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
				t.Fatal(err)
			}
			if count := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, body["operation"]); count != 0 {
				t.Fatalf("request key still exists after sweeping: %d rows", count)
			}

			before := childStatusSnapshotOf(t, rig, keys...)
			replayed := send(t, path, body)
			requireTaken(t, "read the stored takeover despite changed authority", replayed, http.StatusOK)
			answer := decodeBody[map[string]json.RawMessage](t, replayed)
			if string(answer["taken_over"]) != string(raw["taken_over"]) || string(answer["changed"]) != "false" {
				t.Fatalf("replay did not answer the original receipt %s without a write: %s", raw["taken_over"], replayed.Body.String())
			}
			requireChildStatusUnchanged(t, rig, before, keys...)

			stale := issueTakeoverTestBody(nil, root, foreignTakeInArchitect, true, 0)
			requireRefused(t, send(t, path, stale), http.StatusConflict, "ISSUE_CHANGED")
			requireChildStatusUnchanged(t, rig, before, keys...)
		})
	}
}

func TestKeptParentTakeoverRequiresReceivingRootArchitect(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	branch := rig.issue(t, nil, root, "in_progress")
	issue := rig.issue(t, nil, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	rig.publishRoles(t, branch, architectOf(foreignTakeInArchitect))
	send := issueTakeInKeyedDaemon(t, rig)
	path := "/api/v2/issues/" + issue + "/takeovers"
	before := childStatusSnapshotOf(t, rig, root, branch, issue)
	requireRefused(t, send(t, path, issueTakeoverTestBody(nil, root, foreignTakeInArchitect, false, 0)),
		http.StatusForbidden, "TAKE_IN_NOT_PERMITTED")
	requireChildStatusUnchanged(t, rig, before, root, branch, issue)
	body := issueTakeoverTestBody(nil, root, childStatusArchitect, false, 0)
	delete(body, "parent")
	requireTaken(t, "root architect takes over without a parent field", send(t, path, body), http.StatusOK)
}

func TestTakeInDoesNotAcceptTheTakeoverRequest(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	issue := rig.issue(t, nil, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	before := childStatusSnapshotOf(t, rig, root, issue)
	body := issueTakeoverTestBody(root, root, childStatusArchitect, false, 0)
	requireRefused(t, issueTakeInKeyedDaemon(t, rig)(t, "/api/v2/issues/"+issue+"/take-ins", body),
		http.StatusBadRequest, "INVALID_ISSUE")
	requireChildStatusUnchanged(t, rig, before, root, issue)
}

func TestTakeoverLocksIssueBeforeProject(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	issue := rig.issue(t, nil, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	send := issueTakeInKeyedDaemon(t, rig)
	ctx := t.Context()
	issueLock, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer issueLock.Rollback(context.Background())
	if err := store.LockOwner(ctx, issueLock, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	project := store.ProjectOwner(brokerTestProject)
	projectLock, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer projectLock.Rollback(context.Background())
	if err := store.LockOwner(ctx, projectLock, project); err != nil {
		t.Fatal(err)
	}
	if held, err := store.TryLockOwners(ctx, issueLock, project); err != nil || len(held) != 0 {
		t.Fatalf("control: the issue-lock holder also took the held project lock: %v, %v", held, err)
	}
	if err := projectLock.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	responses := make(chan *httptest.ResponseRecorder, 1)
	body := issueTakeoverTestBody(root, root, childStatusArchitect, false, 0)
	go func() { responses <- send(t, "/api/v2/issues/"+issue+"/takeovers", body) }()
	waitForDatabaseLocks(t, issueLock, 1)
	if held, err := store.TryLockOwners(ctx, issueLock, project); err != nil || len(held) != 1 {
		t.Fatalf("takeover waiting on the issue already locked its project: %v, %v", held, err)
	}
	if err := issueLock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "takeover finishes once the issue lock is released", awaitResponse(t, responses), http.StatusOK)
}

func TestIssueTakeoverKeepsTheWorkerAndWritesOneReceipt(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	newRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	newBranch := rig.issue(t, nil, newRoot, "in_progress")
	oldRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, newRoot, architectOf(childStatusArchitect))
	rig.publishRoles(t, oldRoot, architectOf(oldTakeInArchitect))
	const worker = "ses-running-implementer"
	daemon := rig.credential(t, legionDaemonToken)
	send := issueTakeInKeyedDaemon(t, rig)
	for _, row := range []struct {
		name, beforeParent, afterParent, authorityParent string
		parent                                           any
	}{
		{"new parent", oldRoot, newBranch, newBranch, newBranch},
		{"same parent", oldRoot, oldRoot, newRoot, oldRoot},
		{"null keeps the parent", oldRoot, oldRoot, newRoot, nil},
		{"null keeps a root", "", "", newRoot, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, nil, row.beforeParent, "in_progress")
			child := rig.issue(t, nil, issue, "triage")
			closed := rig.issue(t, nil, issue, "done")
			requireTaken(t, "publish the implementer working its step", daemon.send(t, http.MethodPut,
				"/api/v2/issues/"+issue+"/role-holder-session-set", map[string]any{"holders": []issueRoleHolderSetEntry{
					{Role: "implementer", Session: worker, Claim: claimTokenOf(issue, "implementer"), WorksStep: true},
				}}), http.StatusOK)
			beforeWorker := takeoverWorkerRow(t, rig, issue, worker)
			body := issueTakeoverTestBody(row.parent, newRoot, childStatusArchitect, true, 0, oldTakeInArchitect)
			path := "/api/v2/issues/" + issue + "/takeovers"
			first := send(t, path, body)
			requireTaken(t, "take over with the worker still running", first, http.StatusOK)
			answer := decodeBody[struct {
				Issue   model.Issue `json:"issue"`
				TakenIn struct {
					Operation string   `json:"operation"`
					Session   string   `json:"session"`
					BlockID   string   `json:"block_id"`
					Tree      string   `json:"tree"`
					Kind      string   `json:"kind"`
					Revision  *int     `json:"revision"`
					Issues    []string `json:"issues"`
				} `json:"taken_over"`
				Changed bool `json:"changed"`
			}](t, first)
			wantParent := (*string)(nil)
			if row.afterParent != "" {
				wantParent = &row.afterParent
			}
			receipt := answer.TakenIn
			if !answer.Changed || answer.Issue.Key != issue || !stringPointersEqual(answer.Issue.Parent, wantParent) ||
				answer.Issue.Status != "in_progress" || receipt.Kind != "takeover" || receipt.Revision == nil || *receipt.Revision != 1 ||
				receipt.Operation != body["operation"] || receipt.Session != childStatusArchitect || receipt.BlockID != body["block_id"] || receipt.Tree != newRoot {
				t.Fatalf("bad takeover receipt or issue: %s", first.Body.String())
			}
			wantIssues := []string{issue, child}
			slices.Sort(wantIssues)
			if !slices.Equal(receipt.Issues, wantIssues) {
				t.Fatalf("takeover receipt issues = %v, want %v", receipt.Issues, wantIssues)
			}
			requireIssueManager(t, rig, issue, newRoot, row.authorityParent, 1, receipt.Operation)
			requireIssueManager(t, rig, child, newRoot, issue, 1, receipt.Operation)
			if count := countRows(t, rig.database, `select count(*) from issue_managers where issue_key = $1`, closed); count != 0 {
				t.Fatalf("closed descendant %s has a management row", closed)
			}
			if afterWorker := takeoverWorkerRow(t, rig, issue, worker); afterWorker != beforeWorker {
				t.Fatalf("takeover changed the worker role row: before %s, after %s", beforeWorker, afterWorker)
			}
			var seq, count int
			raw := decodeBody[map[string]json.RawMessage](t, first)
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*), coalesce(max(seq), 0)
				from events where issue_key = $1 and type = 'issue.updated' and payload->'taken_in' = $2::jsonb`,
				issue, raw["taken_over"]).Scan(&count, &seq); err != nil || count != 1 || seq != answer.Issue.LastSeq {
				t.Fatalf("receipt events: count=%d seq=%d, want one at %d: %v", count, seq, answer.Issue.LastSeq, err)
			}
			keys := []string{issue, child, closed, oldRoot, newRoot, newBranch}
			after := childStatusSnapshotOf(t, rig, keys...)
			again := send(t, path, body)
			if !replayed(again) || again.Code != first.Code || again.Body.String() != first.Body.String() {
				t.Fatalf("repeat did not return the stored answer: %d %s", again.Code, again.Body.String())
			}
			requireChildStatusUnchanged(t, rig, after, keys...)
			setChildStatusAsPerson(t, rig, child, "done")
			after = childStatusSnapshotOf(t, rig, keys...)
			loseAnswer(t, rig.database, receipt.Operation)
			recovered := send(t, path, body)
			requireTaken(t, "recover a committed takeover after losing its answer", recovered, http.StatusOK)
			recoveredBody := decodeBody[map[string]json.RawMessage](t, recovered)
			if !replayed(recovered) || string(recoveredBody["taken_over"]) != string(raw["taken_over"]) ||
				string(recoveredBody["issue"]) != string(raw["issue"]) || string(recoveredBody["changed"]) != "true" {
				t.Fatalf("repeat after losing the answer did not recover it: %s", recovered.Body.String())
			}
			requireChildStatusUnchanged(t, rig, after, keys...)

			stale := issueTakeoverTestBody(nil, newRoot, childStatusArchitect, true, 0, childStatusArchitect)
			requireRefused(t, send(t, path, stale), http.StatusConflict, "ISSUE_CHANGED")
			requireChildStatusUnchanged(t, rig, after, keys...)
		})
	}
}

func TestIssueTakeoverRequiresEveryArchitectsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	newRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, newRoot, architectOf(childStatusArchitect))
	const holder = "ses-unacknowledged-manager"
	send := issueTakeInKeyedDaemon(t, rig)
	for _, name := range []string{"issue", "old authority chain", "open descendant"} {
		t.Run(name, func(t *testing.T) {
			oldRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
			issue := rig.issue(t, nil, oldRoot, "in_progress")
			child := rig.issue(t, nil, issue, "triage")
			held := map[string]string{"issue": issue, "old authority chain": oldRoot, "open descendant": child}[name]
			rig.publishRoles(t, held, architectOf(holder))
			path := "/api/v2/issues/" + issue + "/takeovers"
			keys := []string{issue, child, oldRoot, newRoot}
			before := childStatusSnapshotOf(t, rig, keys...)
			body := issueTakeoverTestBody(nil, newRoot, childStatusArchitect, true, 0, "ses-not-the-manager")
			refused := send(t, path, body)
			requireRefused(t, refused, http.StatusConflict, "TAKE_IN_HELD")
			for _, detail := range []string{held, holder, "architect"} {
				if !strings.Contains(decodeBody[refusalAnswer](t, refused).Error, detail) {
					t.Errorf("refusal did not name %q: %s", detail, refused.Body.String())
				}
			}
			requireChildStatusUnchanged(t, rig, before, keys...)
			body = issueTakeoverTestBody(nil, newRoot, childStatusArchitect, true, 0, holder)
			requireTaken(t, "take over with the exact holder's acknowledgement", send(t, path, body), http.StatusOK)
			requireIssueManager(t, rig, issue, newRoot, newRoot, 1, body["operation"].(string))
		})
	}
}

func TestIssueTakeoverFencesTheCurrentManagerAtTheNextRevision(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	originalRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	firstRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	secondRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	issue := rig.issue(t, nil, originalRoot, "in_progress")
	child := rig.issue(t, nil, issue, "triage")
	rig.publishRoles(t, originalRoot, architectOf(oldTakeInArchitect))
	rig.publishRoles(t, firstRoot, architectOf(childStatusArchitect))
	rig.publishRoles(t, secondRoot, architectOf(foreignTakeInArchitect))
	path := "/api/v2/issues/" + issue + "/takeovers"
	send := issueTakeInKeyedDaemon(t, rig)
	first := issueTakeoverTestBody(nil, firstRoot, childStatusArchitect, true, 0, oldTakeInArchitect)
	requireTaken(t, "transfer to the first manager without changing the physical parent", send(t, path, first), http.StatusOK)

	keys := []string{issue, child, originalRoot, firstRoot, secondRoot}
	before := childStatusSnapshotOf(t, rig, keys...)
	oldAcknowledges := issueTakeoverTestBody(nil, secondRoot, foreignTakeInArchitect, true, 1, oldTakeInArchitect)
	response := send(t, path, oldAcknowledges)
	requireRefused(t, response, http.StatusConflict, "TAKE_IN_HELD")
	if refusal := decodeBody[refusalAnswer](t, response); !strings.Contains(refusal.Error, childStatusArchitect) {
		t.Fatalf("refusal did not name the current manager %s: %s", childStatusArchitect, response.Body.String())
	}
	requireChildStatusUnchanged(t, rig, before, keys...)

	currentAcknowledges := issueTakeoverTestBody(nil, secondRoot, foreignTakeInArchitect, true, 1, childStatusArchitect)
	requireTaken(t, "transfer again with the current manager's acknowledgement", send(t, path, currentAcknowledges), http.StatusOK)
	operation := currentAcknowledges["operation"].(string)
	requireIssueManager(t, rig, issue, secondRoot, secondRoot, 2, operation)
	requireIssueManager(t, rig, child, secondRoot, issue, 2, operation)
}

func TestIssueTakeoverStillRefusesClaimsAndRequiresIncludeChildren(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	issue := rig.issue(t, nil, "", "in_progress")
	child := rig.issue(t, nil, issue, "todo")
	keys := []string{root, issue, child}
	send := issueTakeInKeyedDaemon(t, rig)
	path := "/api/v2/issues/" + issue + "/takeovers"
	before := childStatusSnapshotOf(t, rig, keys...)
	body := issueTakeoverTestBody(nil, root, childStatusArchitect, false, 0)
	requireRefused(t, send(t, path, body), http.StatusConflict, "TAKE_IN_CHILDREN")
	requireChildStatusUnchanged(t, rig, before, keys...)

	const holder = "ses-dispatch-task-claim"
	claimant := rig.provenSession(t, holder)
	requireTaken(t, "claim an open descendant", claimant.send(t, http.MethodPost,
		"/api/v1/issues/"+child+"/claim", map[string]any{}), http.StatusOK)
	before = childStatusSnapshotOf(t, rig, keys...)
	body = issueTakeoverTestBody(nil, root, childStatusArchitect, true, 0, holder)
	refused := send(t, path, body)
	requireRefused(t, refused, http.StatusConflict, "TAKE_IN_HELD")
	if refusal := decodeBody[refusalAnswer](t, refused); !strings.Contains(refusal.Error, holder) {
		t.Fatalf("refusal did not name the Dispatch claim holder %s: %s", holder, refused.Body.String())
	}
	requireChildStatusUnchanged(t, rig, before, keys...)
}

func TestIssueTakeoverLeavesForeignDescendantManagementUntouched(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	issue := rig.issue(t, nil, "", "in_progress")
	createTestProject(t, rig.handler, legionOtherProject)
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": legionOtherProject, "title": "Child managed by another project", "parent": issue, "force": true,
	})
	requireTaken(t, "file the child in the other project", created, http.StatusCreated)
	child := decodeBody[tourIssue](t, created).Key
	foreignDaemon := rig.brokerCredential(t, "other project daemon", func(answer *ciphertoken.Introspection) {
		answer.Session, answer.Scope = legionDaemonSessionPrefix+legionOtherProject, ciphertoken.ScopeLegionStatus
		answer.Projects = []string{legionOtherProject}
	})
	requireTaken(t, "publish the child's architect", foreignDaemon.send(t, http.MethodPut,
		"/api/v1/issues/"+child+"/role-holders", map[string]any{
			"holders": []issueRoleHolder{architectOf(foreignTakeInArchitect)},
		}), http.StatusOK)

	send := issueTakeInKeyedDaemon(t, rig)
	path := "/api/v2/issues/" + issue + "/takeovers"
	keys := []string{issue, child, root}
	before := childStatusSnapshotOf(t, rig, keys...)
	requireRefused(t, send(t, path, issueTakeoverTestBody(nil, root, childStatusArchitect, false, 0)),
		http.StatusConflict, "TAKE_IN_CHILDREN")
	requireChildStatusUnchanged(t, rig, before, keys...)

	foreignBefore := childStatusSnapshotOf(t, rig, child)
	response := send(t, path, issueTakeoverTestBody(nil, root, childStatusArchitect, true, 0))
	requireTaken(t, "take over without the foreign architect's acknowledgement", response, http.StatusOK)
	answer := decodeBody[struct {
		TakenIn struct {
			Issues []string `json:"issues"`
		} `json:"taken_over"`
	}](t, response)
	if !slices.Equal(answer.TakenIn.Issues, []string{issue}) {
		t.Fatalf("takeover receipt issues = %v, want only %s", answer.TakenIn.Issues, issue)
	}
	requireChildStatusUnchanged(t, rig, foreignBefore, child)
}

func TestIssueTakeoverPreservesInheritedRepository(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	oldParent := rig.issue(t, nil, "", "in_progress")
	newRoot := rig.issue(t, []string{"legion"}, "", "in_progress")
	newParent := rig.issue(t, nil, newRoot, "in_progress")
	const oldRepo, newRepo = "acme/previous", "acme/receiving"
	for key, repo := range map[string]string{oldParent: oldRepo, newRoot: newRepo} {
		requireTaken(t, "set the ancestor's repository", rig.asPerson(t, http.MethodPatch,
			"/api/v1/issues/"+key, map[string]any{"repo": repo}), http.StatusOK)
	}
	rig.publishRoles(t, newRoot, architectOf(childStatusArchitect))
	if before := readTestIssue(t, rig.handler, newParent); before.Repo != nil || repoName(before.ResolvedRepo) != newRepo {
		t.Fatalf("the receiving parent must inherit %s, got own=%v resolved=%s", newRepo, before.Repo, repoName(before.ResolvedRepo))
	}
	send := issueTakeInKeyedDaemon(t, rig)
	for _, kind := range []string{"takeover", "take_in"} {
		t.Run(kind, func(t *testing.T) {
			issue := rig.issue(t, nil, oldParent, "todo")
			before := readTestIssue(t, rig.handler, issue)
			if before.Repo != nil || repoName(before.ResolvedRepo) != oldRepo {
				t.Fatalf("the original issue must inherit %s, got own=%v resolved=%s", oldRepo, before.Repo, repoName(before.ResolvedRepo))
			}
			body := issueTakeInTestBody(newParent, oldParent, newRoot, childStatusArchitect, false)
			want, wantOwn := newRepo, before.Repo
			route := issueTakeInPattern
			if kind == "takeover" {
				route = issueTakeoverPattern
				body = issueTakeoverTestBody(newParent, newRoot, childStatusArchitect, false, 0)
				want, wantOwn = oldRepo, before.ResolvedRepo
			}
			response := send(t, "/api/v2"+strings.Replace(route, "{key}", issue, 1), body)
			requireTaken(t, "move the issue to the receiving parent", response, http.StatusOK)
			for _, after := range []model.Issue{decodeBody[issueTakeInAnswer](t, response).Issue, readTestIssue(t, rig.handler, issue)} {
				if after.Parent == nil || *after.Parent != newParent || !stringPointersEqual(after.Repo, wantOwn) || repoName(after.ResolvedRepo) != want {
					t.Fatalf("%s: parent=%v own repository=%s resolved=%s, want parent %s and repository %s (own %s)",
						kind, after.Parent, repoName(after.Repo), repoName(after.ResolvedRepo), newParent, want, repoName(wantOwn))
				}
			}
			if event := lastIssueEventPayload(t, rig.database, issue); event["resolved_repo"] != want {
				t.Fatalf("%s event resolved_repo = %v, want %s", kind, event["resolved_repo"], want)
			}
		})
	}
	t.Run("no original repository", func(t *testing.T) {
		issue := rig.issue(t, nil, "", "todo")
		if before := readTestIssue(t, rig.handler, issue); before.ResolvedRepo != nil {
			t.Fatalf("%s already resolves to %s, want no repository", issue, repoName(before.ResolvedRepo))
		}
		response := send(t, "/api/v2/issues/"+issue+"/takeovers",
			issueTakeoverTestBody(newParent, newRoot, childStatusArchitect, false, 0))
		requireTaken(t, "take over a workflow with no resolved repository", response, http.StatusOK)
		after := decodeBody[issueTakeInAnswer](t, response).Issue
		if after.Repo != nil || repoName(after.ResolvedRepo) != newRepo {
			t.Fatalf("issue with no original repository must inherit %s, got own=%v resolved=%s", newRepo, after.Repo, repoName(after.ResolvedRepo))
		}
	})
}

func TestIssueTakeoverCannotMakeTheReceivingRootItsOwnAuthorityParent(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	issue := rig.issue(t, nil, "", "in_progress")
	receiving := rig.issue(t, []string{"legion"}, issue, "in_progress")
	rig.publishRoles(t, receiving, architectOf(childStatusArchitect))
	keys := []string{issue, receiving}
	before := childStatusSnapshotOf(t, rig, keys...)
	body := issueTakeoverTestBody(nil, receiving, childStatusArchitect, true, 0, childStatusArchitect)
	requireRefused(t, issueTakeInKeyedDaemon(t, rig)(t, "/api/v2/issues/"+issue+"/takeovers", body), http.StatusConflict, "ISSUE_CYCLE")
	requireChildStatusUnchanged(t, rig, before, keys...)
}

func TestIssueSubsetClaimReservesOnlyItsOriginalBlocks(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	composition := rig.issue(t, nil, "", "in_progress")
	tree := rig.issue(t, []string{"legion"}, composition, "in_progress")
	branch := rig.issue(t, nil, tree, "in_progress")
	source := rig.issue(t, []string{"legion"}, composition, "in_progress")
	rig.publishRoles(t, branch, architectOf(childStatusArchitect))
	rig.publishRoles(t, source, architectOf(oldTakeInArchitect))
	path := "/api/v2/issues/" + source + "/take-ins"
	send := issueTakeInKeyedDaemon(t, rig)
	before := childStatusSnapshotOf(t, rig, source, tree, branch)

	body := subsetClaimBody(tree, childStatusArchitect, "b-test", "b-build")
	body["parent"] = nil
	first := send(t, path, body)
	requireTaken(t, "reserve both blocks", first, http.StatusOK)
	answer := decodeBody[issueTakeInAnswer](t, first)
	receipt := answer.TakenIn
	if !answer.Changed || answer.Issue.Key != source || receipt.Kind != "subset" ||
		receipt.Operation != body["operation"] || receipt.Tree != tree || receipt.Session != childStatusArchitect || receipt.Generation != 1 ||
		!slices.Equal(receipt.BlockIDs, []string{"b-build", "b-test"}) {
		t.Fatalf("unexpected subset claim answer: %s", first.Body.String())
	}
	var blockIDs []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(block_id order by block_id)
		from task_reservations where issue_key = $1 and operation = $2 and tree = $3 and session = $4`,
		source, receipt.Operation, tree, childStatusArchitect).Scan(&blockIDs); err != nil ||
		!slices.Equal(blockIDs, []string{"b-build", "b-test"}) {
		t.Fatalf("reserved blocks = %v, want [b-build b-test]: %v", blockIDs, err)
	}
	requireChildStatusUnchanged(t, rig, before, source, tree, branch)
	if got := countRows(t, rig.database, `select count(*) from issue_managers where issue_key = $1`, source); got != 0 {
		t.Fatalf("a subset claim wrote %d source manager rows", got)
	}

	competing := subsetClaimBody(tree, childStatusArchitect, "b-available", "b-build")
	refused := send(t, path, competing)
	requireRefused(t, refused, http.StatusConflict, "TAKE_IN_HELD")
	if text := refused.Body.String(); !strings.Contains(text, tree) || !strings.Contains(text, receipt.Operation) {
		t.Fatalf("refusal does not name the holding tree and operation: %s", text)
	}
	if got := countRows(t, rig.database, `select count(*) from task_reservations where issue_key = $1`, source); got != 2 {
		t.Fatalf("competing claim left %d reservations, want 2", got)
	}

	raw := decodeBody[map[string]json.RawMessage](t, first)
	requireReplay := func(next *httptest.ResponseRecorder) {
		t.Helper()
		requireTaken(t, "replay the subset claim", next, http.StatusOK)
		replay := decodeBody[map[string]json.RawMessage](t, next)
		if string(replay["changed"]) != "false" || string(replay["taken_in"]) != string(raw["taken_in"]) {
			t.Fatalf("replay did not return the original receipt with changed:false: %s", next.Body.String())
		}
	}
	requireReplay(send(t, path, body))
	loseAnswer(t, rig.database, receipt.Operation)
	requireReplay(send(t, path, body))
	if _, err := rig.database.Pool.Exec(t.Context(),
		`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, receipt.Operation); err != nil {
		t.Fatalf("expire the cached answer: %v", err)
	}
	rig.publishRoles(t, branch)
	setChildStatusAsPerson(t, rig, source, "done")
	body["block_ids"] = []string{"b-build", "b-test"}
	requireReplay(send(t, path, body))
	body["block_ids"] = []string{"b-build"}
	requireRefused(t, send(t, path, body), http.StatusConflict, "OPERATION_REUSED")
	body["block_ids"] = []string{"b-build", "b-test"}
	for _, row := range []struct {
		field string
		value any
	}{
		{"tree", branch},
		{"session", oldTakeInArchitect},
		{"generation", 2},
	} {
		prior := body[row.field]
		body[row.field] = row.value
		requireRefused(t, send(t, path, body), http.StatusConflict, "OPERATION_REUSED")
		body[row.field] = prior
	}
	requireRefused(t, send(t, "/api/v2/issues/"+branch+"/take-ins", body), http.StatusConflict, "OPERATION_REUSED")
	if got := countRows(t, rig.database, `select count(*) from task_reservations where issue_key = $1`, source); got != 2 {
		t.Fatalf("replay left %d reservations, want 2", got)
	}
}

func TestIssueStepsShowThePersistedSubsetClaim(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	parent := rig.issue(t, nil, "", "in_progress")
	tree := rig.issue(t, []string{"legion"}, parent, "in_progress")
	source := rig.issue(t, []string{"legion"}, parent, "in_progress")
	rig.publishRoles(t, tree, architectOf(childStatusArchitect))
	rig.publishRoles(t, source, architectOf(oldTakeInArchitect))
	path := "/issues/" + source
	project := legionProjectOf(source)
	artifact := uuid.NewString()
	writePlan := func(generation int) {
		t.Helper()
		putPlanRecordOK(t, rig.handler, source, uuid.NewString(), map[string]any{
			"actor": daemonSessionOf(project), "generation": generation, "source": "owner",
			"artifact_id": artifact, "version": 1, "tasks": []map[string]any{
				{"id": "build", "block_id": "b-build", "steps": []string{"implementer"}},
				{"id": "test", "block_id": "b-test", "steps": []string{"tester"}},
			},
		})
	}
	type row struct {
		Task  string          `json:"task"`
		Claim json.RawMessage `json:"task_claim"`
	}
	read := func(target string) []row {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
		requireTaken(t, target, response, http.StatusOK)
		body := decodeBody[struct {
			Tasks []row `json:"tasks"`
			Items []row `json:"items"`
		}](t, response)
		return append(body.Tasks, body.Items...)
	}
	check := func(target, operation string) {
		t.Helper()
		rows := read(target)
		if len(rows) != 2 || rows[0].Task != "build" || rows[1].Task != "test" {
			t.Fatalf("%s: want build and test, got %+v", target, rows)
		}
		if len(rows[1].Claim) != 0 {
			t.Errorf("%s: unclaimed test shows task_claim=%s", target, rows[1].Claim)
		}
		if operation == "" {
			if len(rows[0].Claim) != 0 {
				t.Errorf("%s: unclaimed build shows task_claim=%s", target, rows[0].Claim)
			}
			return
		}
		var got map[string]string
		if err := json.Unmarshal(rows[0].Claim, &got); err != nil ||
			len(got) != 2 || got["tree"] != tree || got["operation"] != operation {
			t.Errorf("%s: build task_claim=%s, want tree=%s operation=%s", target, rows[0].Claim, tree, operation)
		}
	}
	v1, v2 := "/api/v1"+path+"/steps", "/api/v2"+path+"/step-tasks"
	writePlan(1)
	check(v1, "")
	check(v2, "")
	body := subsetClaimBody(tree, childStatusArchitect, "b-build")
	taken := issueTakeInKeyedDaemon(t, rig)(t, "/api/v2"+path+"/take-ins", body)
	requireTaken(t, "claim a task before its first step", taken, http.StatusOK)
	operation := decodeBody[issueTakeInAnswer](t, taken).TakenIn.Operation
	check(v1, operation)
	check(v2, operation)

	startRun(t, rig.handler, project, source, "build", "implementer", 1, 1, databaseClock(t, rig.database))
	startRun(t, rig.handler, project, source, "test", "tester", 1, 1, databaseClock(t, rig.database))
	check("/api/v2"+path+"/steps", operation)
	// The next generation's plan may reuse the same block IDs without inheriting its claim.
	writePlan(2)
	check(v1, "")
	check(v2, "")
	// The recorded runs still name the old generation and read that generation's reservation.
	check("/api/v2"+path+"/steps", operation)
}

func TestIssueSubsetClaimReservesEachSourceGenerationSeparately(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	composition := rig.issue(t, nil, "", "in_progress")
	tree := rig.issue(t, []string{"legion"}, composition, "in_progress")
	source := rig.issue(t, nil, composition, "in_progress")
	rig.publishRoles(t, tree, architectOf(childStatusArchitect))
	path := "/api/v2/issues/" + source + "/take-ins"
	send := issueTakeInKeyedDaemon(t, rig)
	requireTaken(t, "reserve the first generation", send(t, path, subsetClaimBody(tree, childStatusArchitect, "b-build")), http.StatusOK)
	body := subsetClaimBody(tree, childStatusArchitect, "b-build")
	body["generation"] = 2
	next := send(t, path, body)
	requireTaken(t, "reserve the next generation of the same block", next, http.StatusOK)
	if answer := decodeBody[issueTakeInAnswer](t, next); !answer.Changed || answer.TakenIn.Generation != 2 {
		t.Fatalf("wrong next generation receipt: %s", next.Body.String())
	}
	if got := countRows(t, rig.database, `select count(*) from task_reservations where issue_key = $1 and block_id = 'b-build'`, source); got != 2 {
		t.Fatalf("the two generations have %d reservations, want 2", got)
	}
}

func TestIssueSubsetClaimChecksTheDaemonSourceAndTree(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	composition := rig.issue(t, nil, "", "in_progress")
	tree := rig.issue(t, []string{"legion"}, composition, "in_progress")
	rig.publishRoles(t, tree, architectOf(childStatusArchitect))
	open := rig.issue(t, []string{"legion"}, composition, "in_progress")
	outside := rig.issue(t, []string{"legion"}, "", "in_progress")
	done := rig.issue(t, nil, composition, "done")
	send := issueTakeInKeyedDaemon(t, rig)
	architect := rig.provenSession(t, childStatusArchitect)
	for _, row := range []struct {
		name, source, session, code, message string
		status                               int
		nonDaemon                            bool
	}{
		{"outside", outside, childStatusArchitect, "TAKE_IN_NOT_PERMITTED", "outside the composition", http.StatusForbidden, false},
		{"not daemon", open, childStatusArchitect, "TAKE_IN_NOT_PERMITTED", "proven project daemon", http.StatusForbidden, true},
		{"done", done, childStatusArchitect, "ISSUE_CLOSED", "", http.StatusConflict, false},
		{"not architect", open, oldTakeInArchitect, "TAKE_IN_NOT_PERMITTED", "architect role", http.StatusForbidden, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := "/api/v2/issues/" + row.source + "/take-ins"
			body := subsetClaimBody(tree, row.session, "b-build")
			caller := send
			if row.nonDaemon {
				caller = func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
					return architect.send(t, http.MethodPost, path, body)
				}
			}
			response := caller(t, path, body)
			requireRefused(t, response, row.status, row.code)
			if !strings.Contains(response.Body.String(), row.message) {
				t.Fatalf("refusal did not say %q: %s", row.message, response.Body.String())
			}
			if got := countRows(t, rig.database, `select count(*) from task_reservations where issue_key = $1`, row.source); got != 0 {
				t.Fatalf("refused claim wrote %d reservations", got)
			}
		})
	}
}

func TestIssueSubsetClaimRefusesInvalidBlockListsAndParent(t *testing.T) {
	t.Parallel()
	rig := newIssueTakeInRig(t, true, true)
	composition := rig.issue(t, nil, "", "in_progress")
	tree := rig.issue(t, []string{"legion"}, composition, "in_progress")
	source := rig.issue(t, nil, composition, "in_progress")
	rig.publishRoles(t, tree, architectOf(childStatusArchitect))
	send := issueTakeInKeyedDaemon(t, rig)
	for _, row := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"missing blocks", func(body map[string]any) { delete(body, "block_ids") }},
		{"empty blocks", func(body map[string]any) { body["block_ids"] = []string{} }},
		{"duplicate blocks", func(body map[string]any) { body["block_ids"] = []string{"b-build", "b-build"} }},
		{"parent provided", func(body map[string]any) { body["parent"] = tree }},
		{"missing generation", func(body map[string]any) { delete(body, "generation") }},
		{"zero generation", func(body map[string]any) { body["generation"] = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := subsetClaimBody(tree, childStatusArchitect, "b-build")
			row.change(body)
			requireRefused(t, send(t, "/api/v2/issues/"+source+"/take-ins", body), http.StatusBadRequest, "INVALID_ISSUE")
		})
	}
	if got := countRows(t, rig.database, `select count(*) from task_reservations where issue_key = $1`, source); got != 0 {
		t.Fatalf("invalid requests wrote %d reservations", got)
	}
}

func subsetClaimBody(tree, session string, blockIDs ...string) map[string]any {
	return map[string]any{"kind": "subset", "generation": 1, "tree": tree, "session": session, "operation": uuid.NewString(), "block_ids": blockIDs}
}

func issueTakeoverTestBody(parent any, tree, session string, include bool, revision int, acknowledged ...string) map[string]any {
	return map[string]any{"parent": parent, "tree": tree, "session": session, "operation": uuid.NewString(),
		"block_id": "taking-task-block", "include_children": include, "expected_revision": revision, "acknowledged": acknowledged}
}

func takeoverWorkerRow(t *testing.T, rig *legionStatusRig, issue, session string) string {
	t.Helper()
	var row string
	if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from issue_role_session_holders h
		where issue_key = $1 and role = 'implementer' and session = $2 and works_step`, issue, session).Scan(&row); err != nil {
		t.Fatalf("read %s's running implementer %s: %v", issue, session, err)
	}
	return row
}

func requireIssueManager(t *testing.T, rig *legionStatusRig, key, tree, authorityParent string, revision int, operation string) {
	t.Helper()
	var gotTree, gotParent, gotOperation string
	var gotRevision int
	if err := rig.database.Pool.QueryRow(t.Context(), `select tree, authority_parent, revision, operation::text
		from issue_managers where issue_key = $1`, key).Scan(&gotTree, &gotParent, &gotRevision, &gotOperation); err != nil {
		t.Fatalf("read %s's manager: %v", key, err)
	}
	if gotTree != tree || gotParent != authorityParent || gotRevision != revision || gotOperation != operation {
		t.Fatalf("manager of %s: %s %s %d %s; want %s %s %d %s", key, gotTree, gotParent, gotRevision, gotOperation,
			tree, authorityParent, revision, operation)
	}
}

func issueTakeInTestBody(parent string, expected any, tree, session string, include bool) map[string]any {
	return map[string]any{"parent": parent, "expected_parent": expected, "tree": tree, "session": session,
		"operation": uuid.NewString(), "block_id": "taking-task-block", "include_children": include}
}

func issueTakeInKeyedDaemon(t *testing.T, rig *legionStatusRig) func(*testing.T, string, map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	caller := newBrokerCaller(t)
	const token = "take-in-daemon-token"
	rig.broker.Says(token, liveDaemonToken(caller.jkt))
	return func(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, path, token, body)
		req.Header.Set("Idempotency-Key", body["operation"].(string))
		return rig.serve(req)
	}
}

func assertIssueTakeInAnswer(t *testing.T, response *httptest.ResponseRecorder, issue, parent, tree string, body map[string]any, changed bool) {
	t.Helper()
	answer := decodeBody[struct {
		Issue struct {
			Key    string `json:"key"`
			Parent string `json:"parent"`
		} `json:"issue"`
		TakenIn struct {
			Operation string   `json:"operation"`
			Session   string   `json:"session"`
			BlockID   string   `json:"block_id"`
			Tree      string   `json:"tree"`
			Kind      string   `json:"kind"`
			Revision  *int     `json:"revision"`
			Issues    []string `json:"issues"`
		} `json:"taken_in"`
		Changed *bool `json:"changed"`
	}](t, response)
	if answer.Changed == nil || *answer.Changed != changed || answer.Issue.Key != issue || answer.Issue.Parent != parent ||
		answer.TakenIn.Operation != body["operation"] || answer.TakenIn.Session != body["session"] ||
		answer.TakenIn.BlockID != body["block_id"] || answer.TakenIn.Tree != tree ||
		answer.TakenIn.Kind != "take_in" || answer.TakenIn.Revision == nil || *answer.TakenIn.Revision != 0 || len(answer.TakenIn.Issues) != 0 {
		t.Fatalf("bad take-in answer: %s", response.Body.String())
	}
}

func assertIssueTakeInEvent(t *testing.T, rig *legionStatusRig, response *httptest.ResponseRecorder, issue, parent string) {
	t.Helper()
	answer := decodeBody[map[string]json.RawMessage](t, response)
	var sameReceipt bool
	var receiptCount, linkCount int
	err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key = $1 and type = 'issue.updated' and payload ? 'taken_in'),
		exists (select from events where issue_key = $1 and type = 'issue.updated' and payload->'taken_in' = $3::jsonb),
		(select count(*) from events where issue_key = $2 and type = 'child.added' and payload->>'child_key' = $1)`,
		issue, parent, answer["taken_in"]).Scan(&receiptCount, &sameReceipt, &linkCount)
	if err != nil || receiptCount != 1 || !sameReceipt || linkCount != 1 {
		t.Fatalf("take-in events: receipts=%d match=%t child.added=%d: %v", receiptCount, sameReceipt, linkCount, err)
	}
}
