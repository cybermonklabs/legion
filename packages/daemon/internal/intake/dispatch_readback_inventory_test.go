package intake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// inventoryRow is one pair of a Dispatch event type and the fact variant it decodes to, read back
// from its captured pair (testdata/dispatch-readback), or from the pair its pair builds.
type inventoryRow struct {
	name      string
	eventType string
	// want is the fact variant the delivered envelope decodes to (factVariant).
	want string
	// variant names the captured pair of a row whose pair is nil.
	variant string
	// pair builds the row's pair where no capture holds one: the digest's (digestPair), the check
	// state's (checkStatePair) and the child removal's (childRemovalPair), each from its contract.
	pair func(t *testing.T) capturedPair
	// fields are the fact's fields the divergent stored event changes, its sequence among them.
	fields []string
	// diverge is the divergent case's stored event and delivered envelope of pair: the stored event
	// with its seq and one key changed (the README's key each divergent row changes), the envelope
	// as captured, but for the release, whose delivered copy is the one changed.
	diverge func(t *testing.T, pair capturedPair) (stored, delivered []byte)
	// both is checked on the fact of both the stored and the delivered copy of the divergent case.
	both func(t *testing.T, fact Fact)
	// storedOnly is a second stored row of its type, with no not-stored or divergent case.
	storedOnly bool
	// failures is the row that also takes the not-stored deliveries that may have an open failure.
	failures bool
}

