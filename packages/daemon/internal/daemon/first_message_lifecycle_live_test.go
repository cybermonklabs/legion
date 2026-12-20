//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAClosedOrParkedTreeCannotTakeAFirstMessage checks both states on a held outbox: a root a
// person closed, and one a person parked in the backlog. Each leaves the workflow at phase done
// (workflow's leave), with the status the person gave it.
func TestAClosedOrParkedTreeCannotTakeAFirstMessage(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	for _, state := range []string{"closed", "parked"} {
		t.Run(state, func(t *testing.T) {
			r := startFirstMessageRig(t, "scripts/e2e/first-message-lifecycle.sh", "First-message lifecycle proof", nil)
			firstMessagePauseRuntime(t, r)
			target, live := firstMessageIssue(t, r, state+" tree", false), firstMessageIssue(t, r, "live tree", false)
			r.seed(rigSeed{issue: target, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the target."},
				rigSeed{issue: live, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the live issue."})
			for _, issue := range []string{target, live} {
				implementer := r.token(issue, claim.RoleImplementer)
				seedFirstMessagePlan(t, r, issue, implementer)
				assertFirstMessageClaimVisible(t, r, implementer)
			}
			r.boot()
			for _, issue := range []string{target, live} {
				r.awaitReady(r.token(issue, claim.RoleImplementer))
			}
			status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message lifecycle proof"}, true)
			if status != http.StatusOK {
				t.Fatalf("pause = %d %s", status, body)
			}
			standing := map[string]string{"closed": "done", "parked": "backlog"}[state]
			r.board.show(target, standing)
			if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := r.records.Issue(ctx, tx, target)
				if err != nil {
					return err
				}
				if issue == nil {
					t.Fatalf("target %s disappeared", target)
				}
				issue.Status, issue.Phase = standing, phase.Done
				_, err = seedIssueAt(ctx, tx, r.records, *issue, phase.Done)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			token := r.token(target, claim.RoleTester)
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), "LIFECYCLE-FIRST-MESSAGE", nil, "lifecycle-"+target, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, token, true, 0)
			var queued int
			if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(token)).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if queued != 0 {
				t.Fatalf("%s tree's role %s has %d queued starts, want none", state, token, queued)
			}
			assertNoFirstMessageClaim(t, r, token)
			liveTester := r.token(live, claim.RoleTester)
			text := "LIFECYCLE-LIVE-" + live
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(liveTester), text, nil, "lifecycle-live-"+live, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, liveTester, true, 0)
			firstMessageQueuedStart(t, r, live, liveTester)
			assertNoFirstMessageClaim(t, r, liveTester)
			status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
			if status != http.StatusOK {
				t.Fatalf("resume = %d %s", status, body)
			}
			firstMessageAwaitInput(t, r, liveTester, text)
			waitFirstMessageStartSettled(t, r, live, liveTester)
			assertOneFirstMessageProcess(t, r, liveTester)
		})
	}
}
