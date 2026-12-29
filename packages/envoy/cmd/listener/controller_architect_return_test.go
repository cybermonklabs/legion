package main

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/roleframe"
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
	storedFrame, err := roleframe.Read(reissued[0].Data)
	require.NoError(t, err)
	// An ordinary architect can be replaced as a mailbox holder while still ranking
	// ahead of the next architect in Dispatch. The mailbox successor has no issue role.
	require.NoError(t, handOverDirectFrame(ctx, harness.config, next, mailboxSuccessor, storedFrame, reissued[0]))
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
