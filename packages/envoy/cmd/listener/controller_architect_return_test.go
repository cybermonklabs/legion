package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAStaleArchitectCopyReturnsToTheNextEligibleArchitect(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const issue = "TT-1"
	const first, next = "ses_return_first_architect", "ses_return_next_architect"
	const controller = "legion-tt-controller"
	const body = "Work for the issue architect"
	firstSubject, nextSubject := contracts.LegacyAgentSubject(first), contracts.LegacyAgentSubject(next)

	database := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	require.NoError(t, gate.Initialize(ctx, nil))
	url := testnats.URL(t)
	client := relayRigClient(t, url, bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))
	var allowReturn atomic.Bool
	var returns testwait.Stream[bus.ControllerArchitectReturnRequest]
	serveArchitectReturnControllerDelivery(t, client, gate, func(ctx context.Context, request bus.ControllerArchitectReturnRequest) error {
		returns.Add(request)
		if !allowReturn.Load() {
			return errors.New("the fixture refuses the first architect return")
		}
		return gate.ReturnArchitectDelivery(ctx, client, request)
	})
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithControllerDeliveryClaims(client)})
	harness.config.controllerDeliveryGate = true
	proxy := testnats.StartProxy(t, url)
	rig := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, proxy.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = time.Hour
	rig.relays.delivery.consumers.SetAckWait(time.Hour)
	firstReceiver := startSessionStandIn(t, url, first, nil)
	registration := rig.subscribe(t, consumerRegistration(first, "epoch-1"))
	require.NotNil(t, registration.Delivery)
	require.Equal(t, rig.streamID(t), registration.Delivery.StreamID)

	_, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TT-1', 'TT', 1, 'An issue with two architects', '{"kind":"user","id":"alice"}', 'U');
	`)
	require.NoError(t, err)
	_, err = database.Pool.Exec(ctx, `
		insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven, works_step)
		values ($1, 'architect', $2, 'first-architect-claim', true, true),
		       ($1, 'architect', $3, 'next-architect-claim', true, false)
	`, issue, first, next)
	require.NoError(t, err)

	addComment := func(author model.Actor, body string, parent *string) model.Comment {
		t.Helper()
		comment := model.Comment{IssueKey: new(issue), Author: author, Body: body, ReplyTo: parent}
		authorJSON, err := json.Marshal(author)
		require.NoError(t, err)
		require.NoError(t, database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, reply_to) values ($1, $2, $3, $4)
			returning id::text, created_at
		`, issue, authorJSON, body, parent).Scan(&comment.ID, &comment.CreatedAt))
		return comment
	}
	broker := events.NewBroker()
	person := model.Actor{Kind: "user", ID: "alice"}
	comment := addComment(person, body, nil)
	fact := outboxEvent(t, database, broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: person, Notify: true,
		Payload: model.CommentEventPayload{Comment: comment},
	})
	runPublisher := func() func() {
		return runOutboxWithRoleWake(t, harness, database, broker, client, nil, true, func(deps *outbox.Deps) {
			deps.ControllerDeliveryGate = true
		})
	}
	stop := runPublisher()
	settled := testwait.Until(t, "the original comment to have a PostgreSQL publication timestamp", func() (*time.Time, bool) {
		at := publishedEventAt(t, database, fact.ID)
		return at, at != nil
	})
	var destinations []string
	require.NoError(t, database.Pool.QueryRow(ctx, `select published_destinations from events where id = $1`, fact.ID).Scan(&destinations))
	require.Contains(t, destinations, firstSubject)
	require.NotContains(t, destinations, nextSubject)

	readCopies := func(subject string) []bus.StoredMessage {
		t.Helper()
		copies, err := readStored(ctx, client, subject)
		require.NoError(t, err)
		return copies
	}
	copies := readCopies(firstSubject)
	require.Len(t, copies, 1)
	require.Empty(t, readCopies(nextSubject))
	original := copies[0]
	require.NotZero(t, original.Sequence)
	require.NotEmpty(t, original.MsgID)
	header, err := natsgo.DecodeHeadersMsg(original.HeaderBlock)
	require.NoError(t, err)
	before, err := client.ControllerDeliveryState(ctx, first)
	require.NoError(t, err)
	require.False(t, before.Controller)
	require.False(t, before.Pending)
	require.NotZero(t, before.Epoch)
	require.Equal(t, strconv.FormatUint(before.Epoch, 10), header.Get(bus.ControllerDeliveryEpochHeader))
	var permit string
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select permit_id from controller_delivery_reservations
		where session_id = $1 and epoch = $2 and result = 'committed'
	`, first, before.Epoch).Scan(&permit))
	commit, err := client.LastStoredMessage(ctx, bus.ControllerDeliveryPermits+permit)
	require.NoError(t, err)
	require.Equal(t, string(bus.DeliveryPermitCommitted), string(commit.Data))
	require.Less(t, commit.Sequence, original.Sequence)

	var initial contracts.Envelope
	require.NoError(t, json.Unmarshal(original.Data, &initial))
	factCopies := func(subject string) []bus.StoredMessage {
		t.Helper()
		var matched []bus.StoredMessage
		for _, stored := range readCopies(subject) {
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal(stored.Data, &item))
			if item.EventID == initial.EventID || item.SourceEventID == initial.SourceEventID {
				matched = append(matched, stored)
			}
		}
		return matched
	}
	require.Equal(t, fmt.Sprintf("dispatch-%d", fact.ID), initial.EventID)
	require.Equal(t, initial.EventID, initial.DedupeKey)
	require.Equal(t, "dispatch", initial.Source)
	require.Equal(t, strconv.FormatInt(fact.ID, 10), initial.SourceEventID)
	var carried struct {
		model.Event
		Payload model.Comment `json:"payload"`
	}
	require.NoError(t, json.Unmarshal([]byte(initial.Payload), &carried))
	require.Equal(t, fact.ID, carried.ID)
	require.Equal(t, fact.Seq, carried.Seq)
	require.Equal(t, new(issue), carried.IssueKey)
	require.Equal(t, "comment.created", carried.Type)
	require.Equal(t, comment.ID, carried.Payload.ID)
	require.Equal(t, body, carried.Payload.Body)

	info, err := rig.consumers.Info(ctx, first)
	require.NoError(t, err)
	require.Equal(t, uint64(1), info.NumPending)
	require.Zero(t, info.NumAckPending)
	require.Less(t, info.Delivered.Stream, original.Sequence)
	_, claim, err := harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
		Role: controller, SessionID: first, MachineID: harness.config.machineID,
	})
	require.NoError(t, err)
	require.Equal(t, first, claim.HolderSessionID)
	after, err := client.ControllerDeliveryState(ctx, first)
	require.NoError(t, err)
	require.True(t, after.Controller)
	require.False(t, after.Pending)
	require.Greater(t, after.Epoch, before.Epoch)

	root := addComment(model.Actor{Kind: "session", ID: first}, "A comment to answer", nil)
	reply := addComment(person, "A reply expressly addressed to the controller", &root.ID)
	replyFact := outboxEvent(t, database, broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: person,
		Payload: model.CommentEventPayload{Comment: reply},
	})
	testwait.Eventually(t, "Dispatch to publish the addressed reply", func() bool {
		return publishedEventAt(t, database, replyFact.ID) != nil
	})
	stop()
	copies = readCopies(firstSubject)
	require.Len(t, copies, 2)
	addressed := copies[1]
	addressedHeader, err := natsgo.DecodeHeadersMsg(addressed.HeaderBlock)
	require.NoError(t, err)
	require.Empty(t, addressedHeader.Get(bus.ControllerDeliveryEpochHeader))

	ack := proxy.Withhold("", "+ACK")
	giveBack := proxy.Withhold("", "-NAK")
	t.Cleanup(ack.Release)
	t.Cleanup(giveBack.Release)
	rig.relays.setOwned(true)
	frame := firstReceiver.receive(t, 1)[0]
	require.Equal(t, addressed.Sequence, frame.seq)
	require.Equal(t, registration.Delivery.StreamID, frame.msg.Header.Get(bus.RelayHeaderStreamID))
	require.Equal(t, strconv.FormatInt(replyFact.ID, 10), frame.item.SourceEventID)
	require.Equal(t, root.ID, frame.item.InReplyTo)
	testwait.Eventually(t, "listener intake to answer the first return attempt at the broker", func() bool {
		return ack.Requests() != 0 || giveBack.Requests() != 0
	})
	require.Equal(t, 1, giveBack.Requests(), "the refused return must give the stale frame back")
	require.Zero(t, ack.Requests(), "the returned refusal must leave the stale frame unacknowledged")
	wantReturn := bus.ControllerArchitectReturnRequest{
		SessionID: first, StreamID: registration.Delivery.StreamID, Sequence: original.Sequence,
	}
	readReturn := func(attempt string) bus.ControllerArchitectReturnRequest {
		t.Helper()
		return testwait.Next(t, "listener intake's "+attempt+" typed return request", &returns, func(bus.ControllerArchitectReturnRequest) bool {
			return true
		})
	}
	require.Equal(t, wantReturn, readReturn("first"))
	info, err = rig.consumers.Info(ctx, first)
	require.NoError(t, err)
	require.Equal(t, addressed.Sequence, info.Delivered.Stream)
	require.Equal(t, 2, info.NumAckPending, "both the stale frame and the reply still await settlement")
	require.Less(t, info.AckFloor.Stream, original.Sequence)
	var returnCount int
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where (stream_id = $1 and stream_sequence = $2) or event_id = $3
	`, wantReturn.StreamID, wantReturn.Sequence, fact.ID).Scan(&returnCount))
	require.Zero(t, returnCount, "a refused return must create no publisher debt")
	require.Empty(t, factCopies(nextSubject))

	firstReceiver.reply(frame, bus.RelayReplyReceived)
	allowReturn.Store(true)
	giveBack.Release()
	require.Equal(t, wantReturn, readReturn("retry"))
	testwait.Receive(t, "the relay to acknowledge the stale frame after the retry", ack.Held())
	info, err = rig.consumers.Info(ctx, first)
	require.NoError(t, err)
	require.Positive(t, info.NumRedelivered, "JetStream must deliver the refused frame again")
	require.Equal(t, 2, info.NumAckPending)
	require.Less(t, info.AckFloor.Stream, original.Sequence)

	var returnedEvent int64
	var returnedSubject string
	var returnedAt time.Time
	var processedAt *time.Time
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select event_id, subject, returned_at, processed_at from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2
	`, wantReturn.StreamID, wantReturn.Sequence).Scan(&returnedEvent, &returnedSubject, &returnedAt, &processedAt))
	require.Equal(t, fact.ID, returnedEvent)
	require.Equal(t, firstSubject, returnedSubject)
	require.False(t, returnedAt.IsZero())
	require.Nil(t, processedAt, "the publisher is stopped")
	require.Empty(t, factCopies(nextSubject))
	require.Equal(t, settled, publishedEventAt(t, database, fact.ID))

	ack.Release()
	awaitAckState(t, rig.consumers, first, 1, original.Sequence)

	stop = runPublisher()
	testwait.Eventually(t, fmt.Sprintf("the restarted outbox to place original fact %d with the next architect", fact.ID), func() bool {
		return len(factCopies(nextSubject)) != 0
	})
	testwait.Eventually(t, "the outbox to settle the recorded architect return", func() bool {
		require.NoError(t, database.Pool.QueryRow(ctx, `
			select processed_at from outbox_architect_returns
			where stream_id = $1 and stream_sequence = $2
		`, wantReturn.StreamID, wantReturn.Sequence).Scan(&processedAt))
		return processedAt != nil && publishedEventAt(t, database, fact.ID) != nil
	})
	stop()
	reissued := factCopies(nextSubject)
	require.Len(t, reissued, 1)
	require.Greater(t, reissued[0].Sequence, original.Sequence)
	require.NotEmpty(t, reissued[0].MsgID)
	require.NotEqual(t, original.MsgID, reissued[0].MsgID)
	successorHeader, err := natsgo.DecodeHeadersMsg(reissued[0].HeaderBlock)
	require.NoError(t, err)
	nextState, err := client.ControllerDeliveryState(ctx, next)
	require.NoError(t, err)
	require.False(t, nextState.Controller)
	require.False(t, nextState.Pending)
	require.NotZero(t, nextState.Epoch)
	require.Equal(t, strconv.FormatUint(nextState.Epoch, 10), successorHeader.Get(bus.ControllerDeliveryEpochHeader))
	var successor contracts.Envelope
	require.NoError(t, json.Unmarshal(reissued[0].Data, &successor))
	require.Equal(t, nextSubject, successor.Topic)
	require.Equal(t, initial.EventID, successor.EventID)
	require.Equal(t, initial.DedupeKey, successor.DedupeKey)
	require.Equal(t, initial.Source, successor.Source)
	require.Equal(t, initial.SourceEventID, successor.SourceEventID)
	require.Equal(t, initial.IssuedAt, successor.IssuedAt)
	require.JSONEq(t, initial.Payload, successor.Payload)
	republished := publishedEventAt(t, database, fact.ID)
	require.NotNil(t, republished)
	require.False(t, republished.Before(*settled))

	firstReceiver.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, first, addressed.Sequence)
	remaining := readCopies(firstSubject)
	require.Equal(t, []bus.StoredMessage{original, addressed}, remaining, "the controller's subject holds only the original frame and addressed reply")

	const later, mailboxSuccessor = "ses_return_later_architect", "ses_return_mailbox_successor"
	laterSubject := contracts.LegacyAgentSubject(later)
	_, err = database.Pool.Exec(ctx, `
		insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven, works_step, recorded_at)
		values ($1, 'architect', $2, 'later-architect-claim', true, false, now() - interval '1 hour')
	`, issue, later)
	require.NoError(t, err)
	require.NoError(t, handOverDirectFrame(ctx, harness.config, next, mailboxSuccessor, checkedStoredFrame(t, reissued[0].Subject, reissued[0].Data), reissued[0]))
	require.Equal(t, bus.ControllerArchitectReturnRequest{
		SessionID: next, StreamID: registration.Delivery.StreamID, Sequence: reissued[0].Sequence,
		Handover: true, MessageID: reissued[0].MsgID,
	}, readReturn("handover"))
	stop = runPublisher()
	testwait.Eventually(t, "the next ranked architect to receive the returned handover", func() bool {
		return len(factCopies(laterSubject)) == 1
	})
	stop()
	require.Len(t, factCopies(laterSubject), 1)
	require.Equal(t, reissued, factCopies(nextSubject))
	require.Empty(t, factCopies(contracts.LegacyAgentSubject(mailboxSuccessor)))
}

func TestAWithheldArchitectCopyReturnsBeforeItsBrokerAcknowledgement(t *testing.T) {
	t.Parallel()
	const previous = "ses_return_withheld"
	const controller = "legion-tt-controller"
	for _, tc := range []struct {
		name      string
		loseScope bool
		omitEpoch bool
	}{
		{name: "the recipient lost read scope", loseScope: true},
		{name: "the committed copy has no epoch header", omitEpoch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database, gate, rig, proxy := newArchitectReturnRelayFixture(t)
			client := rig.harness.client
			receiver := startSessionStandIn(t, rig.url, previous, nil)
			registration := rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
			require.NotNil(t, registration.Delivery)
			streamID := registration.Delivery.StreamID

			if tc.loseScope {
				rig.relays.private = listedCopy("TT")
				rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
				entry, err := rig.harness.sessions.Get(previous)
				require.NoError(t, err)
				entry.BrokerToken, entry.Projects = true, []string{"TT"}
				require.NoError(t, rig.harness.sessions.Put(previous, entry))
			}
			fact, item := appendArchitectReturnFact(t, database, previous, "Work for the issue architect")
			var seq uint64
			if tc.omitEpoch {
				seq = storeArchitectFixtureWithoutEpoch(t, client, gate, previous, item)
			} else {
				result, err := client.PublishAutomaticEnvelope(ctx, previous, item.Topic, item, item.EventID, bus.Keep{})
				require.NoError(t, err)
				seq = result.Sequence
			}
			markArchitectFixturePublished(t, database, fact, item.Topic)
			stored, err := client.LastStoredMessage(ctx, item.Topic)
			require.NoError(t, err)
			require.Equal(t, seq, stored.Sequence)
			header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
			require.NoError(t, err)
			state, err := gate.State(ctx, previous)
			require.NoError(t, err)
			if tc.omitEpoch {
				require.Empty(t, header.Get(bus.ControllerDeliveryEpochHeader))
				_, _, err := rig.harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
					Role: controller, SessionID: previous, MachineID: rig.harness.config.machineID,
				})
				require.NoError(t, err)
				now, err := gate.State(ctx, previous)
				require.NoError(t, err)
				require.True(t, now.Controller)
				require.Greater(t, now.Epoch, state.Epoch)
			}
			if tc.loseScope {
				require.Equal(t, strconv.FormatUint(state.Epoch, 10), header.Get(bus.ControllerDeliveryEpochHeader))
				msg := bus.SessionMessage{Subject: stored.Subject, Header: header, Data: stored.Data, StreamSeq: seq}
				require.Equal(t, framePasses(), rig.relays.privateWithholds(previous, msg))
				entry, err := rig.harness.sessions.Get(previous)
				require.NoError(t, err)
				entry.Projects = []string{"PUB"}
				require.NoError(t, rig.harness.sessions.Put(previous, entry))
				require.Equal(t, frameDrops(withheldPrivateProject), rig.relays.privateWithholds(previous, msg))
				now, err := gate.State(ctx, previous)
				require.NoError(t, err)
				require.Equal(t, state, now, "read scope changed while the same ordinary delivery epoch remained current")
			}

			marker := contracts.Envelope{Topic: item.Topic, Source: "agent", EventID: "deliberate", DedupeKey: "deliberate", Payload: "A deliberately addressed message"}
			visible, err := client.PublishStoredAckKeptFor(ctx, marker.Topic, marker, marker.EventID, bus.Keep{})
			require.NoError(t, err)
			ack, nak := proxy.Withhold("", "+ACK"), proxy.Withhold("", "-NAK")
			t.Cleanup(ack.Release)
			t.Cleanup(nak.Release)
			rig.relays.setOwned(true)
			require.Equal(t, visible.Sequence, receiver.noneBefore(t, marker).seq)

			testwait.Eventually(t, "the relay to answer for the withheld architect copy", func() bool {
				return ack.Requests() > 0 || nak.Requests() > 0
			})
			var returned int
			require.NoError(t, database.Pool.QueryRow(ctx, `
				select count(*) from outbox_architect_returns
				where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and returned_at is not null
			`, streamID, seq, fact, item.Topic).Scan(&returned))
			require.Equal(t, 1, returned, "Dispatch must own the exact withheld copy before acknowledgement (ACKs %d, NAKs %d)", ack.Requests(), nak.Requests())
			testwait.Receive(t, "the architect return's broker acknowledgement", ack.Held())
			ack.Release()
			awaitAckState(t, rig.consumers, previous, 1, seq)
		})
	}
}

func TestASoleArchitectReceivesAReturnedCopyAfterRegainingScope(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const architect = "ses_return_sole_architect"
	database, gate, rig, proxy := newArchitectReturnRelayFixture(t)
	client := rig.harness.client
	rig.relays.private = listedCopy("TT")
	rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
	receiver := startSessionStandIn(t, rig.url, architect, nil)
	registration := rig.subscribe(t, consumerRegistration(architect, "epoch-1"))
	require.NotNil(t, registration.Delivery)
	streamID := registration.Delivery.StreamID
	_, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'TT'`)
	require.NoError(t, err)
	_, err = database.Pool.Exec(ctx, `
		insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven, works_step)
		values ('TT-1', 'architect', $1, 'sole-architect-claim', true, true)
	`, architect)
	require.NoError(t, err)

	entry, err := rig.harness.sessions.Get(architect)
	require.NoError(t, err)
	entry.BrokerToken, entry.Projects = true, []string{"TT"}
	require.NoError(t, rig.harness.sessions.Put(architect, entry))
	ordinary, err := gate.State(ctx, architect)
	require.NoError(t, err)
	require.False(t, ordinary.Controller)
	require.False(t, ordinary.Pending)

	fact, expected := appendArchitectReturnFact(t, database, architect, "Private work for a sole architect")
	publish := func() func() {
		return runOutboxWithRoleWake(t, rig.harness, database, events.NewBroker(), client, nil, true, func(deps *outbox.Deps) {
			deps.ControllerDeliveryGate = true
		})
	}
	stop := publish()
	testwait.Eventually(t, "the original architect copy to be published", func() bool {
		return publishedEventAt(t, database, fact) != nil
	})
	stop()
	original, err := client.LastStoredMessage(ctx, expected.Topic)
	require.NoError(t, err)
	var originalItem contracts.Envelope
	require.NoError(t, json.Unmarshal(original.Data, &originalItem))
	require.Equal(t, expected.EventID, originalItem.EventID)
	require.Equal(t, bus.ControllerDeliveryArchitect, originalItem.ControllerDelivery)
	require.NotEmpty(t, original.MsgID)
	header, err := natsgo.DecodeHeadersMsg(original.HeaderBlock)
	require.NoError(t, err)
	require.Equal(t, strconv.FormatUint(ordinary.Epoch, 10), header.Get(bus.ControllerDeliveryEpochHeader))
	msg := bus.SessionMessage{Subject: original.Subject, Header: header, Data: original.Data, StreamSeq: original.Sequence}
	entry.Projects = []string{"PUB"}
	require.NoError(t, rig.harness.sessions.Put(architect, entry))
	require.Equal(t, frameDrops(withheldPrivateProject), rig.relays.privateWithholds(architect, msg))
	ack := proxy.Withhold("", "+ACK")
	t.Cleanup(ack.Release)
	rig.relays.setOwned(true)
	testwait.Receive(t, "the ACK for the architect copy refused by project scope", ack.Held())
	var returned int
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and returned_at is not null
	`, streamID, original.Sequence, fact, expected.Topic).Scan(&returned))
	require.Equal(t, 1, returned)
	ack.Release()
	awaitAcked(t, rig.consumers, architect, original.Sequence)

	stop = publish()
	testwait.Eventually(t, "the outbox to process the returned copy while scope is still missing", func() bool {
		var processedAt *time.Time
		require.NoError(t, database.Pool.QueryRow(ctx, `
			select processed_at from outbox_architect_returns where stream_id = $1 and stream_sequence = $2
		`, streamID, original.Sequence).Scan(&processedAt))
		return processedAt != nil
	})
	stop()
	require.Nil(t, publishedEventAt(t, database, fact), "Dispatch still owes the event")
	held, err := client.LastStoredMessage(ctx, expected.Topic)
	require.NoError(t, err)
	require.Equal(t, original.Sequence, held.Sequence)

	entry.Projects = []string{"TT"}
	require.NoError(t, rig.harness.sessions.Put(architect, entry))
	require.Equal(t, framePasses(), rig.relays.privateWithholds(architect, msg))
	restored, err := gate.State(ctx, architect)
	require.NoError(t, err)
	require.Equal(t, ordinary, restored)
	_, err = database.Pool.Exec(ctx, `
		update outbox_architect_returns set returned_at = now() - interval '1 day'
		where stream_id = $1 and stream_sequence = $2
	`, streamID, original.Sequence)
	require.NoError(t, err)
	_, err = database.Pool.Exec(ctx, `update events set next_attempt_at = now() where id = $1`, fact)
	require.NoError(t, err)

	stop = publish()
	read, cancelRead := context.WithTimeout(ctx, 15*time.Second)
	defer cancelRead()
	last := held
	fresh := testwait.Until(t, "the sole architect's restored scope to permit a new broker copy", func() (bus.StoredMessage, bool) {
		stored, err := client.LastStoredMessage(read, expected.Topic)
		if read.Err() != nil {
			return last, true
		}
		require.NoError(t, err)
		last = stored
		return stored, stored.Sequence > original.Sequence
	})
	stop()
	require.Greater(t, fresh.Sequence, original.Sequence, "the verified scope was restored, but no new copy reached the sole architect")
	require.NotEmpty(t, fresh.MsgID)
	require.NotEqual(t, original.MsgID, fresh.MsgID)
	frame := receiver.receive(t, 1)[0]
	require.Equal(t, fresh.Sequence, frame.seq)
	require.Equal(t, originalItem.EventID, frame.item.EventID)
	require.Equal(t, originalItem.DedupeKey, frame.item.DedupeKey)
	require.Equal(t, originalItem.SourceEventID, frame.item.SourceEventID)
	require.JSONEq(t, originalItem.Payload, frame.item.Payload)
	require.Equal(t, strconv.FormatUint(ordinary.Epoch, 10), frame.msg.Header.Get(bus.ControllerDeliveryEpochHeader))
	receiver.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, architect, fresh.Sequence)
	var accepted int
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and message_id = $5 and accepted_at is not null
	`, streamID, fresh.Sequence, fact, expected.Topic, fresh.MsgID).Scan(&accepted))
	require.Equal(t, 1, accepted)
}

