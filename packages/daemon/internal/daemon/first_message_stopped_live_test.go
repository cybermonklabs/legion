//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAStoppedTaskCannotTakeAFirstMessage starts with the task already stopped.
func TestAStoppedTaskCannotTakeAFirstMessage(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-stopped.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Stopped first-message proof"}, nil)
	newIssue := func(title string) string {
		var result struct {
			Key string `json:"key"`
		}
		dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": title}, &result)
		if result.Key == "" || !claim.KeyOfProject(r.cfg.Project, result.Key) {
			t.Fatalf("issue %q is not in %s", result.Key, r.cfg.Project)
		}
		return result.Key
	}
	stopped, live := newIssue("stopped task"), newIssue("live task")
	r.seed(rigSeed{issue: stopped, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the stopped issue."},
		rigSeed{issue: live, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the live issue."})
	for _, issue := range []string{stopped, live} {
		implementer := r.token(issue, claim.RoleImplementer)
		seedFirstMessagePlan(t, r, issue, implementer)
		assertFirstMessageClaimVisible(t, r, implementer)
	}
	r.boot()
	for _, issue := range []string{stopped, live} {
		r.awaitReady(r.token(issue, claim.RoleImplementer))
	}
	if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.StopTask(ctx, tx, stopped, 1, "p", "stopped before the wake")
	}); err != nil {
		t.Fatal(err)
	}
	token := r.token(stopped, claim.RoleTester)
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), "STOPPED-FIRST-MESSAGE", nil, "stopped-before-"+stopped, rigLaunchSession); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, token, true, 0)
	var queued int
	if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(token)).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("stopped task's role %s has %d queued starts, want none", token, queued)
	}
	assertNoFirstMessageClaim(t, r, token)

	liveTester := r.token(live, claim.RoleTester)
	text := "LIVE-FIRST-MESSAGE-" + live
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(liveTester), text, nil, "live-before-"+live, rigLaunchSession); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, liveTester, true, 0)
	firstMessageAwaitInput(t, r, liveTester, text)
	waitFirstMessageStartSettled(t, r, live, liveTester)
	assertOneFirstMessageProcess(t, r, liveTester)
}
