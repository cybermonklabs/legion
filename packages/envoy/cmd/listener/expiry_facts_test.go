//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const factsTopic = "notifications.github.acme.widgets.ci.>"

type factsChange struct {
	name   string
	change func(t *testing.T, next *expiryRig)
}

var factsChanges = []factsChange{
	{"a new table gives the repository another name", func(t *testing.T, next *expiryRig) {
		renames, err := ghrename.Parse("acme/widgets=acme/gadgets")
		if err != nil {
			t.Fatalf("read the new table of renames: %v", err)
		}
		next.relays.cfg.repositoryRenames = renames
	}},
	{"a release reads the facts from a message in another way", func(t *testing.T, next *expiryRig) {
		if err := next.deps.known.UpdateExpiry(testwait.Context(t), next.sessionID, func(record *session.KnownSession, _ uint64) error {
			for i := range record.Expiry.Owed {
				record.Expiry.Owed[i].AccessFacts = session.ExpiryAccessFacts{Projects: []string{"AS-THE-RELEASE-BEFORE-READ-IT"}}
			}
			return nil
		}); err != nil {
			t.Fatalf("leave the record as another release wrote it: %v", err)
		}
	}},
}

func (r *expiryRig) nextListener(t *testing.T) *expiryRig {
	t.Helper()
	client := relayRigClient(t, r.url, bus.WithKeepInterval(backgroundReadsHeld))
	next := unwalkedExpiryRigOn(t, newRelayRigUnownedOn(t, client, r.url, relayPauseFirst, relayPauseMax))
	next.sessionID, next.resume = r.sessionID, r.resume
	return next
}

func (r *expiryRig) nextRecipientListener(t *testing.T) *expiryRig {
	t.Helper()
	next := r.nextListener(t)
	next.relays.cfg.sessionAccess = bus.NewDispatchSessionAccess(next.harness.client)
	next.relays.cfg.privacy = listenerPrivacyAnswer(t, next.harness.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, next.relays.cfg.privacy)
	return next
}

func (c factsChange) owedBefore(t *testing.T) (next *expiryRig, first, second uint64) {
	t.Helper()
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expirySession, factsTopic)
	_, item := expiryCIMail(t)
	data := marshalListenerEnvelope(t, item)
	first, second = rig.storeRaw(t, item.Topic, data), rig.storeRaw(t, item.Topic, data)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", first)

	next = rig.nextListener(t)
	c.change(t, next)
	next.pass(t, walkedAge+time.Hour)
	recorded := next.readExpiry(t, next.sessionID).Owed
	read := next.relays.expiryCandidate(next.sessionID, next.streamID(t), bus.StoredMessage{Sequence: second, Subject: item.Topic, Data: data}).AccessFacts
	if len(recorded) != 1 || recorded[0].Sequence != first || recorded[0].AccessFacts.Equal(read) {
		t.Fatalf("UNKNOWN: the record owes %+v and the listener reads the facts %+v from the next message, want the message at %d with other facts", recorded, read, first)
	}
	return next, first, second
}

func TestALossIsToldWhereItsAccessFactsChangedBeforeTheAnswerToTheMessageBeforeIt(t *testing.T) {
	t.Parallel()
	for _, change := range factsChanges {
		for _, handed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, and the later message is handed out: %t", change.name, handed), func(t *testing.T) {
				t.Parallel()
				rig, first, second := change.owedBefore(t)
				if handed {
					leaveUnconfirmed(t, rig.consumers, rig.sessionID, 2)
					standIn := rig.attach(t, nil)
					frames := standIn.receive(t, 2)
					standIn.reply(frames[1], bus.RelayReplyReceived)
					standIn.reply(frames[0], bus.RelayReplyDone)
					awaitAckState(t, rig.consumers, rig.sessionID, 1, first)
				} else {
					rig.answered(t, first)
				}
				rig.ageOut(t, second)
				rig.leave(t)
				rig.requireLoss(t, "after the later message expired unread", expiryReturn{topics: []string{factsTopic}}, second)
			})
		}
	}
}

