package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestKeptRoleDeliberateCopyPassesBlockedRoutineCopy(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"gate_off", "holder_snapshot_failed", "authority_unavailable"} {
		t.Run(fault, func(t *testing.T) {
			ctx := testwait.Context(t)
			harness := newListenerDeliveryHarness(t)
			cfg, client := harness.config, harness.client
			const role, holder = "kept-reviewer", "ses_kept_cursor_holder"
			_, _, err := harness.registry.SetRole(holder, cfg.machineID, role, false)
			require.NoError(t, err)
			lane := keptLane{role: role}
			ordinary := keptLane{role: role, ordinaryOnly: true}
			subject := contracts.LegacyAgentSubject(holder)

			routine := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-routine-copy")
			routine.EventID, routine.Source = routine.DedupeKey, "dispatch"
			routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
			routine.Payload = `{"type":"issue.updated","issue_key":"TT-1"}`
			since := time.Now().Truncate(time.Millisecond)
			keep := bus.Keep{Since: since, For: time.Hour, Key: "original-kept-key", Origin: routine.Topic}
			lane.keepFor = keep.For
			first, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), routine, routine.DedupeKey, keep)
			require.NoError(t, err)
			require.NotZero(t, first.Sequence)

			cfg.controllerDeliveryGate = fault != "gate_off"
			switch fault {
			case "gate_off":
				require.ErrorContains(t, cfg.checkRoleForwardDelivery(subject, routine), routine.EventID)
			case "holder_snapshot_failed":
				controller := contracts.ControllerRoleToken("tt")
				_, err := registryRoleKV(t, harness.registry).Put(controller, []byte(`{"holder_session_id":7}`))
				require.NoError(t, err)
				_, err = roles.NewBuckets(client, roles.Windows{}).ReadControllerHolders(ctx)
				require.ErrorContains(t, err, "read claim of "+controller)
			case "authority_unavailable":
				_, err := client.ControllerDeliveryState(ctx, holder)
				require.ErrorIs(t, err, nats.ErrNoResponders)
			}

			walk := func(lane keptLane) error {
				t.Helper()
				head, err := readKeptLaneHead(ctx, client, lane)
				require.NoError(t, err)
				_, err = walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, cfg.now, reportsInline)
				return err
			}
			firstFailure := walk(lane)
			copies, err := readStored(ctx, client, subject)
			require.NoError(t, err)
			require.Empty(t, copies, "the holder received the refused copy %s", routine.EventID)

			deliberate := listenerTestEnvelope(routine.Topic, "kept-deliberate-copy")
			deliberate.EventID, deliberate.Source = deliberate.DedupeKey, "dispatch"
			deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			later, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), deliberate, deliberate.DedupeKey, keep)
			require.NoError(t, err)
			sources, err := readStored(ctx, client, lane.subject())
			require.NoError(t, err)
			require.Len(t, sources, 2)
			require.Equal(t, first.Sequence, sources[0].Sequence)
			require.Equal(t, later.Sequence, sources[1].Sequence)

			retryFailure := walk(lane)
			copies, err = readStored(ctx, client, subject)
			require.NoError(t, err)
			require.Len(t, copies, 1, "holder after passes: first error %v, retry error %v", firstFailure, retryFailure)
			frame, err := roleframe.Read(copies[0].Data)
			require.NoError(t, err)
			require.Equal(t, deliberate.EventID, frame.Envelope().EventID)
			require.Equal(t, contracts.ControllerDeliveryDeliberate, frame.Envelope().DispatchDeliveryClass())

			parked, err := readStored(ctx, client, ordinary.subject())
			require.NoError(t, err)
			require.Len(t, parked, 1)
			require.Greater(t, parked[0].Sequence, first.Sequence)
			require.Equal(t, fmt.Sprintf("envoy.kept-ordinary.%d.1", first.Sequence), parked[0].MsgID)
			require.Equal(t, keep.For, parked[0].Keep.For)
			require.Equal(t, keep.Key, parked[0].Keep.Key)
			require.Equal(t, since.UnixMilli(), parked[0].Keep.Since.UnixMilli())
			require.Equal(t, keep.Origin, parked[0].Keep.Origin)
			frame, err = roleframe.Read(parked[0].Data)
			require.NoError(t, err)
			require.Equal(t, routine, frame.Envelope())
			_ = walk(ordinary)
			ordinaryCursor, err := client.ReadKeptRoleCursorAt(ctx, role, ordinary.cursorSubject())
			require.NoError(t, err)
			require.Zero(t, ordinaryCursor.Cursor.Kept, "the retry must leave the parked copy owed")
			sourceCursor, err := client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			require.NoError(t, err)
			require.Equal(t, later.Sequence, sourceCursor.Cursor.Kept)
			copies, err = readStored(ctx, client, subject)
			require.NoError(t, err)
			require.Len(t, copies, 1, "retry of %s delivered another session copy", routine.EventID)
		})
	}
}