func TestAReturnedArchitectCopyStaysWithheldWhenOldScopeReturns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const previous, successor = "ses_return_scope_restored", "ses_return_scope_successor"
	database, gate, rig, proxy := newArchitectReturnRelayFixture(t)
	client := rig.harness.client
	rig.relays.delivery.consumers.SetAckWait(3 * time.Second)
	rig.relays.private = listedCopy("TT")
	rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
	receiver := startSessionStandIn(t, rig.url, previous, nil)
	registration := rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
	require.NotNil(t, registration.Delivery)

	entry, err := rig.harness.sessions.Get(previous)
	require.NoError(t, err)
	entry.BrokerToken, entry.Projects = true, []string{"TT"}
	require.NoError(t, rig.harness.sessions.Put(previous, entry))
	ordinary, err := gate.State(ctx, previous)
	require.NoError(t, err)
	require.False(t, ordinary.Controller)
	require.False(t, ordinary.Pending)

	fact, item := appendArchitectReturnFact(t, database, previous, "Work sent before read scope changed")
	original, err := client.PublishAutomaticEnvelope(ctx, previous, item.Topic, item, item.EventID, bus.Keep{})
	require.NoError(t, err)
	markArchitectFixturePublished(t, database, fact, item.Topic)
	stored, err := client.LastStoredMessage(ctx, item.Topic)
	require.NoError(t, err)
	require.Equal(t, original.Sequence, stored.Sequence)
	header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
	require.NoError(t, err)
	require.Equal(t, strconv.FormatUint(ordinary.Epoch, 10), header.Get(bus.ControllerDeliveryEpochHeader))
	msg := bus.SessionMessage{Subject: stored.Subject, Header: header, Data: stored.Data, StreamSeq: stored.Sequence}
	require.Equal(t, framePasses(), rig.relays.privateWithholds(previous, msg))
	entry.Projects = []string{"PUB"}
	require.NoError(t, rig.harness.sessions.Put(previous, entry))
	require.Equal(t, frameDrops(withheldPrivateProject), rig.relays.privateWithholds(previous, msg))

	firstAck := proxy.Withhold("", "+ACK")
	t.Cleanup(firstAck.Release)
	rig.relays.setOwned(true)
	testwait.Receive(t, "the first ACK to be held after the exact privacy return", firstAck.Held())
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	firstAck.Drop()
	pending, err := rig.consumers.Info(ctx, previous)
	require.NoError(t, err)
	require.Equal(t, stored.Sequence, pending.Delivered.Stream)
	require.Equal(t, 1, pending.NumAckPending)
	require.Zero(t, pending.NumRedelivered, "freeze the delivery connection before the broker first redelivers the copy")

	request := bus.ControllerArchitectReturnRequest{
		SessionID: previous, StreamID: registration.Delivery.StreamID, Sequence: stored.Sequence, MessageID: stored.MsgID,
	}
	var returned int
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and returned_at is not null
	`, request.StreamID, request.Sequence, fact, item.Topic).Scan(&returned))
	require.Equal(t, 1, returned)
	require.ErrorIs(t, gate.AcceptArchitectDelivery(ctx, client, request), dispatchstore.ErrControllerArchitectAlreadyReturned)

	entry.Projects = []string{"TT"}
	require.NoError(t, rig.harness.sessions.Put(previous, entry))
	require.Equal(t, framePasses(), rig.relays.privateWithholds(previous, msg))
	restored, err := gate.State(ctx, previous)
	require.NoError(t, err)
	require.Equal(t, ordinary, restored, "scope restoration leaves the previous architect at the original delivery epoch")

	_, err = database.Pool.Exec(ctx, `
		insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven, works_step)
		values ('TT-1', 'architect', $1, 'previous-architect-claim', true, true),
		       ('TT-1', 'architect', $2, 'successor-architect-claim', true, false)
	`, previous, successor)
	require.NoError(t, err)
	stop := runOutboxWithRoleWake(t, rig.harness, database, events.NewBroker(), client, nil, true, func(deps *outbox.Deps) {
		deps.ControllerDeliveryGate = true
	})
	successorSubject := contracts.LegacyAgentSubject(successor)
	reissued := testwait.Until(t, "the restarted outbox to give the returned event to the successor", func() (bus.StoredMessage, bool) {
		copy, err := client.LastStoredMessage(ctx, successorSubject)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return bus.StoredMessage{}, false
		}
		require.NoError(t, err)
		return copy, true
	})
	stop()
	var successorItem contracts.Envelope
	require.NoError(t, json.Unmarshal(reissued.Data, &successorItem))
	require.Equal(t, item.EventID, successorItem.EventID)
	require.Equal(t, item.SourceEventID, successorItem.SourceEventID)
	require.Greater(t, reissued.Sequence, stored.Sequence)

	retryAck := proxy.Withhold("", "+ACK")
	t.Cleanup(retryAck.Release)
	proxy.Restore()
	testwait.Eventually(t, "the original broker redelivery to settle without reaching the predecessor", func() bool {
		select {
		case frame := <-receiver.frames:
			t.Fatalf("the predecessor was offered %s at broker sequence %d after the return and scope restoration", frame.item.EventID, frame.seq)
			return false
		default:
			return retryAck.Requests() > 0
		}
	})
	retry, err := rig.consumers.Info(ctx, previous)
	require.NoError(t, err)
	require.Equal(t, stored.Sequence, retry.Delivered.Stream)
	require.Positive(t, retry.NumRedelivered, "the second ACK must follow an actual broker redelivery")
	require.Equal(t, 1, retry.NumAckPending)
	retryAck.Release()
	awaitAcked(t, rig.consumers, previous, stored.Sequence)

	marker := contracts.Envelope{Topic: item.Topic, Source: "agent", EventID: "after-return", DedupeKey: "after-return", Payload: "A deliberately addressed message"}
	visible, err := client.PublishStoredAckKeptFor(ctx, marker.Topic, marker, marker.EventID, bus.Keep{})
	require.NoError(t, err)
	require.Equal(t, visible.Sequence, receiver.noneBefore(t, marker).seq)
}

func TestArchitectHandoverSkipsTheCopyAcceptedAboveAnAckGap(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const previous, successor = "ses_return_ack_gap", "ses_return_ack_gap_successor"
	const role = "ack-gap-mailbox"
	database, _, rig, proxy := newArchitectReturnRelayFixture(t)
	client := rig.harness.client
	receiver := startSessionStandIn(t, rig.url, previous, nil)
	registration := rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
	require.NotNil(t, registration.Delivery)
	streamID := registration.Delivery.StreamID
	cfg := rig.harness.config
	cfg.known = openKnownSessionsOn(t, client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)

	publish := func(body string) (int64, uint64) {
		t.Helper()
		fact, item := appendArchitectReturnFact(t, database, previous, body)
		ack, err := client.PublishAutomaticEnvelope(ctx, previous, item.Topic, item, item.EventID, bus.Keep{})
		require.NoError(t, err)
		markArchitectFixturePublished(t, database, fact, item.Topic)
		return fact, ack.Sequence
	}
	unreadEvent, unread := publish("Still waiting for the architect")
	acceptedEvent, accepted := publish("Already accepted by the architect")
	rig.relays.setOwned(true)
	frames := receiver.receive(t, 2)
	require.Equal(t, unread, frames[0].seq)
	require.Equal(t, accepted, frames[1].seq)
	require.Equal(t, streamID, frames[1].msg.Header.Get(bus.RelayHeaderStreamID))
	before, err := rig.consumers.Info(ctx, previous)
	require.NoError(t, err)
	require.Equal(t, 2, before.NumAckPending)
	require.Equal(t, accepted, before.Delivered.Stream)
	ack := proxy.Withhold("", "+ACK")
	t.Cleanup(ack.Release)
	receiver.reply(frames[1], bus.RelayReplyDone)
	testwait.Receive(t, "the individually accepted copy's acknowledgement", ack.Held())
	retained, err := client.LastStoredMessage(ctx, contracts.LegacyAgentSubject(previous))
	require.NoError(t, err)
	require.Equal(t, accepted, retained.Sequence)
	var witnessed int
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and message_id = $5 and accepted_at is not null
	`, streamID, accepted, acceptedEvent, retained.Subject, retained.MsgID).Scan(&witnessed))
	require.Equal(t, 1, witnessed, "the exact acceptance must be durable before sending the broker acknowledgement")
	disposition, err := bus.ControllerDeliveryRequest[bus.ControllerArchitectDispositionAnswer](ctx, client, bus.ControllerDeliveryArchitectDispositionOperation,
		bus.ControllerArchitectReturnRequest{SessionID: previous, StreamID: streamID, Sequence: accepted, MessageID: retained.MsgID})
	require.NoError(t, err)
	require.Equal(t, bus.ControllerArchitectDispositionAnswer{Accepted: true}, disposition)
	ack.Release()
	awaitAckState(t, rig.consumers, previous, 1, 0)
	rig.relays.stop(ctx)
	newEvent, undelivered := publish("Published after the predecessor stopped taking deliveries")
	require.NoError(t, rig.harness.sessions.Delete(ctx, previous))
	floor, known, err := client.SessionReadFloor(ctx, previous)
	require.NoError(t, err)
	require.True(t, known)
	require.Less(t, floor, unread, "the accepted copy must be beyond the earlier unacknowledged copy")
	pending, err := rig.consumers.Info(ctx, previous)
	require.NoError(t, err)
	require.Equal(t, 1, pending.NumAckPending, "the earlier delivered copy is still in predecessor custody")
	require.Equal(t, uint64(1), pending.NumPending, "the last copy has never been delivered")
	require.Equal(t, accepted, pending.Delivered.Stream)

	_, _, err = rig.harness.registry.SetRole(successor, cfg.machineID, role, false)
	require.NoError(t, err)
	require.NoError(t, publishHandover(ctx, cfg, role, previous, successor))
	records, err := client.TakeoverRecords(ctx, role)
	require.NoError(t, err)
	require.Len(t, records, 1)
	result, err := runTakeoverPass(ctx, cfg, records[0])
	require.NoError(t, err)
	require.True(t, result.done)
	require.Greater(t, result.record.Record.Next, undelivered)

	rows, err := database.Pool.Query(ctx, `
		select event_id, stream_sequence from outbox_architect_returns
		where stream_id = $1 and subject = $2 and handover order by stream_sequence
	`, streamID, contracts.LegacyAgentSubject(previous))
	require.NoError(t, err)
	defer rows.Close()
	var returnedEvents []int64
	var returnedSequences []uint64
	for rows.Next() {
		var eventID int64
		var seq uint64
		require.NoError(t, rows.Scan(&eventID, &seq))
		returnedEvents = append(returnedEvents, eventID)
		returnedSequences = append(returnedSequences, seq)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []uint64{unread, undelivered}, returnedSequences, "a dead predecessor's unaccepted copies must return, skipping the exact acceptance at %d", accepted)
	require.Equal(t, []int64{unreadEvent, newEvent}, returnedEvents, "handover must recover both forms of unread custody without reopening %d", acceptedEvent)
}

