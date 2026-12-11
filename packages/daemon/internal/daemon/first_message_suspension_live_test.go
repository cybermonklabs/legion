//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestASuspendedRoleKeepsItsHoldOnAnotherMessage uses the real listener for a second message.
func TestASuspendedRoleKeepsItsHoldOnAnotherMessage(t *testing.T) {
	for _, source := range []string{"operator", "controller"} {
		t.Run(source, func(t *testing.T) {
			issuer, identity := firstMessageIdentity(t)
			r := startRig(t, rigOptions{script: "scripts/e2e/first-message-suspension.sh", model: rigModelStandin, dispatch: true,
				listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
				listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
					"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
			dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "First-message suspension proof"}, nil)
			var created struct {
				Key string `json:"key"`
			}
			dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Suspension proof"}, &created)
			issue := created.Key
			if issue == "" || !claim.KeyOfProject(r.cfg.Project, issue) {
				t.Fatalf("issue %q is not in %s", issue, r.cfg.Project)
			}
			implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
			r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
			seedFirstMessagePlan(t, r, issue, implementer)
			assertFirstMessageClaimVisible(t, r, implementer)
			r.boot()
			r.awaitReady(implementer)
			initial := "INITIAL-SUSPENSION-MESSAGE-" + issue
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), initial, nil, "suspend-initial-"+issue); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, tester)
			firstMessageAwaitInput(t, r, tester, initial)
			waitFirstMessageStartSettled(t, r, issue, tester)
			r.awaitReady(tester)
			before, found := r.heldClaim(tester)
			if !found || before.Session == "" {
				t.Fatal("the tester has no session before suspension")
			}
			pane := r.rt.current(tester)
			if pane == nil || !pane.running() {
				t.Fatal("the tester has no running process before suspension")
			}
			controller := &p0StartLive{liveProof: r.liveProof}
			if source == "controller" {
				controller.registerController()
			}
			firstMessageSuspendAction(t, r, controller, source, issue, tester, "suspend")
			r.await("the tester to be suspended by "+source, 3*time.Minute, func() bool {
				view, exists := r.heldClaim(tester)
				return exists && view.State == string(supervise.StateSuspended) && view.SuspendedBy == source && !pane.running()
			})
			starts := firstMessageLaunchCount(r, tester)
			if starts != 1 {
				t.Fatalf("tester launches before the held wake = %d, want one", starts)
			}
			sequence := firstMessageLastKeptWake(r, tester)
			text := "HELD-SUSPENSION-MESSAGE-" + issue
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "suspend-held-"+issue); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitNextWakeAck(t, r, tester, sequence)
			firstMessageSuspendAction(t, r, controller, source, issue, tester, "resume")
			r.await("the control's planted resume to leave the held state", 3*time.Minute, func() bool {
				c, found := firstMessageRecordedClaim(t, r, tester)
				return found && c.State != supervise.StateSuspended
			})
			stored, exists := firstMessageRecordedClaim(t, r, tester)
			if !exists || stored.State != supervise.StateSuspended || string(stored.SuspendedBy) != source || stored.Session != before.Session {
				t.Fatalf("held tester after wake = %+v, found %t; want same session suspended by %s", stored, exists, source)
			}
			var queued int
			if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'role' = 'tester' and payload->>'wakeKind' = 'role_message'`, issue).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if queued != 0 || firstMessageLaunchCount(r, tester) != starts {
				t.Fatalf("held tester has %d queued starts and %d launches; want zero and %d", queued, firstMessageLaunchCount(r, tester), starts)
			}
			firstMessageSuspendAction(t, r, controller, source, issue, tester, "resume")
			r.awaitReady(tester)
			r.await("the held message in the resumed tester session", 3*time.Minute, func() bool {
				view, exists := r.heldClaim(tester)
				if !exists || view.Session != before.Session || view.SessionFile == "" {
					return false
				}
				body, err := os.ReadFile(view.SessionFile)
				return err == nil && strings.Contains(string(body), text) && firstMessageLaunchCount(r, tester) == starts+1
			})
		})
	}
}

func firstMessageSuspendAction(t *testing.T, r *rig, controller *p0StartLive, source, issue string, token claim.Token, action string) {
	t.Helper()
	var status int
	var body []byte
	if source == "operator" {
		status, body = r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, nil, true)
	} else {
		status, body = r.d.request(http.MethodPost, "/legion/v1/agents/"+action,
			api.ClaimRequest{GrantID: controller.controllerGrant(), Issue: issue, Role: string(claim.RoleTester)}, false)
	}
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("%s %s = %d %s", source, action, status, body)
	}
}

func firstMessageLaunchCount(r *rig, token claim.Token) int {
	count := 0
	for _, pane := range r.rt.startedPanes() {
		if pane.spec.Claim == token {
			count++
		}
	}
	return count
}

func firstMessageLastKeptWake(r *rig, token claim.Token) uint64 {
	var latest uint64
	for _, message := range r.nats.storedOn("notifications.legion.wake") {
		var envelope struct {
			Payload string `json:"payload"`
		}
		var wake struct {
			Kind string `json:"kind"`
			Role string `json:"role"`
			Kept bool   `json:"kept"`
		}
		if json.Unmarshal(message.data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &wake) != nil {
			continue
		}
		if wake.Kind == "role_message" && wake.Role == string(token) && wake.Kept && message.seq > latest {
			latest = message.seq
		}
	}
	return latest
}

func firstMessageAwaitNextWakeAck(t *testing.T, r *rig, token claim.Token, previous uint64) {
	t.Helper()
	if previous == 0 {
		t.Fatal("the initial kept wake was not found; the second wake cannot be identified")
	}
	var sequence uint64
	r.await("a later kept wake for "+string(token), 3*time.Minute, func() bool {
		sequence = firstMessageLastKeptWake(r, token)
		return sequence > previous
	})
	r.await("the daemon to acknowledge the later kept wake for "+string(token), 3*time.Minute, func() bool {
		consumer, err := r.nats.js.Consumer(testwait.Context(t), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-wake")
		if err != nil {
			return false
		}
		info, err := consumer.Info(testwait.Context(t))
		return err == nil && info.AckFloor.Stream >= sequence
	})
}
