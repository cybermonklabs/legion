//go:build e2e

package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAStoppedTaskCannotTakeAFirstMessage(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-stopped.sh", "Stopped first-message proof", nil)
	client, issues := firstMessageTaskIssues(t, r, "stopped task", "live task")
	stopped, live := issues[0], issues[1]
	firstMessageBootTasks(t, r, client, stopped, live)
	firstMessageStopIssue(t, r, stopped)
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
	assertNoFirstMessageClaim(t, r, liveTester)
	firstMessageMakeChecksReady(t, r, client, live, firstMessageLiveRepository.head)
	firstMessageTaskTakesFirstMessage(t, r, client, live, claim.RoleTester, text)
	firstMessageAssertNoRoleLaunch(t, r, client, stopped, claim.RoleTester)
}