func TestAnArchitectCopyEndsReturnedOrAcceptedAndNeverBoth(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const recipient = "ses_return_or_accept"
	database := migratedDispatchDatabase(t)
	_, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TT-1', 'TT', 1, 'An issue with an architect', '{"kind":"user","id":"alice"}', 'U');
	`)
	require.NoError(t, err)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	require.NoError(t, gate.Initialize(ctx, nil))
	client := relayRigClient(t, testnats.URL(t), bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))
	serveArchitectReturnControllerDelivery(t, client, gate, func(ctx context.Context, request bus.ControllerArchitectReturnRequest) error {
		return gate.ReturnArchitectDelivery(ctx, client, request)
	})
	streamID, err := client.StreamID(ctx)
	require.NoError(t, err)
	storeCopy := func(body string) bus.ControllerArchitectReturnRequest {
		t.Helper()
		fact, item := appendArchitectReturnFact(t, database, recipient, body)
		_, err := client.PublishAutomaticEnvelope(ctx, recipient, item.Topic, item, item.EventID, bus.Keep{})
		require.NoError(t, err)
		markArchitectFixturePublished(t, database, fact, item.Topic)
		stored, err := client.LastStoredMessage(ctx, item.Topic)
		require.NoError(t, err)
		require.NotEmpty(t, stored.MsgID)
		return bus.ControllerArchitectReturnRequest{SessionID: recipient, StreamID: streamID, Sequence: stored.Sequence, MessageID: stored.MsgID}
	}
	type copyEnd struct {
		Rows               int
		Returned, Accepted bool
		MessageID          string
	}
	readEnd := func(copy bus.ControllerArchitectReturnRequest) copyEnd {
		t.Helper()
		var end copyEnd
		require.NoError(t, database.Pool.QueryRow(ctx, `
			select count(*), coalesce(bool_or(returned_at is not null), false), coalesce(bool_or(accepted_at is not null), false),
				coalesce(string_agg(message_id, ','), '')
			from outbox_architect_returns where stream_id = $1 and stream_sequence = $2
		`, copy.StreamID, copy.Sequence).Scan(&end.Rows, &end.Returned, &end.Accepted, &end.MessageID))
		return end
	}
	disposition := func(copy bus.ControllerArchitectReturnRequest) bus.ControllerArchitectDispositionAnswer {
		t.Helper()
		answer, err := gate.ArchitectDeliveryDisposition(ctx, client, copy)
		require.NoError(t, err)
		return answer
	}

	acceptedFirst := storeCopy("Accepted before any return")
	require.NoError(t, gate.AcceptArchitectDelivery(ctx, client, acceptedFirst))
	privacyReturn, handoverReturn := acceptedFirst, acceptedFirst
	privacyReturn.PrivacyDenied, handoverReturn.Handover = true, true
	require.NoError(t, gate.ReturnArchitectDelivery(ctx, client, privacyReturn))
	require.NoError(t, gate.ReturnArchitectDelivery(ctx, client, handoverReturn))
	wantAccepted := copyEnd{Rows: 1, Accepted: true, MessageID: acceptedFirst.MessageID}
	require.Equal(t, wantAccepted, readEnd(acceptedFirst), "a return after the acceptance must leave the accepted copy as it was")
	require.Equal(t, bus.ControllerArchitectDispositionAnswer{Accepted: true}, disposition(acceptedFirst))

	returnedFirst := storeCopy("Returned before any acceptance")
	privacyReturn = returnedFirst
	privacyReturn.PrivacyDenied = true
	require.NoError(t, gate.ReturnArchitectDelivery(ctx, client, privacyReturn))
	require.ErrorIs(t, gate.AcceptArchitectDelivery(ctx, client, returnedFirst), dispatchstore.ErrControllerArchitectAlreadyReturned)
	wantReturned := copyEnd{Rows: 1, Returned: true}
	require.Equal(t, wantReturned, readEnd(returnedFirst), "an acceptance after the return must leave the returned copy as it was")
	require.Equal(t, bus.ControllerArchitectDispositionAnswer{Returned: true}, disposition(returnedFirst))

	endConstraints := []string{"outbox_architect_returns_accepted", "outbox_architect_returns_one_end", "outbox_architect_returns_returned"}
	for _, write := range []struct {
		name, statement string
		copy            bus.ControllerArchitectReturnRequest
	}{
		{"the returned row accepted", `update outbox_architect_returns set accepted_at = now(), message_id = 'forged', retry_reason = null
			where stream_id = $1 and stream_sequence = $2`, returnedFirst},
		{"the accepted row returned", `update outbox_architect_returns set returned_at = now() where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"the accepted row given a return time by an upsert", `insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, returned_at)
			select stream_id, stream_sequence, event_id, subject, now() from outbox_architect_returns where stream_id = $1 and stream_sequence = $2
			on conflict (stream_id, stream_sequence) do update set returned_at = excluded.returned_at`, acceptedFirst},
		{"the accepted row handed over by the return's upsert without its guard", `insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, handover, retry_reason, returned_at)
			select stream_id, stream_sequence, event_id, subject, true, null, now() from outbox_architect_returns where stream_id = $1 and stream_sequence = $2
			on conflict (stream_id, stream_sequence) do update
			set handover = excluded.handover, retry_reason = excluded.retry_reason, processed_at = null
			where not outbox_architect_returns.handover
			  and (excluded.handover or (outbox_architect_returns.retry_reason is null and excluded.retry_reason is not null))`, acceptedFirst},
		{"the accepted row owed a reoffer by the return's upsert without its guard", `insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, handover, retry_reason, returned_at)
			select stream_id, stream_sequence, event_id, subject, false, 'scope', now() from outbox_architect_returns where stream_id = $1 and stream_sequence = $2
			on conflict (stream_id, stream_sequence) do update
			set handover = excluded.handover, retry_reason = excluded.retry_reason, processed_at = null
			where not outbox_architect_returns.handover
			  and (excluded.handover or (outbox_architect_returns.retry_reason is null and excluded.retry_reason is not null))`, acceptedFirst},
		{"a new row returned and accepted", `insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject, returned_at, accepted_at, message_id)
			select stream_id, stream_sequence + 100, event_id, subject, now(), now(), 'forged' from outbox_architect_returns where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"a new row neither returned nor accepted", `insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject)
			select stream_id, stream_sequence + 100, event_id, subject from outbox_architect_returns where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"the accepted row handed over", `update outbox_architect_returns set handover = true where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"the accepted row owed a reoffer", `update outbox_architect_returns set retry_reason = 'scope' where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"the accepted row processed", `update outbox_architect_returns set processed_at = now() where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"the accepted row without its message", `update outbox_architect_returns set message_id = null where stream_id = $1 and stream_sequence = $2`, acceptedFirst},
		{"the returned row with a message", `update outbox_architect_returns set message_id = 'forged' where stream_id = $1 and stream_sequence = $2`, returnedFirst},
	} {
		t.Run(write.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, write.statement, write.copy.StreamID, write.copy.Sequence)
			state := dispatchstore.ReadSQLState(err)
			if !state.Is("23514") {
				t.Fatalf("%s was not refused by a check constraint: %v", write.name, err)
			}
			require.Contains(t, endConstraints, state.PgError().ConstraintName)
			t.Logf("%s is refused by %s", write.name, state.PgError().ConstraintName)
		})
	}
	require.Equal(t, wantAccepted, readEnd(acceptedFirst))
	require.Equal(t, wantReturned, readEnd(returnedFirst))
}

func newArchitectReturnRelayFixture(t *testing.T) (*dispatchstore.Store, *dispatchstore.ControllerDeliveryGate, *relayRig, *testnats.Proxy) {
	t.Helper()
	ctx := testwait.Context(t)
	database := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	require.NoError(t, gate.Initialize(ctx, nil))
	_, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TT-1', 'TT', 1, 'An issue with an architect', '{"kind":"user","id":"alice"}', 'U');
	`)
	require.NoError(t, err)
	url := testnats.URL(t)
	client := relayRigClient(t, url, bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))
	serveArchitectReturnControllerDelivery(t, client, gate, func(ctx context.Context, request bus.ControllerArchitectReturnRequest) error {
		return gate.ReturnArchitectDelivery(ctx, client, request)
	})
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithControllerDeliveryClaims(client)})
	harness.config.controllerDeliveryGate = true
	proxy := testnats.StartProxy(t, url)
	rig := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, proxy.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = time.Hour
	rig.relays.delivery.consumers.SetAckWait(time.Hour)
	return database, gate, rig, proxy
}

