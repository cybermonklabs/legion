package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func messageTo(t *testing.T, issue, sessionID, words string) string {
	t.Helper()
	return payloadOf(t, personsSend(t, sessionID, sessionID, issue, words, "", "m-1:steer"))
}

func childOf(t *testing.T, parent, words string) string {
	t.Helper()
	return payloadOf(t, dispatchEventFrame(t, "INFRA", "issue.created", map[string]any{"title": words, "parent": parent}, "", ""))
}

func commentTo(t *testing.T, sessionID, words string) string {
	t.Helper()
	return payloadOf(t, sentComment(t, sessionID, "INFRA-7", words, "session:"+sessionID, "c-1:steer"))
}

func quoting(t *testing.T, project, sessionID, words string) string {
	t.Helper()
	return replacedIn(t, "commentTo", commentTo(t, sessionID, words), `"reply_block":null`,
		`"reply_block":{"node":"comment/11111111-1111-4111-8111-111111111111#b1","block_id":"b1","text":"the words that it quotes","removed":false},"reply_block_projects":`+payloadJSON(t, []string{project}), 1)
}

func commentBy(t *testing.T, author dispatchActor, sessionID, words string) string {
	t.Helper()
	comment := replacedIn(t, "commentTo", commentTo(t, sessionID, words), `"actor":`+personJSON, `"actor":`+author.written, 1)
	return replacedIn(t, "commentTo", comment, `"author":`+personJSON, `"author":`+author.written, 1)
}

func checkWithResultOf(t *testing.T, project, words string) string {
	t.Helper()
	return payloadOf(t, dispatchEventFrame(t, "INFRA", frameprojects.CheckStateEventType, map[string]any{
		"check": words, "roles": []string{"tester"}, "results": []string{"r-1"},
		"result_sources": []map[string]string{{"project": project, "role": "tester"}},
	}, "", ""))
}

func noticeAbout(t *testing.T, words string, projects ...string) string {
	t.Helper()
	const name = `role.undelivered on INFRA-1, of an event of ["INFRA" "PRIV"]`
	notice := replacedIn(t, name, payloadOf(t, dispatchFrame(t, name)), `"reason":""`, `"reason":`+payloadJSON(t, words), 1)
	return replacedIn(t, name, notice, `"event_projects":["INFRA","PRIV"]`, `"event_projects":`+payloadJSON(t, projects), 1)
}

func dispatchClassOf(t *testing.T, payload string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatalf("decode the payload %s: %v", payload, err)
	}
	if _, delivered := fields["delivery"]; delivered {
		return contracts.ControllerDeliveryDeliberate
	}
	return contracts.ControllerDeliveryRoutine
}

