package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func managingStopWriters(t *testing.T, rig *legionStatusRig) []legionCredential {
	t.Helper()
	person := rig.credential(t, legionBrowserSignIn)
	person.name = "person"
	controller := rig.provenSession(t, childStatusController)
	controller.name = "controller"
	return []legionCredential{person, controller}
}

func TestManagingArchitectCannotUndoAStopThatReachedItsChild(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			stored := ruleRig{database: rig.database}
			architect := rig.provenSession(t, childStatusArchitect)
			for _, stopper := range managingStopWriters(t, rig) {
				for _, stop := range []struct {
					cause        string
					body         map[string]any
					resumeParent bool
				}{
					{contracts.DispatchStopCauseBacklog, map[string]any{"status": "backlog", "include_children": true}, false},
					{contracts.DispatchStopCauseBacklog, map[string]any{"status": "backlog", "include_children": true}, true},
					{contracts.DispatchStopCauseLabelRemoved, map[string]any{"labels": []string{}}, false},
				} {
					for _, route := range []childStatusRoute{childStatusRoutes[0], childStatusRoutes[1], childStatusRoutes[4], childStatusRoutes[5]} {
						name := stopper.name + "/" + stop.cause + "/" + route.name
						if stop.resumeParent {
							if stopper.name != "person" || route != patch {
								continue
							}
							name = "after the person resumes the parent"
						}
						t.Run(name, func(t *testing.T) {
							root := rig.issue(t, []string{"legion"}, "", "in_progress")
							parent := rig.issue(t, []string{"legion"}, root, "in_progress")
							rig.publishRoles(t, parent, architectOf(childStatusArchitect))
							parked := rig.issue(t, nil, parent, "in_progress")
							requireTaken(t, "the architect parks an active child",
								patch.write(t, rig, architect, parked, "backlog", false), http.StatusOK)
							unstarted := rig.issue(t, nil, parent, "backlog")
							beforeStop := map[string]int64{parked: rig.lastSeqOf(t, parked), unstarted: rig.lastSeqOf(t, unstarted)}
							requireTaken(t, "the "+stopper.name+" stops the parent",
								stopper.send(t, http.MethodPatch, "/api/v2/issues/"+parent, stop.body), http.StatusOK)
							notices := stopNotices(t, rig)
							if stop.resumeParent {
								requireTaken(t, "the person separately resumes the parent",
									patch.write(t, rig, stopper, parent, "todo", false), http.StatusOK)
								stored.requireIssue(t, parent, "todo", root)
							}
							for _, child := range []struct{ name, key string }{{"architect park", parked}, {"never started", unstarted}} {
								t.Run(child.name, func(t *testing.T) {
									stored.requireIssue(t, child.key, "backlog", parent)
									var reached bool
									for _, notice := range notices {
										if notice.issue == child.key && notice.by == parent && notice.cause == stop.cause && notice.seq > beforeStop[child.key] {
											reached = true
										}
									}
									if !reached {
										t.Fatalf("the stop of %s did not reach %s with cause %q: %+v", parent, child.key, stop.cause, notices)
									}
									before := childStatusSnapshotOf(t, rig, child.key, parent, root)
									resume := route.write(t, rig, architect, child.key, "todo", false)
									requireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", "ancestor")
									requireChildStatusUnchanged(t, rig, before, child.key, parent, root)
									requireTaken(t, "the stopping "+stopper.name+" can set the child to todo",
										route.write(t, rig, stopper, child.key, "todo", false), http.StatusOK)
									stored.requireIssue(t, child.key, "todo", parent)
								})
							}
						})
					}
				}
			}
		})
	}
}

