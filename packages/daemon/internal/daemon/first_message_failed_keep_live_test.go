//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAFailedKeepDoesNotStartARole denies the listener's kept-lane write at a real NATS server.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAFailedKeepDoesNotStartARole(t *testing.T) {
	for _, denied := range []bool{true, false} {
		name := "denied"
		if !denied {
			name = "permitted"
		}
		t.Run(name, func(t *testing.T) {
			r := startFirstMessageRig(t, "scripts/e2e/first-message-failed-keep.sh", "Failed keep proof", func(opts *rigOptions) {
				if denied {
					opts.listenerPublishDeny = []string{"notifications.envoy.kept.>"}
				}
			})
			issue := firstMessageIssue(t, r, "Failed keep proof", false)
			implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
			r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
			seedFirstMessagePlan(t, r, issue, implementer)
			assertFirstMessageClaimVisible(t, r, implementer)
			r.boot()
			r.awaitReady(implementer)
			text := "FAILED-KEEP-" + issue
			if !denied {
				if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "keep-permitted-"+issue, rigLaunchSession); err != nil {
					t.Fatal(err)
				}
				firstMessageAwaitWakeAck(t, r, tester, true, 0)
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
			r.await("the listener to report the denied kept-lane write", 3*time.Minute, func() bool {
				for _, line := range strings.Split(r.listener.Output(), "\n") {
					if strings.Contains(line, "Permissions Violation for Publish to") &&
						strings.Contains(line, "notifications.envoy.kept.role."+string(tester)) {
						return true
					}
				}
				return false
			})
			firstMessageAwaitWakeAck(t, r, tester, false, 0)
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
