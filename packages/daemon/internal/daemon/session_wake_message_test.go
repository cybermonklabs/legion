package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const idleRigExitedArchitect = "exited-architect"

const (
	idleRigRoleLapsed    = roleholder.HolderLapsed
	idleRigRoleUnclaimed = roleholder.Unclaimed
)

type idleRigRoleAnswer struct {
	Kept        bool   `json:"kept"`
	KeptReason  string `json:"kept_reason"`
	KeptUntil   int64  `json:"kept_until"`
	Reason      string `json:"reason"`
	Holder      string `json:"holder"`
	HolderState string `json:"holder_state"`
}

func idleRigRoleAnswerOf(t *testing.T, body string) idleRigRoleAnswer {
	t.Helper()
	var answer idleRigRoleAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the role publish's answer %q: %v", body, err)
	}
	return answer
}

type idleRigSendAnswer struct {
	State          string `json:"state"`
	RecipientState string `json:"recipient_state"`
	LastSeen       int64  `json:"last_seen"`
}

func idleRigSendAnswerOf(t *testing.T, body string) idleRigSendAnswer {
	t.Helper()
	var answer idleRigSendAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the send's answer %q: %v", body, err)
	}
	return answer
}

func idleRigTexts(messages []idleRigMessage) []string {
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		texts = append(texts, message.Text)
	}
	return texts
}

func (r *idleWakeRig) session(issue idleRigIssue) string {
	r.t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	if seen.Session == "" {
		r.t.Fatalf("%s's role process has registered no session", issue.key)
	}
	return seen.Session
}

func (r *idleWakeRig) startArchitect(issue idleRigIssue) idleRigIssue {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	architect := issue
	architect.role = claim.RoleArchitect
	r.awaitResumed(architect, 1)
	return architect
}

func (r *idleWakeRig) awaitNoLiveRoleHolder(role string) {
	r.t.Helper()
	lookup := notify.New(r.listener.url, "")
	var last string
	idleRigEventually(r.t, "the listener reading no live holder of role "+role, func() bool {
		holder, err := lookup.RoleHolder(r.t.Context(), role)
		last = fmt.Sprintf("holder %q, state %q, error %v", holder.Session, holder.State, err)
		return err == nil && (holder.Session == "" || holder.State != notify.StateLive)
	})
	r.t.Logf("the listener reads no live holder of role %s (%s)", role, last)
}

func idleRigDeliveredOnce(t *testing.T, rig *idleWakeRig, issue idleRigIssue, message string) {
	t.Helper()
	recorded := func(text string) int {
		return idleRigCount(rig.agents.messages(issue.key, string(issue.role)), text)
	}
	idleRigEventually(t, "the message reaching the woken session of "+issue.key, func() bool {
		return recorded(message) >= 1
	})
	after := fmt.Sprintf("the rig's next message to %s, its %dth", issue.key,
		len(rig.agents.messages(issue.key, string(issue.role))))
	status, body := rig.listener.send(map[string]any{
		"target_session": rig.session(issue), "message": after,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": after,
	})
	if status != http.StatusOK {
		t.Fatalf("the message sent to the session of %s after %q answered %d %s, want 200",
			issue.key, message, status, body)
	}
	idleRigSendAnswerOf(t, body)
	idleRigEventually(t, "the message sent to "+issue.key+" after the one its wake was for", func() bool {
		return recorded(after) >= 1
	})
	if got := recorded(message); got != 1 {
		t.Fatalf("the woken session of %s recorded the message %d times for the one attempt the listener accepted, want once: %v",
			issue.key, got, idleRigTexts(rig.agents.messages(issue.key, string(issue.role))))
	}
}