func TestANoticeAfterChangedAccessFactsNamesOnlyTheMessageThatWasNotRead(t *testing.T) {
	t.Parallel()
	for _, change := range factsChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig, first, second := change.owedBefore(t)
			leaveUnconfirmed(t, rig.consumers, rig.sessionID, 2)
			standIn := rig.attach(t, nil)
			frames := standIn.receive(t, 2)
			standIn.reply(frames[0], bus.RelayReplyReceived)
			standIn.reply(frames[1], bus.RelayReplyDone)
			awaitAckState(t, rig.consumers, rig.sessionID, 1, rig.resume)
			rig.leave(t)

			next := rig.nextListener(t)
			next.relays.cfg.repositoryRenames = rig.relays.cfg.repositoryRenames
			next.pass(t, walkedAge+2*time.Hour)
			next.ageOut(t, second)
			back := expiryReturn{topics: []string{factsTopic}, confirms: true}
			answer := next.comeBack(t, back)
			if !answer.gap || answer.key == nil {
				t.Fatalf("after the message at %d expired unread the answer tells no gap with a key: %s", first, answer.raw)
			}
			unread := []session.ExpiryKey{{StreamID: next.streamID(t), Sequence: first}}
			if named := next.reported(t, next.sessionID, *answer.key); !slices.Equal(named, unread) {
				t.Errorf("the notice names %+v, want the message at %d once, which expired unread, and not the one at %d, which the session has read", named, first, second)
			}
			next.requireNoLoss(t, "at the notice's confirmation", back.confirming(answer.key))
			next.takes(t)
			next.requireNoLoss(t, "after the session took a message", back)
		})
	}
}

func TestALossOfPrivateMailIsToldOnlyToASessionThatMayReadItNow(t *testing.T) {
	t.Parallel()
	const sessionID, path = "ses_mail_expiry", "/v1/interests/subscribe"
	lose := func(t *testing.T, send func(access *privateRig, body string) *httptest.ResponseRecorder) (*privateRig, *edgeClock, *expiryRig, uint64) {
		t.Helper()
		clock := &edgeClock{}
		access := newPrivateRigWith(t, privateRigOptions{now: clock.now, url: expiryURL(t), clock: newAheadClock()})
		access.relays.setOwned(false)
		rig := expiryRigOn(t, access.relayRig)
		rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
			t.Helper()
			return send(access, body)
		}
		rig.join(t, sessionID, issueWild)
		lost := rig.store(t, privEvent)
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		access.makePrivate(t, "PRIV")
		return access, clock, rig, lost
	}
	t.Run("a session of the shared key", func(t *testing.T) {
		t.Parallel()
		access, _, rig, lost := lose(t, func(access *privateRig, body string) *httptest.ResponseRecorder {
			return access.callShared(t, http.MethodPost, path, body)
		})
		back := expiryReturn{topics: []string{issueWild}, resume: &rig.resume}
		rig.requireNoLoss(t, "to the shared key, with PRIV private", back)
		access.makePublic(t, "PRIV")
		rig.requireLoss(t, "to the shared key, once PRIV is public", back, lost)
	})
	t.Run("a member whose project check is over", func(t *testing.T) {
		t.Parallel()
		var token string
		access, clock, rig, lost := lose(t, func(access *privateRig, body string) *httptest.ResponseRecorder {
			if token == "" {
				token = mailTokenAt(access, sessionID, time.Now().UnixMilli(), "PRIV")
			}
			return access.call(t, http.MethodPost, token, path, body)
		})
		back := expiryReturn{topics: []string{issueWild}, resume: &rig.resume}
		clock.advance(mailProjectCheckLifetime)
		access.read(t)
		rig.requireNoLoss(t, "to the member, nine minutes after its check", back)
		token = mailTokenAt(access, sessionID, clock.now().UnixMilli(), "PRIV")
		rig.requireLoss(t, "to the member, after a fresh check", back, lost)
	})
}

