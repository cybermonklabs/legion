package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestFrozenApprovedVersionChangedDefaultPlanRecovery(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two archive entries.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.issue.Key + "/spec#b-limit@v2",
	}})
	team := uuid.NewString()
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the task under the approved authored plan",
		takeTaskApprovalFixture(t, rig, "work", keys["work"], team), http.StatusOK))
	worker := rig.worker(t, "session-exact-spec-default-recovery")
	binding := rig.confirm(t, grant.Attempt, team, worker)
	initialRevision := rig.launchRevision(t, grant.Attempt)
	writeTaskApprovalSpec(t, rig, rig.issue, 3, "Return three archive entries.")
	ask := requestApproval(t, rig.handler, rig.issue.Document)
	if ask.ID == "" || ask.Approval.RequestedVersion != 3 {
		t.Fatalf("request must name Spec v3: %+v", ask)
	}
	defaultPlan := uuid.NewString()
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select a new default plan retaining the exact task",
		rig.call(t, http.MethodPut, "/plans/"+defaultPlan, rig.daemon, map[string]any{
			"source": "default", "generation": 2,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "block_id": keys["work"]}},
		}), http.StatusOK))
	if selected.ID != defaultPlan || selected.ArtifactID != nil || selected.Version != nil ||
		len(selected.Tasks) != 1 || selected.Tasks[0].BlockID != keys["work"] || selected.Tasks[0].Text != "" {
		t.Fatalf("the default selection must keep the exact task without the approved authored brief: %+v", selected)
	}
	if reviews := listReviews(t, rig.handler, rig.issue.Document); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
		t.Fatalf("only the original Spec v2 may be approved: %+v", reviews)
	}
	if snapshot := rig.snapshot(t); len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != grant.Attempt ||
		len(snapshot.Attempts[0].Launches) != 1 || snapshot.Attempts[0].Launches[0].Session != worker.Token {
		t.Fatalf("default selection must retain the original committed worker binding: %+v", snapshot.Attempts)
	}
	revision := rig.launchRevision(t, grant.Attempt)
	if revision <= initialRevision {
		t.Fatalf("default selection did not advance the held attempt: %d to %d", initialRevision, revision)
	}
	recovered := rig.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", rig.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
	})
	if recovered.Code != http.StatusConflict {
		t.Errorf("default-plan-recovery: HTTP %d authorizes delivery after selecting the unapproved default basis: %s", recovered.Code, recovered.Body.String())
	} else if code, reason := refusalOf(t, recovered); !strings.Contains(reason, "still needs its spec approval") {
		t.Errorf("default-plan-recovery: conflict was %s %s, want the requested Spec v3 hold", code, reason)
	}
	wantStatus(t, "the original worker still reports under its committed v2 authority",
		rig.submit(t, grant.Attempt, binding, worker, report.Facts{
			Summary: "The original two-entry work is complete", Commit: taskWorkflowHead, Body: "{}",
		}), http.StatusOK)
}
