package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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
	records := rig.followReturns(t, sessionID)
	rig.relays.setOwned(endlessTerm())
	return rig, records
}

func (rig *relayRig) followReturns(t *testing.T, sessionID string) *moveRecords {
	t.Helper()
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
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
	return followMoves(t, rig.sessionConsumerRig)
}

func (rig *relayRig) bringBack(t *testing.T, records *moveRecords, sessionID string) {
	t.Helper()
	records.delivery.returned.ctx = nil
	records.putReturned(t, sessionID, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
	records.delivery.askSide(testwait.Context(t), sessionID, nil)
}

func (rig *relayRig) finishWithReturn(t *testing.T, sessionID string) {
	t.Helper()
	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), sessionID); err != nil {
		t.Fatal(err)
	}
}

func (rig *relayRig) awaitUnmarkedRow(t *testing.T, sessionID string) {
	t.Helper()
	waitFor(t, "the listener to see that no row of "+sessionID+" bears its stay's number", func() bool { return !tookReturn(rig.deps, sessionID, 2) })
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

// The session's record still promises the start that it was told before it left. Each registration and each restart of
// its relay after the return could go back there.
func TestAPromiseFromBeforeASessionLeftBringsNoFinishedMailBack(t *testing.T) {
	t.Parallel()
	const session = "ses_promised_before_it_left"
	rig, records := newReturnRig(t, session)
	standIn := startSessionStandIn(t, rig.url, session, func(frame relayedFrame) []string {
		if frame.item.Topic == otherTopic {
			return []string{bus.RelayReplyReceived}
		}
		return answerDone(frame)
	})
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	entry := rig.entry(t, session)
	entry.ConsumerCreatedAt = time.Time{}
	entry.MarkConsumerUnconfirmed()
	if err := rig.harness.sessions.Put(session, entry); err != nil {
		t.Fatal(err)
	}
	records.leave(t, rig, session)

	_, start := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	if promised := rig.entry(t, session).PromisedStart(); promised == 0 || promised > start {
		t.Fatalf("control: the record of %s promises the start %d, want one up to %d", session, promised, start)
	}
	records.putReturned(t, session, rig.streamID(t), start, func(*native.TransferStart) {})
	finished, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	registers := func(epoch string) {
		t.Helper()
		if answer := rig.subscribe(t, consumerRegistration(session, epoch)); answer.Delivery == nil || answer.Delivery.ConsumerStart < start+1 {
			t.Errorf("answer %s, want no start up to %d, where the session's stay begins", answer.raw, start)
		}
	}
	registers("epoch-2")
	standIn.next(t, finished)
	awaitAcked(t, rig.consumers, session, seq)
	made := rig.created(t, session)
	for range 2 {
		registers("epoch-2")
		rig.requireSameConsumer(t, session, made)
	}

	unfinished, _ := rig.storeEvent(t, otherTopic)
	standIn.next(t, unfinished)
	registers("epoch-3")
	standIn.next(t, unfinished)
	made = rig.created(t, session)
	registers("epoch-3")
	rig.requireSameConsumer(t, session, made)
	rig.noneThroughMarker(t, standIn, session)
}

func TestAPromiseCountsOnlyInTheStayThatItWasMadeIn(t *testing.T) {
	t.Parallel()
	for name, stay := range map[string]uint64{"before the session left": 0, "after its return": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_promised_in_a_stay"
			rig := newSessionConsumerRig(t)
			records := followMoves(t, rig)
			records.delivery.returned.ctx = nil
			start := rig.store(t, contracts.LegacyAgentSubject("ses_another"))
			promised, want := rig.store(t, contracts.LegacyAgentSubject(session)), rig.store(t, contracts.LegacyAgentSubject(session))
			records.putReturned(t, session, rig.streamID(t), start, func(*native.TransferStart) {})
			records.delivery.askSide(testwait.Context(t), session, nil)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			makeLater := rig.anotherConsumerAt(t, session, want)
			if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, session)); err != nil {
				t.Fatal(err)
			}
			makeLater()
			entry := rig.entry(t, session)
			if entry.ConsumerStart != promised || entry.ConsumerStay != 2 {
				t.Fatalf("control: the record of %s names the start %d of the stay %d, want %d of 2", session, entry.ConsumerStart, entry.ConsumerStay, promised)
			}
			entry.ConsumerCreatedAt, entry.ConsumerStay = time.Time{}, stay
			entry.MarkConsumerUnconfirmed()
			if err := rig.harness.sessions.Put(session, entry); err != nil {
				t.Fatal(err)
			}
			if stay != 0 {
				want = promised
			}
			rig.subscribe(t, consumerRegistration(session, "epoch-2"))
			if got := rig.startSeq(t, session); got != want {
				t.Fatalf("the consumer of %s starts at %d, want %d", session, got, want)
			}
		})
	}
}