func TestTheWalkRecordsAnAgentWithoutAProjectAsAnotherOnlyToTheOtherSessions(t *testing.T) {
	t.Parallel()
	const acting, beside = "ses_expiry_acting", "ses_expiry_beside"
	rig := expiryRigOn(t, expiryRelay(t))
	for _, sessionID := range []string{acting, beside} {
		rig.join(t, sessionID, issueWild)
	}
	event := issueEvent("PRIV", "comment.created", comment("PRIV-1", "a comment"))
	event.Actor = personThroughAgent(acting)
	message := rig.storeRaw(t, privEvent, routed(t, event, privEvent, ""))
	rig.pass(t, walkedAge)
	for sessionID, unplaced := range map[string]bool{acting: false, beside: true} {
		owed := rig.readExpiry(t, sessionID).Owed
		if len(owed) != 1 || owed[0].Sequence != message || owed[0].AccessFacts.Asks == nil || owed[0].AccessFacts.Asks.Unplaced != unplaced {
			t.Errorf("%s is owed %s, want the message at %d, which names another session: %t", sessionID, mustJSON(t, owed), message, unplaced)
		}
	}
}

func newRecipientExpiryRig(t *testing.T) (*privateRig, *expiryRig, *bustest.UnreadableReads) {
	t.Helper()
	url := expiryURL(t)
	reads := bustest.StartUnreadableReads(t, url)
	access := newPrivateRigWith(t, privateRigOptions{url: before(t, url, reads.URL()), deliveryURL: url, clock: newAheadClock()})
	return access, recipientExpiryRigOn(t, access), reads
}

func recipientExpiryRigOn(t *testing.T, access *privateRig) *expiryRig {
	t.Helper()
	return recipientExpiryRigAsking(t, access, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
}

func recipientExpiryRigAsking(t *testing.T, access *privateRig, dispatch func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error)) *expiryRig {
	t.Helper()
	access.relays.setOwned(false)
	rig := expiryRigOn(t, access.relayRig)
	listenerAccessService(t, access, dispatch)
	token := access.namedToken(privIntruder, "INFRA")
	rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return access.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
	}
	rig.join(t, privIntruder)
	return rig
}

func expiryRecipientReads(reads *bustest.UnreadableReads, sequence uint64) int {
	count := 0
	for _, read := range reads.Reads() {
		if read.Kind == bustest.SequenceRead && read.Seq == sequence && !read.NoHeader {
			count++
		}
	}
	return count
}

func TestOwedNonDispatchMailReadsItsRecipientOnce(t *testing.T) {
	t.Parallel()
	for _, message := range []string{"GitHub", "undecodable"} {
		for _, privacy := range []string{bus.PrivacyAnswerRestricted, "unknown"} {
			for _, captured := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, privacy %s, inspected by the walk %t", message, privacy, captured), func(t *testing.T) {
					t.Parallel()
					access, rig, reads := newRecipientExpiryRig(t)
					setPrivacy := func() {
						if privacy == "unknown" {
							attachPrivacyAnswer(access, newPrivacyAnswer(rig.harness.client, rig.relays.logger))
						} else {
							rigPrivacyAnswer(t, access, privacy)
						}
					}
					rigPrivacyAnswer(t, access, bus.PrivacyAnswerOpen)
					if captured {
						setPrivacy()
					}
					_, item := expiryCIMail(t)
					subject, data := item.Topic, marshalListenerEnvelope(t, item)
					if message == "undecodable" {
						subject, data = "notifications.team.expiry-undecodable", []byte(`{"source":`)
					}
					sequence := rig.storeRaw(t, subject, data)
					candidate := rig.relays.expiryCandidate(rig.sessionID, rig.streamID(t), bus.StoredMessage{
						Sequence: sequence, Subject: subject, Data: data, Time: rig.now(),
					})
					if err := rig.relays.recordOwed(testwait.Context(t), rig.sessionID, candidate); err != nil {
						t.Fatal(err)
					}
					if !captured {
						setPrivacy()
					}
					for judgment := range 2 {
						notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, candidate.StreamID, nil, nil)
						if err != nil || notice != nil {
							t.Fatalf("judgment %d of mail still stored returned notice %+v, error %v", judgment+1, notice, err)
						}
					}
					wantReads := 1
					if captured {
						wantReads = 0
					}
					if got := expiryRecipientReads(reads, sequence); got != wantReads {
						t.Errorf("two judgments read the owed message %d times, want %d", got, wantReads)
					}
					if owed := rig.readExpiry(t, rig.sessionID).Owed; len(owed) != 1 || owed[0].Sequence != sequence ||
						!owed[0].AccessFacts.Equal(candidate.AccessFacts) {
						t.Fatalf("inspection changed the recorded message's facts: %+v, want %+v", owed, candidate.AccessFacts)
					}
				})
			}
		}
	}
}

