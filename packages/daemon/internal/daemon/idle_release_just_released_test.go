package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const idleRigStopLine = "the Envoy session of a role whose process is gone was stopped"

func idleRigWakeJustReleased(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	agent, role, routed := rig.issue(idleRigJustReleasedAgent), rig.issue(idleRigJustReleasedRole), rig.issue(idleRigJustReleasedRouted)
	agentSession, roleSession, routedSession := rig.session(agent), rig.session(role), rig.session(routed)
	token := string(rig.token(role))

	released := []struct {
		issue   idleRigIssue
		session string
	}{{agent, agentSession}, {role, roleSession}, {routed, routedSession}}
	var stopped map[string]bool
	testwait.Holds(testwait.Remaining(t), idleRigPoll, func() bool {
		stopped = map[string]bool{}
		for _, entry := range rig.loggedEntries(idleRigStopLine) {
			stopped[fmt.Sprint(entry["session"])] = true
		}
		for _, pod := range released {
			if !stopped[pod.session] {
				return false
			}
		}
		return true
	})
	for _, pod := range released {
		if !stopped[pod.session] {
			t.Errorf("the daemon logged no %q for %s's session %s: the release's stop of its process did not delete its registration",
				idleRigStopLine, pod.issue.key, pod.session)
		}
	}

	const agentMessage, agentKey = "a direct message to a session just released", "just-released-agent-1"
	status, body := rig.listener.send(map[string]any{
		"target_session": agentSession, "message": agentMessage,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": agentKey,
	})
	if !idleRigIsStoredForGone(status, body) {
		t.Errorf("the send to %s answered %d %s, want 200 stored with state %s, recipient_state %s and the record's last_seen: the release's stop deleted its registration",
			agentSession, status, body, idleRigSendStopped, idleRigRecipientGone)
	}

	const roleMessage, roleKey = "a role message to a role just released", "just-released-role-1"
	status, body = rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + token, "message": roleMessage,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": roleKey,
	})
	var answer idleRigRoleAnswer
	decoded := json.Unmarshal([]byte(body), &answer) == nil
	if !decoded || status != http.StatusAccepted || !answer.Kept || answer.KeptReason != idleRigRoleLapsed ||
		answer.Holder != roleSession || answer.HolderState != idleRigRecipientGone || answer.KeptUntil <= time.Now().UnixMilli() {
		t.Errorf("the role publish to %s answered %d %s, want 202 kept for %s, naming its holder %s with holder_state %s and kept_until ahead of now: the role's claim still names the session the release's stop deleted",
			token, status, body, idleRigRoleLapsed, roleSession, idleRigRecipientGone)
	}

	const routedMessage, routedEvent = "a person's answer routed to a session just released", "just-released-routed-1"
	acks := idleRigWatchAcks(t, rig, "listener-idlerig")
	rig.publish(idleRigAgentSubjectPrefix+routedSession, "dispatch", routedEvent, routedMessage)
	idleRigAdvanceListenerWait(t, acks, rig, routedSession, routedEvent, idleRigAgentWait)

	wakes := []struct {
		issue        idleRigIssue
		kind, detail string
	}{
		{agent, pods.WakeAgentMessage, agentSession},
		{role, pods.WakeRoleMessage, token},
		{routed, pods.WakeAgentMessage, routedSession},
	}
	for _, wake := range wakes {
		rig.awaitResumed(wake.issue, 2)
	}
	for _, wake := range wakes {
		rig.awaitTask(wake.issue, workflow.WakeTask(wake.kind, wake.detail, workflow.StoppedByRelease))
		if resumes := rig.resumesOf(wake.issue); len(resumes) != 1 || resumes[0].Kind != wake.kind {
			t.Errorf("the resumes of %s are recorded as %+v, want one, of kind %q", wake.issue.key, resumes, wake.kind)
		}
	}

	idleRigDeliveredOnce(t, rig, agent, agentMessage)
	idleRigDeliveredOnce(t, rig, role, roleMessage)

	idleRigDeliveredOnce(t, rig, routed, routedMessage)
}