func TestAReturnDuringAnUnansweredCreateIsToldNoPlaceBeforeIt(t *testing.T) {
	t.Parallel()
	c := startCutOffCreate(t, "ses_back_during_its_create", false, nil)
	records := followMoves(t, c.sessionConsumerRig)
	records.delivery.returned.ctx = nil
	records.putReturned(t, c.sessionID, c.streamID, c.asked, func(*native.TransferStart) {})
	records.delivery.askSide(testwait.Context(t), c.sessionID, nil)

	again := c.subscribe(t, consumerResumeRegistration(c.sessionID, "epoch-2", c.streamID, c.asked-1))
	requireLateCreateAnswer(t, again, c.sessionID, c.streamID, c.asked+1)
	if promised := c.entry(t, c.sessionID).PromisedStart(); promised != c.asked+1 {
		t.Fatalf("the record of %s promises the start %d, want %d, where the session's stay begins", c.sessionID, promised, c.asked+1)
	}
}

func TestATopicThatIsEndedBeforeTheListenerTakesAReturnOverStaysOut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		left         bool
		method, path string
		body         string
	}{
		"by the session":                        {true, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_ends_a_topic","topics":["` + otherTopic + `"]}`},
		"by the session, before the first look": {false, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_ends_a_topic","topics":["` + otherTopic + `"]}`},
		"with all others":                       {true, http.MethodDelete, "/v1/interests/ses_ends_a_topic", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_ends_a_topic"
			rig, records := newReturnRig(t, session)
			records.delivery.returned.ctx = nil
			ends := func(body string) *httptest.ResponseRecorder {
				answer := httptest.NewRecorder()
				rig.mux.ServeHTTP(answer, httptest.NewRequest(c.method, c.path, strings.NewReader(body)))
				return answer
			}
			if c.left {
				rig.subscribe(t, consumerRegistration(session, "epoch-1", topicBeforeTheMove))
				records.leave(t, rig, session)
				if c.body != "" {
					if answer := ends(c.body); answer.Code != http.StatusOK {
						t.Fatalf("while the other path serves the session, a topic's end was answered %d %s; want %d", answer.Code, answer.Body, http.StatusOK)
					}
				}
			}
			records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
			if c.left {
				records.reads.fail.Store(true)
				if answer := ends(c.body); answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), listenerwire.CodeBusUnanswered) {
					t.Fatalf("while nothing says whether the session came back, the topic's end was answered %d %s; want %d %s", answer.Code, answer.Body, http.StatusServiceUnavailable, listenerwire.CodeBusUnanswered)
				}
				if answer := ends(strings.ReplaceAll(c.body, session, "ses_stayed")); c.body != "" && answer.Code != http.StatusOK {
					t.Fatalf("meanwhile the topic's end of a session that never left was answered %d %s", answer.Code, answer.Body)
				}
				records.reads.fail.Store(false)
			}
			if answer := ends(c.body); answer.Code != http.StatusOK && answer.Code != http.StatusNoContent {
				t.Fatalf("the topic's end was answered %d %s", answer.Code, answer.Body)
			}
			rig.subscribe(t, consumerRegistration(session, "epoch-2"))
			row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), session)
			if want := []string{contracts.LegacyAgentSubject(session)}; err != nil || !slices.Equal(row.Topics, want) || row.Stay != 2 {
				t.Fatalf("after the session's registration the row is %+v, %v; want the topics %v of the stay 2", row, err, want)
			}
		})
	}
}

