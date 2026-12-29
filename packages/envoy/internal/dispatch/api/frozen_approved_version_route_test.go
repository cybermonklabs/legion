package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const frozenApprovalFaultEnv = "FROZEN_APPROVED_VERSION_FAULT"

// This is the authored-citation probe. The frozen launch authority currently
// gates on the issue's approval/request, so its first take is expected to expose
// the missing comparison when the only reference to v3 is on the authored task.
func TestFrozenApprovedVersionAuthoredSpecV3(t *testing.T) {
	frozenSpecV3(t, false)
}

// This independently checks the open-request behavior the frozen route does
// implement. It supplies a comparator for the stricter authored-citation probe.
func TestFrozenApprovedVersionRequestedSpecV3(t *testing.T) {
	frozenSpecV3(t, true)
}

func frozenSpecV3(t *testing.T, requestV3 bool) {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
	version := func(number int, words string) {
		t.Helper()
		body := ":::requirement{#limit}\n" + words + "\n:::\n"
		written := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "spec.md", body)
		if written.Artifact.ID != rig.issue.Document || written.Version.Number != number {
			t.Fatalf("write Spec v%d = %s v%d, want %s v%d", number, written.Artifact.ID, written.Version.Number, rig.issue.Document, number)
		}
		awaitSettled(t, rig.database, rig.issue.Document)
	}
	version(2, "The reader accepts two records in a request.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	version(3, "The reader accepts three records in a request.")
	citation := "dispatch://" + rig.issue.Key + "/spec#b-limit@v3"
	plan := seedPlanWithStagedAttributes(t, rig.handler, rig.issue.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=%q}\nImplement the requirement at %s.\n:::\n", citation, citation))
	awaitSettled(t, rig.database, plan.ID)
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the authored plan that cites Spec v3",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK))
	if len(selected.Tasks) != 1 || selected.Tasks[0].ID != "work" || selected.Tasks[0].BlockID == "" {
		t.Fatalf("the selected authored task has no block identity: %+v", selected.Tasks)
	}
	taskKey := selected.Tasks[0].BlockID
	if requestV3 {
		ask := requestApproval(t, rig.handler, rig.issue.Document)
		if ask.ID == "" || ask.Approval.RequestedVersion != 3 {
			t.Fatalf("request for Spec v3 = %+v", ask)
		}
	}
	reviews := listReviews(t, rig.handler, rig.issue.Document)
	if len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Actor.ID != "alice" {
		t.Fatalf("the control needs one personal approval at v2 and no approval at v3: %+v", reviews)
	}
	team := uuid.NewString()
	frozenRefuseEarlyTake(t, rig, team, taskKey, "early-U", "Spec v3 has no personal approval")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
	frozenConfirmImplementer(t, rig, team, taskKey)
}

