package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const oldTakeInArchitect = "ses-replaced-architect"
const foreignTakeInArchitect = "ses-other-tree-architect"

func init() { addTourSteps("issue take-in", issueTakeInTourSteps) }

func issueTakeInTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/take-ins", Status: http.StatusOK,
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
				Path: map[string]string{"key": issue.Key}, Body: issueTakeInTestBody(parent, nil, parent, tourSession, false),
				As: tourCaller{Token: token, Broker: caller},
			}
		},
	}}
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
		TakenIn map[string]string `json:"taken_in"`
		Changed *bool             `json:"changed"`
	}](t, response)
	if answer.Changed == nil || *answer.Changed != changed || answer.Issue.Key != issue || answer.Issue.Parent != parent ||
		answer.TakenIn["operation"] != body["operation"] || answer.TakenIn["session"] != body["session"] ||
		answer.TakenIn["block_id"] != body["block_id"] || answer.TakenIn["tree"] != tree {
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