func TestARegistrationThatHearsOfAReturnTooLateIsAskedForAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_returned_unheard"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
	if err := rig.deps.registry.TakeReturn(testwait.Context(t), session, 2, []string{otherTopic}, func() (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	rig.refusedSubscribe(t, consumerRegistration(session, "epoch-2")).requireRefused(t, http.StatusServiceUnavailable, listenerwire.CodePathUnknown)
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	if entry := rig.entry(t, session); entry.ConsumerStay != 2 {
		t.Fatalf("the session's entry is of the stay %d, want 2", entry.ConsumerStay)
	}
}

func TestATopicThatIsEndedOnTheWayBackIsAskedForAgain(t *testing.T) {
	t.Parallel()
	const session, role = "ses_ends_one_too_early", "notifications.role.ends-too-early"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	rig.subscribe(t, consumerRegistration(session, "epoch-1", topicBeforeTheMove))
	ends := func(topic string, status int, code string, follows bool) {
		t.Helper()
		answer := httptest.NewRecorder()
		rig.mux.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(`{"session_id":"`+session+`","topics":["`+topic+`"]}`)))
		var refused listenerwire.APIError
		if err := json.Unmarshal(answer.Body.Bytes(), &refused); err != nil || answer.Code != status || refused.Code != code {
			t.Errorf("the end of %s was answered %d %s, want %d %q", topic, answer.Code, answer.Body, status, code)
		}
		row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), session)
		if err != nil || slices.Contains(row.Topics, topicBeforeTheMove) != follows {
			t.Errorf("after the end of %s the row is %+v, %v; want %s in it: %t", topic, row, err, topicBeforeTheMove, follows)
		}
	}
	records.put(t, session, func(r *native.Transfer) { r.To = native.SideLegacy })
	records.delivery.askSide(testwait.Context(t), session, nil)
	ends(topicBeforeTheMove, http.StatusServiceUnavailable, listenerwire.CodePathElsewhere, true)
	ends(role, http.StatusOK, "", true)
	records.put(t, session, moveEnded(native.SideLegacy, false))
	ends(topicBeforeTheMove, http.StatusOK, "", false)
}

func TestATopicThatIsEndedDuringTheFirstLookStaysOut(t *testing.T) {
	t.Parallel()
	const session = "ses_ends_one_at_the_start"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	rig.subscribe(t, consumerRegistration(session, "epoch-1", otherTopic))
	records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
	whileTheFirstLookBegins(t, records, func() {
		if err := records.delivery.takeReturnBeforeRemoval(testwait.Context(t), rig.deps, session, []string{otherTopic}); err != nil {
			t.Fatal(err)
		}
	})
	if row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), session); err != nil || row.Stay != 2 {
		t.Fatalf("before the topic leaves it, the row is %+v, %v; want the one of the stay 2, which no look takes over again", row, err)
	}
}

func whileTheFirstLookBegins(t *testing.T, records *moveRecords, act func()) {
	t.Helper()
	begun, released := make(chan struct{}), make(chan struct{})
	var asked atomic.Int64
	wait := func(ctx context.Context) {
		switch asked.Add(1) {
		case 1:
			records.follow()
			testwait.Receive(t, "the first look to read its first record", begun)
		case 3:
			close(begun)
			select {
			case <-released:
			case <-ctx.Done():
			}
		}
	}
	records.reads.wait.Store(&wait)
	act()
	records.reads.wait.Store(nil)
	close(released)
}