func TestTheNextHolderReadsNoRecipientThatAnEarlierOneInspected(t *testing.T) {
	t.Parallel()
	access, rig, reads := newRecipientExpiryRig(t)
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerOpen)
	_, item := expiryCIMail(t)
	data := marshalListenerEnvelope(t, item)
	sequence := rig.storeRaw(t, item.Topic, data)
	candidate := rig.relays.expiryCandidate(rig.sessionID, rig.streamID(t), bus.StoredMessage{
		Sequence: sequence, Subject: item.Topic, Data: data, Time: rig.now(),
	})
	if err := rig.relays.recordOwed(testwait.Context(t), rig.sessionID, candidate); err != nil {
		t.Fatal(err)
	}
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerRestricted)
	requireReads := func(listener *expiryRig, when string, want int) {
		t.Helper()
		notice, err := listener.relays.expiryNotice(testwait.Context(t), rig.sessionID, candidate.StreamID, nil, nil)
		if err != nil || notice != nil {
			t.Fatalf("%s: mail still stored returned notice %+v, error %v", when, notice, err)
		}
		if got := expiryRecipientReads(reads, sequence); got != want {
			t.Fatalf("%s: the listeners read the owed message %d times, want %d", when, got, want)
		}
	}
	requireReads(rig, "after the first holder's judgment", 1)
	next := rig.nextRecipientListener(t)
	requireReads(next, "after the next holder's judgment", 1)
	if err := next.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Owed[0].RecipientRead = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireReads(next, "after a judgment of a record that names no inspection", 2)
}

func TestALossJudgementEndsWithItsTermAndTheNextHolderAsksAgain(t *testing.T) {
	t.Parallel()
	access := newPrivateRigWith(t, privateRigOptions{url: expiryURL(t), clock: newAheadClock()})
	released, release := newRelease(t)
	asked := make(chan struct{}, 8)
	var questions atomic.Int32
	rig := recipientExpiryRigAsking(t, access, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Named != nil {
			questions.Add(1)
			asked <- struct{}{}
			select {
			case <-released:
			case <-ctx.Done():
				return bus.DispatchSessionAccessAnswer{}, ctx.Err()
			}
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	awaitReceivingReports(t, access)
	data := routed(t, issueEvent("INFRA", "plan.recorded", map[string]string{"issue": "INFRA-1"}), infraEvent, "")
	lost := rig.relays.expiryCandidate(rig.sessionID, rig.streamID(t), bus.StoredMessage{
		Sequence: rig.storeRaw(t, infraEvent, data), Subject: infraEvent, Data: data, Time: rig.now(),
	})
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Lose(lost)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := string(mustJSON(t, rig.readExpiry(t, rig.sessionID)))
	awaitRuns := func(what string, most int) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			rig.relays.runs.mu.Lock()
			defer rig.relays.runs.mu.Unlock()
			return rig.relays.runs.n <= most
		})
	}

	rig.attach(t, nil)
	testwait.Receive(t, "the first term's question about the loss", asked)
	rig.relays.setOwned(false)
	awaitRuns("the session's relay to end", 1)
	release()
	awaitRuns("the judgement beside the relay's start to end", 0)
	if after := string(mustJSON(t, rig.readExpiry(t, rig.sessionID))); after != before {
		t.Fatalf("the ended term wrote the record on a late answer: %s, want %s", after, before)
	}

	earlier := questions.Load()
	next := rig.nextRecipientListener(t)
	notice, err := next.relays.expiryNotice(testwait.Context(t), rig.sessionID, lost.StreamID, nil, nil)
	if err != nil || notice == nil {
		t.Fatalf("the next holder told no loss: notice %+v, error %v", notice, err)
	}
	if asks := questions.Load() - earlier; asks != 1 {
		t.Fatalf("the next holder asked Dispatch %d times about the loss, want once", asks)
	}
	if named := next.reported(t, rig.sessionID, lossKey(notice.key)); !slices.Equal(named, []session.ExpiryKey{lost.Key()}) {
		t.Fatalf("the next holder's notice names %+v, want the loss at %d", named, lost.Sequence)
	}
}