func TestAStoredPrivateItemGivesAStoppedAgentTheWakeAlone(t *testing.T) {
	t.Parallel()
	const (
		target = "ses_stored_private_agent"
		words  = "the words of this message"
	)
	private, public := messageTo(t, "PRIV-7", target, words), messageTo(t, "INFRA-7", target, words)
	direct, unread := messageTo(t, "", target, words), messageTo(t, "", "ses_another", words)
	namesTwo := commentTo(t, target, words)
	asksLogin := payloadOf(t, protectedBy(t, personsSend(t, target, target, "INFRA-7", words, "", "m-1:steer"), `["login:INFRA"]`))
	asksUnreadably := payloadOf(t, protectedBy(t, personsSend(t, target, target, "INFRA-7", words, "", "m-1:steer"), `["login:infra"]`))
	listed := func(projects ...string) *privateProjects {
		now := time.Now()
		copied := newPrivateProjects(nil, logging.New("test"))
		copied.now = func() time.Time { return now }
		copied.recordRead(projects, "", copied.now())
		return copied
	}
	unlisted := newPrivateProjects(nil, logging.New("test"))
	for _, row := range []struct {
		name, source, payload string
		private               *privateProjects
		handedOff, givenBack  bool
	}{
		{"a private item", "dispatch", private, listed("PRIV"), false, false},
		{"an item whose project cannot be read", "dispatch", unread, listed("PRIV"), false, false},
		{"a public item", "dispatch", public, listed("PRIV"), true, false},
		{"a public item with a private parent", "dispatch", childOf(t, "PRIV-1", words), listed("PRIV"), false, false},
		{"a public item with a public parent", "dispatch", childOf(t, "CORE-1", words), listed("PRIV"), true, false},
		{"a public item that quotes a private comment", "dispatch", quoting(t, "PRIV", target, words), listed("PRIV"), false, false},
		{"a public item that quotes a public comment", "dispatch", quoting(t, "CORE", target, words), listed("PRIV"), true, false},
		{"a public comment of a person through another agent", "dispatch", commentBy(t, actorNamed(t, "alice, through ses_foreign_member"), target, words), listed("PRIV"), true, false},
		{"a check with a result of another public project", "dispatch", checkWithResultOf(t, "CORE", words), listed("PRIV"), true, false},
		{"a check with a result of the private project", "dispatch", checkWithResultOf(t, "PRIV", words), listed("PRIV"), false, false},
		{"a notice of an event of another public project", "dispatch", noticeAbout(t, words, "INFRA", "CORE"), listed("PRIV"), true, false},
		{"a notice of an event of the private project", "dispatch", noticeAbout(t, words, "INFRA", "PRIV"), listed("PRIV"), false, false},
		{"a public comment that names two agents", "dispatch", namesTwo, listed("PRIV"), true, false},
		{"a person's direct message, which names no project", "dispatch", direct, listed("PRIV"), true, false},
		{"an item that names no project", "agent", words, listed("PRIV"), true, false},
		{"an item that names no project, the list unread", "agent", words, unlisted, true, false},
		{"an item whose project cannot be read, no project private", "dispatch", unread, listed(), true, false},
		{"a private item on a listener with no list", "dispatch", private, nil, true, false},
		{"an item whose project cannot be read, on a listener with no list", "dispatch", unread, nil, true, false},
		{"an item that names a project, the list unread", "dispatch", public, unlisted, false, true},
		{"an item whose project cannot be read, the list unread", "dispatch", unread, unlisted, false, true},
		{"a public item that asks for a login while no project is private", "dispatch", asksLogin, listed(), false, false},
		{"a public item that asks for a login on a listener with no list", "dispatch", asksLogin, nil, false, false},
		{"a public item that asks for a login while the list is unread", "dispatch", asksLogin, unlisted, false, false},
		{"a public item that asks for a login which cannot be read, on a listener with no list", "dispatch", asksUnreadably, nil, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			cfg := harness.config
			cfg.unplaceableRetryWindow = aloneWindow
			cfg.private = row.private
			withLegionAgent(t, &listenerDeps{client: harness.client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg},
				legionAgentEntry(target, "INFRA-204", "implementer"))
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "stored-private-item")
			item.Source, item.Payload = row.source, row.payload
			if row.source == "dispatch" {
				item.ControllerDelivery = dispatchClassOf(t, row.payload)
			}
			if row.payload == namesTwo {
				item.MentionDedupeKeys = map[string]string{target: "key-1", "ses_another": "key-2"}
			}
			run := startEnvelopeDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target, item)
			awaitDurableState(t, harness.client, run.consumer, 0, run.seq)

			sentBack := int64(1)
			if row.givenBack {
				sentBack = consumerMaxDeliver - 1
			}
			if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != sentBack {
				t.Errorf("the item was sent back %d times, want %d", got, sentBack)
			}
			wantHandoffs, wantWakes := uint64(1), 0
			if !row.handedOff {
				wantHandoffs, wantWakes = 0, 1
			}
			if count, data := handoffs(t, harness.client, target); count != wantHandoffs || (row.handedOff && !strings.Contains(string(data), words)) {
				t.Errorf("the stream holds %d hand-offs, the last %s; want %d, with the item whole", count, data, wantHandoffs)
			}
			wakes := storedWakeCopies(t, harness.client, wakeKindAgent, target)
			if (len(wakes) > 0) != !row.handedOff {
				t.Errorf("the stream holds the wakes %v, want them only for an item that is not handed off", wakes)
			}
			for subject, copies := range wakes {
				if len(copies) != wantWakes || strings.Contains(string(copies[0].data), words) {
					t.Errorf("the stream holds %d wakes on %s, the first %s; want one, with no word of the item", len(copies), subject, copies[0].data)
				}
			}
		})
	}
}