func TestAListenerThatStartsRepairsNoNewerConsumer(t *testing.T) {
	t.Parallel()
	const session = "ses_repaired_at_the_start"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	rig.subscribe(t, consumerRegistration(session, "epoch-1", otherTopic))
	rig.store(t, otherTopic)
	back := bus.SessionReturn{Stay: 2, Start: rig.store(t, otherTopic), Log: rig.streamID(t)}
	records.putReturned(t, session, back.Log, back.Start, func(*native.TransferStart) {})
	other, err := bus.ConnectSessionConsumers([]string{rig.url}, 0, nil, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	other.SetReturns(func(string) bus.SessionReturn { return back })
	if _, err := other.Ensure(testwait.Context(t), session, rig.filters(t, session), 0); err != nil {
		t.Fatal(err)
	}
	made := rig.created(t, session)
	whileTheFirstLookBegins(t, records, func() {
		records.delivery.repairRegistered(testwait.Context(t), rig.deps, session, repairFloor{}, repairAfterRegistration)
	})
	rig.requireSameConsumer(t, session, made)
}

func TestTopicsThatASessionEndedStayOutThoughItsKnownRecordIsDamaged(t *testing.T) {
	t.Parallel()
	const session = "ses_ended_all_damaged"
	rig, records := newReturnRig(t, session)
	records.delivery.returned.ctx = nil
	records.putReturned(t, session, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
	records.delivery.askSide(testwait.Context(t), session, nil)
	rig.subscribe(t, consumerRegistration(session, "epoch-1"))
	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), session); err != nil {
		t.Fatal(err)
	}
	known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := known.Get(session)
	if err != nil {
		t.Fatal(err)
	}
	withoutItsPieces := append([]byte(`{"chunked":{"generation":"gone","chunks":1,"bytes":1,"sha256":""},`), whole.Value()[1:]...)
	if _, err := known.Put(session, withoutItsPieces); err != nil {
		t.Fatal(err)
	}
	rows, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.Delete(session); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the listener to see the damage and that the row is gone", func() bool {
		_, held := rig.deps.known.Get(session)
		return !held && !tookReturn(rig.deps, session, 2)
	})
	if err := records.delivery.takeReturn(testwait.Context(t), rig.deps, session, 2); err != nil {
		t.Fatal(err)
	}
	if row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), session); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("before the session registers the row is %+v, %v; want none", row, err)
	}
	rig.subscribe(t, consumerRegistration(session, "epoch-2"))
	row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), session)
	if err != nil || slices.Contains(row.Topics, otherTopic) || row.Stay != 2 {
		t.Fatalf("the row is %+v, %v; want one of the stay 2 without the topic that the session ended", row, err)
	}
}

func TestTopicsThatASessionEndedStayOutWhileNothingSaysThatItHadThem(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_ended_all"
	rig, records := newReturnRig(t, sessionID)
	records.delivery.returned.ctx = nil
	records.putReturned(t, sessionID, rig.streamID(t), rig.store(t, otherTopic), func(*native.TransferStart) {})
	records.delivery.askSide(testwait.Context(t), sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if _, err := rig.relays.finishReturnOnce(testwait.Context(t), sessionID); err != nil {
		t.Fatal(err)
	}
	rows, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.Delete(sessionID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the listener to see that the row is gone", func() bool { return !tookReturn(rig.deps, sessionID, 2) })

	known := rig.deps.known
	rig.deps.known = new(session.KnownSessions)
	if err := records.delivery.takeReturn(testwait.Context(t), rig.deps, sessionID, 2); !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		t.Fatalf("while the known-session records cannot be read the topics are taken over with %v, want %v", err, session.ErrKnownSessionsUnavailable)
	}
	rig.deps.known = known
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), sessionID)
	if want := []string{contracts.LegacyAgentSubject(sessionID)}; err != nil || !slices.Equal(row.Topics, want) || row.Stay != 2 {
		t.Fatalf("the row is %+v, %v; want the topics %v of the stay 2", row, err, want)
	}
}