func TestManagingArchitectCannotResumeItsParkAfterTheChildsLegionLabelIsRemoved(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			stored := ruleRig{database: rig.database}
			architect := rig.provenSession(t, childStatusArchitect)
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			for _, stopper := range managingStopWriters(t, rig) {
				for _, route := range []childStatusRoute{childStatusRoutes[0], childStatusRoutes[1], childStatusRoutes[4], childStatusRoutes[5]} {
					for _, restore := range []bool{false, true} {
						if restore && route.marked {
							continue
						}
						name := stopper.name + "/" + route.name
						if restore {
							name += "/restore label"
						} else {
							name += "/status only"
						}
						t.Run(name, func(t *testing.T) {
							child := rig.issue(t, []string{"legion"}, parent, "in_progress")
							requireTaken(t, "the architect parks its active child", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
							seq := issueLastSeq(t, rig.database, child)
							removed := stopper.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"labels": []string{}})
							requireTaken(t, "the "+stopper.name+" removes only the child's Legion label", removed, http.StatusOK)
							if got := decodeBody[model.Issue](t, removed).Labels; len(got) != 0 {
								t.Fatalf("the child still has labels %v", got)
							}
							stored.requireIssue(t, child, "backlog", parent)
							var change string
							if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'legion_label_change' from events
								where issue_key = $1 and type = 'issue.updated' and seq > $2 order by seq desc limit 1`, child, seq).Scan(&change); err != nil || change != "removed" {
								t.Fatalf("the label removal on %s recorded %q, want removed: %v", child, change, err)
							}
							before := childStatusSnapshotOf(t, rig, child, parent)
							body := map[string]any{"status": "todo"}
							if restore {
								body["labels_add"] = []string{"legion"}
							}
							if route.marked {
								body["expected_sequence"] = issueLastSeq(t, rig.database, child)
								body["write_id"] = uuid.NewString()
							}
							resume := architect.send(t, route.method, "/api/"+route.version+"/issues/"+child+route.suffix, body)
							requireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", "legion label was removed")
							requireChildStatusUnchanged(t, rig, before, child, parent)
						})
					}
				}
			}
		})
	}
}

func TestManagingArchitectCannotSetAnAlreadyStartedOrPausedChildTodoInAnUnlistedProject(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, unlistedProject.serving)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	for _, route := range []childStatusRoute{childStatusRoutes[0], childStatusRoutes[1], childStatusRoutes[4], childStatusRoutes[5]} {
		for _, scenario := range []struct{ start, status, reason string }{
			{"todo", "triage", "paused"},
			{"in_progress", "in_progress", "already started"},
		} {
			t.Run(route.name+"/"+scenario.status, func(t *testing.T) {
				child := rig.issue(t, nil, parent, scenario.start)
				if scenario.status == "triage" {
					requireTaken(t, "the person moves the waiting child back to triage", rig.asPerson(t, http.MethodPatch,
						"/api/v2/issues/"+child, map[string]any{"status": "triage"}), http.StatusOK)
				}
				(ruleRig{database: rig.database}).requireIssue(t, child, scenario.status, parent)
				before := childStatusSnapshotOf(t, rig, child, parent)
				requireChildStatusRefusal(t, route.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", scenario.reason)
				requireChildStatusUnchanged(t, rig, before, child, parent)
			})
		}
	}
}

func TestManagingArchitectCanAdmitANeverRunChildAfterBacklogPlacement(t *testing.T) {
	t.Parallel()
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			architect := rig.provenSession(t, childStatusArchitect)
			patch := childStatusRoutes[1]
			stored := ruleRig{database: rig.database}
			for _, placer := range managingStopWriters(t, rig) {
				t.Run(placer.name, func(t *testing.T) {
					child := rig.issue(t, nil, parent, "triage")
					for _, status := range []string{"icebox", "backlog"} {
						requireTaken(t, "the "+placer.name+" places the never-run child in "+status,
							patch.write(t, rig, placer, child, status, false), http.StatusOK)
						stored.requireIssue(t, child, status, parent)
					}
					if notices := stopNotices(t, rig); len(notices) != 0 {
						t.Fatalf("initial placement wrote stop notices: %+v", notices)
					}
					logStoredChildHistory(t, rig, child)
					requireTaken(t, "the architect makes the first admission",
						patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
					stored.requireIssue(t, child, "todo", parent)
				})
			}
		})
	}
}

func TestAnInheritedStopKeepsAnotherTeamsExactTaskLaunch(t *testing.T) {
	t.Parallel()
	source, taker, team, take := manualOutsideTask(t)
	parent := decodeBody[model.Issue](t, wantStatus(t, "create the ancestor in the source project",
		dispatchRequest(t, source.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": legionProjectOf(source.issue.Key), "title": "Parent of the task source", "labels": []string{"legion"}, "force": true}, "alice"),
		http.StatusCreated))
	setIssueStatus(t, source.handler, parent.Key, "in_progress")
	wantStatus(t, "place the backlogged source under the ancestor",
		source.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{"parent": parent.Key}), http.StatusOK)
	attempt := take()
	worker := taker.worker(t, "session-working-outside-before-inherited-stop")
	binding := uuid.NewString()
	launch := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "confirm the exact outside launch",
		source.call(t, http.MethodPut, launch, taker.daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, attempt),
		}), http.StatusOK)
	wantStatus(t, "the outside worker reads the launch before the stop",
		source.call(t, http.MethodGet, launch+"?task=work", worker, nil), http.StatusOK)

	wantStatus(t, "a person stops the ancestor",
		dispatchRequest(t, source.handler, http.MethodPatch, "/api/v2/issues/"+parent.Key,
			map[string]any{"status": "backlog", "include_children": true}, "alice"), http.StatusOK)
	notice := newestEventPayload[stopNotice](t, source.database, contracts.DispatchIssueStopped, source.issue.Key)
	if notice.By != parent.Key || notice.Cause != contracts.DispatchStopCauseBacklog {
		t.Fatalf("the source did not receive its ancestor's backlog stop: %+v", notice)
	}
	workflow := readDependencyWorkflow(t, source)
	slot := taskSlotIn(t, *workflow.TaskWorkflow, "work")
	held := taskAttemptIn(t, *workflow.TaskWorkflow, attempt)
	if slot.Attempt != attempt || slot.TeamRun != team || slot.ClosedAt != nil || slot.ReleaseRequired ||
		!held.Current || held.TeamIssue != taker.issue.Key || held.LatestLaunch() == nil || held.LatestLaunch().Session != worker.Token {
		t.Fatalf("the ancestor stop changed the other team's task or launch: slot=%+v attempt=%+v", slot, held)
	}
	wantStatus(t, "the outside worker still reads the exact launch after the inherited stop",
		source.call(t, http.MethodGet, launch+"?task=work", worker, nil), http.StatusOK)
	wantStatus(t, "a person stops the executing team's own issue",
		taker.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{"status": "backlog"}), http.StatusOK)
	requireRefused(t, source.call(t, http.MethodGet, launch+"?task=work", worker, nil),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
}

func TestAnArchitectsLaterParkCannotClearARecordedStop(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			stored := ruleRig{database: rig.database}
			architect := rig.provenSession(t, childStatusArchitect)
			for _, stopper := range managingStopWriters(t, rig) {
				for _, cause := range []string{"ancestor", "child label", "own status", "repeat backlog"} {
					t.Run(stopper.name+"/"+cause, func(t *testing.T) {
						parent := rig.issue(t, []string{"legion"}, "", "in_progress")
						rig.publishRoles(t, parent, architectOf(childStatusArchitect))
						initial := "in_progress"
						if cause == "repeat backlog" {
							initial = "backlog"
						}
						child := rig.issue(t, []string{"legion"}, parent, initial)
						reason := stopper.name + " stopped"
						switch cause {
						case "ancestor":
							requireTaken(t, "stop the parent without rewriting the child's status",
								patch.write(t, rig, stopper, parent, "backlog", false), http.StatusOK)
							if notice := newestEventPayload[stopNotice](t, rig.database, contracts.DispatchIssueStopped, child); notice.By != parent {
								t.Fatalf("the stop of %s did not reach %s: %+v", parent, child, notice)
							}
							reason = "ancestor"
						case "child label":
							requireTaken(t, "remove the active child's Legion label",
								stopper.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"labels": []string{}}), http.StatusOK)
							reason = "legion label was removed"
						default:
							requireTaken(t, "stop the child in backlog", patch.write(t, rig, stopper, child, "backlog", false), http.StatusOK)
							requireTaken(t, "the stopping writer makes a status change other than Todo",
								patch.write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						}
						logStoredChildHistory(t, rig, child)
						stored.requireIssue(t, child, "in_progress", parent)
						requireTaken(t, "the architect parks the child after the stop",
							patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
						before := childStatusSnapshotOf(t, rig, child, parent)
						requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false),
							"STATUS_WRITE_NOT_PERMITTED", reason)
						requireChildStatusUnchanged(t, rig, before, child, parent)

						requireTaken(t, "the stopping writer sets the child to todo", patch.write(t, rig, stopper, child, "todo", false), http.StatusOK)
						requireTaken(t, "the authorized writer makes the child active again", patch.write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						requireTaken(t, "the architect parks the new work", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
						requireTaken(t, "the architect resumes its new park", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
						stored.requireIssue(t, child, "todo", parent)
					})
				}
			}
		})
	}
}

func TestAManagingArchitectCannotStartAPersonOrControllerStoppedChildFromTriage(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			architect := rig.provenSession(t, childStatusArchitect)
			for _, stopper := range managingStopWriters(t, rig) {
				for _, status := range model.IssueStatusesInFlight {
					t.Run(stopper.name+"/"+status, func(t *testing.T) {
						child := rig.issue(t, nil, parent, "todo")
						requireTaken(t, "the "+stopper.name+" stops the waiting child in triage",
							patch.write(t, rig, stopper, child, "triage", false), http.StatusOK)
						(ruleRig{database: rig.database}).requireIssue(t, child, "triage", parent)
						before := childStatusSnapshotOf(t, rig, child, parent)
						requireChildStatusRefusal(t, patch.write(t, rig, architect, child, status, false), "STATUS_WRITE_NOT_PERMITTED", "")
						requireChildStatusUnchanged(t, rig, before, child, parent)
					})
				}
			}
		})
	}
}

func TestChildHistoryRecordsAReasonedCancellation(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.foldChild(t)
	logStoredChildHistory(t, f.rig, f.child)
	stopped, err := legion.UnclearedChildStop(t.Context(), f.rig.database.Pool, f.child, childStatusArchitect,
		append([]string{model.IssueStatusTriage}, model.IssueStatusesParked...))
	if err != nil || stopped != "The child was closed as cancelled." {
		t.Fatalf("the cancelled child has stop %q: %v", stopped, err)
	}
	started, paused, err := legion.ChildStartHistory(t.Context(), f.rig.database.Pool, brokerTestProject, f.child, model.IssueStatusesInFlight)
	if err != nil || !started || !paused {
		t.Fatalf("the cancelled child has started=%v paused=%v, want both true: %v", started, paused, err)
	}
}

func TestAControllersTodoFromAnActiveStatusClearsTheChildStop(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, unlistedProject.serving)
	patch := childStatusRoutes[1]
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := rig.issue(t, nil, parent, "in_progress")
	architect := rig.provenSession(t, childStatusArchitect)
	controller := rig.provenSession(t, childStatusController)
	requireTaken(t, "a person stops the parent without changing the child's status", rig.asPerson(t, http.MethodPatch,
		"/api/v2/issues/"+parent, map[string]any{"status": "backlog"}), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, child, "in_progress", parent)
	requireTaken(t, "the controller resumes the still-in-progress child",
		patch.write(t, rig, controller, child, "todo", false), http.StatusOK)
	var role string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(payload->>'status_role', '') from events
		where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'
		order by seq desc limit 1`, child).Scan(&role); err != nil || role != "controller" {
		t.Fatalf("the controller's Todo recorded status_role=%q, want controller: %v", role, err)
	}
	requireTaken(t, "the controller marks the resumed child active",
		patch.write(t, rig, controller, child, "in_progress", false), http.StatusOK)
	requireTaken(t, "the architect parks the newly authorized work",
		patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
	requireTaken(t, "the architect can resume its new park",
		patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
}

func TestAPersonsBearerTodoClearsTheChildStop(t *testing.T) {
	t.Parallel()
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			patch := childStatusRoutes[1]
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			child := rig.issue(t, nil, parent, "in_progress")
			stored := ruleRig{database: rig.database}
			person := rig.credential(t, "a personal token holding person")
			architect := rig.provenSession(t, childStatusArchitect)
			requireTaken(t, "the person using a bearer token stops the child in triage",
				patch.write(t, rig, person, child, "triage", false), http.StatusOK)
			stored.requireIssue(t, child, "triage", parent)
			before := childStatusSnapshotOf(t, rig, child, parent)
			requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "in_progress", false),
				"STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, before, child, parent)
			requireTaken(t, "the same person sets the child to Todo",
				patch.write(t, rig, person, child, "todo", false), http.StatusOK)
			requireTaken(t, "the person marks the resumed child active",
				patch.write(t, rig, person, child, "in_progress", false), http.StatusOK)
			requireTaken(t, "the architect parks the newly authorized work",
				patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
			requireTaken(t, "the architect can resume its new park",
				patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
			stored.requireIssue(t, child, "todo", parent)
		})
	}
}

func TestAnUnlistedCancelledChildNeedsAnAuthorizedTodo(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.foldChild(t)
	patch := childStatusRoutes[1]
	rig := f.rig
	architect := rig.provenSession(t, childStatusArchitect)
	controller := rig.provenSession(t, childStatusController)
	before := childStatusSnapshotOf(t, rig, f.child, f.parent)
	requireChildStatusRefusal(t, patch.write(t, rig, architect, f.child, "todo", false),
		"STATUS_WRITE_NOT_PERMITTED", "closed as cancelled")
	requireChildStatusUnchanged(t, rig, before, f.child, f.parent)
	requireTaken(t, "the controller reopens the cancelled child to Todo",
		patch.write(t, rig, controller, f.child, "todo", false), http.StatusOK)
	requireTaken(t, "the controller marks the resumed child active",
		patch.write(t, rig, controller, f.child, "in_progress", false), http.StatusOK)
	requireTaken(t, "the architect parks the newly authorized work",
		patch.write(t, rig, architect, f.child, "backlog", false), http.StatusOK)
	requireTaken(t, "the architect can resume its new park",
		patch.write(t, rig, architect, f.child, "todo", false), http.StatusOK)
	(ruleRig{database: rig.database}).requireIssue(t, f.child, "todo", f.parent)
}

func TestManagingArchitectCascadeParkKeepsItsProvenance(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			stored := ruleRig{database: rig.database}
			architect := rig.provenSession(t, childStatusArchitect)
			const successor = "ses-successor-of-cascade-architect"
			for _, scenario := range []struct {
				name, childStatus, refusal string
				includeChildren            bool
			}{
				{"same architect resumes its cascade", "in_progress", "", true},
				{"another managing session cannot resume the notice", "backlog", "another session parked this child", true},
				{"a later person stop supersedes the cascade", "in_progress", "ancestor stopped this child", true},
				{"same architect parks a descendant that stayed active", "in_progress", "", false},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					root := rig.issue(t, []string{"legion"}, "", "in_progress")
					parent := rig.issue(t, nil, root, "in_progress")
					child := rig.issue(t, nil, parent, scenario.childStatus)
					rig.publishRoles(t, root, architectOf(childStatusArchitect))
					requireTaken(t, "the managing architect parks the parent",
						architect.send(t, http.MethodPatch, "/api/v2/issues/"+parent,
							map[string]any{"status": "backlog", "include_children": scenario.includeChildren}), http.StatusOK)
					stored.requireIssue(t, parent, "backlog", root)
					notice := newestEventPayload[stopNotice](t, rig.database, contracts.DispatchIssueStopped, child)
					if notice.By != parent || notice.Cause != contracts.DispatchStopCauseBacklog {
						t.Fatalf("the child's stop notice is %+v, want the parent's backlog stop", notice)
					}
					if !scenario.includeChildren {
						stored.requireIssue(t, child, "in_progress", parent)
						requireTaken(t, "the architect parks the child itself",
							patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
					}
					stored.requireIssue(t, child, "backlog", parent)

					writer := architect
					switch scenario.refusal {
					case "another session parked this child":
						rig.publishRoles(t, root, architectOf(successor))
						writer = rig.provenSession(t, successor)
					case "ancestor stopped this child":
						for _, status := range []string{"todo", "backlog"} {
							requireTaken(t, "the person moves the parent to "+status, rig.asPerson(t, http.MethodPatch,
								"/api/v2/issues/"+parent, map[string]any{"status": status}), http.StatusOK)
							stored.requireIssue(t, child, "backlog", parent)
						}
						stop := newestEventPayload[stopNotice](t, rig.database, contracts.DispatchIssueStopped, child)
						if stop.By != parent || stop.BySeq <= notice.BySeq {
							t.Fatalf("the later person stop %+v did not supersede the architect's %+v", stop, notice)
						}
					}
					before := childStatusSnapshotOf(t, rig, child, parent, root)
					resume := patch.write(t, rig, writer, child, "todo", false)
					if scenario.refusal != "" {
						requireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", scenario.refusal)
						requireChildStatusUnchanged(t, rig, before, child, parent, root)
						return
					}
					requireTaken(t, "the same architect resumes the child", resume, http.StatusOK)
					stored.requireIssue(t, child, "todo", parent)
					stored.requireIssue(t, parent, "backlog", root)
				})
			}
		})
	}
}