// Every Dispatch fact is read back from Dispatch before it is prepared or applied: one read of the
// event by the subject's issue key and the envelope's id for each delivery, and then the event
// Dispatch stores applies, or nothing. The table holds one row of each pair of an event type that
// dispatchFactTypes lists and the fact variant it decodes to, each of a pair captured from a real
// Dispatch (testdata/dispatch-readback; the digest's, the check state's and the child removal's are
// built from their contracts, since no Dispatch of this source writes them in a capture), and it
// fails for a type the list holds that no row reads back and for a row with no pair of fixtures.
//
// For each row: not stored, the reader is asked once and nothing is prepared, applied or recorded,
// the warn line names the delivery, and the message is acknowledged once, with no termination and
// no nak; stored, the fact applied, recorded under the envelope's id and handed to the preparers is
// the fact the delivered envelope decodes to, which proves that the decoder reads the feed's
// answer as it reads the envelope; and stored with its sequence and one more field changed, the
// fact applied is the stored event's, not the delivery's. A row with no fields (the child removal,
// whose fact holds only the former parent) shows instead that its changed payload leaves the fact
// unchanged. A person's approval also takes the not-stored deliveries that may have an open
// failure: a redelivery, and the first delivery of a consumer made again, whose delete of the open
// failure, refused, is a nak and, answered, comes before the acknowledgement. The read is by the
// subject's key, not the envelope's topic, and the subject's project form is read back as its
// key-alone form is. A variant that decodes to no fact makes no read.
func TestEveryDispatchFactIsReadBackBeforeItApplies(t *testing.T) {
	t.Parallel()
	status := func(t *testing.T, pair capturedPair) ([]byte, []byte) { return storedBacklog(t, pair), pair.envelope }
	actor := storedWith(func(t *testing.T, event map[string]any) { event["actor"] = sessionActor(otherSession) })
	askID := storedWith(func(t *testing.T, event map[string]any) {
		object(t, event, "payload")["id"] = "00000000-0000-4000-8000-0000000000d1"
	})
	turnAndActor := storedWith(func(t *testing.T, event map[string]any) {
		payload := object(t, event, "payload")
		if payload["ask_waiting_on"] == "agent" {
			payload["ask_waiting_on"] = "human"
		} else {
			payload["ask_waiting_on"] = "agent"
		}
		event["actor"] = sessionActor(otherSession)
	})
	waitsOnTheHuman := func(t *testing.T, fact Fact) {
		if reply, _ := fact.(DispatchAskReply); reply.WaitingOn != "human" {
			t.Errorf("the hand-back decodes to %+v, want it waiting on the human whatever its payload holds", fact)
		}
	}
	// seqAlone is the divergent case of a fact that reads nothing of its event but the issue and
	// the sequence: the stored event is the captured one at another sequence.
	seqAlone := storedWith(func(*testing.T, map[string]any) {})
	rows := []inventoryRow{
		{name: "issue.created", eventType: "issue.created", want: "DispatchIssue", variant: "issue-created",
			fields: []string{"Seq", "Status"}, diverge: status},
		{name: "issue.updated", eventType: "issue.updated", want: "DispatchIssue", variant: "issue-updated",
			fields: []string{"Seq", "Status"}, diverge: status},
		{name: "issue.closed", eventType: "issue.closed", want: "DispatchIssue", variant: "issue-closed",
			fields: []string{"Seq", "Status"}, diverge: status},
		{name: "child.removed", eventType: "child.removed", want: "DispatchChildRemoved", pair: childRemovalPair,
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, event, "payload")["child_key"] = "OTHER-10"
			})},
		{name: "artifact.approved by a person at the browser", eventType: "artifact.approved", want: "DispatchArtifact approved",
			variant: "artifact-approved-person", fields: []string{"Mark.Seq", "Actor"}, diverge: actor, failures: true},
		{name: "artifact.approved by a person through a session", eventType: "artifact.approved", want: "DispatchArtifact approved",
			variant: "artifact-approved-session", fields: []string{"Mark.Seq", "Actor"}, diverge: actor},
		{name: "artifact.approved by a plan review", eventType: "artifact.approved", want: "DispatchArtifact approved",
			variant: "artifact-approved-plan-review", fields: []string{"Mark.Seq", "Actor"}, diverge: actor},
		{name: "artifact.changes_requested", eventType: "artifact.changes_requested", want: "DispatchArtifact changes_requested",
			variant: "artifact-changes-requested", fields: []string{"Mark.Seq", "Reason"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, event, "payload")["reason"] = "Name the stored reason instead."
			})},
		{name: "artifact.version", eventType: "artifact.version", want: "DispatchArtifact version", variant: "artifact-version",
			fields: []string{"Mark.Seq", "Version"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, object(t, event, "payload"), "version")["number"] = 3
			})},
		{name: "artifact.digest", eventType: "artifact.digest", want: "DispatchArtifact digest", pair: digestPair,
			fields:  []string{"Mark.Seq", "Version"},
			diverge: storedWith(func(t *testing.T, event map[string]any) { object(t, event, "payload")["version"] = 3 })},
		{name: "ask.opened", eventType: "ask.opened", want: "DispatchAskOpened", variant: "ask-opened",
			fields: []string{"Mark.Seq", "AuthorSession"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, event, "payload")["author"] = sessionActor(otherSession)
			})},
		{name: "ask.opened restored", eventType: "ask.opened", want: "DispatchAskRestored", variant: "ask-opened-restored",
			fields: []string{"Mark.Seq", "Ask"}, diverge: askID},
		{name: "ask.answered", eventType: "ask.answered", want: "DispatchAskClosed", variant: "ask-answered",
			fields: []string{"Mark.Seq", "Actor"}, diverge: actor},
		{name: "ask.answered restored", eventType: "ask.answered", want: "DispatchAskRestored", variant: "ask-answered-restored",
			fields: []string{"Mark.Seq", "Ask"}, diverge: askID},
		{name: "ask.resolved", eventType: "ask.resolved", want: "DispatchAskClosed", variant: "ask-resolved",
			fields: []string{"Mark.Seq", "Actor"}, diverge: actor},
		{name: "ask.resolved by a person's decline", eventType: "ask.resolved", want: "DispatchAskClosed declined",
			variant: "ask-resolved-declined", fields: []string{"Mark.Seq", "Decline"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				resolution := object(t, object(t, event, "payload"), "resolution")
				resolution["reason"], resolution["dispatch_words"] = "Stored: not mine either.", "The stored words of Dispatch."
			})},
		{name: "ask.resolved restored", eventType: "ask.resolved", want: "DispatchAskRestored", variant: "ask-resolved-restored",
			fields: []string{"Mark.Seq", "Ask"}, diverge: askID},
		{name: "ask.handed_back", eventType: "ask.handed_back", want: "DispatchAskReply", variant: "ask-handed-back",
			fields: []string{"Mark.Seq", "Actor"}, diverge: actor, both: waitsOnTheHuman},
		{name: "ask.edited of a moved approval request", eventType: "ask.edited", want: "DispatchApprovalMoved", variant: "ask-edited-moved",
			fields: []string{"Mark.Seq", "Artifact"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, object(t, event, "payload"), "approval")["artifact_id"] = "00000000-0000-4000-8000-0000000000a1"
			})},
		{name: "comment.created on an ask", eventType: "comment.created", want: "DispatchAskReply", variant: "comment-created-ask-reply",
			fields: []string{"Mark.Seq", "WaitingOn", "Actor"}, diverge: turnAndActor},
		{name: "comment.created on an ask, deleted before its read", eventType: "comment.created", want: "DispatchAskReply",
			variant: "comment-created-ask-reply-deleted", storedOnly: true},
		{name: "comment.answered on an ask", eventType: "comment.answered", want: "DispatchAskReply", variant: "comment-answered",
			fields: []string{"Mark.Seq", "WaitingOn", "Actor"}, diverge: turnAndActor},
		{name: "issue.claimed", eventType: "issue.claimed", want: "DispatchClaim", variant: "issue-claimed",
			fields: []string{"Seq", "ClaimedBy"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, object(t, event, "payload"), "claim")["actor"] = sessionActor(otherSession)
			})},
		{name: "issue.released", eventType: "issue.released", want: "DispatchClaim", variant: "issue-released",
			fields: []string{"Seq", "ClaimedBy"},
			diverge: func(t *testing.T, pair capturedPair) ([]byte, []byte) {
				stored, _ := storedWith(func(*testing.T, map[string]any) {})(t, pair)
				delivered := editedEnvelope(t, pair.envelope, func(event map[string]any) {
					object(t, event, "payload")["claim"] = map[string]any{"at": "2026-12-01T11:16:52.545727Z",
						"actor": sessionActor("00000000-0000-7000-8000-000000000001")}
				})
				return stored, delivered
			}},
		{name: "check.state_changed", eventType: "check.state_changed", want: "DispatchCheckState", pair: checkStatePair,
			fields: []string{"Mark.Seq", "Head"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, event, "payload")["head"] = "3333333333333333333333333333333333333333"
			})},
		{name: "result.recorded", eventType: "result.recorded", want: "DispatchResultChanged", variant: "result-recorded",
			fields: []string{"Seq", "Verdict"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, event, "payload")["verdict"] = "pass"
			})},
		{name: "result.retracted", eventType: "result.retracted", want: "DispatchResultChanged", variant: "result-retracted",
			fields: []string{"Seq", "ResultID"},
			diverge: storedWith(func(t *testing.T, event map[string]any) {
				object(t, event, "payload")["result_id"] = "00000000-0000-4000-8000-0000000000e1"
			})},
		{name: "issue.pull_request_attribution_changed", eventType: "issue.pull_request_attribution_changed", want: "DispatchResultChanged",
			variant: "issue-pull-request-attribution-changed", fields: []string{"Seq"}, diverge: seqAlone},
		{name: "deploy.recorded", eventType: "deploy.recorded", want: "DispatchResultChanged", variant: "deploy-recorded",
			fields: []string{"Seq"}, diverge: seqAlone},
	}

	for _, typ := range dispatchFactTypes {
		if !slices.ContainsFunc(rows, func(row inventoryRow) bool { return row.eventType == typ }) {
			t.Errorf("dispatchFactTypes holds %s, and no row reads an event of it back", typ)
		}
	}
	for _, row := range rows {
		if !slices.Contains(dispatchFactTypes, row.eventType) {
			t.Errorf("row %q reads back an event of %s, which dispatchFactTypes does not hold", row.name, row.eventType)
		}
		if row.pair != nil {
			continue
		}
		for _, file := range []string{row.variant + ".envelope.json", row.variant + ".ids.json"} {
			if _, err := os.Stat(filepath.Join(readBackDir, file)); err != nil {
				t.Errorf("row %q has no pair of fixtures: %v", row.name, err)
			}
		}
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := inventoryPair(t, row)
			if typ := eventTypeOf(t, pair.event); typ != row.eventType {
				t.Fatalf("the row's feed event is of %s, want %s", typ, row.eventType)
			}
			if got := factVariant(decodedEnvelope(t, pair.subject, pair.envelope)); got != row.want {
				t.Fatalf("the row's envelope decodes to %s, want %s", got, row.want)
			}
			if row.storedOnly {
				t.Run("a reply deleted before its read", func(t *testing.T) {
					t.Parallel()
					requireMaskedReply(t, pair)
					requireStoredApplies(t, pair)
				})
				return
			}
			t.Run("not stored", func(t *testing.T) {
				t.Parallel()
				r := newReadBack(t)
				d := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
				r.requireReads(t, pair.asked())
				r.requireNothingHandled(t)
				r.requireNothingPrepared(t)
				r.requireNotProcessed(t)
				r.requireNotStoredLine(t, notStoredWant{subject: pair.subject, eventID: pair.eventID(), read: true, issue: pair.key, seq: pair.seq})
				requireAsked(t, d, 1, 0, 0)
			})
			t.Run("stored", func(t *testing.T) {
				t.Parallel()
				requireStoredApplies(t, pair)
			})
			change := strings.Join(row.fields, " and ")
			if change == "" {
				change = "unused fields"
			}
			t.Run("stored with its "+change+" changed", func(t *testing.T) {
				t.Parallel()
				storedEvent, envelope := row.diverge(t, pair)
				stored := decodedEvent(t, pair.key, storedEvent)
				delivered := decodedEnvelope(t, pair.subject, envelope)
				if len(row.fields) == 0 && !reflect.DeepEqual(stored, delivered) {
					t.Errorf("unused fields changed the cue from %#v to %#v", delivered, stored)
				}
				for _, field := range row.fields {
					if same := factField(t, stored, field); reflect.DeepEqual(same, factField(t, delivered, field)) {
						t.Fatalf("the stored event's %s is the delivered one's, %+v: the row cannot tell them apart", field, same)
					}
				}
				if row.both != nil {
					row.both(t, stored)
					row.both(t, delivered)
				}
				r := newReadBack(t)
				r.feed.store(pair.key, pair.id, storedEvent)
				d := r.deliver(r.message(pair.subject, envelope, 10, readBackStored))
				r.requireReads(t, pair.asked())
				r.requireApplied(t, stored)
				r.requirePreparedWith(t, stored)
				r.requireProcessedOnce(t, pair.eventID())
				requireAsked(t, d, 1, 0, 0)
			})
			if !row.failures {
				return
			}
			notStoredLine := notStoredWant{subject: pair.subject, eventID: pair.eventID(), read: true, issue: pair.key, seq: pair.seq}
			t.Run("not stored, delivered again with the open failure its first delivery left", func(t *testing.T) {
				t.Parallel()
				r := newReadBack(t)
				r.seedFailure(pair.subject, pair.envelope, 10, pair.eventID())
				d := r.message(pair.subject, pair.envelope, 10, readBackStored).deliveredAgain(2)
				openAtAck := r.deliverWatchingTheAck(d)
				r.requireReads(t, pair.asked())
				r.requireNothingHandled(t)
				r.requireNothingPrepared(t)
				r.requireNotProcessed(t)
				r.requireNotStoredLine(t, notStoredLine)
				if openAtAck {
					t.Errorf("the message's open failure was still recorded when it was acknowledged, want it deleted first")
				}
				if failure, found := r.openFailure(10); found {
					t.Errorf("intake_failures holds %+v, want the open failure deleted and no give-up", failure)
				}
				requireAsked(t, d, 1, 0, 0)
			})
			t.Run("not stored, the first delivery of a consumer made again, whose delete of the open failure is refused", func(t *testing.T) {
				t.Parallel()
				r := newReadBack(t)
				r.seedFailure(pair.subject, pair.envelope, 10, pair.eventID())
				r.run.remade.add(readBackConsumer, []record.OpenFailure{{StreamSeq: 10}})
				r.pool.refuse.Store(true)
				d := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
				r.requireReads(t, pair.asked())
				r.requireNothingHandled(t)
				r.requireNothingPrepared(t)
				r.requireNotProcessed(t)
				requireAsked(t, d, 0, 0, 1)
				if failure, found := r.openFailure(10); !found || failure.GivenUp() {
					t.Errorf("intake_failures holds %+v (found %t), want the open failure still open, with no give-up", failure, found)
				}
				if r.pool.refused.Load() == 0 {
					t.Errorf("no delete of the open failure was tried, want one, refused")
				}
			})
			t.Run("not stored, the first delivery of a consumer made again", func(t *testing.T) {
				t.Parallel()
				r := newReadBack(t)
				r.seedFailure(pair.subject, pair.envelope, 10, pair.eventID())
				r.run.remade.add(readBackConsumer, []record.OpenFailure{{StreamSeq: 10}})
				d := r.message(pair.subject, pair.envelope, 10, readBackStored)
				openAtAck := r.deliverWatchingTheAck(d)
				r.requireReads(t, pair.asked())
				r.requireNothingHandled(t)
				r.requireNothingPrepared(t)
				r.requireNotProcessed(t)
				r.requireNotStoredLine(t, notStoredLine)
				if openAtAck {
					t.Errorf("the message's open failure was still recorded when it was acknowledged, want it deleted first")
				}
				if failure, found := r.openFailure(10); found {
					t.Errorf("intake_failures holds %+v, want the open failure deleted and no give-up", failure)
				}
				requireAsked(t, d, 1, 0, 0)
			})
		})
	}

	// The decoder takes the key from the message's subject and checks only that the envelope's
	// topic is not empty, so the read is by the subject's key: a topic that names another issue
	// is never read, and the outcome is the subject's issue's stored event.
	t.Run("a subject of ACME-1 under a topic of ACME-2", func(t *testing.T) {
		t.Parallel()
		pair := readBackPair(t, "issue-updated")
		envelope := editedJSON(t, pair.envelope, func(fields map[string]any) {
			fields["topic"] = "notifications.dispatch.issue.ACME-2.issue.updated"
		})
		storedEvent := storedBacklog(t, pair)
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, storedEvent)
		d := r.deliver(r.message(pair.subject, envelope, 10, readBackStored))
		r.requireReads(t, feedRead{"ACME-1", pair.id})
		r.requireApplied(t, decodedEvent(t, "ACME-1", storedEvent))
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, d, 1, 0, 0)
	})

	// The consumer takes an issue event on the project's form of its subject too
	// (notifications.dispatch.issue.<PROJECT>.<KEY>.<type>), and reads it back by the key that form
	// names, as it reads back the key-alone form Dispatch's publisher writes.
	t.Run("an issue.updated on the project's form of the subject", func(t *testing.T) {
		t.Parallel()
		const subject = "notifications.dispatch.issue.ACME.ACME-1.issue.updated"
		pair := readBackPair(t, "issue-updated")
		storedEvent := storedBacklog(t, pair)
		stored := decodedEvent(t, "ACME-1", storedEvent)
		r := newReadBack(t)
		r.feed.store(pair.key, pair.id, storedEvent)
		d := r.deliver(r.message(subject, pair.envelope, 10, readBackStored))
		r.requireReads(t, feedRead{"ACME-1", pair.id})
		r.requireApplied(t, stored)
		if issue, _ := stored.(DispatchIssue); issue.Status != "backlog" || issue.Seq != pair.seq+100 {
			t.Errorf("the stored issue decodes to %+v, want status backlog at sequence %d", stored, pair.seq+100)
		}
		r.requireProcessedOnce(t, pair.eventID())
		requireAsked(t, d, 1, 0, 0)
	})

	// A variant that decodes to no fact is acknowledged before the read-back, as today: no read.
	for _, noFact := range []struct {
		name, variant string
		edit          func(t *testing.T, event map[string]any)
	}{
		{"an ask.edited that moves no approval request", "ask-edited-moved", func(t *testing.T, event map[string]any) {
			object(t, object(t, event, "payload"), "approval")["requested_version"] = 2
		}},
		{"a comment on no ask", "comment-created-ask-reply", func(t *testing.T, event map[string]any) {
			delete(object(t, event, "payload"), "ask_id")
		}},
		{"an issue.claimed whose claim names nobody", "issue-claimed", func(t *testing.T, event map[string]any) {
			object(t, event, "payload")["claim"] = nil
		}},
	} {
		t.Run(noFact.name+" makes no read", func(t *testing.T) {
			t.Parallel()
			pair := readBackPair(t, noFact.variant)
			envelope := editedEnvelope(t, pair.envelope, func(event map[string]any) { noFact.edit(t, event) })
			if fact := decodedEnvelope(t, pair.subject, envelope); fact != nil {
				t.Fatalf("the envelope decodes to %+v, want no fact", fact)
			}
			r := newReadBack(t)
			r.feed.store(pair.key, pair.id, pair.event)
			d := r.deliver(r.message(pair.subject, envelope, 10, readBackStored))
			r.requireReads(t)
			r.requireNothingHandled(t)
			r.requireNotProcessed(t)
			requireAsked(t, d, 1, 0, 0)
		})
	}
}

