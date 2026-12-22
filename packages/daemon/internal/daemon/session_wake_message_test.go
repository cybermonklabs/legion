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

// idleRigExitedArchitect is the issue of the rig below: its root architect reports its own exit,
// and a message to its role topic starts it again.
const idleRigExitedArchitect = "exited-architect"

// The holder states a role publish's answer names for a role no live session holds: one whose
// session's record is gone while its role claim still stands, and one no claim names any more,
// once the listener's role reaper has freed it (idleRigListener.freeClaims). Both answers of a
// role publish carry these words, the 202's kept_reason and the 404's reason.
const (
	idleRigRoleLapsed    = roleholder.HolderLapsed
	idleRigRoleUnclaimed = roleholder.Unclaimed
)

// idleRigRoleAnswer is what a role publish's answer says about the keep and the holder: the 202's
// own kept, kept_reason and kept_until (listenerwire.PublishResponse), the 404's reason
// (listenerwire.RoleRefusal), which names the same holder states in the same words, and the holder
// and holder_state both carry for a holder the claim names.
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

// idleRigSendAnswer is what a send's answer says of its target: the state the listener found it
// in, its recipient state and its last registration (Unix ms).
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

// idleRigTexts is what a failure prints of the messages a role recorded.
func idleRigTexts(messages []idleRigMessage) []string {
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		texts = append(texts, message.Text)
	}
	return texts
}

// session is the session id the issue's role process registered.
func (r *idleWakeRig) session(issue idleRigIssue) string {
	r.t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	if seen.Session == "" {
		r.t.Fatalf("%s's role process has registered no session", issue.key)
	}
	return seen.Session
}

// startArchitect starts the root architect of issue, a tree root of the rig, as admission's
// promotion starts a tree's architect: a plain start of the role, which the outbox runs by
// creating the claim and spawning it in the issue's pod, where podReady starts its launcher. It
// waits for the architect's process to register and its claim to be live, and answers the
// architect as the rig's waits read a role.
func (r *idleWakeRig) startArchitect(issue idleRigIssue) idleRigIssue {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	architect := issue
	architect.role = claim.RoleArchitect
	r.awaitResumed(architect, 1)
	return architect
}

// idleRigDeliveredOnce waits for message to reach the woken session of issue's role, then sends
// that session a message of its own and waits for that one too, and then requires message to have
// reached the session once: the second message is read after the first in the session's own
// consumer, so a second copy of the first would have been recorded by then. It is an observation
// of the rig's own delivery rather than a guess at how long one takes.
func idleRigDeliveredOnce(t *testing.T, rig *idleWakeRig, issue idleRigIssue, message string) {
	t.Helper()
	recorded := func(text string) int {
		return idleRigCount(rig.agents.messages(issue.key, string(issue.role)), text)
	}
	idleRigEventually(t, "the message reaching the woken session of "+issue.key, func() bool {
		return recorded(message) >= 1
	})
	// The text is the session's own message count, which only grows, so each of this row's
	// deliveries is followed by a message of its own and no wait here is answered by an earlier
	// one. It holds none of the message's own words, which idleRigCount matches on.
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
	// The send's answer is read, so an answer that does not decode fails the row.
	idleRigSendAnswerOf(t, body)
	idleRigEventually(t, "the message sent to "+issue.key+" after the one its wake was for", func() bool {
		return recorded(after) >= 1
	})
	if got := recorded(message); got != 1 {
		t.Fatalf("the woken session of %s recorded the message %d times for the one attempt the listener accepted, want once: %v",
			issue.key, got, idleRigTexts(rig.agents.messages(issue.key, string(issue.role))))
	}
}

// On the acceptance rig of INFRA-945 (idle_rig_test.go says where each part comes from): a tree
// root's architect runs, and its process reports its own exit (POST /legion/v1/claims/exit, as
// pi-legion reports it with the registration's secret), which ends its session and leaves its claim
// queued with that session kept (supervise's exit). A message published to the root architect's
// role topic, which no live session holds, is kept and its wake reported: the daemon starts the
// architect again in the session it kept (workflow's sessionWake), and the woken process gets the
// message once, through the real listener. The rig runs on the wall clock: the architect's launch
// into the issue's pod waits for the implementer's session load to settle (supervise's pod start
// gate, podLoadSettle), a timer the rig's still clock never fires.
//
// The control: with sessionWake taken away from the listener's wake, the message marks the claim
// and starts nothing, and the wait for the woken session never ends.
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

	message := "a decision for the root architect whose own exit ended its session"
	status, published := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "exited-architect-1",
	})
	// The exit ended the process, so the role's claim on the listener names a lapsed holder, or none
	// once the listener's reaper freed it; either way the message is kept.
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
