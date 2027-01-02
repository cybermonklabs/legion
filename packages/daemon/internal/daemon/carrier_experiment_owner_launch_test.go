package daemon

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCarrierOwnerAloneReceivesImplementation(t *testing.T) {
	natsURL := testnats.URL(t)
	listener := startIdleRigListener(t, natsURL, "owner-alone")
	rig := newPersonHandoverRigOn(t, scratchDispatchOptions{
		natsURL: natsURL, env: []string{"ENVOY_URL=" + listener.url},
	}, 1)
	rig.cfg.EnvoyURL = listener.url
	for _, setting := range sharedScratchBroker().withDaemonIdentity(nil) {
		name, value, _ := strings.Cut(setting, "=")
		t.Setenv(name, value)
	}
	rig.scratch.acceptProofsAt(rig.baseURL)
	rig.cfg.DispatchTokenBroker = true
	rig.cfg.Projects[rig.cfg.Project] = config.Project{Experiments: []config.Experiment{{
		Name: "planning", Mode: config.ExperimentOn, Unit: config.ExperimentIssue, OnVariant: "c",
		Variants: []config.Variant{{Name: "a", Weight: 2, Plan: config.PlanGroupOwner},
			{Name: "b", Weight: 1, Plan: config.PlanGroupDefault}, {Name: "c", Weight: 1, Plan: config.PlanGroupOwnerAlone}},
	}}}
	rig.boot()
	issue := rig.create(asSession, "Inspect assigned architect work delivery", map[string]any{"labels": []string{"legion"}})
	rig.admit(issue.Key)
	architect := rig.architects[issue.Key]
	rig.ready(issue.Key)
	owner := architect.launch
	rig.d.tells(owner.Claim, supervise.StreamTurnStart{Claim: owner.Claim, Generation: owner.Generation},
		supervise.StreamTurnEnd{Claim: owner.Claim, Generation: owner.Generation})
	stored := rig.d.stored(owner.Claim)
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the architect's first turn to settle before it takes implementation", func() bool {
		return claimHeldIn(rig.d.claim(owner.Claim), supervise.StateIdle, stored)
	})
	id := rig.uploadDocument(issue.Key, "plan.md", ":::plan_task{#owner-proposal role=\"implementer\" merges=\"false\"}\nImplement this.\n:::\n")
	if proposal := rig.givePlan(issue.Key, id); proposal.status != http.StatusConflict {
		t.Fatalf("owner-alone did not refuse the authored replacement: %d", proposal.status)
	}
	rig.registerGate(issue.Key, issue.PrimaryArtifactID)
	rig.approve(issue.PrimaryArtifactID)
	var selected dispatch.WorkflowSnapshot
	var delivered string
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch to select the recorded owner-alone plan", func() bool {
		dispatchCall(t, rig.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		return selected.Plan != nil && selected.Plan.Group == "owner-alone" && len(selected.Plan.Tasks) == 2
	})
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the original architect to receive the exact owner-alone implementation", func() bool {
		for _, method := range []string{"Spawn", "Resume"} {
			for _, call := range rig.rt.CallsOf(method) {
				if call.Spec.Issue != issue.Key || call.Spec.Claim == architect.launch.Claim || call.Spec.Role != claim.RoleImplementer {
					continue
				}
				t.Fatalf("owner-alone launched a different implementer: architect claim=%s session=%s; implementer claim=%s", architect.launch.Claim, architect.session, call.Spec.Claim)
			}
		}
		dispatchCall(t, rig.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		for _, slot := range selected.Tasks {
			if slot.Role != string(claim.RoleImplementer) || slot.Attempt == "" {
				continue
			}
			attempt, found := taskAttemptOf(selected, slot.Attempt)
			if !found || attempt.Definition.Role != string(claim.RoleImplementer) {
				t.Fatalf("Dispatch holds %+v for the implementation %s", attempt, slot.Attempt)
			}
			for _, launch := range attempt.Launches {
				if !launch.Retired && launch.Session == architect.session {
					delivered = attempt.ID
					return true
				}
			}
		}
		return false
	})
	t.Logf("owner-alone delivered implementation to original architect session=%s attempt=%s", architect.session, delivered)

	requireAssignment := func() time.Time {
		t.Helper()
		assignments := rig.d.state().Issues[issue.Key].Assignments
		var drawnAt time.Time
		for _, assignment := range assignments {
			if assignment.Experiment != "planning" {
				continue
			}
			if !drawnAt.IsZero() || assignment.Variant != "c" ||
				assignment.Plan != string(config.PlanGroupOwnerAlone) || assignment.DrawnAt == nil || assignment.DrawnAt.IsZero() {
				t.Fatalf("the issue changed or repeated its owner-alone assignment: %+v", assignments)
			}
			drawnAt = *assignment.DrawnAt
		}
		if drawnAt.IsZero() {
			t.Fatalf("the issue has no recorded planning assignment: %+v", assignments)
		}
		return drawnAt
	}
	drawnAt := requireAssignment()
	// Deliberately change the test daemon's next draw. Restart must read the
	// existing assignment and must not apply the new configuration to this issue.
	project := rig.cfg.Projects[rig.cfg.Project]
	project.Experiments[0].OnVariant = "a"
	rig.cfg.Projects[rig.cfg.Project] = project
	rig.restart()
	if after := requireAssignment(); !after.Equal(drawnAt) {
		t.Fatalf("restart redrew the planning assignment: before %v, after %v", drawnAt, after)
	}
	var reopened dispatch.WorkflowSnapshot
	dispatchCall(t, rig.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &reopened)
	if reopened.Plan == nil || reopened.Plan.ID != selected.Plan.ID || reopened.Plan.Group != selected.Plan.Group ||
		len(reopened.Plan.Tasks) != len(selected.Plan.Tasks) {
		t.Fatalf("restart selected a different plan after the draw changed: %+v", reopened.Plan)
	}
	for _, task := range reopened.Plan.Tasks {
		if task.Agent != "owner" || (task.Role != "acceptance" && task.Role != "implementer") {
			t.Fatalf("the fixed owner-alone plan changed role or actor after restart: %+v", task)
		}
	}
}