func TestANoticeThatReplacesARefusedOneIsToldUnderItsConsumer(t *testing.T) {
	t.Parallel()
	const refused, allowed = "dispatch-41", "dispatch-42"
	access := newPrivateRigWith(t, privateRigOptions{url: expiryURL(t), clock: newAheadClock()})
	rig := recipientExpiryRigAsking(t, access, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: request.Named == nil || request.Named.EventID != refused, Settled: true}, nil
	})
	awaitReceivingReports(t, access)
	streamID := rig.streamID(t)
	lost := func(eventID string) session.ExpiryCandidate {
		data := alteredEvent(t, routed(t, issueEvent("INFRA", "plan.recorded", map[string]string{"issue": "INFRA-1"}), infraEvent, ""), func(item *contracts.Envelope) {
			item.EventID = eventID
		})
		return rig.relays.expiryCandidate(rig.sessionID, streamID, bus.StoredMessage{
			Sequence: rig.storeRaw(t, infraEvent, data), Subject: infraEvent, Data: data, Time: rig.now(),
		})
	}
	withdrawn, due := lost(refused), lost(allowed)
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Lost = []session.ExpiryCandidate{withdrawn, due}
		record.Expiry.Reports = []session.ExpiryReport{{Key: session.ExpiryReportKey(1), Losses: []session.ExpiryKey{withdrawn.Key()}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	began := time.Date(2026, 12, 28, 12, 0, 0, 13, time.UTC)
	run := &relayRun{sessionID: rig.sessionID}
	rig.relays.relayFor(rig.sessionID, nil, run, relayStartRegistration)
	rig.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: streamID, CreatedAt: began})

	notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, streamID, nil, nil)
	if err != nil || notice == nil {
		t.Fatalf("the loss that the session may hear of gave the notice %+v, error %v", notice, err)
	}
	expiry := rig.readExpiry(t, rig.sessionID)
	if len(expiry.Reports) != 1 || !slices.Equal(expiry.Reports[0].Losses, []session.ExpiryKey{due.Key()}) {
		t.Fatalf("the record holds the reports %+v, want only one of the loss at %d", expiry.Reports, due.Sequence)
	}
	if !expiry.ToldUnder.Equal(began) {
		t.Fatalf("the record says that the session was told under the consumer made at %s, want the one made at %s", expiry.ToldUnder, began)
	}
}

func TestNonDispatchExpiryFactsStayOneSetAcrossARestriction(t *testing.T) {
	t.Parallel()
	access, rig, _ := newRecipientExpiryRig(t)
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerOpen)
	_, item := expiryCIMail(t)
	data, streamID := marshalListenerEnvelope(t, item), rig.streamID(t)
	var first uint64
	for _, privacy := range []string{bus.PrivacyAnswerOpen, bus.PrivacyAnswerRestricted} {
		rigPrivacyAnswer(t, access, privacy)
		sequence := rig.storeRaw(t, item.Topic, data)
		if first == 0 {
			first = sequence
		}
		candidate := rig.relays.expiryCandidate(rig.sessionID, streamID, bus.StoredMessage{
			Sequence: sequence, Subject: item.Topic, Data: data, Time: rig.now(),
		})
		if err := rig.relays.recordOwed(testwait.Context(t), rig.sessionID, candidate); err != nil {
			t.Fatal(err)
		}
	}
	if owed := rig.readExpiry(t, rig.sessionID).Owed; len(owed) != 1 || owed[0].Sequence != first {
		t.Fatalf("equal GitHub mail across a restriction made separate sets: %+v", owed)
	}
}

