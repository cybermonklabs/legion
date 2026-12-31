package daemon

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCarrierOwnerAloneReceivesImplementation(t *testing.T) {
	natsURL := testnats.URL(t)
	listener := startIdleRigListener(t, natsURL, "owner-alone", "-private-projects")
	rig := newPersonHandoverRigOn(t, scratchDispatchOptions{
		natsURL: natsURL, env: []string{"ENVOY_URL=" + listener.url},
	}, 1)
	rig.cfg.EnvoyURL = listener.url
	idleRigEventually(t, "the listener to hold the list of private projects that Dispatch's writer put (envoy_private_projects_unknown 0)", func() bool {
		return listener.privateProjectsUnknown() == "0"
	})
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
	worker.send(shimwire.Response{ID: first.ID, Command: shimwire.TypePrompt, Success: true})
	worker.send(shimwire.AgentStart{DeliveryID: first.DeliveryID})
	worker.send(shimwire.AgentEnd{})
	worker.send(shimwire.PromptResult{ID: first.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	stored := rig.d.stored(architect.launch.Claim)
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the architect's first turn to settle before it takes implementation", func() bool {
		c := rig.d.claim(architect.launch.Claim)
		return claimHeldIn(c, supervise.StateIdle, stored) &&
			(c.Pending == nil || c.Pending.ID == first.DeliveryID && c.Pending.ConfirmedAt != nil && first.TaskLaunch != nil)
	})
	boundPrompts := make(chan shimwire.Prompt, 1)
	finishTurn := func(frame shimwire.Prompt) {
		worker.send(shimwire.AgentEnd{})
		worker.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted})
	}
	worker.serve(func() {
		for {
			line, err := worker.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			message, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("decode the architect's frame: %v", err)
				return
			}
			switch frame := message.(type) {
			case shimwire.NegotiateProtocol:
				worker.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				worker.answerState(frame.ID, worker.inTurn.Load())
			case shimwire.Prompt:
				worker.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
				worker.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
				if frame.TaskLaunch == nil {
					finishTurn(frame)
					continue
				}
				select {
				case boundPrompts <- frame:
				case <-t.Context().Done():
					return
				}
			}
		}
	})
	id := rig.uploadDocument(issue.Key, "plan.md", ":::plan_task{#owner-proposal role=\"implementer\" merges=\"false\"}\nImplement this.\n:::\n")
	if proposal := rig.givePlan(issue.Key, id, grant); proposal.status != http.StatusConflict {
		t.Fatalf("owner-alone did not refuse the authored replacement: %d", proposal.status)
	}
	rig.registerGate(issue.Key, issue.PrimaryArtifactID, grant)
	rig.approve(issue.PrimaryArtifactID)
	var selected dispatch.WorkflowSnapshot
	var delivered api.ClaimTaskResponse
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
				session, secret := registerLaunch(t, rig.d, call.Spec)
				status, _ := rig.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
					ClaimToken: call.Spec.Claim, SessionID: session, Secret: secret, Generation: call.Spec.Generation,
				}, false)
				t.Fatalf("owner-alone launched a different implementer: architect claim=%s session=%s; implementer claim=%s session=%s ready status=%d", architect.launch.Claim, architect.session, call.Spec.Claim, session, status)
			}
		}
		var frame shimwire.Prompt
		select {
		case frame = <-boundPrompts:
		default:
			return false
		}
		dispatchCall(t, rig.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &selected)
		if frame.TaskLaunch.Issue != issue.Key {
			t.Fatalf("the original architect received a launch for a different issue: %+v", frame.TaskLaunch)
		}
		var implementation *dispatch.WorkflowTaskSlot
		for i := range selected.Tasks {
			slot := &selected.Tasks[i]
			if slot.Key == frame.TaskLaunch.Task && slot.Role == string(claim.RoleImplementer) {
				implementation = slot
				break
			}
		}
		if implementation == nil {
			finishTurn(frame)
			return false
		}
		attempt, found := taskAttemptOf(selected, implementation.Attempt)
		launchedToOwner := slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return !launch.Retired && launch.Number == frame.TaskLaunch.Launch && launch.Session == architect.session
		})
		if frame.TaskLaunch.Attempt != implementation.Attempt || !found || attempt.Definition.Role != string(claim.RoleImplementer) || !launchedToOwner {
			t.Fatalf("the original architect received a different implementation launch: frame %+v, selected attempt %+v", frame.TaskLaunch, attempt)
		}
		status, body := rig.d.request(http.MethodPost, "/legion/v1/claims/task", api.ClaimTaskRequest{
			BootToken: architect.launch.BootToken, Generation: architect.launch.Generation,
			DeliveryID: frame.DeliveryID, TaskLaunch: frame.TaskLaunch,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("read architect's task: %d", status)
		}
		if err := json.Unmarshal(body, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.DeliveryID != frame.DeliveryID {
			t.Fatalf("launcher authorization named %q, want delivery %q", delivered.DeliveryID, frame.DeliveryID)
		}
		return true
	})
	if delivered.DeliveryID == "" {
		t.Fatal("the architect was given task text with no delivery identity")
	}
	t.Logf("owner-alone delivered implementation to original architect session=%s delivery=%s", architect.session, delivered.DeliveryID)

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