func TestAMessageToARootArchitectWhoseOwnExitEndedItsSessionWakesItAndReachesIt(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}}, nil, idleRigExitedArchitect)
	issue := rig.issue(idleRigExitedArchitect)
	architect := rig.startArchitect(issue)
	token := rig.token(architect)
	held := rig.api.claim(token)
	process := rig.agents.role(architect.key, string(claim.RoleArchitect))
	exit := claim.ExitRequest{ClaimToken: token, SessionID: process.Session, Secret: process.Secret,
		Generation: held.Generation, Reason: "the agent ended its session"}
	if status, answer := rig.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		t.Fatalf("the architect's exit answered %d %s, want 204", status, answer)
	}
	idleRigEventually(t, "the root architect of "+issue.key+" queued with its session kept after its own exit", func() bool {
		c := rig.api.claim(token)
		return claimHeldIn(c, supervise.StateQueued, nil) && c.Session == held.Session && c.Locator == nil
	})
	rig.awaitNoLiveRoleHolder(string(token))

	message := "a decision for the root architect whose own exit ended its session"
	status, published := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "exited-architect-1",
	})
	if answer := idleRigRoleAnswerOf(t, published); status != http.StatusAccepted || !answer.Kept ||
		(answer.KeptReason != idleRigRoleLapsed && answer.KeptReason != idleRigRoleUnclaimed) {
		t.Fatalf("the message's publish answered %d %s, want 202 kept for %q or %q: no live session holds the role",
			status, published, idleRigRoleLapsed, idleRigRoleUnclaimed)
	}
	rig.awaitResumed(architect, 2)
	if got := rig.api.claim(token).Session; got != held.Session {
		t.Errorf("the woken root architect of %s runs session %q, want the session it kept, %q", issue.key, got, held.Session)
	}
	idleRigDeliveredOnce(t, rig, architect, message)
}