func TestAnOwedMessageMissingAheadOfTheFrontHoldsNoOtherNotice(t *testing.T) {
	t.Parallel()
	access, rig, reads := newRecipientExpiryRig(t)
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerOpen)
	lost := rig.store(t, rig.inbox())
	rig.ageOut(t, lost)
	rig.storeBeside(t)
	_, item := expiryCIMail(t)
	data := marshalListenerEnvelope(t, item)
	missing := rig.storeRaw(t, item.Topic, data)
	candidate := rig.relays.expiryCandidate(rig.sessionID, rig.streamID(t), bus.StoredMessage{
		Sequence: missing, Subject: item.Topic, Data: data, Time: rig.now(),
	})
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Owe(candidate)
		record.Expiry.Lose(session.ExpiryCandidate{StreamID: candidate.StreamID, Sequence: lost})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, missing); err != nil {
		t.Fatal(err)
	}
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerRestricted)
	stream, err := rig.harness.client.ExpiryStream(testwait.Context(t))
	if err != nil || stream.First <= lost || stream.First >= missing {
		t.Fatalf("the stream's front is %d (%v), want it after %d and before the missing message at %d", stream.First, err, lost, missing)
	}
	notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, candidate.StreamID, nil, nil)
	if err != nil || notice == nil {
		t.Fatalf("the missing owed message suppressed the other loss's notice: %+v, %v", notice, err)
	}
	if got := rig.reported(t, rig.sessionID, lossKey(notice.key)); !slices.Equal(got, []session.ExpiryKey{{StreamID: candidate.StreamID, Sequence: lost}}) {
		t.Fatalf("the notice names %+v, want only the independently known loss at %d", got, lost)
	}
	if owed := rig.readExpiry(t, rig.sessionID).Owed; len(owed) != 1 || !owed[0].AccessFacts.Equal(candidate.AccessFacts) {
		t.Fatalf("a missing identity read changed the owed message's existing facts: %+v", owed)
	}
	if got := expiryRecipientReads(reads, missing); got != 1 {
		t.Fatalf("the missing message was read %d times, want once", got)
	}
	if again, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, candidate.StreamID, nil, nil); err != nil || again == nil || again.key != notice.key {
		t.Fatalf("the next judgment lost the other loss's existing notice: %+v, %v", again, err)
	}
	if got := expiryRecipientReads(reads, missing); got != 2 {
		t.Fatalf("two judgments read the missing message %d times, want two because neither inspected it", got)
	}
}

func TestAnUnansweredExpiryIdentityReadWritesNothingUntilReadsResume(t *testing.T) {
	t.Parallel()
	url := expiryURL(t)
	unanswered := testnats.StartUnansweredRelayOn(t, url, storedReads)
	client := relayRigClient(t, unanswered.URL(), bus.WithKeepInterval(backgroundReadsHeld), bus.WithRequestWait(time.Second))
	relay := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	access := newPrivateRigWith(t, privateRigOptions{relay: relay, clock: newAheadClock()})
	rig := recipientExpiryRigOn(t, access)
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerOpen)
	lost := rig.store(t, rig.inbox())
	rig.ageOut(t, lost)
	rig.storeBeside(t)
	_, item := expiryCIMail(t)
	data := marshalListenerEnvelope(t, item)
	sequence := rig.storeRaw(t, item.Topic, data)
	candidate := rig.relays.expiryCandidate(rig.sessionID, rig.streamID(t), bus.StoredMessage{
		Sequence: sequence, Subject: item.Topic, Data: data, Time: rig.now(),
	})
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Owe(candidate)
		record.Expiry.Lose(session.ExpiryCandidate{StreamID: candidate.StreamID, Sequence: lost})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerRestricted)
	bucket, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	before, err := bucket.Get(rig.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	unanswered.Arm(1)
	for judgment, want := range []error{bus.ErrStoredReadUnanswered, bus.ErrStoredReadsHeld} {
		notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, candidate.StreamID, nil, nil)
		if notice != nil || !errors.Is(err, want) {
			t.Fatalf("judgment %d returned notice %+v, error %v, want no notice and %v", judgment+1, notice, err, want)
		}
		after, err := bucket.Get(rig.sessionID)
		if err != nil || after.Revision() != before.Revision() {
			t.Fatalf("an unfinished identity read wrote the record: before %d, after %+v, error %v", before.Revision(), after, err)
		}
	}
	if got := unanswered.Sent(); got != 1 {
		t.Fatalf("the unanswered and held judgments sent %d stored reads, want one", got)
	}
	client.ResumeStoredReads()
	notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, candidate.StreamID, nil, nil)
	if err != nil || notice == nil {
		t.Fatalf("the judgment after reads resumed returned notice %+v, error %v", notice, err)
	}
	if got := rig.reported(t, rig.sessionID, lossKey(notice.key)); !slices.Equal(got, []session.ExpiryKey{{StreamID: candidate.StreamID, Sequence: lost}}) {
		t.Fatalf("the recovered notice names %+v, want the loss at %d", got, lost)
	}
}