func childRemovalPair(t *testing.T) capturedPair {
	t.Helper()
	const event = `{"id":303,"issue_key":"ACME-1","seq":32,"notify":true,"type":"child.removed","payload":{"child_key":"OTHER-9"}}`
	pair := pairOf(t, []byte(event), envelopeJSON(t, "dispatch-303", "dispatch", event))
	pair.subject = "notifications.dispatch.issue.ACME-1.child.removed"
	return pair
}

// inventoryPair is the pair a row reads back: the one its pair builds, or else its capture.
func inventoryPair(t *testing.T, row inventoryRow) capturedPair {
	t.Helper()
	if row.pair != nil {
		return row.pair(t)
	}
	return readBackPair(t, row.variant)
}

// storedWith is a divergent case whose stored event is the pair's feed event with its seq 100
// above the captured one and edit made on it, delivered as captured.
func storedWith(edit func(t *testing.T, event map[string]any)) func(*testing.T, capturedPair) ([]byte, []byte) {
	return func(t *testing.T, pair capturedPair) ([]byte, []byte) {
		t.Helper()
		stored := editedJSON(t, pair.event, func(event map[string]any) {
			event["seq"] = pair.seq + 100
			edit(t, event)
		})
		return stored, pair.envelope
	}
}

// storedBacklog is another event Dispatch could store under pair's id: its feed event, an issue
// event's, with status backlog at a sequence 100 above the captured one.
func storedBacklog(t *testing.T, pair capturedPair) []byte {
	t.Helper()
	stored, _ := storedWith(func(t *testing.T, event map[string]any) { object(t, event, "payload")["status"] = "backlog" })(t, pair)
	return stored
}

