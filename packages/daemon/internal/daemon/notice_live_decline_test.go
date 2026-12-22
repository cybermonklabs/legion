package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
				if _, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue,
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
			r.untold(controllerRoleTopic)
			_, accepted := r.alerts.state()
			if len(accepted) != 1 {
				t.Errorf("alert topic got %+v, want one decline alert", accepted)
			}
		})
	}
}

func TestALiveOnlyNoticeDoesNotChangeAnotherNoticesEligibility(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-2"
	const session = "ses_planner"
	r := newCoreRig(t, false, false)
	token := mustClaimToken(t, issue, claim.RolePlanner)
	topic := notify.RoleTopicPrefix + string(token)
	if _, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1",
		Issue: issue, Role: claim.RolePlanner, State: supervise.StateWorking, Session: session}, ""); err != nil {
		t.Fatal(err)
	}
	r.listener.holds(string(token), session)

	ordinary := r.queue(issue, record.CapPrompt{Claim: token, Role: claim.RolePlanner, Body: "Read the ordinary prompt."})
	liveOnly := r.queue(issue, record.RoleMessage{Role: string(token), CloseTurnStop: true, Body: "Stop the phase work of this turn."})
	r.run()
	sent := r.listener.to(topic)
	if len(sent) != 2 || sent[0].key != rowKey(t, r.pool, ordinary) || sent[1].key != rowKey(t, r.pool, liveOnly) {
		t.Fatalf("publishes before the move = %+v, want one stored copy of each notice in row order", sent)
	}
	for _, id := range []int64{ordinary, liveOnly} {
		if _, found := outboxRowOf(t, r.pool, id); !found {
			t.Fatalf("storage finished notice %d without a take", id)
		}
	}

	// The same planner keeps running when the issue leaves the workflow.
	putOutboxIssue(t, r.pool, r.records, closeWaitChild(phase.Done, "backlog"))
	r.after(time.Minute)
	if posts := r.dispatch.postsOn(issue); len(posts) != 1 || !strings.Contains(posts[0], record.MessageMarker(ordinary)) {
		t.Fatalf("issue fallback = %q, want only the ordinary notice %d; the live-only notice still has a running recipient", posts, ordinary)
	}
	if _, found := outboxRowOf(t, r.pool, liveOnly); !found {
		t.Fatalf("live-only notice %d finished without a take when the issue left the workflow", liveOnly)
	}
	r.report(intake.NoticeReportTaken, topic, sent[1].key)
	if _, found := outboxRowOf(t, r.pool, liveOnly); found {
		t.Fatalf("live-only notice %d remains after its exact take", liveOnly)
	}
	if attempts := r.listener.to(topic); len(attempts) != 2 || podResumes(t, r.pool, issue) != 0 {
		t.Fatalf("after the two notices settled: publishes %+v, want exactly the original two and no resume", attempts)
	}
}

func TestALiveOnlyFallbackDoesNotFinishAnOrdinaryNoticeToAReleasedRole(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-2"
	const session = "ses_planner"
	r := newCoreRig(t, false, false)
	token := mustClaimToken(t, issue, claim.RolePlanner)
	topic := notify.RoleTopicPrefix + string(token)
	held := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue,
		Role: claim.RolePlanner, Generation: 1, State: supervise.StateIdle, Session: session}
	if _, _, err := createPinnedForTest(t, r.sup, t.Context(), held, ""); err != nil {
		t.Fatal(err)
	}
	r.listener.holds(string(token), session)
	liveOnly := r.queue(issue, record.RoleMessage{Role: string(token), CloseTurnStop: true, Body: "Stop the phase work of this turn."})
	ordinary := r.queue(issue, record.CapPrompt{Claim: token, Role: claim.RolePlanner, Body: "Read the ordinary prompt."})
	r.run()
	sent := r.listener.to(topic)
	if len(sent) != 2 || sent[0].key != rowKey(t, r.pool, liveOnly) || sent[1].key != rowKey(t, r.pool, ordinary) {
		t.Fatalf("before release: stored %+v; want both notices under their original keys", sent)
	}

	// Recover the same claim as an idle release left it, while the original copies still await takes.
	released, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	held.State, held.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	if _, _, err := createPinnedForTest(t, released, t.Context(), held, ""); err != nil {
		t.Fatal(err)
	}
	r.runner.supervisor = released
	r.clock = r.clock.Add(time.Minute)
	row, found := outboxRowOf(t, r.pool, liveOnly)
	if !found {
		t.Fatalf("live-only notice %d ended before its retry", liveOnly)
	}
	if err := r.runner.runRow(t.Context(), row); err != nil {
		t.Fatalf("run the live-only notice %d: %v", liveOnly, err)
	}
	if posts := r.dispatch.postsOn(issue); len(posts) != 1 || !strings.Contains(posts[0], record.MessageMarker(liveOnly)) {
		t.Fatalf("issue fallback = %q, want only the live-only notice %d", posts, liveOnly)
	}
	if _, pending := outboxRowOf(t, r.pool, ordinary); !pending {
		t.Fatalf("ordinary notice %d ended before its delayed take", ordinary)
	}
	r.report(intake.NoticeReportTaken, topic, sent[1].key)
	if posts := r.dispatch.postsOn(issue); len(posts) != 1 {
		t.Fatalf("issue fallback after the delayed take = %q, want only the live-only notice %d", posts, liveOnly)
	}
	if rows := outboxRows(t, r.pool); rows != 0 {
		t.Fatalf("%d outbox rows after the ordinary notice's take, want none", rows)
	}
	if podResumes(t, r.pool, issue) != 0 {
		t.Fatal("the live-only notice woke the released planner")
	}
}
