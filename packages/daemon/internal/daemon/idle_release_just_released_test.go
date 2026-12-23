package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// idleRigStopLine is the line the daemon logs once the listener deleted the registration of a
// role whose process ended (sessionStop.send), beside the session it deleted.
const idleRigStopLine = "the Envoy session of a role whose process is gone was stopped"

// idleRigWakeJustReleased drives three of the pods whose sessions end as a released Oh My Pi's
// does in production (idleRigPlan.ExitsAsReleasedInProduction), one for each message a sender
// sends such a pod: nothing of the process deletes its registration, so the daemon's clean stop at
// the release is what makes the session gone, and a message to it then wakes its pod. Each
// message has a pod of its own, because the daemon takes one wake per role while its pod comes
// back (store.TakePodWake).
//
// Steps 1 to 3 fail without stopping, so a run where the session still reads live says what each
// sender met before the wait for a resume that never comes ends the subtest. Step 1's wait gives
// up no later than testwait's margin, 30 s, before the test binary's deadline (testwait.Remaining),
// and the sends of steps 2 and 3 are requests of the listener, which end only replySpare, 15 s,
// before it (replyContext): they are answered after step 1 gave up, under any -timeout, and each
// says what its sender met.
func idleRigWakeJustReleased(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	agent, role, routed := rig.issue(idleRigJustReleasedAgent), rig.issue(idleRigJustReleasedRole), rig.issue(idleRigJustReleasedRouted)
	agentSession, roleSession, routedSession := rig.session(agent), rig.session(role), rig.session(routed)
	token := string(rig.token(role))

	// 1. The release's stop of each process sent the clean stop of its session, and the
	//    listener deleted the registration. The stop runs on a goroutine of its own once the
	//    machine's decision is made (cleanSessionStop), so the lines are waited for. Each poll
	//    reads the daemon's log once, collecting every session it logged that line for, and a
	//    failure names the sessions the last read was missing.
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

	// 2. A direct message to the agent pod's session: the registry holds no entry of it, and the
	//    listener's known-session store still holds its record, so the send is stored on the
	//    session's agent subject, answered 200 stopped and gone, and reports the wake beside that
	//    answer (idleRigIsStoredForGone). Before the stop, the entry still stood: the send was
	//    answered for a live session and no wake was reported.
	const agentMessage, agentKey = "a direct message to a session just released", "just-released-agent-1"
	status, body := rig.listener.send(map[string]any{
		"target_session": agentSession, "message": agentMessage,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": agentKey,
	})
	if !idleRigIsStoredForGone(status, body) {
		t.Errorf("the send to %s answered %d %s, want 200 stored with state %s, recipient_state %s and the record's last_seen: the release's stop deleted its registration",
			agentSession, status, body, idleRigSendStopped, idleRigRecipientGone)
	}

	// 3. A role message to the role pod, from a sender that sets no keep flag. Nothing of the
	//    release frees the role's claim, so the claim still names the session whose registration
	//    the stop deleted, a holder that is gone: the listener keeps the message on the role's
	//    kept lane for the role's next live holder and answers 202 kept for holder_lapsed, naming
	//    that session, its state and when the copy's hour ends (dispatch://INFRA-2846's R4), and
	//    reports the wake beside that answer. Before the stop, the session still read live: the
	//    message was delivered to it and no wake was reported.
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

	// 4. A message routed to the routed pod's session as Dispatch's outbox routes a person's
	//    answer to a claimed issue's session: published straight onto the stream on the session's
	//    agent subject, with no send route to refuse it. The session's interest row still names
	//    the rig's listener, which finds no record of the session: it waits once for its agent
	//    wait (idleRigAgentWait) and then reports the wake.
	const routedMessage, routedEvent = "a person's answer routed to a session just released", "just-released-routed-1"
	acks := idleRigWatchAcks(t, rig, "listener-idlerig")
	rig.publish(idleRigAgentSubjectPrefix+routedSession, "dispatch", routedEvent, routedMessage)
	idleRigAdvanceListenerWait(t, acks, rig, routedSession, routedEvent, idleRigAgentWait)

	// 5. Each pod comes back for its own message, and its role's task names that wake. The
	//    routed pod's wake comes after the listener's agent wait (idleRigAgentWait), and its
	//    resume after the launch that follows the wake.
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

	// 6. The direct message was stored when it was sent, so it reaches the woken session once,
	//    from the session's own consumer, and its sender has no second attempt to make. The role
	//    message was kept for the role's next live holder, so the woken session's claim of the
	//    role is what hands it over (drainKeptRole): it reaches that session once, and its sender
	//    has no second attempt to make either.
	idleRigDeliveredOnce(t, rig, agent, agentMessage)
	idleRigDeliveredOnce(t, rig, role, roleMessage)

	// 7. The routed copy waited in the stream for the session's consumer, which the woken
	//    session reads again: it is given the message once, and nobody sent it a second time.
	idleRigDeliveredOnce(t, rig, routed, routedMessage)
}