func TestFrozenApprovedVersionChildWaitsForParentOwner(t *testing.T) {
	fault := os.Getenv(frozenApprovalFaultEnv)
	if fault != "" && fault != "allow-child-before-parent-review" {
		t.Fatalf("unknown child fault %q", fault)
	}
	tour := newRouteTour(t)
	project := tour.project(t)
	handler := tour.handler
	publishGatedSteps(t, handler, project, []string{"spec"})
	create := func(title, spec, parent string) tourIssue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "spec": spec, "assignee": "alice", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		issue := decodeBody[tourIssue](t, wantStatus(t, "create "+title,
			dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"), http.StatusCreated))
		awaitSettled(t, tour.database, issue.Document)
		setIssueStatus(t, handler, issue.Key, "in_progress")
		return issue
	}
	parent := create("P: Archive service", ":::requirement{#read-entry}\nRead every archive entry.\n:::\n", "")
	approveVersion(t, handler, parent.Document, "alice", 1)
	parentRef := "dispatch://" + parent.Key + "/spec#b-read-entry"
	child := create("C: Archive reader", fmt.Sprintf(":::requirement{#read-title}\nReturn the title. [Parent requirement](%s)\n:::\n", parentRef), parent.Key)
	const ownerSession = "session-parent-approval-owner"
	daemon := outageByItsDaemon(t, tour, project, nil).As
	p := taskWorkflowRig{routeTour: tour, issue: parent, daemon: daemon}
	c := taskWorkflowRig{routeTour: tour, issue: child, daemon: daemon}
	owner := p.worker(t, ownerSession)
	wantStatus(t, "publish P's proven current architect", p.call(t, http.MethodPut, "/role-holder-session-set", daemon,
		map[string]any{"holders": parentApprovalArchitectHolder(parent.Key, ownerSession)}), http.StatusOK)
	c.setPlan(t, map[string]any{"id": "work", "role": "implementer"})

	changed := uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "spec.md",
		fmt.Sprintf(":::requirement{#read-title}\nReturn the title and its identifier. [Parent requirement](%s)\n:::\n", parentRef))
	if changed.Artifact.ID != child.Document || changed.Version.Number != 2 {
		t.Fatalf("the child requirements edit did not produce v2: %+v", changed)
	}
	awaitSettled(t, tour.database, child.Document)
	if reviews := listReviews(t, handler, child.Document); len(reviews) != 0 {
		t.Fatalf("a review exists before P's owner acts: %+v", reviews)
	}
	// Project defaults cover roots. Publish and read back C's own Spec gate.
	publishHold := func(holds bool) {
		t.Helper()
		wantStatus(t, "publish C's exact Spec hold", c.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
			"design_gates": []map[string]any{{"step": "spec", "artifact_id": child.Document, "holds": holds}},
		}), http.StatusOK)
		gates := recordedDesignGates(t, handler, child.Key)
		if len(gates) != 1 || gates[0].Step != "spec" || gates[0].ArtifactID != child.Document ||
			gates[0].Holds == nil || *gates[0].Holds != holds {
			t.Fatalf("C's stored design gates are %+v, want its Spec %s with holds=%t", gates, child.Document, holds)
		}
	}
	publishHold(true)
	if fault != "" {
		// The stored hold must change before the same take can admit C early.
		publishHold(false)
	}
	team := uuid.NewString()
	frozenRefuseEarlyTake(t, c, team, "work", "early-C", "P's owner has not approved changed child Spec v2")

	wantStatus(t, "P's proven owner approves changed child Spec v2", c.call(t, http.MethodPost, "/parent-approvals", owner, map[string]any{
		"spec_version": 2, "divides": map[string]string{"read-title": parentRef},
	}), http.StatusCreated)
	reviews := listReviews(t, handler, child.Document)
	if len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
		reviews[0].Actor.Kind != "session" || reviews[0].Actor.ID != ownerSession || !reviews[0].Actor.Proven ||
		reviews[0].ParentIssueKey == nil || *reviews[0].ParentIssueKey != parent.Key {
		t.Fatalf("child approval evidence = %+v, want C v2 approved by P owner %s", reviews, ownerSession)
	}
	frozenConfirmImplementer(t, c, team, "work")
}

func frozenTakeImplementer(t *testing.T, rig taskWorkflowRig, team, taskKey string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take",
		rig.daemon, takeTaskBody(team, uuid.NewString(), rig.revision(t, "work")))
}

func frozenRefuseEarlyTake(t *testing.T, rig taskWorkflowRig, team, taskKey, marker, reason string) {
	t.Helper()
	response := frozenTakeImplementer(t, rig, team, taskKey)
	if response.Code == http.StatusOK {
		t.Fatalf("%s: Dispatch granted implementer work before approval (%s): %s", marker, reason, response.Body.String())
	}
	wantStatus(t, "refuse the pending implementation", response, http.StatusConflict)
	if code, reason := refusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
		t.Fatalf("expected approval-specific conflict for %s: %s %s", marker, code, reason)
	}
	if got := rig.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("%s: Dispatch persisted an implementer attempt before approval (%s): %+v", marker, reason, got.Attempts)
	}
}

func frozenConfirmImplementer(t *testing.T, rig taskWorkflowRig, team, taskKey string) {
	t.Helper()
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the approved implementation",
		frozenTakeImplementer(t, rig, team, taskKey), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("implementation take = %+v, want an attempt for team %s", grant, team)
	}
	attempt := grant.Attempt
	worker := rig.worker(t, "session-frozen-version-implementer")
	rig.confirm(t, attempt, team, worker)
	got := rig.snapshot(t)
	if len(got.Attempts) != 1 || got.Attempts[0].ID != attempt || len(got.Attempts[0].Launches) != 1 ||
		got.Attempts[0].Launches[0].Session != worker.Token {
		t.Fatalf("confirmed implementation launch absent from Dispatch: %+v", got.Attempts)
	}
}
