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
func TestARemovedRoleCannotTakeAFirstMessage(t *testing.T) {
	for _, afterQueue := range []bool{false, true} {
		name := "before"
		if afterQueue {
			name = "after"
		}
		t.Run(name, func(t *testing.T) {
			r := startFirstMessageRig(t, "scripts/e2e/first-message-removed.sh", "Removed-role proof", nil)
			firstMessagePauseRuntime(t, r)
			client, issues := firstMessageTaskIssues(t, r, "Removed-role proof")
			issue := issues[0]
			tester, reviewer := r.token(issue, claim.RoleTester), r.token(issue, claim.RoleReviewer)
			firstMessageBootTasks(t, r, client, issue)
			if afterQueue {
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message role removal proof"}, true)
				if status != http.StatusOK {
					t.Fatalf("pause = %d %s", status, body)
				}
			} else {
				removeFirstMessageTester(t, r, client, issue)
			}
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), "REMOVED-FIRST-MESSAGE", nil, "removed-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, tester, true, 0)
			text := "REMAINING-ROLE-" + issue
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "remaining-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, reviewer, true, 0)
			assertNoFirstMessageClaim(t, r, reviewer)
			if !afterQueue {
				var queued int
				if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
					and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(tester)).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued != 0 {
					t.Fatalf("removed role %s has %d queued starts, want none", tester, queued)
				}
			}
			assertNoFirstMessageClaim(t, r, tester)
			firstMessageMakeChecksReady(t, r, client, issue, firstMessageLiveRepository.head)
			if afterQueue {
				firstMessageHeldTaskStart(t, r, client, issue, "tester", true)
				assertNoFirstMessageClaim(t, r, tester)
				removeFirstMessageTester(t, r, client, issue)
				firstMessageHeldTaskStart(t, r, client, issue, "tester", false)
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
				if status != http.StatusOK {
					t.Fatalf("resume = %d %s", status, body)
				}
			}
			firstMessageTaskTakesFirstMessage(t, r, client, issue, claim.RoleReviewer, text)
			firstMessageAssertNoRoleLaunch(t, r, client, issue, claim.RoleTester)
		})
	}
}
