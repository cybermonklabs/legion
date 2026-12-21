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
// opens the gated root's step; a person's answer answers the root's wait on the ask; an
// issue.updated records its sequence, and the root's next real event applies. What applies is the
// stored event, never the delivered payload: an issue.updated whose stored status and sequence
// differ from the delivered ones records the stored ones; an envelope whose event_id names a
// stored issue.updated while its payload, dedupe_key and source_event_id copy a stored approval of
// the same root applies the issue.updated alone, under its own id, and the approval stays
// unapplied until its own envelope comes; an answer delivered as a session's and stored as the
// person's is the person's answer, and the converse is a session's close; and a changes request
// delivered as a person's with one reason and stored as a session's with another closes the step,
// as a changes request on the approved version does whoever made it, and Envoy stores the notice
// with the stored reason and maker for the root's architect.
//
// The roots' gate seeds run at boot, while the fake shows each document with no review, and from
// then on the fake holds every read of the gated roots' documents.
func TestADispatchEventThatDispatchStoresApplies(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, sequenced, diverged, copied, changes := r.key(1), r.key(3), r.key(4), r.key(5), r.key(8)
	asked, personsAnswer, sessionsAnswer := r.key(2), r.key(6), r.key(7)
	gated := []string{approved, sequenced, diverged, copied}
	for _, key := range gated {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.gatedRoot(changes, "spec-"+changes, 4)
	gated = append(gated, changes)
	for _, key := range []string{asked, personsAnswer, sessionsAnswer} {
		r.waitingOnAsk(key, "ask-"+key)
	}
	architect, err := claim.NewToken(r.project, changes, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	// Envoy's holder lookup alone does not make an architect eligible for a notice.
	r.architectClaim(changes)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, gated...)
	r.notices.holds(string(architect), r.registerArchitect(changes).session)
	for _, key := range gated {
		r.board.holdDocument("spec-" + key)
	}

	// readOnce fails the test unless the fake was read once for event, under its own issue.
	readOnce := func(t *testing.T, event busEvent) {
		t.Helper()
		if reads := r.board.idReadsOf(event.ID); len(reads) != 1 || reads[0].Issue != event.Key {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s: the daemon applies a Dispatch event only as its read shows it", event.ID, reads, event.Key)
		}
	}

	t.Run("an artifact.approved naming a person opens the gate", func(t *testing.T) {
		event := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		r.store(event)
		r.applied(event)
		if gate := r.gate(approved); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it open on the person's approval Dispatch stores", approved, gateShown(gate))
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
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: the envelope names B, an issue.updated, whatever its payload copies", copied, gateShown(gate))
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
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after A's own envelope = %s, want it open", copied, gateShown(gate))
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
		closed := r.lines(itemLeftLine, map[string]any{"issue": sessionsAnswer, "ask": "ask-" + sessionsAnswer, "left_by": string(record.AnsweredByClosed)})
		if ask.PersonAnswerSeq != 0 || len(closed) != 1 {
			t.Fatalf("%s's ask has person_answer_seq %d, and lines %q = %v; want no person's answer, the session's close of the last question answering the wait",
				sessionsAnswer, ask.PersonAnswerSeq, itemLeftLine, closed)
		}
		readOnce(t, event)
	})

	t.Run("a changes request delivered as a person's and stored as a session's", func(t *testing.T) {
		opened := r.approval(changes, "spec-"+changes, 4, 2, busPerson)
		r.store(opened)
		r.applied(opened)
		if gate := r.gate(changes); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it open on the person's approval of version 4 before the changes request", changes, gateShown(gate))
		}
		stored := r.event(changes, "artifact.changes_requested", 3, busSession, reviewPayload("spec-"+changes, 4, busSession)).with(map[string]any{"reason": "stored"})
		r.store(stored)
		delivered := stored.with(map[string]any{"reason": "delivered", "actor": busPerson})
		delivered.Actor = busPerson
		r.handled(r.publish(delivered))
		if gate := r.gate(changes); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed by the changes request on its approved version", changes, gateShown(gate))
		}
		if lines := r.lines("workflow: design gate closed", map[string]any{"issue": changes}); len(lines) != 1 {
			t.Fatalf("design gate closed lines of %s = %v, want one", changes, lines)
		}
		var told map[string]any
		testwait.Eventually(t, "Envoy to store the design-changes-requested notice for the root architect", func() bool {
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
// ask it waits on (record.AnsweredByAsk), and itemLeftLine its line of a wait whose last item left
// the person by another's act, a session's close among them (record.AnsweredByClosed).
const (
	answeredByAskLine = "workflow: an architect ask was answered"
	itemLeftLine      = "workflow: an item of a root's wait left the person, and nothing else is with them"
)

// answeredByAsk is every line of key's wait on ask-<key> answered by the person's answer.
func (r *busRig) answeredByAsk(key string) []map[string]any {
	return r.lines(answeredByAskLine, map[string]any{"issue": key, "ask": "ask-" + key})
}