func appendArchitectReturnFact(t *testing.T, database *dispatchstore.Store, recipient, body string) (int64, contracts.Envelope) {
	t.Helper()
	const issue = "TT-1"
	person := model.Actor{Kind: "user", ID: "alice"}
	comment := model.Comment{IssueKey: new(issue), Author: person, Body: body}
	authorJSON, err := json.Marshal(person)
	require.NoError(t, err)
	require.NoError(t, database.Pool.QueryRow(testwait.Context(t), `
		insert into comments (issue_key, author, body) values ($1, $2, $3)
		returning id::text, created_at
	`, issue, authorJSON, body).Scan(&comment.ID, &comment.CreatedAt))
	event := outboxEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: person, Notify: true,
		Payload: model.CommentEventPayload{Comment: comment},
	})
	payload, err := json.Marshal(event)
	require.NoError(t, err)
	sourceID := strconv.FormatInt(event.ID, 10)
	return event.ID, contracts.Envelope{
		Topic: contracts.LegacyAgentSubject(recipient), Source: "dispatch", SourceEventID: sourceID,
		EventID: "dispatch-" + sourceID, DedupeKey: "dispatch-" + sourceID, Payload: string(payload),
		ControllerDelivery: bus.ControllerDeliveryArchitect,
	}
}

