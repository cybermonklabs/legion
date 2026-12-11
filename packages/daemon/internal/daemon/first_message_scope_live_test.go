//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFirstMessageRejectsUnassignedAndUnknownLive waits for each real wake to be acknowledged.
func TestFirstMessageRejectsUnassignedAndUnknownLive(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-scope.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": r.cfg.Project, "name": "First-message scope proof"}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "First-message scope proof"}, &created)
	issue := created.Key
	// The scratch issue's project must match the daemon for an unassigned role to exercise its guard.
	if !claim.KeyOfProject(r.cfg.Project, issue) {
		t.Fatalf("scratch issue %s is not in daemon project %s", issue, r.cfg.Project)
	}
	implementer, tester, merger := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleMerger)
	missingIssue := r.cfg.Project + "-999999"
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."},
		rigSeed{issue: missingIssue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the planted issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	seedFirstMessagePlan(t, r, missingIssue, r.token(missingIssue, claim.RoleImplementer))
	assertFirstMessageClaimVisible(t, r, implementer)
	r.boot()
	r.awaitReady(implementer)

	missing, err := claim.NewToken(r.project, r.cfg.Project+"-999999", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []claim.Token{merger, missing} {
		text := "FIRST-SCOPE-" + string(token)
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), text, nil, "scope-"+string(token)); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, token)
		var queued int
		if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox
			where kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(token)).Scan(&queued); err != nil {
			t.Fatalf("read queued starts for %s: %v", token, err)
		}
		if queued != 0 {
			t.Fatalf("%s has %d queued first-message starts, want none", token, queued)
		}
		assertNoFirstMessageClaim(t, r, token)
	}

	// A valid future tester, published through the same listener and read by the same checks,
	// must start. This is the positive control for the no-start cases above.
	text := "FIRST-SCOPE-VALID-" + issue
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "scope-valid-"+issue); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, tester)
	firstMessageAwaitInput(t, r, tester, text)
	waitFirstMessageStartSettled(t, r, issue, tester)
	assertOneFirstMessageProcess(t, r, tester)
}

// firstMessageAwaitWakeAck proves that the listener stored this role's kept report and the daemon's
// wake consumer acknowledged that report before the test judges whether it created a claim.
func firstMessageAwaitWakeAck(t *testing.T, r *rig, token claim.Token) {
	t.Helper()
	var sequence uint64
	r.await("the kept wake report for "+string(token), 3*time.Minute, func() bool {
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
			if wake.Kind == "role_message" && wake.Role == string(token) && wake.Kept {
				sequence = message.seq
				return true
			}
		}
		return false
	})
	r.await("the daemon to acknowledge the kept wake for "+string(token), 3*time.Minute, func() bool {
		consumer, err := r.nats.js.Consumer(testwait.Context(t), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-wake")
		if err != nil {
			return false
		}
		info, err := consumer.Info(testwait.Context(t))
		return err == nil && info.AckFloor.Stream >= sequence
	})
}