func TestARecordOnAPrivateSubjectGoesToNoDaemonWithOrWithoutAList(t *testing.T) {
	t.Parallel()
	const consumer, target, seq = "listener-private-record", "ses_private_record_agent", uint64(7)
	private := privateRecordMessage(t, "PRIV")
	private.Data = routineCopy(t, private.Data)
	publicSubject := contracts.PublicForm(private.Subject)
	public := bus.SessionMessage{Subject: publicSubject, Data: routineCopy(t, dispatchEventFrame(t, "PRIV", "plan.recorded", map[string]string{"body": "public"}, publicSubject, ""))}
	for _, row := range []struct {
		name      string
		private   *privateProjects
		record    bus.SessionMessage
		handedOff uint64
	}{
		{"a private record, no list", nil, private, 0},
		{"a private record, a list without its project", listedCopy(), private, 0},
		{"control: the same record on its public subject, no list", nil, public, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			acks := watchHarnessAcks(t)
			cfg := harness.config
			cfg.private = row.private
			withLegionAgent(t, &listenerDeps{client: harness.client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg},
				legionAgentEntry(target, "INFRA-204", "implementer"))
			var item contracts.Envelope
			if err := json.Unmarshal(row.record.Data, &item); err != nil {
				t.Fatalf("decode the record: %v", err)
			}
			kept := forwardedFrom(row.record.Subject, target, row.record.Data)
			msg := ackedDelivery(ackBoundSubscription(t, testnats.URL(t)), consumer, seq, 1)
			msg.Header = kept.Header

			decideNoRecordAgentMessage(cfg, deliveryMessage{
				frame: checkedStoredFrame(t, kept.Subject, kept.Data), mode: durableDelivery, subject: kept.Subject, ctx: context.Background(), msg: msg,
				metadata: &nats.MsgMetadata{NumDelivered: 1, Timestamp: time.Now(), Sequence: nats.SequencePair{Stream: seq}},
			}, item, target, dedupe.Attempt{})

			if answer := acks.answer(t, consumer, seq, 1); !answer.acknowledged() {
				t.Errorf("the record was answered %s, want an acknowledgement", answer)
			}
			if count, data := handoffs(t, harness.client, target); count != row.handedOff {
				t.Errorf("the daemon was handed %d records, the last %s; want %d", count, data, row.handedOff)
			}
			if wakes := storedWakeCopies(t, harness.client, wakeKindAgent, target); (len(wakes) > 0) != (row.handedOff == 0) {
				t.Errorf("the stream holds the wakes %v, want them only for a record that no daemon gets", wakes)
			}
		})
	}
}