func TestAGeneratedRetrosFindingReachesItsRootArchitectAfterVerifiedClose(t *testing.T) {
	t.Parallel()
	const name, task, serves = "late-retro", "generated/retro/1/default/build", "default/build"
	ctx := t.Context()
	var st *store.Store
	var attempt string
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{},
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue(name)
			st = openOutboxStore(t, r.pool)
			pull := dispatch.WorkflowPull{Repository: liveRepo, Number: idleRigPullNumber(issue.key), Head: idleRigHead(issue.key)}
			attempt = r.tasks.giveDefinition(ctx, st, issue.key, dispatch.WorkflowTask{
				ID: task, BlockID: task, Role: string(claim.RoleRetro), Type: "review", Agent: string(claim.RoleRetro),
				Repository: pull.Repository, PullRequest: pull.Number,
			}, &pull, 1)
		},
	}, idleRigSeed{name: name, roles: []claim.Role{claim.RoleRetro}, withoutTask: true,
		plan: &idleRigPlan{TakeTurn: true, HoldTurn: true}})
	issue := rig.issue(name)
	retroToken := rig.token(issue)
	readRetro := func() supervise.Claim {
		c, found, err := st.ClaimOfProject(ctx, rig.project, retroToken)
		if err != nil || !found {
			t.Fatalf("read the generated retro claim: found %t, %v", found, err)
		}
		return c
	}
	testwait.WithinPolling(t, 45*time.Second, testwait.Poll, "the generated retro's bound turn to start", func() bool {
		c := readRetro()
		return c.State == supervise.StateWorking && c.Pending != nil && c.Pending.TaskLaunch != nil &&
			c.Pending.TaskLaunch.Task == task && c.Pending.TaskLaunch.Attempt == attempt
	})
	retro := readRetro()
	architect := rig.startArchitect(issue)
	token := rig.token(architect)
	process := rig.agents.role(architect.key, string(architect.role))
	session := process.Session
	stopped := func() bool {
		c := rig.api.claim(token)
		return claimHeldIn(c, supervise.StateQueued, nil) && c.Session == session && c.Locator == nil
	}
	stream, err := rig.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	keepFinding := func(finding, key string) uint64 {
		t.Helper()
		rig.awaitNoLiveRoleHolder(string(token))
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		status, body := rig.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + string(token), "message": finding,
			"source": "agent", "source_session": retro.Session, "idempotency_key": key,
		})
		if answer := idleRigRoleAnswerOf(t, body); status != http.StatusAccepted || !answer.Kept {
			t.Fatalf("the retro's role publish answered %d %s, want HTTP 202 and a kept message", status, body)
		}
		next := info.State.LastSeq + 1
		var wake uint64
		testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "Envoy to store the role wake for "+finding, func() bool {
			message, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject("notifications.legion.wake"))
			if err != nil {
				return false
			}
			next = message.Sequence + 1
			report, ok := decodeWakeReport(message.Data)
			if !ok || !report.Kept || report.Kind != "role_message" || report.Role != string(token) {
				return false
			}
			wake = message.Sequence
			return true
		})
		return wake
	}
	awaitWakeAck := func(finding string, wake uint64) {
		t.Helper()
		testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon to acknowledge the kept finding's role wake", func() bool {
			return wakeAcked(ctx, rig.js, rig.cfg.Project, wake)
		})
		t.Logf("Envoy kept %q and the daemon acknowledged its wake at stream sequence %d", finding, wake)
	}

	held := rig.api.claim(token)
	exit := claim.ExitRequest{ClaimToken: token, SessionID: session, Secret: process.Secret, Generation: held.Generation,
		Reason: "the agent ended its session"}
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		t.Fatalf("the architect's exit answered %d %s, want HTTP 204", status, body)
	}
	idleRigEventually(t, "the architect's session stopped while the issue is open", stopped)
	const control = "Before Close, the retro found that an example is missing."
	awaitWakeAck(control, keepFinding(control, "retro-before-verified-close"))
	idleRigDeliveredOnce(t, rig, architect, control)
	if resumed := rig.session(architect); resumed != session {
		t.Fatalf("the before-Close finding reached architect session %q, want the session that exited %q", resumed, session)
	}

	client := dispatch.New(rig.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	snapshot, err := client.WorkflowSnapshot(ctx, issue.key)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Tasks) != 1 || len(snapshot.Attempts) != 1 || snapshot.Tasks[0].Key != task ||
		snapshot.Attempts[0].ID != attempt || snapshot.Attempts[0].Report != nil {
		t.Fatalf("before Close, Dispatch must hold the unreported generated retro; tasks %+v, attempts %+v", snapshot.Tasks, snapshot.Attempts)
	}
	launches := snapshot.Attempts[0].Launches
	if len(launches) != 1 || launches[0].Session != retro.Session || launches[0].EndedAt != nil || launches[0].Retired {
		t.Fatalf("before Close, Dispatch must hold the retro's live session %s; launches %+v", retro.Session, launches)
	}
	snapshot.Tasks[0].Role, snapshot.Tasks[0].Serves = string(claim.RoleRetro), new(serves)
	now := time.Now().UTC().Truncate(time.Microsecond)
	revision, event, id := rig.board.storeNextOf(issue.key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": issue.key, "project": rig.cfg.Project, "seq": seq, "type": "issue.closed", "notify": true, "created_at": now,
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(rig.cfg.Project)},
			"payload": map[string]any{"key": issue.key, "status": record.DoneStatus, "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": now,
				"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}},
		}
	})
	snapshot.Status, snapshot.Open, snapshot.Revision = record.DoneStatus, false, revision
	rig.board.showWorkflow(issue.key, snapshot)
	rig.board.show(issue.key, record.DoneStatus)
	rig.publish("notifications.dispatch.issue."+issue.key+".issue.closed", "dispatch", id, string(event))
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "verified Close to stop the architect", func() bool {
		root, err := store.ReadOnly(ctx, rig.pool, "verified Close of the retro's issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return rig.records.Issue(ctx, tx, issue.key)
		})
		if err != nil {
			t.Fatal(err)
		}
		return root != nil && root.VerifiedClosedRoot() && root.ClosedOnChecksAt.Equal(now) && stopped()
	})
	survivor := readRetro()
	if held, err := st.TaskProcessHeld(ctx, survivor); err != nil || !held || survivor.State != supervise.StateWorking ||
		survivor.Session != retro.Session || survivor.Generation != retro.Generation ||
		survivor.Pending == nil || survivor.Pending.ID != retro.Pending.ID {
		t.Fatalf("verified Close did not keep the retro's original bound turn: state %s, session %s, held %t, error %v",
			survivor.State, survivor.Session, held, err)
	}

	const late = "After verified Close, the retro found a second missing example."
	awaitWakeAck(late, keepFinding(late, "retro-after-verified-close"))
	count := func() int { return idleRigCount(rig.agents.messages(architect.key, string(architect.role)), late) }
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool { return count() > 0 }) {
		t.Fatalf("the root architect received the late finding %d times after Envoy kept it and the daemon acknowledged its wake, want 1 (architect state %s)",
			count(), rig.api.claim(token).State)
	}
	idleRigDeliveredOnce(t, rig, architect, late)
	if resumed := rig.session(architect); resumed != session {
		t.Fatalf("the late finding reached architect session %q, want the session stopped by Close %q", resumed, session)
	}

	retroProcess := rig.agents.role(issue.key, string(issue.role))
	const retroExitReason = "the retained retro ended its session after Close"
	retroExit := claim.ExitRequest{ClaimToken: retroToken, SessionID: retro.Session, Secret: retroProcess.Secret,
		Generation: retro.Generation, Reason: retroExitReason}
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/claims/exit", retroExit, false); status != http.StatusNoContent {
		t.Fatalf("the retained retro's exit answered %d %s, want HTTP 204", status, body)
	}
	idleRigEventually(t, "the retained retro's exit to be recorded on its claim", func() bool {
		ended := readRetro()
		return ended.State == supervise.StateQueued && ended.Locator == nil && ended.Session == retro.Session &&
			ended.EndCause.Kind == supervise.EndVoluntaryExit && ended.EndCause.Generation == retro.Generation &&
			ended.EndCause.Reason == retroExitReason
	})
	revision, event, id = rig.board.storeNextOf(issue.key, func(seq int64) map[string]any {
		return idleRigTaskChanged(rig.cfg.Project, issue.key, seq, task)
	})
	snapshot.Revision = revision
	rig.board.showWorkflow(issue.key, snapshot)
	rig.publish("notifications.dispatch.issue."+issue.key+"."+report.TaskChangedEvent, "dispatch", id, string(event))
	var endedAt time.Time
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the original retro launch to record its end", func() bool {
		launch, err := st.ReadTaskLaunch(ctx, *retro.Pending.TaskLaunch, retro.Pending.TaskLaunchProof.TeamRun)
		if err != nil {
			t.Fatalf("read the original retro launch after its exit: %v", err)
		}
		if launch.TaskLaunchProof != retro.Pending.TaskLaunchProof || launch.Session != retro.Session ||
			launch.ProcessGeneration != retro.Generation {
			t.Fatalf("the original retro launch changed identity after exit: %+v", launch)
		}
		if launch.EndedAt == nil {
			return false
		}
		endedAt = *launch.EndedAt
		return true
	})
	if !endedAt.After(now) {
		t.Fatalf("the retained retro ended at %s, want an end after verified Close at %s", endedAt, now)
	}
	t.Logf("the original retro launch %d for session %s recorded its voluntary exit at %s",
		retro.Pending.TaskLaunch.Launch, retro.Session, endedAt)

	process = rig.agents.role(architect.key, string(architect.role))
	exit.Secret, exit.Generation = process.Secret, rig.api.claim(token).Generation
	if status, body := rig.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		t.Fatalf("the resumed architect's exit answered %d %s, want HTTP 204", status, body)
	}
	idleRigEventually(t, "the resumed architect's session to stop before daemon shutdown", stopped)
	rig.stopDaemon()

	const afterEnd = "After the retro ended, its final finding was that a third example is missing."
	const afterEndKey = "retro-after-recorded-end-during-daemon-stop"
	if publishAt := time.Now(); !publishAt.After(endedAt) || !publishAt.Before(endedAt.Add(time.Hour)) {
		t.Fatalf("publish at %s must be within one hour after the original retro's recorded end at %s", publishAt, endedAt)
	}
	wake := keepFinding(afterEnd, afterEndKey)
	if wakeAcked(ctx, rig.js, rig.cfg.Project, wake) {
		t.Fatalf("the daemon acknowledged the kept wake at stream sequence %d before restart", wake)
	}
	if got := idleRigCount(rig.agents.messages(architect.key, string(architect.role)), afterEnd); got != 0 {
		t.Fatalf("the stopped architect received the post-end finding %d times before daemon restart, want zero", got)
	}

	rig.boot()
	awaitWakeAck(afterEnd, wake)
	idleRigDeliveredOnce(t, rig, architect, afterEnd)
	messages := rig.agents.messages(architect.key, string(architect.role))
	for _, finding := range []string{control, late, afterEnd} {
		count := 0
		for _, message := range messages {
			if message.Text != finding {
				continue
			}
			count++
			if message.Session != session {
				t.Fatalf("the finding %q reached architect session %q, want the original session %q", finding, message.Session, session)
			}
		}
		if count != 1 {
			t.Fatalf("after restart the root architect recorded %q %d times, want once: %v", finding, count, idleRigTexts(messages))
		}
	}
}
