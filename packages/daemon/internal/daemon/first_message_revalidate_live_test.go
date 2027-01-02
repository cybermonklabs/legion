//go:build e2e

package daemon

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAStoppedTaskCannotTakeAFirstMessageQueuedDuringPause(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-revalidate.sh", "First-message revalidation proof", nil)
	firstMessagePauseRuntime(t, r)
	client, issues := firstMessageTaskIssues(t, r, "stop after wake", "stay live after wake")
	stopped, live := issues[0], issues[1]
	firstMessageBootTasks(t, r, client, stopped, live)
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message proof"}, true)
	if status != http.StatusOK {
		t.Fatalf("pause = %d %s", status, body)
	}

	for _, issue := range []string{stopped, live} {
		token := r.token(issue, claim.RoleTester)
		text := "FIRST-PAUSED-" + issue
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(token), text, nil, "paused-"+issue, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		firstMessageAwaitWakeAck(t, r, token, true, 0)
		assertNoFirstMessageClaim(t, r, token)
		firstMessageMakeChecksReady(t, r, client, issue, firstMessageLiveRepository.head)
		firstMessageHeldTaskStart(t, r, client, issue, "tester", true)
		assertNoFirstMessageClaim(t, r, token)
	}
	firstMessageStopIssue(t, r, stopped)
	status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		t.Fatalf("resume = %d %s", status, body)
	}

	firstMessageTaskTakesFirstMessage(t, r, client, live, claim.RoleTester, "FIRST-PAUSED-"+live)
	assertNoFirstMessageClaim(t, r, r.token(stopped, claim.RoleTester))
	firstMessageAssertNoRoleLaunch(t, r, client, stopped, claim.RoleTester)
}