func TestRemovingTheChildsLegionLabelAndSettingTodoStillStopsIt(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			stored := ruleRig{database: rig.database}
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			architect := rig.provenSession(t, childStatusArchitect)
			for _, stopper := range managingStopWriters(t, rig) {
				for _, remedy := range []bool{false, true} {
					name := stopper.name + "/same_write_stops"
					if remedy {
						name = stopper.name + "/later_todo_clears_stop"
					}
					t.Run(name, func(t *testing.T) {
						child := rig.issue(t, []string{"legion", "keep"}, parent, "in_progress")
						requireTaken(t, "the writer removes only the Legion label and sets Todo",
							stopper.send(t, http.MethodPatch, "/api/v2/issues/"+child,
								map[string]any{"labels": []string{"keep"}, "status": "todo"}), http.StatusOK)
						stored.requireIssue(t, child, "todo", parent)
						event := newestEventPayload[model.IssueEventPayload](t, rig.database, "issue.updated", child)
						if event.Status != "todo" || event.LegionLabelChange != "removed" ||
							!slices.Equal(event.Labels, []string{"keep"}) || !slices.Contains(event.Changed, "status") {
							t.Fatalf("the same issue event must record both the Todo and label removal: status=%q label_change=%q labels=%v changed=%v",
								event.Status, event.LegionLabelChange, event.Labels, event.Changed)
						}
						logStoredChildHistory(t, rig, child)
						requireTaken(t, "the writer marks the child active", patch.write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						requireTaken(t, "the architect parks the active child", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
						stored.requireIssue(t, child, "backlog", parent)
						if !remedy {
							before := childStatusSnapshotOf(t, rig, child, parent)
							requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false),
								"STATUS_WRITE_NOT_PERMITTED", "legion label was removed")
							requireChildStatusUnchanged(t, rig, before, child, parent)
							return
						}
						requireTaken(t, "the same writer clears the stop with a later Todo", patch.write(t, rig, stopper, child, "todo", false), http.StatusOK)
						requireTaken(t, "the writer marks the resumed child active", patch.write(t, rig, stopper, child, "in_progress", false), http.StatusOK)
						requireTaken(t, "the architect parks the resumed child", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
						requireTaken(t, "the architect resumes its new park", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
						stored.requireIssue(t, child, "todo", parent)
					})
				}
			}
		})
	}
}