func idleRigOutboxWakesJustReleased(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigJustReleasedOutbox)
	session := rig.session(issue)
	registered := rig.agents.role(issue.key, string(issue.role)).Registered

	idleRigEventually(t, "the daemon's stop of "+issue.key+"'s session "+session, func() bool {
		return rig.logged(idleRigStopLine, map[string]string{"session": session}) >= 1
	})

	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true, HoldsBeforeEnvoy: true})
	counts := map[string]int{"reviewing-implementing": 1}
	hook := record.HookPrompt{Hook: "back-to-implementing", Role: issue.role, From: phase.Reviewing, To: phase.Implementing,
		Count: 1, Counts: counts, Prompt: "Read the reviewer's thread before you write anything."}
	loop := record.HookPrompt{Hook: "review-loop", Role: issue.role, From: phase.Reviewing, To: phase.Implementing,
		Count: 1, Counts: counts, Prompt: "Say what the reviewer asked for last time and what you did about it."}
	now := time.Now().UTC()
	prompts := [...]record.HookPrompt{hook, loop}
	var rows [len(prompts)]int64
	ctx := context.Background()
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, prompt := range prompts {
			row := mustOutboxRow(t, issue.key, prompt, now)
			id, err := rig.records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			rows[i] = id
		}
		return nil
	}); err != nil {
		t.Fatalf("enqueue both hook prompts of %s: %v", issue.key, err)
	}

	topic := notify.RoleTopicPrefix + string(rig.token(issue))
	defer func() {
		if t.Failed() {
			for _, line := range rig.listener.publishesTo(topic) {
				t.Logf("listener hook publish: %s", line)
			}
		}
	}()
	var kept []string
	idleRigEventually(t, "the listener keeping both hook prompts of "+issue.key+" for the role's next session", func() bool {
		kept = rig.listener.publishEvents(topic, http.StatusAccepted, "broker")
		return len(kept) >= len(rows)
	})
	idleRigEventually(t, "the woken process of "+issue.key+" registered with the daemon", func() bool {
		return rig.agents.role(issue.key, string(issue.role)).Registered > registered
	})
	if left := idleRigHookRows(t, rig, issue); left != 2 {
		t.Fatalf("after the listener kept each prompt, %d hook-prompt rows of %s are left, want both waiting for a session of the role to take them", left, issue.key)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
	idleRigEventually(t, "the woken session of "+issue.key+" taking both kept prompts", func() bool {
		for _, prompt := range prompts {
			if idleRigCount(rig.agents.messages(issue.key, string(issue.role)), idleRigPublishedText(t, prompt.Message(issue.key))) == 0 {
				return false
			}
		}
		return true
	})
	idleRigAwaitTakeEnded(t, rig, string(rig.token(issue)), "the end of both hook-prompt rows of "+issue.key, func() bool {
		return idleRigHookRows(t, rig, issue) == 0
	})

	rig.awaitResumed(issue, registered+1)
	if resumes := rig.resumesOf(issue); len(resumes) != 1 || (resumes[0].Kind != pods.WakeRoleMessage && resumes[0].Kind != pods.WakeDelivery) {
		t.Errorf("the resumes of %s are recorded as %+v, want one, of kind %q or %q", issue.key, resumes, pods.WakeRoleMessage, pods.WakeDelivery)
	}

	for _, prompt := range prompts {
		text := idleRigPublishedText(t, prompt.Message(issue.key))
		idleRigDeliveredOnce(t, rig, issue, text)
		for _, message := range rig.agents.messages(issue.key, string(issue.role)) {
			if strings.Contains(message.Text, text) && !slices.Contains(kept, message.ID) {
				t.Errorf("the woken session of %s was given the %s hook's prompt as event %s, which is none of the event ids the listener kept the prompts under, %v",
					issue.key, prompt.Hook, message.ID, kept)
			}
		}
	}
}

func idleRigHookRows(t *testing.T, rig *idleWakeRig, issue idleRigIssue) int {
	t.Helper()
	var left int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
		issue.key, string(record.OutboxKindHookPrompt)).Scan(&left); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", issue.key, err)
	}
	return left
}

func idleRigPublishedText(t *testing.T, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatalf("encode %q: %v", text, err)
	}
	return string(encoded)
}
