package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const topicBeforeTheMove = "notifications.slack.C0BEFORE"

func (r *moveRecords) putReturned(t *testing.T, sessionID, log string, start uint64, change func(*native.TransferStart)) {
	t.Helper()
	r.put(t, sessionID, func(record *native.Transfer) {
		moveEnded(native.SideLegacy, false)(record)
		record.To, record.Log, record.Change.Place = native.SideLegacy, log, 2
		record.Change.Start = &native.TransferStart{Seq: start, Source: native.StartSourceNewSide, Log: log, Topics: []string{otherTopic}}
		change(record.Change.Start)
	})
}

func (rig *relayRig) storedLetters(t *testing.T) (letters []contracts.Envelope) {
	t.Helper()
	stored, err := readStoredFrom(testwait.Context(t), rig.harness.client, ">", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range stored {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && strings.HasPrefix(item.PayloadSummary, "Envoy changed how your session") {
			letters = append(letters, item)
		}
	}
	return letters
}

func (rig *relayRig) storedReady(t *testing.T, project string) (reports []listenerwire.DeliveryReady) {
	t.Helper()
	stored, err := readStoredFrom(testwait.Context(t), rig.harness.client, contracts.LegionWakeSubject(project), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range stored {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil || item.Source != "envoy" {
			t.Fatalf("the project's wake lane holds %s, %v; want an envelope of envoy", message.Data, err)
		}
		report, err := listenerwire.DecodeDeliveryReady(item.Payload)
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, report)
	}
	return reports
}

func newReturnRig(t *testing.T, sessionID string) (*relayRig, *moveRecords) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agents.Put(testwait.Context(t), legionagents.Entry{
		SessionID: sessionID, LegionProject: "infra", Issue: "INFRA-1", Role: "implementer", RoleToken: "legion-infra-infra-1-implementer",
		Title: "an agent that went back", Harness: "omp", StartedAt: "2026-12-09T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	rig.relays.cfg.handoff = &legionHandoff{agents: newLegionAgentRegistry(agents)}
	records := followMoves(t, rig.sessionConsumerRig)
	rig.relays.setOwned(endlessTerm())
	return rig, records
}

func (r *moveRecords) leave(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	r.put(t, sessionID, moveDeletes)
	r.delivery.askSide(testwait.Context(t), sessionID, nil)
	r.delivery.handedOver.work.Wait()
	rig.requireNoConsumer(t, sessionID)
}

func TestASessionThatComesBackGoesOnWhereItsRecordSays(t *testing.T) {
	t.Parallel()
	const session = "ses_comes_back"
	rig, records := newReturnRig(t, session)
	standIn := startSessionStandIn(t, rig.url, session, answerDone)
	rig.subscribe(t, consumerRegistration(session, "epoch-1", topicBeforeTheMove))
	records.leave(t, rig, session)

	_, start := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	first, _ := rig.storeEvent(t, otherTopic)
	rig.storeEvent(t, topicBeforeTheMove)
	unread := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	records.putReturned(t, session, rig.streamID(t), start, func(s *native.TransferStart) { s.Back = &native.TransferBack{UnreadSince: unread} })
	answer := rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != start+1 {
		t.Fatalf("answer %s, want the consumer after %d, where the record starts", answer.raw, start)
	}
	standIn.noneBefore(t, first)
	row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), session)
	if want := []string{contracts.LegacyAgentSubject(session), otherTopic}; err != nil || !slices.Equal(row.Topics, want) || row.Stay != 2 {
		t.Fatalf("the row is %+v, %v; want the topics %v of the stay 2", row, err, want)
	}

	waitFor(t, "the letter about the return", func() bool { return len(rig.storedLetters(t)) == 1 })
	reports := rig.storedReady(t, "infra")
	if len(reports) != 1 || reports[0].Session != session || reports[0].Path != listenerwire.DeliveryReadyPathOld || reports[0].MissingSince == nil || *reports[0].MissingSince != unread.UnixMilli() {
		t.Fatalf("the project's wake lane holds the reports %+v, want one of %s on the old path with mail missing since %s", reports, session, unread)
	}
}

