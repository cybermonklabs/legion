package daemon

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The Dispatch events TestAForgedDispatchEventAppliesNothing forges, stored, apply as Dispatch
// stores them, each after one read of the event by its issue and its id: a person's approval
// raises the record's cache of the root's spec to the version approved; a person's answer answers
// the root's wait on the ask; an issue.updated records its sequence, and the root's next real event
// applies. What applies is the stored event, never the delivered payload: an issue.updated whose
// stored status and sequence differ from the delivered ones records the stored ones; an envelope
// whose event_id names a stored issue.updated while its payload, dedupe_key and source_event_id
// copy a stored approval of the same root applies the issue.updated alone, under its own id, and
// the approval stays unapplied until its own envelope comes; an answer delivered as a session's and
// stored as the person's is the person's answer, and the converse is a session's close; and a
// changes request delivered as a person's with one reason and stored as a session's with another
// leaves the approval standing, as a changes request does whoever made it, and the root's architect
// is told the stored reason and maker.
func TestADispatchEventThatDispatchStoresApplies(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, sequenced, diverged, copied, changes := r.key(1), r.key(3), r.key(4), r.key(5), r.key(8)
	asked, personsAnswer, sessionsAnswer := r.key(2), r.key(6), r.key(7)
	for _, key := range []string{approved, sequenced, diverged, copied} {
		r.designRoot(key, "spec-"+key, 1)
	}
	r.designRoot(changes, "spec-"+changes, 4)
	for _, key := range []string{asked, personsAnswer, sessionsAnswer} {
		r.waitingOnAsk(key, "ask-"+key)
	}
	architect, err := claim.NewToken(r.project, changes, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	r.notices.holds(string(architect), "ses_architect")
	r.boot()

	// readOnce fails the test unless the fake was read once for event, under its own issue.
	readOnce := func(t *testing.T, event busEvent) {
		t.Helper()
		if reads := r.board.idReadsOf(event.ID); len(reads) != 1 || reads[0].Issue != event.Key {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s: the daemon applies a Dispatch event only as its read shows it", event.ID, reads, event.Key)
		}
	}

	t.Run("an artifact.approved naming a person records the approval", func(t *testing.T) {
		event := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		r.store(event)
		r.applied(event)
		if approval := r.specApproval(approved); !approvedAt(approval, 1) {
			t.Fatalf("the cached spec of %s = %s, want version 1 approved on the person's approval Dispatch stores", approved, approvalShown(approval))
		}
		readOnce(t, event)
	})

	t.Run("an ask.answered naming a person answers the root's wait", func(t *testing.T) {
		event := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		r.store(event)
		r.applied(event)
		// The handling answers the wait by the person's answer and resumes the root at once,
		// clearing the wait, so its line is the record of the answer.
		if lines := r.answeredByAsk(asked); len(lines) != 1 {
			t.Fatalf("lines %q of %s = %v, want one: the person's answer Dispatch stores answers the wait", answeredByAskLine, asked, lines)
		}
		readOnce(t, event)
	})

	t.Run("an issue.updated records the stored sequence and the next real event applies", func(t *testing.T) {
		event := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(event)
		r.applied(event)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 2 {
			t.Fatalf("%s's recorded sequence = %d, want the stored event's 2", sequenced, root.LastDispatchSeq)
		}
		readOnce(t, event)
		next := r.issueUpdated(sequenced, "in_progress", 3)
		r.store(next)
		r.applied(next)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 3 {
			t.Fatalf("%s's recorded sequence after its next real event = %d, want 3", sequenced, root.LastDispatchSeq)
		}
	})

	t.Run("an issue.updated whose stored status and sequence differ from the delivered ones", func(t *testing.T) {
		event := r.issueUpdated(diverged, "in_progress", 5)
		r.store(event)
		delivered := event.with(map[string]any{"status": "backlog", "last_seq": 9})
		delivered.Seq = 9
		r.handled(r.publish(delivered))
		if root := r.recorded(diverged); root.LastDispatchSeq != 5 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want the stored 5 and in_progress, not the delivered 9 and backlog", diverged, root.LastDispatchSeq, root.DispatchStatus)
		}
		if !r.processed(event.ID) {
			t.Fatalf("processed_events holds no dispatch-%d, want the stored event recorded under its id", event.ID)
		}
		readOnce(t, event)
	})

	t.Run("a copied payload under a stored id applies the stored event of that id", func(t *testing.T) {
		// B, an issue.updated of the root with a status and a sequence of its own, and A, the
		// person's approval of its spec, both stored.
		b := r.issueUpdated(copied, "in_progress", 2)
		a := r.approval(copied, "spec-"+copied, 1, 3, busPerson)
		r.store(b)
		r.store(a)
		// Only event_id names B: the dedupe_key and the source_event_id are A's, and the payload is
		// A's whole event, its id among it. No Nats-Msg-Id, so the stream keeps A's own envelope
		// later.
		subject := dispatchSubject(copied, a.Type)
		envelope := dispatchEnvelope(subject, a.ID, a.raw())
		envelope["event_id"] = fmt.Sprintf("dispatch-%d", b.ID)
		envelope["trace_id"] = envelope["event_id"]
		r.handled(r.publishEnvelope(subject, envelope))
		if approval := r.specApproval(copied); approval.Approved() {
			t.Fatalf("the cached spec of %s = %s, want no version approved: the envelope names B, an issue.updated, whatever its payload copies", copied, approvalShown(approval))
		}
		if r.processed(a.ID) {
			t.Fatalf("processed_events holds dispatch-%d, A's, want it free for A's own envelope", a.ID)
		}
		if root := r.recorded(copied); root.LastDispatchSeq != 2 || !r.processed(b.ID) {
			t.Fatalf("%s's recorded sequence = %d, dispatch-%d recorded %t; want B's 2, recorded under its id", copied, root.LastDispatchSeq, b.ID, r.processed(b.ID))
		}
		if reads := r.board.idReadsOf(b.ID); len(reads) != 1 || reads[0].Issue != copied {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s", b.ID, reads, copied)
		}
		r.applied(a)
		if approval := r.specApproval(copied); !approvedAt(approval, 1) {
			t.Fatalf("the cached spec of %s after A's own envelope = %s, want version 1 approved", copied, approvalShown(approval))
		}
	})

	t.Run("an answer delivered as a session's and stored as the person's", func(t *testing.T) {
		event := r.askAnswered(personsAnswer, "ask-"+personsAnswer, 2, busPerson)
		r.store(event)
		delivered := event
		delivered.Actor = busSession
		r.handled(r.publish(delivered))
		ask := r.rootAsk(personsAnswer, "ask-"+personsAnswer)
		if lines := r.answeredByAsk(personsAnswer); ask.PersonAnswerSeq != 2 || len(lines) != 1 {
			t.Fatalf("%s's ask has person_answer_seq %d, and lines %q = %v; want the stored person's answer at 2, answering the wait by the ask",
				personsAnswer, ask.PersonAnswerSeq, answeredByAskLine, lines)
		}
		readOnce(t, event)
	})

	t.Run("an answer delivered as the person's and stored as a session's", func(t *testing.T) {
		event := r.askAnswered(sessionsAnswer, "ask-"+sessionsAnswer, 2, busSession)
		r.store(event)
		delivered := event
		delivered.Actor = busPerson
		r.handled(r.publish(delivered))
		ask := r.rootAsk(sessionsAnswer, "ask-"+sessionsAnswer)
		closed := r.lines(questionLeftLine, map[string]any{"issue": sessionsAnswer, "ask": "ask-" + sessionsAnswer, "left_by": string(record.AnsweredByClosed)})
		if ask.PersonAnswerSeq != 0 || len(closed) != 1 {
			t.Fatalf("%s's ask has person_answer_seq %d, and lines %q = %v; want no person's answer, the session's close of the last question answering the wait",
				sessionsAnswer, ask.PersonAnswerSeq, questionLeftLine, closed)
		}
		readOnce(t, event)
	})

	t.Run("a changes request delivered as a person's and stored as a session's", func(t *testing.T) {
		opened := r.approval(changes, "spec-"+changes, 4, 2, busPerson)
		r.store(opened)
		r.applied(opened)
		if approval := r.specApproval(changes); !approvedAt(approval, 4) {
			t.Fatalf("the cached spec of %s = %s, want version 4 approved by the person before the changes request", changes, approvalShown(approval))
		}
		stored := r.event(changes, "artifact.changes_requested", 3, busSession, reviewPayload("spec-"+changes, 4, busSession)).with(map[string]any{"reason": "stored"})
		r.store(stored)
		delivered := stored.with(map[string]any{"reason": "delivered", "actor": busPerson})
		delivered.Actor = busPerson
		r.handled(r.publish(delivered))
		if approval := r.specApproval(changes); !approvedAt(approval, 4) {
			t.Fatalf("the cached spec of %s = %s, want version 4 still approved: a changes request lowers no approval", changes, approvalShown(approval))
		}
		var told map[string]any
		testwait.Eventually(t, "the root architect's design-changes-requested notice", func() bool {
			for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
				var payload map[string]any
				if err := json.Unmarshal([]byte(published.Payload), &payload); err == nil && payload["kind"] == "design-changes-requested" {
					told = payload
					return true
				}
			}
			return false
		})
		if told["reason"] != "stored" || told["actor"] != actorName(busSession) {
			t.Fatalf("the notice told = reason %q actor %q, want the stored reason %q and maker %q", told["reason"], told["actor"], "stored", actorName(busSession))
		}
		readOnce(t, stored)
	})
}

// answeredByAskLine is the workflow's line of a root's wait answered by the person's answer of the
// ask it waits on (record.AnsweredByAsk), and questionLeftLine its line of a wait whose last
// question left the person by another's act, a session's close among them
// (record.AnsweredByClosed).
const (
	answeredByAskLine = "workflow: an architect ask was answered"
	questionLeftLine  = "workflow: a question of a root's wait left the person, and nothing else is with them"
)

// answeredByAsk is every line of key's wait on ask-<key> answered by the person's answer.
func (r *busRig) answeredByAsk(key string) []map[string]any {
	return r.lines(answeredByAskLine, map[string]any{"issue": key, "ask": "ask-" + key})
}