func TestAnArchitectCannotMaskAnEarlierParkByAnotherWriter(t *testing.T) {
	t.Parallel()
	patch := childStatusRoutes[1]
	for _, project := range managementProjects {
		t.Run(project.name, func(t *testing.T) {
			rig := provenSessionsRigOn(t, project.serving)
			stored := ruleRig{database: rig.database}
			original := rig.provenSession(t, childStatusArchitect)
			const nextSession = "ses-architect-after-an-earlier-park"
			for _, scenario := range []struct{ name, reason string }{
				{"inherited park", "another session parked this child. the stop came from an ancestor"},
				{"direct park", "another session parked"},
				{"unknown actor", "cannot verify who parked"},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					root := rig.issue(t, []string{"legion"}, "", "in_progress")
					parent := rig.issue(t, nil, root, "in_progress")
					child := rig.issue(t, nil, parent, "in_progress")
					rig.publishRoles(t, root, architectOf(childStatusArchitect))
					person := rig.credential(t, legionBrowserSignIn)
					if scenario.name == "inherited park" {
						requireTaken(t, "the original architect parks the parent without moving the child",
							patch.write(t, rig, original, parent, "backlog", false), http.StatusOK)
						if notice := newestEventPayload[stopNotice](t, rig.database, contracts.DispatchIssueStopped, child); notice.By != parent {
							t.Fatalf("the child received %+v, want a notice from %s", notice, parent)
						}
					} else {
						requireTaken(t, "the original architect parks the child directly",
							patch.write(t, rig, original, child, "backlog", false), http.StatusOK)
						if scenario.name == "unknown actor" {
							seedExec(t, rig.database, "keep the older park without actor proof", `update events
								set actor = actor - 'proven' where issue_key = $1 and type = 'issue.updated'
								and payload->>'status' = 'backlog' and payload->'changed' ? 'status'`, child)
						}
						requireTaken(t, "the person moves the child to In Progress without a Todo",
							patch.write(t, rig, person, child, "in_progress", false), http.StatusOK)
					}
					stored.requireIssue(t, child, "in_progress", parent)
					rig.publishRoles(t, root, architectOf(nextSession))
					successor := rig.provenSession(t, nextSession)
					requireTaken(t, "the current architect parks the active child",
						patch.write(t, rig, successor, child, "backlog", false), http.StatusOK)
					before := childStatusSnapshotOf(t, rig, child, parent, root)
					resume := patch.write(t, rig, successor, child, "todo", false)
					requireChildStatusRefusal(t, resume, "STATUS_WRITE_NOT_PERMITTED", scenario.reason)
					requireChildStatusUnchanged(t, rig, before, child, parent, root)

					requireTaken(t, "the person sets the child to Todo later",
						patch.write(t, rig, person, child, "todo", false), http.StatusOK)
					requireTaken(t, "the person marks the resumed child active",
						patch.write(t, rig, person, child, "in_progress", false), http.StatusOK)
					requireTaken(t, "the current architect parks the resumed child",
						patch.write(t, rig, successor, child, "backlog", false), http.StatusOK)
					requireTaken(t, "the current architect resumes its new park",
						patch.write(t, rig, successor, child, "todo", false), http.StatusOK)
					stored.requireIssue(t, child, "todo", parent)
				})
			}
		})
	}
}

