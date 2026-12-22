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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A queued start rechecks the task after the project pause clears.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestATaskThatLeftCannotTakeAFirstMessageQueuedDuringPause(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-revalidate.sh", "First-message revalidation proof", nil)
	// The rig names the Kubernetes runtime at the shipped wake pacing; it still runs local worker processes.
	firstMessagePauseRuntime(t, r)
	stopped, live := firstMessageIssue(t, r, "stop after wake", false), firstMessageIssue(t, r, "stay live after wake", false)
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
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message proof"}, true)
	if status != http.StatusOK {
		t.Fatalf("pause = %d %s", status, body)
	}

	rows := map[string]int64{}
	for _, issue := range []string{stopped, live} {
		token := r.token(issue, claim.RoleTester)
		text := "FIRST-PAUSED-" + issue
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), text, nil, "paused-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, token, true, 0)
		rows[issue] = firstMessageQueuedStart(t, r, issue, token)
		assertNoFirstMessageClaim(t, r, token)
	}
	if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		due, err := r.records.DueRows(ctx, tx, r.cfg.Project, "", nil, time.Now().Add(time.Hour))
		if err != nil {
			return err
		}
		for _, row := range due {
			if row.ID == rows[stopped] || row.ID == rows[live] {
				t.Fatalf("paused first-message row %d is due", row.ID)
			}
		}
		id := storedTaskID(t, tx, r.records, stopped, 1, "p")
		return r.records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskLeft)
	}); err != nil {
		t.Fatal(err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		t.Fatalf("resume = %d %s", status, body)
	}

	r.await("the stopped task's queued start to be decided", 3*time.Minute, func() bool {
		var exists bool
		if err := r.st.Pool().QueryRow(testwait.Context(t), "select exists(select 1 from outbox where id = $1)", rows[stopped]).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return !exists
	})
	assertNoFirstMessageClaim(t, r, r.token(stopped, claim.RoleTester))
	liveTester := r.token(live, claim.RoleTester)
	firstMessageAwaitInput(t, r, liveTester, "FIRST-PAUSED-"+live)
	waitFirstMessageStartSettled(t, r, live, liveTester)
	assertOneFirstMessageProcess(t, r, liveTester)
}

// firstMessageQueuedStart waits until issue's first-message start of token's role
// (record.SuperviseRequest.FirstMessage) is queued, and answers its row's id.
func firstMessageQueuedStart(t *testing.T, r *rig, issue string, token claim.Token) int64 {
	t.Helper()
	var id int64
	r.await("the first-message start for "+string(token)+" to be queued", 3*time.Minute, func() bool {
		err := r.st.Pool().QueryRow(testwait.Context(t), `select id from outbox where issue = $1 and kind = 'supervise'
			and coalesce((payload->>'firstMessage')::boolean, false) and payload->>'wakeDetail' = $2`, issue, string(token)).Scan(&id)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	return id
}
