//go:build e2e

package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The live task proves that the message path can launch an eligible role.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestATaskThatLeftCannotTakeAFirstMessage(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-stopped.sh", "Stopped first-message proof", nil)
	stopped, live := firstMessageIssue(t, r, "stopped task", false), firstMessageIssue(t, r, "live task", false)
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
		id := storedTaskID(t, tx, r.records, stopped, 1, "p")
		return r.records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskLeft)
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
