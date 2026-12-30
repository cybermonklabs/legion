package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const idleRigExitedArchitect = "exited-architect"

const (
	idleRigRoleLapsed    = roleholder.HolderLapsed
	idleRigRoleUnclaimed = roleholder.Unclaimed
)

type idleRigRoleAnswer struct {
	EventID     string `json:"event_id"`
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
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{},
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue(idleRigExitedArchitect)
			r.board.retainStatusChange(issue.key, 1, "in_progress", "", true)
		},
	}, idleRigSeed{name: idleRigExitedArchitect, roles: []claim.Role{claim.RoleArchitect}})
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
	if _, err := rig.pool.Exec(t.Context(), `
		create table observed_wake_starts (id bigint not null, issue text not null, payload jsonb not null);
		create function observe_wake_start() returns trigger language plpgsql as $$
		begin
			if new.kind = 'supervise' and new.payload->>'op' = 'start' and new.payload->>'wakeKind' <> '' then
				insert into observed_wake_starts values (new.id, new.issue, new.payload);
			end if;
			return new;
		end
		$$;
		create trigger observe_wake_start after insert on outbox
		for each row execute function observe_wake_start()`); err != nil {
		t.Fatalf("observe starts as their outbox rows are written: %v", err)
	}

	message := "a decision for the root architect whose own exit ended its session"
	status, published := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "exited-architect-1",
	})
	accepted := idleRigRoleAnswerOf(t, published)
	if status != http.StatusAccepted || !accepted.Kept || accepted.EventID == "" ||
		(accepted.KeptReason != idleRigRoleLapsed && accepted.KeptReason != idleRigRoleUnclaimed) {
		t.Fatalf("the message's publish answered %d %s, want 202 kept for %q or %q: no live session holds the role",
			status, published, idleRigRoleLapsed, idleRigRoleUnclaimed)
	}
	rig.awaitResumed(architect, 2)
	if got := rig.api.claim(token).Session; got != held.Session {
		t.Errorf("the woken root architect of %s runs session %q, want the session it kept, %q", issue.key, got, held.Session)
	}
	idleRigDeliveredOnce(t, rig, architect, message)
	var executed int64
	if err := rig.pool.QueryRow(t.Context(), `select last_start_row from claims where token = $1`, token).Scan(&executed); err != nil {
		t.Fatalf("read the start row recorded by the woken architect: %v", err)
	}
	var count int
	var startID int64
	var payload json.RawMessage
	if err := rig.pool.QueryRow(t.Context(), `select count(*), coalesce(max(id), 0)
		from observed_wake_starts where issue = $1 and payload->>'role' = 'architect'`, issue.key).Scan(&count, &startID); err != nil {
		t.Fatalf("read starts of the woken architect: %v", err)
	}
	if count != 1 || startID != executed {
		t.Fatalf("observed %d start rows ending at %d for %s; the woken architect records %d",
			count, startID, token, executed)
	}
	if err := rig.pool.QueryRow(t.Context(), `select payload from observed_wake_starts where id = $1`, startID).Scan(&payload); err != nil {
		t.Fatalf("read the executed start that woke the architect: %v", err)
	}
	requireWakeDeliveryID(t, payload, accepted.EventID)
}

func requireWakeDeliveryID(t *testing.T, payload json.RawMessage, want string) {
	t.Helper()
	var start struct {
		WakeDeliveryID string `json:"wakeDeliveryId"`
	}
	if err := json.Unmarshal(payload, &start); err != nil {
		t.Fatalf("read the start's delivery identity: %v", err)
	}
	if start.WakeDeliveryID != want {
		t.Fatalf("the retained delivery %q and the architect start both exist, but the start carries %q", want, start.WakeDeliveryID)
	}
}