// idleRigOutboxWakesJustReleased drives the fourth of those pods, the one the daemon's own
// messages are for: the release's stop of its process is what deletes its registration, so its
// session reads gone, and the daemon then queues its role two hook prompts, each a row of the
// role-message lane, as two hooks of the deployment firing on one move back queue them. No
// sender tries either again. The first row's first attempt wakes the pod (wakeForDelivery) and
// waits on its backoff, and each row's attempts after that resume has launched publish, with
// keep, while the woken session has not claimed the role yet: its process is held before it
// registers with the listener (idleRigPlan.HoldsBeforeEnvoy), as a woken Oh My Pi is still
// starting then. No live session holds the role, and the publish names no source session, so the
// listener refuses it with nothing kept (404, its request line's outcome role_no_source_session),
// and each row waits on its backoff (publishKeptToRole). The process is held until the listener has
// refused each prompt twice, past two of the row's backoff steps. Once the process goes on, its
// registration and its claim of the role give the role a live holder, and each row's next attempt
// delivers its prompt to the woken session. A refused publish stores nothing, so each prompt
// reaches that session once. A row that ended at the refusal, as the daemon's rows did when the
// listener kept such a publish, would leave the woken session with no prompt at all.
func idleRigOutboxWakesJustReleased(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigJustReleasedOutbox)
	session := rig.session(issue)
	registered := rig.agents.role(issue.key, string(issue.role)).Registered

	// 1. The release's stop of the process sent the clean stop of its session, and the listener
	//    deleted the registration. The stop runs on a goroutine of its own once the machine's
	//    decision is made (cleanSessionStop), so the line is waited for.
	idleRigEventually(t, "the daemon's stop of "+issue.key+"'s session "+session, func() bool {
		return rig.logged(idleRigStopLine, map[string]string{"session": session}) >= 1
	})

	// 2. The woken process will hold before Envoy, and the two rows are written through the
	//    record store the daemon writes them through, each for the issue's implementer, the role
	//    its pod runs: the prompts of two hooks that fired on one move back from reviewing.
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

	// 3. The woken process registers with the daemon and holds. Count two recorded retries
	//    after a sessionless 404 for each row, not retries spent waiting for the pod to launch.
	//    The listener log independently counts refusals of publishes to this role.
	topic := notify.RoleTopicPrefix + string(rig.token(issue))
	var lastAttempt, refusals [len(rows)]int
	bringDue := func(id int64, attempts int) {
		t.Helper()
		if _, err := rig.pool.Exec(ctx, `update outbox set next_at = now()
			where id = $1 and attempts = $2 and lease_token = '' and next_at > now()`, id, attempts); err != nil {
			t.Fatalf("bring hook row %d due after attempt %d: %v", id, attempts, err)
		}
	}
	idleRigEventually(t, "both hook rows of "+issue.key+" retried twice after the listener refused to keep them", func() bool {
		for i, id := range rows {
			var attempts int
			var lastError string
			if err := rig.pool.QueryRow(ctx, `select attempts, last_error from outbox where id = $1`, id).Scan(&attempts, &lastError); err != nil {
				t.Fatalf("read retry metadata for the %s hook row %d: %v", prompts[i].Hook, id, err)
			}
			if attempts > lastAttempt[i] && strings.Contains(lastError, "listener returned 404 Not Found:") &&
				strings.Contains(lastError, "nothing was kept, because the publish names no source_session") {
				refusals[i]++
			}
			lastAttempt[i] = attempts
			if attempts > 0 && refusals[i] < 2 {
				bringDue(id, attempts)
			}
		}
		return refusals[0] >= 2 && refusals[1] >= 2 && idleRigNoSessionRefusals(rig, topic) >= 4
	})
	idleRigEventually(t, "the woken process of "+issue.key+" registered with the daemon", func() bool {
		return rig.agents.role(issue.key, string(issue.role)).Registered > registered
	})
	if left := idleRigHookRows(t, rig, issue); left != 2 {
		t.Fatalf("after two refusals of each prompt, %d hook-prompt rows of %s are left, want both waiting for a session to hold the role", left, issue.key)
	}
	rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
	lookup := notify.New(rig.listener.url, "")
	idleRigEventually(t, "the woken session to hold the role at the listener", func() bool {
		holder, state, err := lookup.RoleHolder(ctx, string(rig.token(issue)))
		return err == nil && holder == session && state == "live"
	})
	for i, id := range rows {
		bringDue(id, lastAttempt[i])
	}
	idleRigEventually(t, "the two hook-prompt rows of "+issue.key+" finished", func() bool {
		return idleRigHookRows(t, rig, issue) == 0
	})

	// 4. The pod comes back once. The first row's wake is the one resume: a later attempt of
	//    either row finds the claim no longer released and wakes nothing, and the listener's wake
	//    report beside each refused publish meets the resume that wake opened.
	rig.awaitResumed(issue, registered+1)
	if resumes := rig.resumesOf(issue); len(resumes) != 1 || resumes[0].Kind != pods.WakeDelivery {
		t.Errorf("the resumes of %s are recorded as %+v, want one, of kind %q", issue.key, resumes, pods.WakeDelivery)
	}

	// 5. Each row's attempt after the woken session holds the role delivers its prompt, so each
	//    reaches that session once, and nothing sends either again. The daemon publishes a role
	//    message's text as its payload too, which the listener carries as a JSON document
	//    (notify's Publish), and the session records that payload, so it is the text's JSON
	//    encoding that is counted.
	idleRigDeliveredOnce(t, rig, issue, idleRigPublishedText(t, hook.Message(issue.key)))
	idleRigDeliveredOnce(t, rig, issue, idleRigPublishedText(t, loop.Message(issue.key)))
}

// idleRigHookRows is how many hook-prompt rows of issue the outbox holds.
func idleRigHookRows(t *testing.T, rig *idleWakeRig, issue idleRigIssue) int {
	t.Helper()
	var left int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
		issue.key, string(record.OutboxKindHookPrompt)).Scan(&left); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", issue.key, err)
	}
	return left
}

// idleRigNoSessionRefusals counts the listener's sessionless 404 publish records for topic.
func idleRigNoSessionRefusals(rig *idleWakeRig, topic string) int {
	refused := 0
	for line := range strings.SplitSeq(rig.listener.log(), "\n") {
		var entry struct {
			Msg     string `json:"msg"`
			Outcome string `json:"outcome"`
			Topic   string `json:"topic"`
			Status  int    `json:"status"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if entry.Msg == "listener publish" && entry.Outcome == "role_no_source_session" && entry.Topic == topic && entry.Status == http.StatusNotFound {
			refused++
		}
	}
	return refused
}

// idleRigPublishedText is text as a role session records a message the daemon published: the
// payload it sent, text encoded as a JSON document.
func idleRigPublishedText(t *testing.T, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatalf("encode %q: %v", text, err)
	}
	return string(encoded)
}