func TestAnItemWhoseListIsUnreadKeepsItsTriesInAYoungTerm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		delivered        uint64
		young, givenBack bool
	}{
		{"past the handler's tries in a young term", consumerMaxDeliver + 5, true, true},
		{"past the handler's tries in an old term", consumerMaxDeliver + 5, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const consumer, target, seq = "listener-unread-list", "ses_unread_list", uint64(7)
			harness := unplaceableHarness(t)
			acks := watchHarnessAcks(t)
			now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			cfg := harness.config
			cfg.now = func() time.Time { return now }
			cfg.private = newPrivateProjects(nil, logging.New("test"))
			if row.young {
				cfg.undecided.begin(0, 0, now)
			}
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "unread-list-item")
			item.Source, item.Payload, item.ControllerDelivery = "dispatch", messageTo(t, "INFRA-7", target, "the words of this message"), contracts.ControllerDeliveryDeliberate

			decideNoRecordAgentMessage(cfg, deliveryMessage{
				frame: checkedStoredFrame(t, item.Topic, marshalListenerEnvelope(t, item)), mode: durableDelivery, subject: item.Topic, ctx: context.Background(),
				msg:      ackedDelivery(ackBoundSubscription(t, testnats.URL(t)), consumer, seq, row.delivered),
				metadata: &nats.MsgMetadata{NumDelivered: row.delivered, Timestamp: now, Sequence: nats.SequencePair{Stream: seq}},
			}, item, target, dedupe.Attempt{})

			answer, wakes := acks.answer(t, consumer, seq, row.delivered), storedWakeCount(t, harness.client)
			if row.givenBack && (!answer.waited(durableRetryDelay) || wakes != 0) {
				t.Fatalf("the item was answered %s with %d wakes stored, want it given back for %s with no wake: a new term has tries left", answer, wakes, durableRetryDelay)
			}
			if !row.givenBack && (!answer.acknowledged() || wakes != 1) {
				t.Fatalf("the item was answered %s with %d wakes stored, want an acknowledgement and one wake", answer, wakes)
			}
		})
	}
}

func TestItemsThatWaitForTheUnreadListStopAtTheDeferralCap(t *testing.T) {
	t.Parallel()
	for name, issue := range map[string]string{"items of a private project": "PRIV-7", "items of a public project": "INFRA-7"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const consumer, target, past = "listener-unread-list-cap", "ses_unread_list_cap", 3
			harness := unplaceableHarness(t)
			acks := watchHarnessAcks(t)
			cfg := harness.config
			cfg.unplaceableRetryWindow = capWait
			cfg.now = func() time.Time { return time.Now().Add(capWait) }
			cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
			cfg.private = newPrivateProjects(nil, logging.New("test"))
			subject := contracts.LegacyAgentSubject(target)
			var stored []uint64
			for index := range unplaceableDeferralCap + past {
				item := listenerTestEnvelope(subject, fmt.Sprintf("unread-list-item-%d", index))
				item.Source, item.Payload, item.ControllerDelivery = "dispatch", messageTo(t, issue, target, "the words of this message"), contracts.ControllerDeliveryDeliberate
				ack, err := harness.client.PublishAckWithin(testwait.Context(t), item)
				if err != nil {
					t.Fatalf("store item %d: %v", index, err)
				}
				stored = append(stored, ack.Sequence)
			}
			decide := jetStreamDeliveryHandler(cfg)
			startDurable(t, harness, func(ctx context.Context, msg *nats.Msg) {
				meta, err := msg.Metadata()
				if err != nil {
					t.Errorf("read the metadata of a delivery: %v", err)
					return
				}
				if meta.NumDelivered > 1 {
					decide(ctx, msg)
				} else if err := msg.Nak(); err != nil {
					t.Errorf("hand a first delivery back, which still owes the agent wait: %v", err)
				}
			}, consumer, subject)

			waiting, woken := 0, 0
			for _, seq := range stored {
				switch answer := acks.answer(t, consumer, seq, 2); {
				case answer.waited(capWait):
					waiting++
				case answer.acknowledged():
					woken++
				default:
					t.Fatalf("an item was answered %s, want it given back for %s or acknowledged", answer, capWait)
				}
			}
			if wakes := storedWakeCount(t, harness.client); waiting != unplaceableDeferralCap || woken != past || wakes != past {
				t.Fatalf("of %d items %d were given back and %d acknowledged, with %d wakes stored; want %d given back, and a wake for each of the others", len(stored), waiting, woken, wakes, unplaceableDeferralCap)
			}
			awaitDurableState(t, harness.client, consumer, unplaceableDeferralCap, 0)
		})
	}
}
