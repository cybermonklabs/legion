//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAFailedKeepDoesNotStartARole denies the listener's kept-lane write at a real NATS server.
func TestAFailedKeepDoesNotStartARole(t *testing.T) {
	for _, denied := range []bool{true, false} {
		name := "denied"
		if !denied {
			name = "permitted"
		}
		t.Run(name, func(t *testing.T) {
			issuer, identity := firstMessageIdentity(t)
			opts := rigOptions{script: "scripts/e2e/first-message-failed-keep.sh", model: rigModelStandin, dispatch: true,
				listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
				listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
					"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}}
			if denied {
				opts.listenerPublishDeny = []string{"notifications.envoy.kept.>"}
			}
			r := startRig(t, opts)
			defer func() {
				if t.Failed() {
					natsLog, _ := os.ReadFile(r.nats.log)
					t.Logf("listener output:\n%s\nNATS output:\n%s", r.listener.Output(), natsLog)
				}
			}()
			dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Failed keep proof"}, nil)
			var created struct {
				Key string `json:"key"`
			}
			dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Failed keep proof"}, &created)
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
			text := "FAILED-KEEP-" + issue
			if !denied {
				if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "keep-permitted-"+issue); err != nil {
					t.Fatal(err)
				}
				firstMessageAwaitWakeAck(t, r, tester)
				firstMessageAwaitInput(t, r, tester, text)
				waitFirstMessageStartSettled(t, r, issue, tester)
				assertOneFirstMessageProcess(t, r, tester)
				return
			}
			body, err := json.Marshal(map[string]any{"topic": "notifications.role." + string(tester), "message": text, "source": "agent",
				"source_session": "rig-launch", "idempotency_key": "keep-denied-" + issue, "keep": true, "handoff": false})
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.front.url+"/v1/messages/publish", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+r.listenerToken)
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("publish with the kept lane denied: %v", err)
			}
			answer, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusNotFound || !strings.Contains(string(answer), `"reason":"unclaimed"`) {
				t.Fatalf("denied keep = %d %s, want 404 unclaimed", response.StatusCode, answer)
			}
			r.await("NATS to report the denied kept-lane write", 3*time.Minute, func() bool {
				log, err := os.ReadFile(r.nats.log)
				return err == nil && strings.Contains(strings.ToLower(string(log)), "permission") && strings.Contains(string(log), "notifications.envoy.kept.")
			})
			firstMessageAwaitUnkeptWakeAck(t, r, tester)
			var queued int
			if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(tester)).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if queued != 0 {
				t.Fatalf("failed keep created %d first-message starts, want none", queued)
			}
			assertNoFirstMessageClaim(t, r, tester)
		})
	}
}
