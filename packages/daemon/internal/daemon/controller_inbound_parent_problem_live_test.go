//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// parentProblemKind is the controller notice the daemon wrote when an architect passed a problem up through the
// removed route POST /legion/v1/escalations (record.ArchitectEscalationNotice, wire value).
const parentProblemKind = "architect-escalation"

// TestAnArchitectPassesAProblemToItsParentAndTheControllerStaysQuietLive is Task E's problem-passed-to-the-parent
// arm of c-silence (INFRA-9487 verification v27: "its architect passes a problem up to the parent architect";
// pass: "The parent architect receives the problem passed up" and the controller receives nothing else; negative
// control: the old automatic send of the problem passed up, restored alone, reaches the controller and fails).
// A child architect (a stood-in process the driver registers, so it holds a real architect grant) first calls the
// old route, which Task B removed (404), and then sends its parent architect the problem in Envoy, as Task B's
// pi-legion tells it to. The parent architect must get the problem as model input; the controller must get no
// architect-escalation notice and no copy of the problem.
//
//nolint:paralleltest // startControllerInboundRigWithSetup owns the process environment.
func TestAnArchitectPassesAProblemToItsParentAndTheControllerStaysQuietLive(t *testing.T) {
	var child string
	var childToken claim.Token
	r := startControllerInboundRigWithSetup(t, controllerInboundScript, "PARENTUP", nil, func(r *controllerInboundRig) {
		var issue struct {
			Key string `json:"key"`
		}
		r.person.request(t, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": r.cfg.Project, "title": "Controller inbound child", "parent": r.rootIssue,
		}, http.StatusCreated, &issue)
		if !claim.KeyOfProject(r.cfg.Project, issue.Key) || issue.Key == r.rootIssue {
			t.Fatalf("Dispatch created child %q under %s, want a new issue in %s", issue.Key, r.rootIssue, r.cfg.Project)
		}
		child = issue.Key
		r.person.request(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
		childToken = r.token(child, claim.RoleArchitect)
		others := r.rt.standsIn
		r.rt.standsIn = func(token claim.Token) bool { return token == childToken || others != nil && others(token) }
		r.seed(rigSeed{issue: child, phase: phase.Admitted, role: claim.RoleArchitect, task: "Acknowledge this child architect assignment."})
		t.Logf("parent-problem: child %s of root %s, its architect %s stood in for the driver to register", child, r.rootIssue, childToken)
	})
	controller := r.controller
	session := r.controllerSession()
	parentSession := r.inboundRoleSession(r.architect)
	childSession, grant := r.registerStoodInArchitect(childToken, child)
	t.Logf("parent-problem: child architect %s registered as %s with grant %s; parent architect %s is %s",
		childToken, childSession, grant, r.architect, parentSession)
	r.awaitInboundIdle(controller)
	r.awaitInboundIdle(r.architect)
	controllerView := r.observe(controller)
	parentView := r.observe(r.architect)
	problem := "parent-problem-" + randomSuffix(t) + ": the schema reader needs the parent's shared schema decision"

	// The old request body (api.EscalateRequest, removed with the route by Task B).
	status, body := r.d.request(http.MethodPost, "/legion/v1/escalations", map[string]string{
		"grantId": grant, "requestId": "6f1c2d3e-4b5a-4c6d-8e7f-9a0b1c2d3e4f", "reason": problem,
	}, false)
	t.Logf("parent-problem: the old route POST /legion/v1/escalations answered %d: %s", status, strings.TrimSpace(string(body)))
	if status != http.StatusNotFound {
		t.Errorf("the removed route POST /legion/v1/escalations answered %d, want 404", status)
	}
	r.await("the outbox to settle every "+parentProblemKind+" row", paneReady, func() bool {
		var pending bool
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from outbox where kind in ('notice', 'controller_notice')
			and payload->>'kind' = $1)`, parentProblemKind).Scan(&pending); err != nil {
			t.Fatalf("read pending %s rows: %v", parentProblemKind, err)
		}
		return !pending
	})

	r.sendInboundAgentMessage(t, childSession, "/v1/messages/publish", "topic", "notifications.role."+string(r.architect), problem)
	got := parentView.await(t, controllerInboundTurnWith(problem))
	t.Logf("parent-problem: parent architect %s received the problem from %s: card=%t turns=%d event=%s",
		parentSession, childSession, got.Card, got.Turns, got.EventID)

	barrier := "parent-problem-barrier-" + randomSuffix(t)
	r.boardQuietBarrier(controller, session, barrier)
	r.awaitInboundIdle(controller)
	if r.standin.turnsHolding(barrier) == 0 {
		t.Fatal("the controller's positive barrier did not reach the model")
	}
	t.Logf("parent-problem: the controller's addressed barrier %s reached its model in %s", barrier, session)
	for _, input := range controllerView.snapshot(t) {
		if strings.Contains(input.Text, problem) {
			t.Errorf("controller transcript holds the problem passed up: card=%t turns=%d event=%s", input.Card, input.Turns, input.EventID)
		}
	}
	received := r.noticesFor(session, parentProblemKind)
	for _, notice := range received {
		id := rigEventID(notice.data)
		if id != "" && r.standin.turnsHolding(`id: `+id+`\n`) > 0 {
			t.Logf("restored escalation notice %s at sequence %d reached the controller model in %s", id, notice.seq, session)
		}
	}
	r.boardQuietAssert(controller, session, parentProblemKind)
	t.Logf("completed parent-problem audience check: child %s, parent %s, controller %s", childSession, parentSession, session)
}

// registerStoodInArchitect registers a stood-in architect claim as the worker would: it dials the daemon's worker
// stream with the boot token the runtime wrote, registers a session, reports ready and takes an architect grant.
func (r *controllerInboundRig) registerStoodInArchitect(token claim.Token, issue string) (session, grant string) {
	t := r.t
	t.Helper()
	path := runtime.SecretFilePath(r.rt.stateDir, string(token))
	var bootToken string
	r.await("the daemon to launch the stood-in architect "+string(token), paneReady, func() bool {
		raw, err := os.ReadFile(path)
		bootToken = strings.TrimSpace(string(raw))
		return err == nil && bootToken != ""
	})
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	if address == "" {
		t.Fatal("the daemon has no worker stream address")
	}
	// The stood-in worker keeps its stream open for the test, as a live worker-shim would.
	worker := dialShim(t, address, bootToken)
	t.Cleanup(worker.end)
	session = "ses_parentup_child_" + randomSuffix(t)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil || registered.ClaimToken != token || registered.Secret == "" {
		t.Fatalf("decode the registration of %s: %+v %v", token, registered, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: registered.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	if !testwait.Holds(paneReady, 250*time.Millisecond, func() bool {
		status, body = r.d.request(http.MethodPost, "/legion/v1/grants",
			api.GrantRequest{SessionID: session, Secret: registered.Secret, Tree: registered.Tree, Issue: issue}, false)
		return status == http.StatusOK
	}) {
		t.Fatalf("the grant of %s = %d %s, want 200", token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil || granted.GrantID == "" {
		t.Fatalf("decode the grant of %s: %v", token, err)
	}
	return session, granted.GrantID
}