func markArchitectFixturePublished(t *testing.T, database *dispatchstore.Store, id int64, subject string) {
	t.Helper()
	_, err := database.Pool.Exec(testwait.Context(t),
		`update events set published_at = now(), published_destinations = array[$2::text] where id = $1`, id, subject)
	require.NoError(t, err)
}

func storeArchitectFixtureWithoutEpoch(t *testing.T, client *bus.Client, gate *dispatchstore.ControllerDeliveryGate, recipient string, item contracts.Envelope) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), bus.PublishBound)
	defer cancel()
	state, err := gate.State(ctx, recipient)
	require.NoError(t, err)
	permit, err := client.PrepareDeliveryPermit(ctx, "headerless-architect-commit")
	require.NoError(t, err)
	require.NoError(t, gate.Reserve(ctx, recipient, state.Epoch, permit))
	epoch := strconv.FormatUint(state.Epoch, 10)
	msgID := item.EventID + ":epoch:" + epoch
	key, err := json.Marshal([]string{recipient, item.Topic, epoch, msgID})
	require.NoError(t, err)
	duplicate := fmt.Sprintf("%s%x", bus.ControllerDeliveryDuplicates, sha256.Sum256(key))
	body, err := json.Marshal(item)
	require.NoError(t, err)
	commit := []*natsgo.Msg{
		{Subject: bus.ControllerDeliveryPermits + permit.ID, Data: []byte(bus.DeliveryPermitCommitted), Header: natsgo.Header{
			natsgo.ExpectedLastSubjSeqHdr: {strconv.FormatUint(permit.Sequence, 10)},
		}},
		{Subject: duplicate, Data: []byte(permit.ID), Header: natsgo.Header{natsgo.ExpectedLastSubjSeqHdr: {"0"}}},
		{Subject: item.Topic, Data: body, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}, "Nats-Batch-Commit": {"1"}}},
	}
	var ack natsgo.PubAck
	for i, msg := range commit {
		msg.Header.Set(natsgo.ExpectedStreamHdr, bus.Stream)
		msg.Header.Set("Nats-Batch-Id", permit.ID)
		msg.Header.Set("Nats-Batch-Sequence", strconv.Itoa(i+1))
		answer, err := client.Conn.RequestMsgWithContext(ctx, msg)
		require.NoError(t, err)
		if i < len(commit)-1 {
			require.Empty(t, answer.Data, "JetStream must stage this witness without settling the batch")
		} else {
			require.NoError(t, json.Unmarshal(answer.Data, &ack))
			require.Equal(t, bus.Stream, ack.Stream, "raw broker acknowledgement: %s", answer.Data)
			require.Greater(t, ack.Sequence, permit.Sequence)
		}
	}
	require.NoError(t, gate.FinishReservation(ctx, permit, bus.DeliveryPermitCommitted))
	return ack.Sequence
}