func TestASessionWhoseRowIsLostSinceItsReturnRegistersWithTopicsOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(rows natsgo.KeyValue, sessionID string) error{
		"gone": func(rows natsgo.KeyValue, sessionID string) error { return rows.Delete(sessionID) },
		"not decodable": func(rows natsgo.KeyValue, sessionID string) error {
			_, err := rows.Put(sessionID, []byte("{"))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const back, stayed = "ses_back_without_a_row", "ses_stayed_without_a_row"
			rig, records := newReturnRig(t, back)
			rig.bringBack(t, records, back)
			rows := interestBucket(t, rig.sessionConsumerRig)
			requireRow := func(when, sessionID string, stay uint64) {
				t.Helper()
				row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), sessionID)
				if want := []string{contracts.LegacyAgentSubject(sessionID), topicBeforeTheMove}; err != nil || !slices.Equal(row.Topics, want) || row.Stay != stay {
					t.Fatalf("%s the row of %s is %+v, %v; want the topics %v of the stay %d", when, sessionID, row, err, want, stay)
				}
			}
			for sessionID, stay := range map[string]uint64{back: 2, stayed: 0} {
				rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", heldFollowed))
				if stay != 0 {
					rig.finishWithReturn(t, sessionID)
				}
				if err := lose(rows, sessionID); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the listener to see that the row is lost", func() bool {
					_, held := rig.deps.registry.Cached(sessionID)
					return !held
				})
				rig.subscribe(t, consumerRegistration(sessionID, "epoch-2", topicBeforeTheMove))
				requireRow("after the registration", sessionID, stay)
			}
			rig.finishWithReturn(t, back)
			requireRow("after the listener finished with the return again", back, 2)

			rig.deps.known = new(session.KnownSessions)
			rig.subscribe(t, consumerRegistration(back, "epoch-3", topicBeforeTheMove))
			requireRow("after a registration without the known-session records", back, 2)
		})
	}
}

func TestATopicFollowedSinceAReturnStaysWhereTheRowLostItsStaysNumber(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_row_of_an_older_build"
	rig, records := newReturnRig(t, sessionID)
	rig.bringBack(t, records, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig.finishWithReturn(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2", topicBeforeTheMove))
	row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), sessionID)
	if err != nil || !slices.Contains(row.Topics, topicBeforeTheMove) {
		t.Fatalf("control: the row is %+v, %v; want %s in it", row, err, topicBeforeTheMove)
	}
	want := row.Topics
	row.Stay = 0
	older, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := interestBucket(t, rig.sessionConsumerRig).Put(sessionID, older); err != nil {
		t.Fatal(err)
	}
	rig.awaitUnmarkedRow(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-3"))
	if row, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), sessionID); err != nil || !slices.Equal(row.Topics, want) || row.Stay != 2 {
		t.Fatalf("the row is %+v, %v; want the topics %v of the stay 2", row, err, want)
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
	opened := rig.relays.cfg.handoff.agents
	rig.relays.cfg.handoff.agents = newLegionAgentRegistry(nil)
	if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), session); !waits || err != nil {
		t.Fatalf("while the registry of agents is not open the listener waits %t, %v; want it to try again", waits, err)
	}
	rig.relays.cfg.handoff.agents = opened
	if waits, err := rig.relays.finishReturnOnce(testwait.Context(t), session); waits || err != nil {
		t.Fatalf("with the entry back the listener waits %t, %v; want it done", waits, err)
	}
	if letters, reports := len(rig.storedLetters(t)), len(rig.storedReady(t, "infra")); letters != 1 || reports != 1 {
		t.Fatalf("with the entry back %d letters and %d reports are stored, want one of each", letters, reports)
	}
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
	}}, at, at)
	letter.EventID, letter.DedupeKey = "0123456789abcdef0123456789abcdef", bus.PublishDedupePrefix+"0123456789abcdef0123456789abcdef"
	const since = "from some time before the earliest time above on"
	if err := deadLetterRefusal("ses_long", letter); !tells || err != nil || !strings.Contains(letter.Payload, since) {
		t.Fatalf("the letter tells %t and is refused: %v; its text is %q", tells, err, letter.Payload)
	}
	if _, tells := letterOfReturn("ses_long", native.TransferChange{Side: native.SideLegacy, Start: &native.TransferStart{}}, time.Time{}, at); tells {
		t.Fatal("a return that leaves nothing to tell has a letter")
	}
	unnamed := native.TransferChange{Side: native.SideLegacy, Start: &native.TransferStart{Back: &native.TransferBack{Left: &native.TransferLeft{Known: true, MoreSubagents: 1}}}}
	if letter, tells := letterOfReturn("ses_long", unnamed, time.Time{}, at); !tells || !strings.Contains(letter.Payload, "subagents") || strings.Contains(letter.Payload, since) {
		t.Fatalf("mail of a subagent that the record only counts tells %t: %q; want a line about it, and no word of a time that it does not name", tells, letter.Payload)
	}
}