func TestKeptRoleDeliberateCopyPassesAnUnconfirmedRoutineForward(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	gate := dispatchstore.NewControllerDeliveryGate(storetest.Open(t).Pool)
	require.NoError(t, gate.Initialize(ctx, nil))
	_, uri := testnats.Start(t)
	reader := bustest.Client(t, uri, answeredClient(t)...)
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, AllowAtomicPublish: true,
	})
	require.NoError(t, err)
	serveKeptControllerDelivery(t, reader, gate)

	const role, holder = "kept-reviewer", "ses_kept_unconfirmed_holder"
	lane := keptLane{role: role}
	ordinary := keptLane{role: role, ordinaryOnly: true}
	subject := contracts.LegacyAgentSubject(holder)
	reads := bustest.StartUnreadableReads(t, uri)
	replies := testnats.StartReplyHold(t, reads.URL())
	writer := bustest.Client(t, replies.URL(), answeredClient(t)...)
	harness := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil,
		[]store.OpenOption{store.WithControllerDeliveryClaims(reader)})
	_, claim, err := harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
		Role: role, SessionID: holder, MachineID: harness.config.machineID,
	})
	require.NoError(t, err)
	require.Equal(t, holder, claim.HolderSessionID)
	cfg := harness.config
	cfg.controllerDeliveryGate = true
	topic := contracts.RoleTopicPrefix + role
	routine := listenerTestEnvelope(topic, "unconfirmed-kept-routine")
	routine.EventID, routine.Source = routine.DedupeKey, "dispatch"
	routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
	deliberate := listenerTestEnvelope(topic, "next-kept-deliberate")
	deliberate.EventID, deliberate.Source = deliberate.DedupeKey, "dispatch"
	deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	keep := bus.Keep{For: time.Hour}
	_, err = reader.PublishStoredAckKeptFor(ctx, lane.subject(), routine, routine.DedupeKey, keep)
	require.NoError(t, err)
	later, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), deliberate, deliberate.DedupeKey, keep)
	require.NoError(t, err)
	walk := func(lane keptLane) error {
		head, err := readKeptLaneHead(ctx, writer, lane)
		if err != nil {
			return err
		}
		_, err = walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, time.Now, reportsInline)
		return err
	}

	reads.Fail(bustest.SequenceRead, "", -1)
	held := replies.Hold(subject)
	done := make(chan error, 1)
	go func() { done <- walk(lane) }()
	testwait.Receive(t, "the broker reply after committing the routine copy", held.Withheld())
	replies.Release()
	committed, err := reader.LastStoredMessage(ctx, subject)
	require.NoError(t, err)
	var frame contracts.Envelope
	require.NoError(t, json.Unmarshal(committed.Data, &frame))
	require.Equal(t, routine.EventID, frame.EventID)
	passErr := testwait.Receive(t, "the shared kept-role walk to complete", done)
	require.True(t, slices.ContainsFunc(reads.Reads(), func(read bustest.StoredRead) bool {
		return read.Unread && read.Seq == committed.Sequence
	}), "the listener did not try to confirm the real committed effect")

	copies, err := readStored(ctx, reader, subject)
	require.NoError(t, err)
	require.Len(t, copies, 2, "the unread routine acknowledgement stopped deliberate mail: %v", passErr)
	require.NoError(t, passErr)
	var nextFrame contracts.Envelope
	require.NoError(t, json.Unmarshal(copies[1].Data, &nextFrame))
	require.Equal(t, deliberate.EventID, nextFrame.EventID)
	cursor, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.Equal(t, later.Sequence, cursor.Cursor.Kept)
	parked, err := reader.LastStoredMessage(ctx, ordinary.subject())
	require.NoError(t, err)
	var parkedFrame contracts.Envelope
	require.NoError(t, json.Unmarshal(parked.Data, &parkedFrame))
	require.Equal(t, routine, parkedFrame)
	require.True(t, parked.Keep.ForwardUnconfirmed)

	reads.Heal()
	require.NoError(t, walk(ordinary))
	cursor, err = reader.ReadKeptRoleCursorAt(ctx, role, ordinary.cursorSubject())
	require.NoError(t, err)
	require.Equal(t, parked.Sequence, cursor.Cursor.Kept)
	copies, err = readStored(ctx, reader, subject)
	require.NoError(t, err)
	require.Len(t, copies, 2, "recovering the routine copy must reconcile the original write")
}

