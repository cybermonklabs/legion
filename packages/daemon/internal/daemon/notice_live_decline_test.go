package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALeftPodDeclineDoesNotStartAClaimOrBypassAPause(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		state    supervise.ClaimState
		paused   bool
		ordinary bool
	}{
		{name: "absent"},
		{name: "suspended", state: supervise.StateSuspended},
		{name: "running_but_paused", state: supervise.StateWorking, paused: true},
		{name: "ordinary_notice_to_a_parked_running_role", state: supervise.StateWorking, ordinary: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newCoreRig(t, false, true)
			const issue = "LEGION-2"
			putOutboxIssue(t, r.pool, r.records, closeWaitChild(phase.Done, "backlog"))
			token := mustClaimToken(t, issue, claim.RolePlanner)
			if c.state != "" {
				if _, _, err := r.sup.Create(t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue,
					Role: claim.RolePlanner, State: c.state, Session: "ses_planner"}, ""); err != nil {
					t.Fatal(err)
				}
			}
			if c.paused {
				openLegionPause(t, r.pool, r.clock)
			}
			decline, _, _, err := r.runner.roleDecline(issue, record.IssueWorkspaceCheck{Close: true, Role: claim.RolePlanner}, r.clock, idleRigUnpushed, nil)
			if err != nil || decline.Message == nil {
				t.Fatalf("produce the protective decline: %+v, %v", decline, err)
			}
			produced, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindRoleMessage, Issue: issue, Payload: decline.Message.Payload})
			if err != nil {
				t.Fatal(err)
			}
			message := produced.(record.RoleMessage)
			if c.ordinary {
				message.LeftPodDecline = false
			}
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, issue, message, r.clock))
			if err := r.runner.execute(t.Context(), row); err != nil {
				t.Fatalf("run the notice under its lease: %v", err)
			}
			if err := r.runner.finish(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			if posts := r.dispatch.postsOn(issue); len(posts) != 1 || !strings.Contains(posts[0], idleRigUnpushed.Commits[0]) {
				t.Errorf("Dispatch received %q, want the decline's words once on its issue", posts)
			}
			if starts := outboxRows(t, r.pool); starts != 0 || podResumes(t, r.pool, issue) != 0 {
				t.Errorf("queued %d rows or resumed the planner; the issue fallback must not start it", starts)
			}
			if got := r.listener.to("notifications.role." + string(token)); len(got) != 0 {
				t.Errorf("the unavailable or paused planner got %+v; want no publish", got)
			}
			r.untold(r.controllerTopic())
			_, accepted := r.alerts.state()
			if len(accepted) != 1 {
				t.Errorf("alert topic got %+v, want one decline alert", accepted)
			}
		})
	}
}