func serveArchitectReturnControllerDelivery(t *testing.T, client *bus.Client, gate *dispatchstore.ControllerDeliveryGate,
	returnArchitect func(context.Context, bus.ControllerArchitectReturnRequest) error,
) {
	t.Helper()
	ctx := testwait.Context(t)
	sub, err := client.ServeControllerDelivery(ctx, func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		switch operation {
		case bus.ControllerDeliveryStateOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryStateRequest) (any, error) {
				return gate.State(ctx, req.SessionID)
			})
		case bus.ControllerDeliveryReserveOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryReserveRequest) (any, error) {
				return struct{}{}, gate.Reserve(ctx, req.SessionID, req.Epoch, req.Permit)
			})
		case bus.ControllerDeliveryFinishOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryFinishRequest) (any, error) {
				return struct{}{}, gate.FinishReservation(ctx, req.Permit, req.Result)
			})
		case bus.ControllerDeliveryBeginClaimOperation:
			return keptDeliveryTestReply(data, func(req listenerwire.ControllerClaimChange) (any, error) {
				return gate.BeginClaimChange(ctx, req)
			})
		case bus.ControllerDeliveryPendingClaimsOperation:
			return keptDeliveryTestReply(data, func(struct{}) (any, error) {
				return gate.PendingClaimChanges(ctx)
			})
		case bus.ControllerDeliveryCompleteOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryCompleteRequest) (any, error) {
				return struct{}{}, gate.CompleteClaimChange(ctx, req.Role, req.OperationID, req.ObservedHolder)
			})
		case bus.ControllerDeliveryAcceptArchitectOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
				err := gate.AcceptArchitectDelivery(ctx, client, req)
				return bus.ControllerArchitectReturnAnswer{Recorded: err == nil}, err
			})
		case bus.ControllerDeliveryArchitectDispositionOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
				return gate.ArchitectDeliveryDisposition(ctx, client, req)
			})
		case bus.ControllerDeliveryReturnArchitectOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
				if err := returnArchitect(ctx, req); err != nil {
					return nil, err
				}
				return bus.ControllerArchitectReturnAnswer{Recorded: true}, nil
			})
		default:
			return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected test operation %s", operation)}
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, client.Conn.FlushWithContext(ctx))
}
