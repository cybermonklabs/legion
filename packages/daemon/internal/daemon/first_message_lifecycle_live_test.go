//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAClosedOrLingeringTreeCannotTakeAFirstMessage checks both states on a held outbox.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAClosedOrLingeringTreeCannotTakeAFirstMessage(t *testing.T) {
	for _, state := range []string{"closed", "lingering"} {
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
			if state == "closed" {
				r.board.show(target, "done")
			}
			if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := r.records.Issue(ctx, tx, target)
				if err != nil {
					return err
				}
				if issue == nil {
					t.Fatalf("target %s disappeared", target)
				}
				if state == "closed" {
					issue.Status, issue.Phase = "done", phase.Done
					_, err := seedIssueAt(ctx, tx, r.records, *issue, phase.Done)
					return err
				}
				until := time.Now().Add(time.Hour)
				issue.LingerUntil = &until
				return recordtest.WriteIssue(ctx, tx, r.records, *issue)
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