func TestAPersonsBearerTodoClearsTheChildStopWithProofOff(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, listedProject.serving)
	patch := childStatusRoutes[1]
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, parent, "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	person := rig.credential(t, "a personal token holding person")
	architect := rig.provenSession(t, childStatusArchitect)
	stored := ruleRig{database: rig.database}
	for _, status := range []string{"backlog", "todo", "in_progress"} {
		requireTaken(t, "the person uses a personal token to move the child to "+status,
			patch.write(t, rig, person, child, status, false), http.StatusOK)
		stored.requireIssue(t, child, status, parent)
	}
	logStoredChildHistory(t, rig, child)
	requireTaken(t, "the architect parks the resumed child",
		patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
	requireTaken(t, "the architect resumes its own park",
		patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
	stored.requireIssue(t, child, "todo", parent)
}

func logStoredChildHistory(t *testing.T, rig *legionStatusRig, child string) {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select jsonb_build_object(
		'seq', seq, 'type', type, 'status', payload->'status', 'changed', payload->'changed',
		'status_role', payload->'status_role', 'status_rights', payload->'status_rights',
		'actor_kind', actor->'kind', 'cause', payload->'cause', 'label_change', payload->'legion_label_change',
		'disposition', payload->'close'->'disposition')::text
		from events where issue_key = $1 and type in ('issue.created', 'issue.updated', 'issue.closed', $2)
		order by seq`, child, contracts.DispatchIssueStopped)
	if err != nil {
		t.Fatalf("read stored history for %s: %v", child, err)
	}
	defer rows.Close()
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("read an event for %s: %v", child, err)
		}
		t.Logf("stored child event %s", event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read stored history for %s: %v", child, err)
	}
}
