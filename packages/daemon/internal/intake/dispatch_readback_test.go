package intake

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A delivered Dispatch fact applies as Dispatch stores the event of its envelope's id, decoded as a
// delivered event is, with its stored type, actor, sequence and payload, and none of the delivered
// payload's (R1 of dispatch://INFRA-6845), recorded under that id. The preparers take the stored
// fact, after the one read, and the stored type decides which preparer runs: the consumer picks
// each by the fact's concrete type. The rig's PrepareRepository hands the issue on with
// PreparedAgainst set to a repository neither the envelope nor the stored event holds, so the fact
// applied is shown to be the one the preparer handed on. Not stored, nothing is prepared. A stored
// event that decodes to no fact is acknowledged with nothing prepared, applied or recorded; one that
// does not decode is a failed handling, naked, with its open failure, and read again when it comes
// again.
func TestADispatchEnvelopeAppliesTheEventDispatchStoresUnderItsID(t *testing.T) {
	t.Parallel()
	const marker = "acme/prepared-against"
	for _, row := range []struct {
		name string
		// pair is the captured pair the delivery is of.
		pair string
		// delivered is the envelope delivered, nil for the captured one.
		delivered func(t *testing.T, pair capturedPair) []byte
		// stored is the event the feed stores under the envelope's id.
		stored func(t *testing.T, pair capturedPair) []byte
		// actor is the actor the fact applied carries, for a row about who made the event.
		actor *dispatch.Actor
	}{
		{name: "an issue.updated stored with another status and sequence", pair: "issue-updated", stored: storedBacklog},
		{name: "an artifact.approved whose id Dispatch stores as an issue.updated of the same issue", pair: "artifact-approved-person",
			stored: func(t *testing.T, pair capturedPair) []byte {
				updated := readBackPair(t, "issue-updated")
				return editedJSON(t, updated.event, func(event map[string]any) {
					event["id"], event["issue_key"], event["seq"] = pair.id, pair.key, pair.seq+100
					object(t, event, "payload")["key"] = pair.key
				})
			}},
		{name: "an approval delivered as a session's and stored as a person's", pair: "artifact-approved-person",
			delivered: func(t *testing.T, pair capturedPair) []byte {
				return editedEnvelope(t, pair.envelope, func(event map[string]any) { event["actor"] = sessionActor(otherSession) })
			},
			stored: func(_ *testing.T, pair capturedPair) []byte { return pair.event },
			actor:  &dispatch.Actor{Kind: "user", ID: "smoke"}},
		{name: "an approval delivered as a person's and stored as a session's", pair: "artifact-approved-person",
			stored: func(t *testing.T, pair capturedPair) []byte {
				return editedJSON(t, pair.event, func(event map[string]any) { event["actor"] = sessionActor(otherSession) })
			},
			actor: &dispatch.Actor{Kind: "session", ID: otherSession}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := readBackPair(t, row.pair)
			envelope := pair.envelope
			if row.delivered != nil {
				envelope = row.delivered(t, pair)
			}
			storedEvent := row.stored(t, pair)
			stored := decodedEvent(t, pair.key, storedEvent)
			if delivered := decodedEnvelope(t, pair.subject, envelope); reflect.DeepEqual(delivered, stored) {
				t.Fatalf("the delivered envelope and the stored event decode to one fact, %+v: the row cannot tell them apart", stored)
			}
			r := newReadBack(t)
			r.feed.marker = marker
			r.feed.store(pair.key, pair.id, storedEvent)
			d := r.deliver(r.message(pair.subject, envelope, 10, readBackStored))

			asked := pair.asked()
			want := []feedStep{{read: &asked}, {preparer: preparerOf(t, stored), fact: stored}}
			if got := r.feed.log(); !reflect.DeepEqual(got, want) {
				t.Errorf("the handling's reads and preparations = %v, want %v: one read, then the preparer of the stored event's type, handed the stored fact",
					got, want)
			}
			applied := stored
			if issue, ok := stored.(DispatchIssue); ok {
				issue.PreparedAgainst = marker
				applied = issue
			}
			r.requireApplied(t, applied)
			if row.actor != nil {
				if _, appliedFacts := r.facts.handed(); len(appliedFacts) != 1 || factField(t, appliedFacts[0], "Actor") != *row.actor {
					t.Errorf("the handler applied %+v, want the stored event's actor %+v", appliedFacts, *row.actor)
				}
			}
			r.requireProcessedOnce(t, pair.eventID())
			requireAsked(t, d, 1, 0, 0)
		})
	}

	t.Run("an issue.updated Dispatch does not store", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.marker = marker
		d := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNotStoredLine(t, notStoredWant{subject: pair.subject, eventID: pair.eventID(), read: true, issue: pair.key, seq: pair.seq})
		requireAsked(t, d, 1, 0, 0)
	})

	// The issue.updated delivered decodes to a fact; the event Dispatch stores under its id is a
	// comment on no ask, which decodes to none.
	t.Run("a stored event that decodes to no fact", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		comment := readBackPair(t, "comment-created-ask-reply")
		storedEvent := editedJSON(t, comment.event, func(event map[string]any) {
			event["id"], event["issue_key"] = pair.id, pair.key
			delete(object(t, event, "payload"), "ask_id")
		})
		if fact := decodedEvent(t, pair.key, storedEvent); fact != nil {
			t.Fatalf("the stored comment decodes to %+v, want no fact", fact)
		}
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, storedEvent)
		d := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		r.requireNoNotStoredLine(t)
		requireAsked(t, d, 1, 0, 0)
	})

	// The event Dispatch stores under the id is an issue.updated whose payload's key disagrees with
	// its issue_key, as dispatch-poison's does, which the decoder refuses.
	t.Run("a stored event that does not decode", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		storedEvent := editedJSON(t, pair.event, func(event map[string]any) { object(t, event, "payload")["key"] = "ACME-9" })
		if fact, _, err := DecodeDispatchEvent("ACME", pair.key, storedEvent); err == nil {
			t.Fatalf("the stored event decodes to %+v, want it refused", fact)
		}
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, storedEvent)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, pair.asked())
		requireAsked(t, first, 0, 0, 1)
		r.requireNothingPrepared(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		if failure, found := r.openFailure(10); !found || failure.GivenUp() || failure.Deliveries != 1 {
			t.Errorf("intake_failures holds %+v (found %t), want the open failure of the first delivery", failure, found)
		}
		again := r.deliver(first.deliveredAgain(2))
		r.requireReads(t, pair.asked(), pair.asked())
		requireAsked(t, again, 0, 0, 1)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
	})
}