func TestAnExpiryWriteConflictReusesIdentityReadsAndReadsNewMailOnce(t *testing.T) {
	t.Parallel()
	access, rig, reads := newRecipientExpiryRig(t)
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerOpen)
	_, item := expiryCIMail(t)
	data, streamID := marshalListenerEnvelope(t, item), rig.streamID(t)
	candidates := make([]session.ExpiryCandidate, 2)
	for i := range candidates {
		sequence := rig.storeRaw(t, item.Topic, data)
		candidates[i] = rig.relays.expiryCandidate(rig.sessionID, streamID, bus.StoredMessage{
			Sequence: sequence, Subject: item.Topic, Data: data, Time: rig.now(),
		})
	}
	if err := rig.relays.recordOwed(testwait.Context(t), rig.sessionID, candidates[0]); err != nil {
		t.Fatal(err)
	}
	winner := rig.deps.known
	probe := &bucketWriteProbe{}
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(probe.wrap)))
	var raced atomic.Bool
	probe.set(func() {
		probe.beforeSend = func(_, key string) error {
			if key != rig.sessionID || !raced.CompareAndSwap(false, true) {
				return nil
			}
			return winner.UpdateExpiry(testwait.Context(t), rig.sessionID, func(record *session.KnownSession, _ uint64) error {
				record.Expiry.Owed[0].AccessFacts.Projects = []string{"FACTS-OF-THE-OTHER-RELEASE"}
				next := candidates[1]
				next.AccessFacts.Projects = []string{"ANOTHER-SET"}
				record.Expiry.Owe(next)
				return nil
			})
		}
	})
	rigPrivacyAnswer(t, access, bus.PrivacyAnswerRestricted)
	notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, streamID, nil, nil)
	if err != nil || notice != nil {
		t.Fatalf("the conflicted judgment returned notice %+v, error %v", notice, err)
	}
	if !raced.Load() || probe.conflicts.Load() != 1 {
		t.Fatalf("the competing record caused %d conflicts, want one", probe.conflicts.Load())
	}
	for _, candidate := range candidates {
		if got := expiryRecipientReads(reads, candidate.Sequence); got != 1 {
			t.Errorf("the judgment read sequence %d %d times across its write conflict, want once", candidate.Sequence, got)
		}
	}
	owed := rig.readExpiry(t, rig.sessionID).Owed
	if len(owed) != 2 || owed[0].Sequence != candidates[0].Sequence || owed[1].Sequence != candidates[1].Sequence ||
		!slices.Equal(owed[0].AccessFacts.Projects, []string{"FACTS-OF-THE-OTHER-RELEASE"}) ||
		!slices.Equal(owed[1].AccessFacts.Projects, []string{"ANOTHER-SET"}) {
		t.Fatalf("reusing identity reads overwrote the newer record's facts or grouping: %+v", owed)
	}
	if notice, err := rig.relays.expiryNotice(testwait.Context(t), rig.sessionID, streamID, nil, nil); err != nil || notice != nil {
		t.Fatalf("the next judgment returned notice %+v, error %v", notice, err)
	}
	for _, candidate := range candidates {
		if got := expiryRecipientReads(reads, candidate.Sequence); got != 1 {
			t.Errorf("the next judgment reread sequence %d: %d identity reads, want one", candidate.Sequence, got)
		}
	}
}