// requireStoredApplies delivers pair's envelope with its feed event stored under its id, and
// fails t unless the one read is of the subject's key and the envelope's id and the fact the
// envelope decodes to, which the feed's event decodes to as well, is prepared, applied and
// recorded under the envelope's id.
func requireStoredApplies(t *testing.T, pair capturedPair) {
	t.Helper()
	delivered := decodedEnvelope(t, pair.subject, pair.envelope)
	if stored := decodedEvent(t, pair.key, pair.event); !reflect.DeepEqual(stored, delivered) {
		t.Errorf("the feed's event decodes to %+v and the envelope to %+v, want one fact: the decoder reads the feed's answer as it reads the envelope",
			stored, delivered)
	}
	r := newReadBack(t)
	r.feed.store(pair.key, pair.id, pair.event)
	d := r.deliver(r.message(pair.subject, pair.envelope, 10, readBackStored))
	r.requireReads(t, pair.asked())
	r.requireApplied(t, delivered)
	r.requirePreparedWith(t, delivered)
	r.requireProcessedOnce(t, pair.eventID())
	r.requireNoNotStoredLine(t)
	requireAsked(t, d, 1, 0, 0)
}

// requireMaskedReply fails t unless pair is a deleted reply as Dispatch serves it: its envelope as
// published holds the reply's body and no deletion, and its feed answer, read after the delete,
// holds no body and its deleted_at.
func requireMaskedReply(t *testing.T, pair capturedPair) {
	t.Helper()
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(pair.envelope, &envelope); err != nil {
		t.Fatalf("read the envelope: %v", err)
	}
	published := payloadKeys(t, []byte(envelope.Payload))
	served := payloadKeys(t, pair.event)
	if _, ok := published["body"]; !ok || string(published["deleted_at"]) != "null" {
		t.Errorf("the published reply holds body %s and deleted_at %s, want its body and no deletion", published["body"], published["deleted_at"])
	}
	if _, ok := served["body"]; ok || len(served["deleted_at"]) == 0 || string(served["deleted_at"]) == "null" {
		t.Errorf("the served reply holds body %s and deleted_at %s, want no body and its deletion", served["body"], served["deleted_at"])
	}
}

// payloadKeys is the payload of event, a Dispatch event, by key.
func payloadKeys(t *testing.T, event []byte) map[string]json.RawMessage {
	t.Helper()
	var fields struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(event, &fields); err != nil || fields.Payload == nil {
		t.Fatalf("read the payload of %s: %v", event, err)
	}
	return fields.Payload
}

// eventTypeOf is the type of event, a Dispatch event.
func eventTypeOf(t *testing.T, event []byte) string {
	t.Helper()
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(event, &head); err != nil {
		t.Fatalf("read the type of %s: %v", event, err)
	}
	return head.Type
}

// factVariant names the variant of a Dispatch fact: its type, a review's or version's kind beside
// DispatchArtifact, and a decline beside DispatchAskClosed.
func factVariant(fact Fact) string {
	switch fact := fact.(type) {
	case nil:
		return "no fact"
	case DispatchArtifact:
		return "DispatchArtifact " + string(fact.Kind)
	case DispatchAskClosed:
		if fact.Decline != nil {
			return "DispatchAskClosed declined"
		}
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", fact), "intake.")
}
