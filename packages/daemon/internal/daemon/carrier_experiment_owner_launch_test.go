package daemon

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCarrierOwnerAloneReceivesImplementation(t *testing.T) {
	rig := newPersonHandoverRig(t, 1)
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
	grant := rig.admit(issue.Key)
	architect := rig.architects[issue.Key]
	rig.ready(issue.Key)
	worker := dialShim(t, "unix://"+filepath.Join(rig.cfg.StateDir, streamSocket), architect.launch.BootToken)
	first := worker.prompt()
	if pending := rig.d.claim(architect.launch.Claim).Pending; pending == nil || pending.ID != first.DeliveryID {
		t.Fatalf("the architect's first prompt %s did not match the queued delivery %+v", first.DeliveryID, pending)
	}
	workTurn(worker, first)
	testwait.Eventually(t, "the architect's first turn to settle before it takes implementation", func() bool {
		c := rig.d.claim(architect.launch.Claim)
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})
	if err := worker.conn.Close(); err != nil {
		t.Fatalf("close the first-turn shim: %v", err)
	}
	id := rig.uploadDocument(issue.Key, "plan.md", ":::plan_task{#owner-proposal role=\"implementer\" merges=\"false\"}\nImplement this.\n:::\n")
	if proposal := rig.givePlan(issue.Key, id, grant); proposal.status != http.StatusConflict {
		t.Fatalf("owner-alone did not refuse the authored replacement: %d", proposal.status)
	}
	rig.registerGate(issue.Key, issue.PrimaryArtifactID, grant)
	rig.approve(issue.PrimaryArtifactID)
	var selected dispatch.WorkflowSnapshot
	var delivered api.ClaimTaskResponse
	testwait.Eventually(t, "owner-alone selected and actual work delivered to the architect", func() bool {
		dispatchCall(t, rig.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		if selected.Plan == nil || selected.Plan.Group != "owner-alone" || len(selected.Plan.Tasks) != 2 {
			return false
		}
		for _, method := range []string{"Spawn", "Resume"} {
			for _, call := range rig.rt.CallsOf(method) {
				if call.Spec.Issue != issue.Key || call.Spec.Claim == architect.launch.Claim || call.Spec.Role != claim.RoleImplementer {
					continue
				}
				session, secret := registerLaunch(t, rig.d, call.Spec)
				status, _ := rig.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
					ClaimToken: call.Spec.Claim, SessionID: session, Secret: secret, Generation: call.Spec.Generation,
				}, false)
				t.Fatalf("owner-alone launched a different implementer: architect claim=%s session=%s; implementer claim=%s session=%s ready status=%d", architect.launch.Claim, architect.session, call.Spec.Claim, session, status)
			}
		}
		status, body := rig.d.request(http.MethodPost, "/legion/v1/claims/task", api.ClaimTaskRequest{
			ClaimToken: architect.launch.Claim, SessionID: architect.session, Secret: architect.secret,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("read architect's task: %d", status)
		}
		if err := json.Unmarshal(body, &delivered); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(delivered.Task, "Work on task ") && strings.Contains(delivered.Task, " as implementer.")
	})
	if delivered.DeliveryID == "" {
		t.Fatal("the architect was given task text with no delivery identity")
	}
	t.Logf("owner-alone delivered implementation to original architect session=%s delivery=%s", architect.session, delivered.DeliveryID)
}