// preparerOf is the preparer the consumer hands fact to: PrepareRepository an issue fact,
// PrepareArtifact a review's.
func preparerOf(t *testing.T, fact Fact) string {
	t.Helper()
	switch fact.(type) {
	case DispatchIssue:
		return "PrepareRepository"
	case DispatchArtifact:
		return "PrepareArtifact"
	}
	t.Fatalf("%T has no preparer", fact)
	return ""
}

// A Dispatch fact whose event Dispatch does not store yet is recorded nowhere and applies nothing,
// so the real envelope of that id, once Dispatch stores the event, applies once (R1).
func TestADispatchFactWhoseEventIsNotStoredYetAppliesWhenItsRealEnvelopeComes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, pair string }{
		{"an issue.updated", "issue-updated"},
		{"a person's artifact.approved", "artifact-approved-person"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := readBackPair(t, row.pair)
			r := newReadBack(t)
			early := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
			r.requireReads(t, pair.asked())
			r.requireNothingHandled(t)
			r.requireNotProcessed(t)
			requireAsked(t, early, 1, 0, 0)

			r.feed.store(pair.key, pair.id, pair.event)
			real := r.deliver(r.message(pair.subject, pair.envelope, 11, readBackStored))
			r.requireReads(t, pair.asked(), pair.asked())
			r.requireApplied(t, decodedEvent(t, pair.key, pair.event))
			r.requireProcessedOnce(t, pair.eventID())
			requireAsked(t, real, 1, 0, 0)
		})
	}
}

// An envelope whose event_id is not dispatch-<n>, n exactly the form Dispatch writes an event's id
// in (an integer from 1 to the largest int64, with no sign and no leading zero), names no event
// Dispatch stores (D-3): its fact is dropped as not stored with no read, with the warn line, and
// acknowledged, recording nothing.
func TestADispatchEnvelopeWhoseIDNamesNoDispatchEventIsDropped(t *testing.T) {
	t.Parallel()
	for _, id := range []string{
		"ACME-1-todo-3", "dispatch-0", "dispatch-x", "dispatch-12a", "dispatch-+1", "dispatch-01", "dispatch-9223372036854775808",
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			pair := readBackPair(t, "issue-updated")
			envelope := envelopeWithID(t, pair.envelope, id)
			r := newReadBack(t)
			d := r.deliver(r.message(pair.subject, envelope, 10, readBackStored))
			r.requireReads(t)
			r.requireNotStoredLine(t, notStoredWant{subject: pair.subject, eventID: id})
			r.requireNothingHandled(t)
			r.requireNothingPrepared(t)
			r.requireNotProcessed(t)
			requireAsked(t, d, 1, 0, 0)
		})
	}
}