func TestTheLetterAboutAReturnWaitsForTheComparisonAndComesOnce(t *testing.T) {
	t.Parallel()
	const session = "ses_told_once"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	lost := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	back := native.TransferBack{Places: &native.TransferPlaces{Since: lost.Add(time.Hour), Until: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}}
	put := func() {
		records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(s *native.TransferStart) {
			s.Lost, s.Back = []native.TransferLoss{{Since: lost}}, nil
			if back != (native.TransferBack{}) {
				s.Back = &back
			}
		})
	}
	finish := func(when string, waits bool, letters, reports int) {
		t.Helper()
		got, err := rig.relays.finishReturnOnce(testwait.Context(t), session)
		if err != nil || got != waits {
			t.Fatalf("%s: the listener waits %t, %v; want %t", when, got, err, waits)
		}
		if told, ready := len(rig.storedLetters(t)), len(rig.storedReady(t, "infra")); told != letters || ready != reports {
			t.Fatalf("%s: %d letters and %d reports are stored, want %d and %d", when, told, ready, letters, reports)
		}
	}
	put()
	finish("without a consumer of this stay", true, 0, 0)
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	finish("while the comparison is owed", true, 0, 1)
	back.Places = nil
	put()
	finish("once it is done", false, 1, 1)
	rig.subscribe(t, consumerRegistration(session, "epoch-3"))
	finish("after another registration", false, 1, 1)
	back.WentTo = &native.TransferWentTo{SessionID: "ses_took_its_place", Since: lost.Add(-time.Hour)}
	put()
	finish("once an owed end names where mail went", false, 2, 1)
	finish("after the second letter", false, 2, 1)
	letters := rig.storedLetters(t)
	if letters[0].EventID == letters[1].EventID || strings.Contains(letters[0].Payload, back.WentTo.SessionID) || !strings.Contains(letters[1].Payload, back.WentTo.SessionID) {
		t.Fatalf("the letters are %+v, want a second one of its own that names %s", letters, back.WentTo.SessionID)
	}
}

func TestAProjectThatCannotBeReadHoldsNoLetterBack(t *testing.T) {
	t.Parallel()
	const session, key = "ses_project_unread", "session.ses_project_unread"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	agents, err := rig.harness.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := agents.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agents.Put(key, []byte("{")); err != nil {
		t.Fatal(err)
	}
	records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(s *native.TransferStart) {
		s.Lost = []native.TransferLoss{{Since: time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)}}
	})
	records.delivery.askSide(testwait.Context(t), session, nil)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))

	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), session); err == nil {
		t.Fatal("the listener finished with a session whose project it could not read, want an error so that it tries again")
	}
	if letters, reports := len(rig.storedLetters(t)), len(rig.storedReady(t, "infra")); letters != 1 || reports != 0 {
		t.Fatalf("with an unreadable entry %d letters and %d reports are stored, want 1 and 0", letters, reports)
	}
	if _, err := agents.Put(key, whole.Value()); err != nil {
		t.Fatal(err)
	}
	if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), session); waits || err != nil {
		t.Fatalf("with the entry back the listener waits %t, %v; want it done", waits, err)
	}
	if letters, reports := len(rig.storedLetters(t)), len(rig.storedReady(t, "infra")); letters != 1 || reports != 1 {
		t.Fatalf("with the entry back %d letters and %d reports are stored, want one of each", letters, reports)
	}
}

func TestMailThatTheWalkPassedBeforeAReturnIsTold(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	records := followMoves(t, rig.sessionConsumerRig)
	rig.elsewhere.delivery = records.delivery
	records.delivery.returned.ctx = nil
	records.leave(t, rig.relayRig, expirySession)
	start := rig.storeBeside(t)
	lost := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	records.putReturned(t, expirySession, rig.streamID(t), start, func(*native.TransferStart) {})
	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), expirySession); err != nil {
		t.Fatal(err)
	}
	rig.ageOut(t, lost)
	rig.requireGaps(t, "while the session can still prove that it lost nothing", expiryReturn{}, false)
	rig.times.pass(session.ExpiryLossPatience)
	rig.setClock(rig.now())
	rig.requireGaps(t, "an hour after mail of the time on the new side has expired", expiryReturn{}, true, false)
}

func TestTheLetterAboutAReturnFitsWithTheLongestNames(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	names := slices.Repeat([]string{strings.Repeat("ü", 128)}, 20)
	letter, tells := letterOfReturn("ses_long", native.TransferChange{Side: native.SideLegacy, Start: &native.TransferStart{
		Reason: native.FloorUnknownUnreadable, Lost: []native.TransferLoss{{Since: at, OpenStart: true}},
		Back: &native.TransferBack{
			UnreadSince: at, WentTo: &native.TransferWentTo{SessionID: names[0], Since: at},
			Left: &native.TransferLeft{Known: true, Messages: 7, OldestAt: at, Sessions: names, MoreSessions: 1, Senders: names, MoreSenders: true, Subagents: names, MoreSubagents: 1},
		},
	}}, at)
	letter.EventID, letter.DedupeKey = "0123456789abcdef0123456789abcdef", bus.PublishDedupePrefix+"0123456789abcdef0123456789abcdef"
	if err := deadLetterRefusal("ses_long", letter); !tells || err != nil {
		t.Fatalf("the letter tells %t and is refused: %v", tells, err)
	}
	if _, tells := letterOfReturn("ses_long", native.TransferChange{Side: native.SideLegacy, Start: &native.TransferStart{}}, at); tells {
		t.Fatal("a return that leaves nothing to tell has a letter")
	}
}