func TestKeptRoleControllerDeliveryCommit(t *testing.T) {
	t.Parallel()
	gate := dispatchstore.NewControllerDeliveryGate(storetest.Open(t).Pool)
	require.NoError(t, gate.Initialize(t.Context(), nil))
	for _, row := range []struct {
		name                              string
		echo, repeat, parked, claim, move bool
		wantCopies, wantParked            int
	}{
		{name: "forward_claim", claim: true, wantParked: 1},
		{name: "echo_claim", echo: true, claim: true, wantParked: 1},
		{name: "repeat_claim", repeat: true, claim: true, wantParked: 1},
		{name: "already_parked_claim", parked: true, claim: true, wantParked: 1},
		{name: "cursor_moved", echo: true, move: true},
		{name: "forward_ordinary", wantCopies: 1},
		{name: "echo_ordinary", echo: true},
		{name: "repeat_ordinary", repeat: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			_, uri := testnats.Start(t)
			reader := bustest.Client(t, uri, answeredClient(t)...)
			js, err := jetstream.New(reader.Conn)
			require.NoError(t, err)
			_, err = js.CreateStream(ctx, jetstream.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
				Retention: jetstream.LimitsPolicy, AllowAtomicPublish: true,
			})
			require.NoError(t, err)
			serveKeptControllerDelivery(t, reader, gate)

			const role = "kept-reviewer"
			holder := "ses_kept_commit_" + row.name
			controller := contracts.ControllerRoleToken(strings.ReplaceAll(row.name, "_", ""))
			lane := keptLane{role: role, ordinaryOnly: row.parked}
			subject := contracts.LegacyAgentSubject(holder)
			holdSubject := subject
			if row.echo || row.repeat {
				holdSubject = lane.cursorSubject()
			}
			relay := testnats.StartUnansweredRelayOn(t, uri, holdSubject)
			writer := bustest.Client(t, relay.URL(), heldClient(t)...)
			harness := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil,
				[]store.OpenOption{store.WithControllerDeliveryClaims(reader)})
			requireClaim := func(role string) {
				t.Helper()
				_, claim, err := harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
					Role: role, SessionID: holder, MachineID: "test-machine",
				})
				require.NoError(t, err)
				require.Equal(t, holder, claim.HolderSessionID)
			}
			requireClaim(role)

			cfg := harness.config
			cfg.controllerDeliveryGate = true
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-41")
			item.EventID, item.Source, item.SourceEventID = "dispatch-41", "dispatch", "41"
			item.ControllerDelivery = contracts.ControllerDeliveryRoutine
			item.Payload = `{"issue_key":"TT-1","project":"TT","type":"message.created","payload":{"body":"A routine update to TT-1"}}`
			if row.echo {
				item.SourceSession = holder
			}
			if row.repeat {
				cfg.dedupeCache.Record(bus.MsgIDKey(item), holder)
			}
			seed, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), item, "kept-commit-fixture", bus.Keep{})
			require.NoError(t, err)
			require.NotZero(t, seed.Sequence)
			original, err := reader.LastStoredMessage(ctx, lane.subject())
			require.NoError(t, err)
			require.Equal(t, seed.Sequence, original.Sequence)
			head, err := readKeptLaneHead(ctx, writer, lane)
			require.NoError(t, err)
			require.True(t, head.left)
			require.Equal(t, seed.Sequence, head.last)

			release := make(chan struct{})
			unhold := sync.OnceFunc(func() { close(release) })
			defer unhold()
			armed := make(chan struct{})
			arm := sync.OnceFunc(func() {
				relay.HoldNext(release)
				close(armed)
			})
			if row.echo || row.repeat {
				setTakeoverFaults(t, cfg, takeoverFaultSet{keptCursorAnswered: func(string) { arm() }})
			} else {
				arm()
			}
			type walkResult struct {
				result roleKeepDrainResult
				err    error
			}
			walked := make(chan walkResult, 1)
			go func() {
				result, err := walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, time.Now, reportsInline)
				walked <- walkResult{result, err}
			}()
			testwait.Receive(t, "the final write hold to be armed", armed)
			testwait.Eventually(t, "the actual cursor completion or session write to stop before reaching JetStream", func() bool {
				return relay.Sent() == 1
			})
			claimed, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			require.NoError(t, err)
			require.NotZero(t, claimed.Sequence)
			require.Equal(t, bus.KeptRoleCursor{Claiming: seed.Sequence}, claimed.Cursor)
			before, err := reader.ControllerDeliveryState(ctx, holder)
			require.NoError(t, err)
			require.NotZero(t, before.Epoch)
			require.False(t, before.Controller)
			require.False(t, before.Pending)

			var moved uint64
			if row.claim {
				requireClaim(controller)
				standing, err := harness.registry.RoleClaimFromLeader(ctx, controller)
				require.NoError(t, err)
				require.Equal(t, holder, standing.HolderSessionID)
				after, err := reader.ControllerDeliveryState(ctx, holder)
				require.NoError(t, err)
				require.True(t, after.Controller)
				require.False(t, after.Pending)
				require.Greater(t, after.Epoch, before.Epoch)
			}
			if row.move {
				data, err := json.Marshal(bus.KeptRoleCursor{Claiming: seed.Sequence, EndID: "competing-cursor"})
				require.NoError(t, err)
				moved, err = reader.PublishCursorAt(ctx, lane.cursorSubject(), data, claimed.Sequence)
				require.NoError(t, err)
				require.Greater(t, moved, claimed.Sequence)
			}
			unhold()
			walk := testwait.Receive(t, "the kept-role walk to settle", walked)
			require.NoError(t, walk.err)

			copies, err := readStored(ctx, reader, subject)
			require.NoError(t, err)
			require.Len(t, copies, row.wantCopies, "stored session copies")
			if row.wantCopies == 1 {
				var delivered contracts.Envelope
				require.NoError(t, json.Unmarshal(copies[0].Data, &delivered))
				require.Equal(t, item.EventID, delivered.EventID)
				require.Equal(t, item.Payload, delivered.Payload)
				require.Equal(t, contracts.ControllerDeliveryRoutine, delivered.ControllerDelivery)
				require.Equal(t, 1, walk.result.forwarded)
			}
			parked, err := readStored(ctx, reader, bus.KeptRoleOrdinarySubject(role))
			require.NoError(t, err)
			require.Len(t, parked, row.wantParked, "parked copies")
			if row.wantParked == 1 {
				var waiting contracts.Envelope
				require.NoError(t, json.Unmarshal(parked[0].Data, &waiting))
				require.Equal(t, item, waiting)
				if row.parked {
					require.Equal(t, seed.Sequence, parked[0].Sequence)
				} else {
					require.Greater(t, parked[0].Sequence, claimed.Sequence)
					require.Equal(t, original.Time.UnixMilli(), parked[0].Keep.Since.UnixMilli())
				}
			}
			after, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			require.NoError(t, err)
			switch {
			case row.move:
				require.Equal(t, moved, after.Sequence)
				require.Equal(t, bus.KeptRoleCursor{Claiming: seed.Sequence, EndID: "competing-cursor"}, after.Cursor)
				require.Equal(t, roleKeepLaneBusy, walk.result.end)
			case row.parked:
				require.Equal(t, bus.KeptRoleCursor{}, after.Cursor)
				require.Equal(t, roleKeepCopyWaits, walk.result.end)
				require.Equal(t, seed.Sequence, walk.result.waiting)
			default:
				require.Equal(t, seed.Sequence, after.Cursor.Kept)
				require.Zero(t, after.Cursor.Claiming)
				require.Zero(t, after.Cursor.ForwardUnconfirmed)
				if row.claim {
					require.Greater(t, after.Sequence, parked[0].Sequence, "source cursor must advance after the parked write")
				}
			}
		})
	}
}

func serveKeptControllerDelivery(t *testing.T, client *bus.Client, gate *dispatchstore.ControllerDeliveryGate) {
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
		default:
			return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected test operation %s", operation)}
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, client.Conn.FlushWithContext(ctx))
}

func keptDeliveryTestReply[T any](data []byte, handle func(T) (any, error)) bus.ControllerDeliveryAnswer {
	var request T
	if err := json.Unmarshal(data, &request); err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	result, err := handle(request)
	if err != nil {
		answer := bus.ControllerDeliveryAnswer{Error: err.Error()}
		if errors.Is(err, dispatchstore.ErrControllerDeliveryMember) {
			answer.Code = "ineligible"
		}
		return answer
	}
	value, err := json.Marshal(result)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	return bus.ControllerDeliveryAnswer{Value: value}
}