// A Dispatch fact already recorded is not read again (R1's cost, D-2): a second delivery of one
// stored event makes no read and runs no handler, not even its ReadFact, and its line, its stream
// position and a replay of it keep the bookkeeping of a duplicate. Another project's event and an
// event that decodes to no fact make no read either. A recorded id is a duplicate on any subject
// (D-16): the same event delivered again on another issue's subject makes no read, prepares and
// applies nothing, and writes the duplicate line, naming that subject, and no not-stored line.
func TestADispatchEventAlreadyAppliedIsNotReadAgain(t *testing.T) {
	t.Parallel()
	t.Run("a second delivery of a stored event, and a replay of it", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		stored := decodedEvent(t, pair.key, pair.event)
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, pair.event)
		first := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		second := r.deliver(r.message(pair.subject, pair.envelope, 11, readBackStored))
		r.requireReads(t, pair.asked())
		r.requireApplied(t, stored)
		if lines := r.linesSaying(droppedDuplicateLine); len(lines) != 1 {
			t.Errorf("%d lines say %q, want one, the second delivery's: %v", len(lines), droppedDuplicateLine, lines)
		}
		if seq := storedStreamSeq(t, r.raw, readBackConsumer); seq != 11 {
			t.Errorf("the durable's recorded position is stream sequence %d, want 11, the second delivery's", seq)
		}
		requireAsked(t, first, 1, 0, 0)
		requireAsked(t, second, 1, 0, 0)

		given := r.givenUp(pair.subject, pair.envelope, 12)
		if replayed := r.replay(given.ID); replayed.Outcome != ReplayAlreadyApplied {
			t.Errorf("the replay answered %+v, want already applied", replayed)
		}
		r.requireReads(t, pair.asked())
		r.requireApplied(t, stored)
		if closed := replayedRecord(t, r.raw, given.ID); closed.ClosedHow != record.IntakeAlreadyApplied {
			t.Errorf("the replayed record = %+v, want it closed as already applied", closed)
		}
		r.requireProcessedOnce(t, pair.eventID())
		r.requireNoNotStoredLine(t)
	})

	t.Run("another project's event", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, pair.event)
		d := r.deliver(r.message("notifications.dispatch.issue.OTHER-1.issue.updated", pair.envelope, 10, readBackStored))
		r.requireReads(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("an event that decodes to no fact", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "comment-created-ask-reply")
		envelope := editedEnvelope(t, pair.envelope, func(event map[string]any) { delete(object(t, event, "payload"), "ask_id") })
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, pair.event)
		d := r.deliver(r.message(pair.subject, envelope, 10, readBackStored))
		r.requireReads(t)
		r.requireNothingHandled(t)
		r.requireNotProcessed(t)
		requireAsked(t, d, 1, 0, 0)
	})

	t.Run("the same event again on another issue's subject", func(t *testing.T) {
		t.Parallel()
		const subject = "notifications.dispatch.issue.ACME-2.issue.updated"
		pair := readBackPair(t, "issue-updated")
		stored := decodedEvent(t, pair.key, pair.event)
		again := editedJSON(t, editedEnvelope(t, pair.envelope, func(event map[string]any) {
			event["issue_key"] = "ACME-2"
			object(t, event, "payload")["key"] = "ACME-2"
		}), func(fields map[string]any) { fields["topic"] = subject })
		if fact := decodedEnvelope(t, subject, again); fact == nil {
			t.Fatalf("the envelope on %s decodes to no fact, want an issue fact of ACME-2", subject)
		}
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, pair.event)
		r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
		d := r.deliver(r.message(subject, again, 11, readBackStored))
		r.requireReads(t, pair.asked())
		r.requirePreparedWith(t, stored)
		r.requireApplied(t, stored)
		lines := r.linesSaying(droppedDuplicateLine)
		if len(lines) != 1 || lines[0]["subject"] != subject {
			t.Errorf("the lines saying %q are %v, want one, naming subject %s", droppedDuplicateLine, lines, subject)
		}
		r.requireNoNotStoredLine(t)
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, d, 1, 0, 0)
	})
}

// OpenConsumers requires the reader of Dispatch's events (D-1): a spec with none is refused, with
// an error that names the field, before any consumer opens, since a consumer that trusted the
// envelope, or dropped every Dispatch fact, would apply what no Dispatch stores or lose what it
// does. The same spec with a reader opens.
func TestOpenConsumersRefusesASpecWithNoReaderOfDispatchEvents(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = nil
	if _, err := OpenConsumers(ctx, js, pool, spec); err == nil || !strings.Contains(err.Error(), "ReadDispatchEvent") {
		t.Errorf("OpenConsumers of a spec with no ReadDispatchEvent = %v, want a refusal that names ReadDispatchEvent", err)
	}
	if _, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project)); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("the Dispatch durable's lookup after the refusal = %v, want %v: the spec is refused before any consumer opens",
			err, jetstream.ErrConsumerNotFound)
	}
	spec.ReadDispatchEvent = newDispatchFeed().read
	if _, err := OpenConsumers(ctx, js, pool, spec); err != nil {
		t.Errorf("OpenConsumers of the same spec with a reader: %v, want the consumers opened", err)
	}
	if _, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project)); err != nil {
		t.Errorf("the Dispatch durable's lookup after the open = %v, want it found", err)
	}
}
