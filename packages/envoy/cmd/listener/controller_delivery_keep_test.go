package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/bus/controllerdeliverytest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
			require.Equal(t, bus.KeptCopyIdentity{Key: bus.MsgIDKey(routine).String(), Role: role, Attempt: 1, After: first.Sequence}.LogicalID(), parked[0].MsgID)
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

func TestARoutineCopyParkedForAnOrdinaryHolderNamesItsSourceUnderEitherMessageID(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, func(t *testing.T, options ...bus.ConnectOption) {
		ctx := testwait.Context(t)
		client := setupPublishTestClientOn(t, testnats.URL(t), options...)
		cfg := newListenerDeliveryHarnessOver(t, client, client.Conn, nil, nil).config
		const role, holder = "parked-source-identity", "ses_parked_source_holder"
		lane := keptLane{role: role}
		routine := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-61")
		routine.EventID, routine.Source, routine.SourceEventID = "dispatch-61", "dispatch", "61"
		routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
		routine.Payload = `{"type":"issue.updated","issue_key":"TT-1"}`
		since := time.Now().Truncate(time.Millisecond)
		identity := bus.KeptCopyIdentity{Key: bus.MsgIDKey(routine).String(), Role: role, Attempt: 2}
		ack, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), routine, identity.LogicalID(),
			bus.Keep{Since: since, Origin: routine.Topic, WriterCopy: &identity})
		require.NoError(t, err)
		source, err := client.StoredMessageAt(ctx, lane.subject(), ack.Sequence)
		require.NoError(t, err)

		for range 2 {
			require.NoError(t, keepForOrdinaryHolder(ctx, cfg, role, holder, source, routine))
		}
		parked, err := readStored(ctx, client, bus.KeptRoleOrdinarySubject(role))
		require.NoError(t, err)
		require.Len(t, parked, 1, "a repeated park must find the copy it stored")
		require.Greater(t, parked[0].Sequence, source.Sequence)
		require.Equal(t, client.UsesKeyedMessageIDs(), bus.KeyedMessageID(parked[0].MsgID))
		item, err := bus.ReadKeptCopy(parked[0], role)
		require.NoError(t, err)
		require.Equal(t, routine.EventID, item.EventID)
		require.Equal(t, since.UnixMilli(), parked[0].Keep.Since.UnixMilli())
		notice := keptCopyExpiry(role, parked[0], item, since.Add(time.Hour), false)
		require.True(t, notice.DeferredForOrdinaryHolder)
		require.Equal(t, source.Sequence, notice.Sequence)
		require.Equal(t, 2, notice.Attempt)
	})
}

func TestKeptRoleDeliberateCopyPassesAnUnconfirmedRoutineForward(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	gate := controllerdeliverytest.New()
	require.NoError(t, gate.Initialize(ctx, nil))
	_, uri := testnats.Start(t)
	reader := bustest.Client(t, uri, answeredClient(t)...)
	provisionOriginSizeNoticeStream(t, uri)
	serveControllerAuthority(t, reader, gate)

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
	state, err := writer.ControllerDeliveryState(ctx, holder)
	require.NoError(t, err)
	require.NotZero(t, state.Epoch)
	require.False(t, state.Controller)
	require.False(t, state.Pending)
	controllers, err := roles.NewBuckets(writer, roles.Windows{}).ReadControllerHolders(ctx)
	require.NoError(t, err)
	require.NotContains(t, controllers, holder)
	const probeRecipient = "ses_kept_unconfirmed_probe"
	probeSubject := contracts.LegacyAgentSubject(probeRecipient)
	probe := listenerTestEnvelope(probeSubject, "kept-unconfirmed-probe")
	probe.Source, probe.ControllerDelivery = "dispatch", contracts.ControllerDeliveryRoutine
	probeCtx, cancelProbe := context.WithTimeout(ctx, roleForwardBound())
	defer cancelProbe()
	probeAck, err := writer.PublishAutomaticEnvelope(probeCtx, probeRecipient, probeSubject, probe, probe.DedupeKey, bus.Keep{})
	require.NoError(t, err, "the broker must commit a healthy delivery permit before the routine ACK is withheld")
	probeCopy, err := reader.LastStoredMessage(ctx, probeSubject)
	require.NoError(t, err)
	require.Equal(t, probeAck.Sequence, probeCopy.Sequence)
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
	routineAck, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), routine, routine.DedupeKey, keep)
	require.NoError(t, err)
	require.NoError(t, writer.Conn.FlushWithContext(ctx))
	walk := func(lane keptLane) error {
		head, err := readKeptLaneHead(ctx, writer, lane)
		if err != nil {
			return err
		}
		_, err = walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, time.Now, reportsInline)
		return err
	}

	var laterSequence atomic.Uint64
	reads.FailWhere(func(read bustest.StoredRead) bool {
		return read.Kind == bustest.SequenceRead && read.Seq != routineAck.Sequence && read.Seq != laterSequence.Load()
	})
	deliberateStored := make(chan struct{})
	letRead := sync.OnceFunc(func() { close(deliberateStored) })
	defer letRead()
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.SequenceRead && read.Unread {
			select {
			case <-deliberateStored:
			case <-ctx.Done():
			}
		}
	})
	held := replies.Hold(subject)
	done := make(chan error, 1)
	go func() { done <- walk(lane) }()
	select {
	case <-held.Withheld():
	case err := <-done:
		t.Fatalf("the walk returned before the broker acknowledged the routine copy: %v", err)
	case <-ctx.Done():
		t.Fatal("the broker did not acknowledge the routine copy before the fixture deadline")
	}
	committed, err := reader.LastStoredMessage(ctx, subject)
	require.NoError(t, err)
	var frame contracts.Envelope
	require.NoError(t, json.Unmarshal(committed.Data, &frame))
	require.Equal(t, routine.EventID, frame.EventID)
	later, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), deliberate, deliberate.DedupeKey, keep)
	require.NoError(t, err)
	laterSequence.Store(later.Sequence)
	replies.Release()
	letRead()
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

func TestKeptRoleDeliberateCopyPassesARefusedWrite(t *testing.T) {
	t.Parallel()
	gate := controllerdeliverytest.New()
	require.NoError(t, gate.Initialize(t.Context(), nil))
	for _, operation := range []string{"parking", "expiry_notice"} {
		for _, fault := range []string{"healthy", "refused"} {
			t.Run(operation+"/"+fault, func(t *testing.T) {
				ctx := testwait.Context(t)
				role := "kept-" + operation + "-" + fault
				holder := "ses_kept_fault_" + operation + "_" + fault
				recipient := "ses_kept_recovery_" + operation + "_" + fault
				successor := "ses_kept_successor_" + operation + "_" + fault
				lane := keptLane{role: role}
				ordinary := keptLane{role: role, ordinaryOnly: true}
				subject := contracts.LegacyAgentSubject(holder)
				recoveredSubject := contracts.LegacyAgentSubject(recipient)
				successorSubject := contracts.LegacyAgentSubject(successor)
				expirySubject := bus.KeptExpiredSubject(role)
				faultSubject := ordinary.subject()
				if operation == "expiry_notice" {
					faultSubject = expirySubject
				}

				var uri, writerURI string
				var granted *testnats.Granted
				var writerOptions []bus.ConnectOption
				var grant testnats.GrantedUser
				parkingDenied := operation == "parking" && fault == "refused"
				if parkingDenied {
					seed, public := testnats.User(t)
					grant = testnats.GrantedUser{Public: public, Grant: testnats.Grant{
						Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{faultSubject}},
						Subscribe: testnats.GrantRules{Allow: []string{">"}},
					}}
					granted = testnats.StartGranted(t, grant)
					uri, writerURI = granted.AdminURL, granted.URL()
					writerOptions = []bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed))}
				} else {
					_, uri = testnats.Start(t)
					writerURI = uri
				}
				reader := bustest.Client(t, uri, answeredClient(t)...)
				js, err := jetstream.New(reader.Conn)
				require.NoError(t, err)
				config := jetstream.StreamConfig{
					Name: bus.Stream, Storage: jetstream.MemoryStorage,
					Subjects: []string{lane.subject(), lane.cursorSubject(), ordinary.subject(),
						ordinary.cursorSubject(), expirySubject, subject, recoveredSubject, successorSubject,
						bus.ControllerDeliveryPermits + ">", bus.ControllerDeliveryDuplicates + ">"},
				}
				const rejectedStream = "KEPT_REFUSED_WRITE"
				if fault == "refused" && !parkingDenied {
					config.Subjects = slices.DeleteFunc(config.Subjects, func(s string) bool { return s == faultSubject })
					_, err := js.CreateStream(ctx, jetstream.StreamConfig{
						Name: rejectedStream, Subjects: []string{faultSubject}, Storage: jetstream.MemoryStorage, MaxMsgSize: 1,
					})
					require.NoError(t, err)
				}
				_, err = js.CreateStream(ctx, config)
				require.NoError(t, err)
				serveControllerAuthority(t, reader, gate)

				now := time.Now().Truncate(time.Millisecond)
				var attempted []error
				var firstExpiryClaim bus.StoredKeptRoleCursor
				var firstExpiryClaimErr error
				newListener := func() listenerDeliveryHarness {
					t.Helper()
					writer := bustest.Client(t, writerURI, append(answeredClient(t), writerOptions...)...)
					harness := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil,
						[]store.OpenOption{store.WithControllerDeliveryClaims(reader)})
					harness.config.controllerDeliveryGate = true
					harness.config.now = func() time.Time { return now }
					park := harness.config.keepPublish
					harness.config.keepPublish = func(ctx context.Context, on string, item contracts.Envelope, key string, keep bus.Keep) (bus.StoredAck, error) {
						ack, err := park(ctx, on, item, key, keep)
						if on == faultSubject {
							attempted = append(attempted, err)
						}
						return ack, err
					}
					expire := harness.config.publishExpiryNotice
					harness.config.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
						if bus.KeptExpiredSubject(notice.Role) == faultSubject && len(attempted) == 0 {
							firstExpiryClaim, firstExpiryClaimErr = reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
						}
						err := expire(ctx, notice)
						if bus.KeptExpiredSubject(notice.Role) == faultSubject {
							attempted = append(attempted, err)
						}
						return err
					}
					return harness
				}
				harness := newListener()
				requireKeptClaim(t, harness, holder, role)
				controller := contracts.ControllerRoleToken(operation[:1] + fault[:1])
				requireKeptClaim(t, harness, holder, controller)
				state, err := reader.ControllerDeliveryState(ctx, holder)
				require.NoError(t, err)
				require.True(t, state.Controller)
				require.False(t, state.Pending)
				require.NotZero(t, state.Epoch)

				topic := contracts.RoleTopicPrefix + role
				routine := listenerTestEnvelope(topic, "dispatch-41")
				routine.EventID, routine.Source, routine.SourceEventID = "dispatch-41", "dispatch", "41"
				routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
				routine.Payload = `{"type":"issue.updated","issue_key":"TT-1"}`
				keep := bus.Keep{Since: now, Origin: topic}
				if operation == "expiry_notice" {
					keep.Since = now.Add(-time.Hour - time.Minute)
				}
				first, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), routine, bus.KeptAttemptMsgID(routine.DedupeKey, role, 3), keep)
				require.NoError(t, err)
				walk := func(cfg listenerDeliveryHandlerConfig, lane keptLane, holder string) error {
					t.Helper()
					head, err := readKeptLaneHead(ctx, cfg.client, lane)
					require.NoError(t, err)
					_, err = walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, cfg.now, reportsInline)
					return err
				}
				stored := func(subject string) []bus.StoredMessage {
					t.Helper()
					rows, err := readStored(ctx, reader, subject)
					require.NoError(t, err)
					return rows
				}
				firstPass := walk(harness.config, lane, holder)
				require.NotEmpty(t, attempted, "the listener never attempted %s for source %d (walk: %v)", faultSubject, first.Sequence, firstPass)
				if parkingDenied {
					for _, refusal := range attempted {
						require.ErrorIs(t, refusal, bus.ErrPublishDenied)
						require.ErrorIs(t, refusal, nats.ErrPermissionViolation)
					}
					require.Empty(t, stored(faultSubject))
				} else if fault == "refused" {
					for _, refusal := range attempted {
						var api *nats.APIError
						require.ErrorAs(t, refusal, &api, "the write to %s must reach JetStream", faultSubject)
						require.Equal(t, nats.ErrorCode(10054), api.ErrorCode, "JetStream size refusal on %s", faultSubject)
					}
					stream, err := js.Stream(ctx, rejectedStream)
					require.NoError(t, err)
					info, err := stream.Info(ctx)
					require.NoError(t, err)
					require.Equal(t, []string{faultSubject}, info.Config.Subjects)
					require.Zero(t, info.State.Msgs)
				} else {
					require.NoError(t, firstPass)
					require.NoError(t, attempted[0])
					require.Len(t, stored(faultSubject), 1)
				}
				require.Empty(t, stored(subject))
				t.Logf("source=%s sequence=%d target=%s write answers=%v first walk=%v", lane.subject(), first.Sequence, faultSubject, attempted, firstPass)

				deliberate := listenerTestEnvelope(topic, "later-kept-deliberate")
				deliberate.EventID, deliberate.Source = deliberate.DedupeKey, "dispatch"
				deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
				later, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), deliberate, deliberate.DedupeKey, bus.Keep{})
				require.NoError(t, err)
				require.Greater(t, later.Sequence, first.Sequence)
				source := stored(lane.subject())
				require.Len(t, source, 2)
				require.Equal(t, first.Sequence, source[0].Sequence)
				require.Equal(t, later.Sequence, source[1].Sequence)

				cursor, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
				require.NoError(t, err)
				claimedAt := now.UnixMilli()
				if fault == "refused" && operation == "expiry_notice" {
					require.NoError(t, firstExpiryClaimErr)
					require.Equal(t, first.Sequence, firstExpiryClaim.Cursor.Claiming)
					now = firstExpiryClaim.Written.Add(time.Millisecond)
					require.True(t, firstExpiryClaim.Cursor.ClaimOutstanding(firstExpiryClaim.Written, func() time.Time { return now }))
					t.Logf("original claim cursor=%d current cursor=%d current claim=%d; later mail starts within the original claim window",
						firstExpiryClaim.Sequence, cursor.Sequence, cursor.Cursor.Claiming)
				} else {
					if cursor.Written.After(now) {
						now = cursor.Written
					}
					now = now.Add(bus.KeptRoleClaimWindow + time.Millisecond)
				}
				var replies *testnats.ReplyHold
				directWriter := writerURI
				if parkingDenied {
					replies = testnats.StartReplyHold(t, writerURI)
					writerURI = replies.URL()
				}
				restarted := newListener()
				writerURI = directWriter
				var nextPass error
				if replies == nil {
					nextPass = walk(restarted.config, lane, holder)
				} else {
					nextPass = walkKeptRoleWithLostCursorAck(t, restarted.config, reader, replies, lane, holder, deliberate.EventID, first.Sequence, later.Sequence)
				}
				restarted = newListener()
				repeatPass := walk(restarted.config, lane, holder)
				copies := stored(subject)
				t.Logf("deliberate source=%d destination=%s copies=%d write answers=%v walks=%v, %v",
					later.Sequence, subject, len(copies), attempted, nextPass, repeatPass)
				require.Len(t, copies, 1, "later deliberate copy %s while %s is %s", deliberate.EventID, faultSubject, fault)
				require.NoError(t, nextPass)
				require.NoError(t, repeatPass)
				frame, err := roleframe.Read(copies[0].Data)
				require.NoError(t, err)
				require.Equal(t, deliberate.EventID, frame.Envelope().EventID)
				require.Equal(t, deliberate.Payload, frame.Envelope().Payload)
				require.Equal(t, contracts.ControllerDeliveryDeliberate, frame.Envelope().DispatchDeliveryClass())
				if fault == "refused" {
					progress := readKeptWriteFaultCursor(t, reader, lane)
					require.Equal(t, later.Sequence, progress.Kept)
					require.Equal(t, []uint64{first.Sequence}, progress.deferred())
					claimRoleFor(t, restarted.registry, restarted.sessions, successor, role, nil)
					standing, err := restarted.registry.RoleClaimFromLeader(ctx, role)
					require.NoError(t, err)
					require.Equal(t, successor, standing.HolderSessionID)
					require.NoError(t, drainKeptRole(ctx, restarted.config, role, restarted.config.now))
					require.Empty(t, stored(successorSubject), "the new holder must not receive a copy already settled for the previous holder")
					holder = successor
				}

				if parkingDenied {
					require.Empty(t, stored(faultSubject), "the parking refusal remained in force during deliberate delivery")
					grant.Grant.Publish.Deny = nil
					granted.Regrant(t, grant)
					restarted = newListener()
				} else if fault == "refused" {
					stream, err := js.Stream(ctx, rejectedStream)
					require.NoError(t, err)
					info, err := stream.Info(ctx)
					require.NoError(t, err)
					require.Zero(t, info.State.Msgs, "the fault remained in force during deliberate delivery")
					require.NoError(t, js.DeleteStream(ctx, rejectedStream))
					config.Subjects = append(config.Subjects, faultSubject)
					_, err = js.UpdateStream(ctx, config)
					require.NoError(t, err)
				}
				require.NoError(t, walk(restarted.config, lane, holder))
				effects := stored(faultSubject)
				require.Len(t, effects, 1)
				if operation == "expiry_notice" {
					var notice bus.KeptCopyExpiry
					require.NoError(t, json.Unmarshal(effects[0].Data, &notice))
					require.Equal(t, first.Sequence, notice.Sequence)
					require.Equal(t, routine.EventID, notice.EventID)
					require.Equal(t, routine.DedupeKey, notice.DedupeKey)
					require.Equal(t, keep.Since.UnixMilli(), notice.KeptAt)
					require.Equal(t, claimedAt, notice.DroppedAt)
					require.Equal(t, 3, notice.Attempt)
					require.Equal(t, fmt.Sprintf("envoy.kept-expired.%s.%d", role, first.Sequence), effects[0].MsgID)
				} else {
					frame, err := roleframe.Read(effects[0].Data)
					require.NoError(t, err)
					require.Equal(t, routine, frame.Envelope())
					require.Equal(t, bus.KeptCopyIdentity{Key: bus.MsgIDKey(routine).String(), Role: role, Attempt: 3, After: first.Sequence}.LogicalID(), effects[0].MsgID)
					require.Equal(t, keep.Since.UnixMilli(), effects[0].Keep.Since.UnixMilli())
					require.Equal(t, keep.Origin, effects[0].Keep.Origin)
					requireKeptClaim(t, restarted, recipient, role)
					require.NoError(t, walk(restarted.config, ordinary, recipient))
					require.NoError(t, walk(restarted.config, ordinary, recipient))
					recovered := stored(recoveredSubject)
					require.Len(t, recovered, 1)
					frame, err = roleframe.Read(recovered[0].Data)
					require.NoError(t, err)
					require.Equal(t, routine.EventID, frame.Envelope().EventID)
					require.Equal(t, routine.Payload, frame.Envelope().Payload)
				}
				require.Len(t, stored(subject), 1)
				require.Len(t, stored(faultSubject), 1)
				settled := readKeptWriteFaultCursor(t, reader, lane)
				require.Equal(t, later.Sequence, settled.Kept)
				require.Empty(t, settled.Gaps)
			})
		}
	}
}

type keptWriteFaultCursor struct {
	Kept  uint64 `json:"kept"`
	EndID string `json:"end_id"`
	Gaps  []struct {
		From     uint64 `json:"from"`
		Through  uint64 `json:"through"`
		Deferred bool   `json:"deferred"`
	} `json:"gaps"`
}

func (c keptWriteFaultCursor) deferred() []uint64 {
	var deferred []uint64
	for _, gap := range c.Gaps {
		if gap.Deferred && gap.From == gap.Through {
			deferred = append(deferred, gap.Through)
		}
	}
	return deferred
}

func readKeptWriteFaultCursor(t *testing.T, reader *bus.Client, lane keptLane) keptWriteFaultCursor {
	t.Helper()
	stored, err := reader.LastStoredMessage(testwait.Context(t), lane.cursorSubject())
	require.NoError(t, err)
	var cursor keptWriteFaultCursor
	require.NoError(t, json.Unmarshal(stored.Data, &cursor))
	return cursor
}

func walkKeptRoleWithLostCursorAck(t *testing.T, cfg listenerDeliveryHandlerConfig, reader *bus.Client, replies *testnats.ReplyHold,
	lane keptLane, holder, event string, first, later uint64,
) error {
	t.Helper()
	ctx := testwait.Context(t)
	forward := cfg.forwardRole
	armed := make(chan *testnats.HeldReplies, 1)
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, key string, window time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, key, window, keep)
		if err != nil || item.EventID != event {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			if err == nil {
				armed <- replies.Hold(lane.cursorSubject())
			}
			return ack, err
		}, nil
	}
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := walkKeptRole(bus.WithLockHeld(ctx), cfg, lane, holder, liveRoleActEntry, head, cfg.now, reportsInline)
		done <- err
	}()
	select {
	case err := <-done:
		return fmt.Errorf("the walk returned before sending the deliberate cursor write: %v", err)
	case held := <-armed:
		testwait.Receive(t, "the broker's deliberate cursor acknowledgement", held.Withheld())
	case <-ctx.Done():
		t.Fatal("the deliberate forward did not reach cursor settlement")
	}
	landed := readKeptWriteFaultCursor(t, reader, lane)
	require.Equal(t, later, landed.Kept, "the broker's exact cursor has already finished the deliberate copy")
	require.Equal(t, []uint64{first}, landed.deferred(), "the earlier refused copy is still owed")
	require.NotEmpty(t, landed.EndID)
	cutMainConnection(t, replies, cfg.client)
	defer replies.Restore()
	err = testwait.Receive(t, "the walk to return after the cursor acknowledgement is lost", done)
	var unsettled *unsettledConfirm
	require.ErrorAs(t, err, &unsettled)
	replies.Restore()
	require.True(t, bus.Reconnected(ctx, err))
	settleConfirm(ctx, cfg, err)
	require.True(t, unsettled.landed)
	return nil
}

func TestKeptRoleDeadLetterAdmitsOnlyAnOrdinarySender(t *testing.T) {
	t.Parallel()
	gate := controllerdeliverytest.New()
	require.NoError(t, gate.Initialize(t.Context(), nil))
	for _, row := range []struct {
		name, sender, project string
		controller, reports   bool
		gateOff               bool
		want                  int
	}{
		{name: "ordinary", sender: "ses_kept_letter_ordinary", project: "ol", want: 1},
		{name: "controller", sender: "ses_kept_letter_controller", project: "cl", controller: true},
		{name: "ordinary_gate_off", sender: "ses_kept_letter_ordinary_gate_off", project: "go", gateOff: true, want: 1},
		{name: "controller_gate_off", sender: "ses_kept_letter_controller_gate_off", project: "cg", gateOff: true, controller: true},
		{name: "daemon_report", sender: "legion-daemon:tt", reports: true, want: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			_, uri := testnats.Start(t)
			provisionOriginSizeNoticeStream(t, uri)
			reader := bustest.Client(t, uri, answeredClient(t)...)
			writer := bustest.Client(t, uri, answeredClient(t)...)
			authority := serveControllerAuthority(t, reader, gate)
			stopAuthority := func() {
				t.Helper()
				require.NoError(t, authority.Unsubscribe())
				require.NoError(t, reader.Conn.FlushWithContext(ctx))
				_, err := writer.ControllerDeliveryState(ctx, row.sender)
				require.ErrorIs(t, err, nats.ErrNoResponders)
			}
			harness := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil,
				[]store.OpenOption{store.WithControllerDeliveryClaims(reader)})
			cfg := harness.config
			cfg.controllerDeliveryGate = !row.gateOff
			role := "kept-letter-" + strings.ReplaceAll(row.name, "_", "-")
			lane := keptLane{role: role}
			controller := contracts.ControllerRoleToken(row.project)
			senderRole := "kept-letter-original-sender"
			if row.controller {
				senderRole = controller
			}
			var state listenerwire.ControllerDeliveryState
			if !row.reports {
				requireKeptClaim(t, harness, row.sender, senderRole)
				var err error
				state, err = reader.ControllerDeliveryState(ctx, row.sender)
				require.NoError(t, err)
				require.Equal(t, row.controller, state.Controller)
				require.False(t, state.Pending)
				require.NotZero(t, state.Epoch)
			}
			if row.gateOff {
				stopAuthority()
			}

			item := listenerCopy(role, row.sender, "message waiting for the role")
			now := time.Now()
			ack, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), item, item.DedupeKey, bus.Keep{
				Since: now.Add(-time.Hour - time.Minute), Receipts: row.reports,
			})
			require.NoError(t, err)
			walk := func() {
				t.Helper()
				head, err := readKeptLaneHead(ctx, writer, lane)
				require.NoError(t, err)
				_, err = walkKeptRole(ctx, cfg, lane, "", liveRoleActEntry, head, func() time.Time { return now }, reportsInline)
				require.NoError(t, err)
			}
			walk()
			walk()
			cursor, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			require.NoError(t, err)
			require.Equal(t, ack.Sequence, cursor.Cursor.Kept)

			subject := contracts.LegacyAgentSubject(row.sender)
			if row.reports {
				copies, err := readStored(ctx, reader, subject)
				require.NoError(t, err)
				require.Empty(t, copies)
				subject = bus.LegionReportSubject("tt")
			}
			letters, err := readStored(ctx, reader, subject)
			require.NoError(t, err)
			t.Logf("verified role=%s sender=%s controller=%t epoch=%d gate_off=%t expired sequence=%d destination=%s copies=%d",
				senderRole, row.sender, state.Controller, state.Epoch, row.gateOff, ack.Sequence, subject, len(letters))
			require.Len(t, letters, row.want)
			if row.want == 0 {
				return
			}
			frame, err := roleframe.Read(letters[0].Data)
			require.NoError(t, err)
			letter := frame.Envelope()
			require.Equal(t, item.EventID, letter.SourceEventID)
			require.Equal(t, "envoy", letter.Source)
			require.Equal(t, subject, letter.Topic)
			if row.reports {
				require.Equal(t, fmt.Sprintf("envoy.dead-letter.%s.%d", role, ack.Sequence), letters[0].MsgID)
			} else {
				form, _, ok := native.ParseLaneMessageID(letters[0].MsgID)
				require.True(t, ok && form == native.LaneMessageIDNoticeKept, "the dead letter's message id %q is no notice id", letters[0].MsgID)
			}
			require.Contains(t, letter.Payload, "The event ID of the message is "+item.EventID+".")
			if row.reports {
				return
			}
			header, err := nats.DecodeHeadersMsg(letters[0].HeaderBlock)
			require.NoError(t, err)
			if row.gateOff {
				require.Empty(t, letter.DispatchDeliveryClass())
				require.Empty(t, header.Get(bus.ControllerDeliveryEpochHeader))
			}
			intake := &sessionRelays{cfg: cfg, logger: cfg.logger}
			msg := bus.SessionMessage{Subject: subject, Header: header, Data: letters[0].Data, StreamSeq: letters[0].Sequence}
			require.Equal(t, framePass, intake.controllerDeliveryFrame(ctx, row.sender, "", msg).action)
			if row.gateOff {
				authority = serveControllerAuthority(t, reader, gate)
			}
			requireKeptClaim(t, harness, row.sender, controller)
			moved, err := reader.ControllerDeliveryState(ctx, row.sender)
			require.NoError(t, err)
			require.True(t, moved.Controller)
			require.Greater(t, moved.Epoch, state.Epoch)
			if row.gateOff {
				stopAuthority()
			}
			require.NotEqual(t, framePass, intake.controllerDeliveryFrame(ctx, row.sender, "", msg).action,
				"a dead letter stored before the controller claim must be refused at intake")
			if row.gateOff {
				return
			}
			letter.ControllerDelivery = ""
			header.Del(bus.ControllerDeliveryEpochHeader)
			msg.Data, err = json.Marshal(letter)
			require.NoError(t, err)
			require.NotEqual(t, framePass, intake.controllerDeliveryFrame(ctx, row.sender, "", msg).action,
				"an unclassified kept-role dead letter from an older listener must be refused at controller intake")
		})
	}
}

func TestKeptRoleDeliberateCopyPassesADeadLetterAwaitingAuthority(t *testing.T) {
	t.Parallel()
	gate := controllerdeliverytest.New()
	require.NoError(t, gate.Initialize(t.Context(), nil))
	for _, fault := range []string{"healthy", "no_responder", "no_reply", "permit_unreadable"} {
		t.Run(fault, func(t *testing.T) {
			ctx := testwait.Context(t)
			_, uri := testnats.Start(t)
			provisionOriginSizeNoticeStream(t, uri)
			reader := bustest.Client(t, uri, answeredClient(t)...)
			var reads *bustest.UnreadableReads
			var replies *testnats.ReplyHold
			writerURL := uri
			if fault == "permit_unreadable" {
				reads = bustest.StartUnreadableReads(t, uri)
				replies = testnats.StartReplyHold(t, reads.URL())
				writerURL = replies.URL()
			}
			writer := bustest.Client(t, writerURL, answeredClient(t)...)
			authority := serveControllerAuthority(t, reader, gate)
			harness := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil,
				[]store.OpenOption{store.WithControllerDeliveryClaims(reader)})
			cfg := harness.config
			cfg.controllerDeliveryGate = true
			const role = "kept-letter-awaiting-authority"
			sender, holder := "ses_letter_sender_"+fault, "ses_letter_holder_"+fault
			requireKeptClaim(t, harness, sender, "kept-letter-sender")
			requireKeptClaim(t, harness, holder, role)
			state, err := reader.ControllerDeliveryState(ctx, sender)
			require.NoError(t, err)
			require.False(t, state.Controller)
			require.False(t, state.Pending)
			require.NotZero(t, state.Epoch)

			lane := keptLane{role: role}
			start := time.Now().Truncate(time.Millisecond)
			firstCopy := listenerCopy(role, sender, "awaiting a dead letter")
			first, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), firstCopy, firstCopy.DedupeKey,
				bus.Keep{Since: start.Add(-listenerRoleKeepWindow - time.Minute)})
			require.NoError(t, err)
			deliberate := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "deliberate-after-dead-letter")
			deliberate.EventID, deliberate.Source = deliberate.DedupeKey, "dispatch"
			deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			deliberate.Payload = `{"message":"deliver while the earlier letter waits"}`
			deliberateSince := start
			if replies != nil {
				deliberateSince = start.Add(bus.KeptRoleClaimWindow/2 - listenerRoleKeepWindow)
			}
			later, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), deliberate, deliberate.DedupeKey, bus.Keep{Since: deliberateSince})
			require.NoError(t, err)
			require.Greater(t, later.Sequence, first.Sequence)

			stored := func(subject string) []bus.StoredMessage {
				t.Helper()
				copies, err := readStored(ctx, reader, subject)
				require.NoError(t, err)
				return copies
			}
			walk := func(at time.Time) error {
				t.Helper()
				head, err := readKeptLaneHead(ctx, writer, lane)
				if err != nil {
					return err
				}
				_, err = walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, func() time.Time { return at }, reportsInline)
				return err
			}
			source := stored(lane.subject())
			require.Len(t, source, 2)
			require.Equal(t, first.Sequence, source[0].Sequence)
			require.Equal(t, later.Sequence, source[1].Sequence)
			target := contracts.LegacyAgentSubject(holder)
			letterSubject := contracts.LegacyAgentSubject(sender)
			var letterKey string
			requireLetterKey := func(msgID string) {
				t.Helper()
				form, _, ok := native.ParseLaneMessageID(msgID)
				require.True(t, ok && form == native.LaneMessageIDNoticeKept, "the dead letter's message id %q is no notice id", msgID)
				if letterKey == "" {
					letterKey = msgID
				}
				require.Equal(t, letterKey, msgID)
			}
			expirySubject := bus.KeptExpiredSubject(role)
			require.Empty(t, stored(target))
			require.Empty(t, stored(letterSubject))
			authoritySubject := bus.ControllerDeliveryServicePrefix + bus.ControllerDeliveryStateOperation
			proveOutage := func() {
				t.Helper()
				_, err := writer.ControllerDeliveryState(ctx, sender)
				require.ErrorIs(t, err, nats.ErrNoResponders)
				require.ErrorContains(t, err, authoritySubject)
			}
			unanswered := make(chan *nats.Msg, 2)
			authorityUnavailable := fault == "no_responder" || fault == "no_reply"
			if authorityUnavailable {
				require.NoError(t, authority.Unsubscribe())
				require.NoError(t, reader.Conn.FlushWithContext(ctx))
				if fault == "no_reply" {
					authority, err = reader.Conn.ChanSubscribe(authoritySubject, unanswered)
					require.NoError(t, err)
					require.NoError(t, reader.Conn.FlushWithContext(ctx))
				} else {
					proveOutage()
				}
			}

			var beforeErr error
			var committedLetter uint64
			var permitSubject string
			if replies == nil {
				beforeErr = walk(start)
			} else {
				held := replies.Hold(letterSubject)
				done := make(chan error, 1)
				go func() { done <- walk(start) }()
				select {
				case <-held.Withheld():
				case err := <-done:
					t.Fatalf("walk ended before the letter acknowledgement was withheld: %v", err)
				case <-ctx.Done():
					t.Fatal("the letter acknowledgement was not withheld")
				}
				letter, err := reader.LastStoredMessage(ctx, letterSubject)
				require.NoError(t, err)
				requireLetterKey(letter.MsgID)
				require.Greater(t, letter.Sequence, uint64(2))
				committedLetter = letter.Sequence
				witness, err := reader.StoredMessageAt(ctx, bus.ControllerDeliveryPermits+">", committedLetter-2)
				require.NoError(t, err)
				require.True(t, strings.HasPrefix(witness.Subject, bus.ControllerDeliveryPermits))
				require.Equal(t, string(bus.DeliveryPermitCommitted), string(witness.Data))
				duplicate, err := reader.StoredMessageAt(ctx, bus.ControllerDeliveryDuplicates+">", committedLetter-1)
				require.NoError(t, err)
				require.True(t, strings.HasPrefix(duplicate.Subject, bus.ControllerDeliveryDuplicates))
				require.Equal(t, strings.TrimPrefix(witness.Subject, bus.ControllerDeliveryPermits), string(duplicate.Data))
				permitSubject = witness.Subject
				reads.Fail(bustest.LastRead, permitSubject, -1)
				replies.Release()
				beforeErr = testwait.Receive(t, "the walk with an unreadable letter permit", done)
				require.True(t, slices.ContainsFunc(reads.Reads(), func(read bustest.StoredRead) bool {
					return read.Kind == bustest.LastRead && read.Subject == permitSubject && read.Unread
				}), "the walk must reach the exact permit read")
				t.Logf("withheld atomic acknowledgement destination=%s key=%s letter_sequence=%d permit=%s witness_sequence=%d first_walk=%v",
					letterSubject, letterKey, committedLetter, permitSubject, witness.Sequence, beforeErr)
				t.Logf("holder keep time remaining after the isolated acknowledgement wait: %s", time.Until(deliberateSince.Add(listenerRoleKeepWindow)))
			}
			before := stored(target)
			lettersBefore := stored(letterSubject)
			require.Empty(t, stored(expirySubject))
			debt, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			require.NoError(t, err)
			t.Logf("authority=%s fault=%s source=%s first=%d later=%d destination=%s before deadline copies=%d letters=%d cursor=%+v walk=%v",
				authoritySubject, fault, lane.subject(), first.Sequence, later.Sequence, target, len(before), len(lettersBefore), debt.Cursor, beforeErr)
			afterDeadline := deliberateSince.Add(listenerRoleKeepWindow + time.Millisecond)
			var probeSequence uint64
			if permitSubject != "" {
				_, err := writer.LastStoredMessage(ctx, permitSubject)
				require.ErrorIs(t, err, bus.ErrUnreadableSubject)
				throughDeadlineErr := walk(afterDeadline)
				t.Logf("permit=%s unreadable past the original keep deadline: destination=%s deliberate_copies=%d walk=%v",
					permitSubject, target, len(stored(target)), throughDeadlineErr)
				_, err = writer.LastStoredMessage(ctx, permitSubject)
				require.ErrorIs(t, err, bus.ErrUnreadableSubject)
				probe := listenerTestEnvelope(target, "holder-route-control")
				probe.Source, probe.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
				ack, err := writer.PublishStoredAckKeptFor(ctx, target, probe, probe.DedupeKey, bus.Keep{})
				require.NoError(t, err, "the writer must still be able to publish deliberately to the exact holder subject")
				witness, err := reader.StoredMessageAt(ctx, target, ack.Sequence)
				require.NoError(t, err)
				require.Equal(t, target, witness.Subject)
				require.Equal(t, probe.DedupeKey, witness.MsgID)
				probeSequence = ack.Sequence
				t.Logf("holder write remained healthy during permit fault: destination=%s probe_sequence=%d cursor_sequence=%d",
					target, probeSequence, debt.Sequence)
				reads.Heal()
				visible, err := writer.LastStoredMessage(ctx, permitSubject)
				require.NoError(t, err)
				require.Equal(t, string(bus.DeliveryPermitCommitted), string(visible.Data))
				if afterClaim := debt.Written.Add(bus.KeptRoleClaimWindow + time.Millisecond); afterClaim.After(afterDeadline) {
					afterDeadline = afterClaim
				}
			}
			if authorityUnavailable {
				require.Empty(t, lettersBefore)
				if fault == "no_responder" {
					proveOutage()
				}
				crossingErr := walk(afterDeadline)
				require.Empty(t, stored(letterSubject))
				t.Logf("authority=%s still unavailable past the original keep deadline: destination=%s copies=%d walk=%v",
					authoritySubject, target, len(stored(target)), crossingErr)
				if fault == "no_reply" {
					for range 2 {
						msg := testwait.Receive(t, "the unanswered admission request", unanswered)
						require.Equal(t, authoritySubject, msg.Subject)
						var request bus.ControllerDeliveryStateRequest
						require.NoError(t, json.Unmarshal(msg.Data, &request))
						require.Equal(t, sender, request.SessionID)
					}
					require.NoError(t, authority.Unsubscribe())
					require.NoError(t, reader.Conn.FlushWithContext(ctx))
				}
				proveOutage()
				serveControllerAuthority(t, reader, gate)
				restored, err := writer.ControllerDeliveryState(ctx, sender)
				require.NoError(t, err)
				require.Equal(t, state, restored)
			}
			afterErr := walk(afterDeadline)
			after, letters, expired := stored(target), stored(letterSubject), stored(expirySubject)
			after = slices.DeleteFunc(after, func(copy bus.StoredMessage) bool { return copy.Sequence == probeSequence })
			for _, row := range expired {
				var notice bus.KeptCopyExpiry
				require.NoError(t, json.Unmarshal(row.Data, &notice))
				t.Logf("expiry=%s source=%d event=%s dropped_at=%d", expirySubject, notice.Sequence, notice.EventID, notice.DroppedAt)
			}
			t.Logf("after original keep deadline and with authority available: destination=%s copies=%d letter_subject=%s letters=%d expiry_notices=%d walk=%v",
				target, len(after), letterSubject, len(letters), len(expired), afterErr)
			if committedLetter != 0 {
				require.Len(t, lettersBefore, 1)
				require.Equal(t, committedLetter, lettersBefore[0].Sequence)
				require.Len(t, letters, 1)
				require.Equal(t, committedLetter, letters[0].Sequence)
			}
			require.Len(t, before, 1, "the later deliberate copy must be stored before its deadline")
			require.NoError(t, beforeErr)
			require.NoError(t, afterErr)
			require.Len(t, after, 1)
			require.Equal(t, before[0].Sequence, after[0].Sequence)
			frame, err := roleframe.Read(after[0].Data)
			require.NoError(t, err)
			require.Equal(t, deliberate.EventID, frame.Envelope().EventID)
			require.Equal(t, deliberate.Payload, frame.Envelope().Payload)
			require.Empty(t, expired)
			var owed bus.NoticeIdentity
			if fault != "healthy" {
				require.Equal(t, later.Sequence, debt.Cursor.Kept)
				require.Zero(t, debt.Cursor.Claiming)
				require.Len(t, debt.Cursor.Gaps, 1)
				owed = debt.Cursor.Gaps[0].Notice
				require.NotEmpty(t, owed.Nonce, "the owed copy must keep the identity its dead letter is stored under")
				require.Equal(t, []bus.KeptGap{{
					From: first.Sequence, Through: first.Sequence, Deferred: true, Unconfirmed: first.Sequence, DeadLetter: "expired",
					Notice: owed, DroppedAt: start.UnixMilli(), DroppedWithHolder: true,
				}}, debt.Cursor.Gaps)
			}
			require.Len(t, letters, 1)
			requireLetterKey(letters[0].MsgID)
			frame, err = roleframe.Read(letters[0].Data)
			require.NoError(t, err)
			require.Equal(t, firstCopy.EventID, frame.Envelope().SourceEventID)
			require.Equal(t, start.UnixMilli(), frame.Envelope().IssuedAt)
			if owed.Nonce != "" {
				kept, err := native.NoticeKeptMessageID(owed.Nonce)
				require.NoError(t, err)
				require.Equal(t, kept, letters[0].MsgID, "the letter must be stored under the identity its owed copy kept")
				require.Equal(t, owed.EventID, frame.Envelope().EventID)
				require.Equal(t, owed.DedupeKey, frame.Envelope().DedupeKey)
			}
			settled, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
			require.NoError(t, err)
			require.Equal(t, later.Sequence, settled.Cursor.Kept)
			require.Empty(t, settled.Cursor.Gaps)
		})
	}
}

func TestKeptRoleDrainPassesAnOwedCopyRemovedByRetention(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	provisionOriginSizeNoticeStream(t, uri)
	reader := bustest.Client(t, uri, answeredClient(t)...)
	reads := bustest.StartUnreadableReads(t, uri)
	writer := bustest.Client(t, reads.URL(), answeredClient(t)...)
	harness := newListenerDeliveryHarnessOver(t, writer, reader.Conn, nil, nil)
	cfg := harness.config
	const role = "kept-debt-after-retention"
	lane := keptLane{role: role}
	ordinary := keptLane{role: role, ordinaryOnly: true}
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	now := time.Now().Truncate(time.Millisecond)
	publish := func(key string) (contracts.Envelope, uint64) {
		t.Helper()
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
		item.EventID, item.Source = key, "dispatch"
		item.ControllerDelivery = contracts.ControllerDeliveryRoutine
		item.Payload = fmt.Sprintf(`{"message":%q}`, key)
		ack, err := reader.PublishStoredAckKeptFor(ctx, lane.subject(), item, bus.KeptAttemptMsgID(key, role, 1),
			bus.Keep{Since: now, Origin: item.Topic})
		require.NoError(t, err)
		return item, ack.Sequence
	}
	_, removed := publish("owed-copy-to-be-removed")
	want, kept := publish("owed-copy-to-be-parked")
	require.Greater(t, kept, removed)
	first, err := stream.GetMsg(ctx, removed)
	require.NoError(t, err)
	require.Equal(t, lane.subject(), first.Subject)
	require.Equal(t, removed, first.Sequence)
	debt := bus.KeptRoleCursor{Kept: kept, Gaps: []bus.KeptGap{
		{From: removed, Through: removed, Deferred: true}, {From: kept, Through: kept, Deferred: true},
	}}
	initial := writeCursorOn(t, reader, lane, debt, 0)
	cfg.keptScanMax = 1
	walk := func() roleKeepDrainResult {
		t.Helper()
		head, err := readKeptLaneHead(ctx, writer, lane)
		require.NoError(t, err)
		result, err := walkKeptRole(ctx, cfg, lane, "", liveRoleActEntry, head, func() time.Time { return now }, reportsInline)
		require.NoError(t, err)
		return result
	}
	reads.Fail(bustest.SequenceRead, "", -1)
	result := walk()
	require.Equal(t, roleKeepCopyWaits, result.end)
	require.Equal(t, removed, result.waiting)
	misses := 0
	for _, read := range reads.Reads() {
		if read.Kind == bustest.SequenceRead && read.Seq == removed && read.Unread {
			misses++
		}
	}
	require.GreaterOrEqual(t, misses, 2, "the listener and its absence proof must both reach an exact JetStream miss")
	protected, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.Equal(t, initial, protected.Sequence)
	require.Equal(t, debt, protected.Cursor)
	stillThere, err := stream.GetMsg(ctx, removed)
	require.NoError(t, err)
	require.Equal(t, first.Data, stillThere.Data)
	require.Equal(t, removed, stillThere.Sequence)
	t.Logf("unreadable source=%s sequence=%d listener exact misses=%d independent exact read present=true cursor=%d",
		lane.subject(), removed, misses, protected.Sequence)
	reads.Heal()

	info, err := stream.Info(ctx)
	require.NoError(t, err)
	limited := info.Config
	limited.MaxMsgsPerSubject = 1
	stream, err = js.UpdateStream(ctx, limited)
	require.NoError(t, err)
	info, err = stream.Info(ctx)
	require.NoError(t, err)
	_, err = stream.GetMsg(ctx, removed)
	require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
	require.Equal(t, kept, info.State.FirstSeq, "the broker's retention floor must exclude the missing exact sequence")
	remaining, err := stream.GetMsg(ctx, kept)
	require.NoError(t, err)
	require.Equal(t, lane.subject(), remaining.Subject)
	frame, err := roleframe.Read(remaining.Data)
	require.NoError(t, err)
	require.Equal(t, want, frame.Envelope())
	t.Logf("retention subject=%s removed exact sequence=%d (%v) stream_first=%d surviving sequence=%d event=%s payload=%s",
		lane.subject(), removed, jetstream.ErrMsgNotFound, info.State.FirstSeq, kept, want.EventID, want.Payload)

	for pass := 1; pass <= 2; pass++ {
		result := walk()
		parked, err := readStored(ctx, reader, ordinary.subject())
		require.NoError(t, err)
		cursor, err := reader.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
		require.NoError(t, err)
		t.Logf("pass=%d cursor=%s kept=%d gaps=%+v parked_subject=%s copies=%d result=%+v",
			pass, lane.cursorSubject(), cursor.Cursor.Kept, cursor.Cursor.Gaps, ordinary.subject(), len(parked), result)
		if pass == 1 {
			require.Empty(t, parked, "one walk can only reconcile the first owed sequence")
			require.Equal(t, roleKeepWorkLeft, result.end, "retiring absent debt must schedule an immediate follow-up")
			require.Equal(t, 1, result.ended)
			require.Equal(t, []bus.KeptGap{{From: kept, Through: kept, Deferred: true}}, cursor.Cursor.Gaps)
			continue
		}
		require.Len(t, parked, 1, "the next walk must park the surviving owed copy")
		require.Equal(t, bus.KeptCopyIdentity{Key: bus.MsgIDKey(want).String(), Role: role, Attempt: 1, After: kept}.LogicalID(), parked[0].MsgID)
		frame, err := roleframe.Read(parked[0].Data)
		require.NoError(t, err)
		require.Equal(t, want, frame.Envelope())
		require.Equal(t, kept, cursor.Cursor.Kept)
		require.Empty(t, cursor.Cursor.Gaps)
	}
}

func requireKeptClaim(t *testing.T, harness listenerDeliveryHarness, holder, role string) {
	t.Helper()
	ctx := testwait.Context(t)
	_, claim, err := harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
		Role: role, SessionID: holder, MachineID: harness.config.machineID,
	})
	require.NoError(t, err)
	require.Equal(t, holder, claim.HolderSessionID)
	standing, err := harness.registry.RoleClaimFromLeader(ctx, role)
	require.NoError(t, err)
	require.Equal(t, holder, standing.HolderSessionID)
}

func TestKeptRoleControllerDeliveryCommit(t *testing.T) {
	t.Parallel()
	gate := controllerdeliverytest.New()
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
				Retention: jetstream.LimitsPolicy,
			})
			require.NoError(t, err)
			serveControllerAuthority(t, reader, gate)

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
				attempt, err := cfg.ledger.Attempt(bus.MsgIDKey(item).String(), holder)
				require.NoError(t, err)
				require.NoError(t, cfg.ledger.Record(attempt))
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

func TestAStaleHandoverPendingNoticeIsDeclinedAfterAControllerClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const previous, recipient = "ses_before_pending_notice", "ses_pending_notice_recipient"
	role := contracts.ControllerRoleToken("acme")
	gate := controllerdeliverytest.New()
	require.NoError(t, gate.Initialize(ctx, nil))
	rig := newRelayRigPatient(t, func(relays *sessionRelays) {
		relays.cfg.controllerDeliveryGate = true
		serveControllerAuthority(t, relays.cfg.client, gate)
	})
	state, err := gate.State(ctx, recipient)
	require.NoError(t, err)
	require.NotZero(t, state.Epoch)
	require.False(t, state.Controller)
	pending, key, err := identifyNotice(handoverPendingNoticeBody(previous, recipient, time.Now(), time.Now().Add(time.Hour)), newNoticeIdentity())
	require.NoError(t, err)
	pending.SourceEventID = pending.EventID
	pending.ControllerDelivery = contracts.ControllerDeliveryRoutine
	message := bus.SessionMessage{Subject: pending.Topic, StreamSeq: 1, Data: marshalListenerEnvelope(t, pending),
		Header: nats.Header{nats.MsgIdHdr: {key}, bus.ControllerDeliveryEpochHeader: {strconv.FormatUint(state.Epoch, 10)}}}
	require.Equal(t, framePass, rig.relays.controllerDeliveryFrame(ctx, recipient, "stream", message).action)

	change := listenerwire.ControllerClaimChange{
		ID: "claim-after-pending-notice", Role: role, Key: role, NewHolder: recipient, Revision: 1,
		Value: []byte(`{"holder_session_id":"` + recipient + `"}`),
	}
	_, err = gate.BeginClaimChange(ctx, change)
	require.NoError(t, err)
	require.NoError(t, gate.CompleteClaimChange(ctx, role, change.ID, recipient))
	got, err := gate.State(ctx, recipient)
	require.NoError(t, err)
	require.True(t, got.Controller)
	require.Greater(t, got.Epoch, state.Epoch)
	require.Equal(t, frameDrops("handover_pending_notice_refused"),
		rig.relays.controllerDeliveryFrame(ctx, recipient, "stream", message))

	legacy, _ := legacyHandoverPendingNotice("reviewer", previous, "ses_original_recipient", time.Now(), time.Now().Add(time.Hour))
	legacy.DedupeKey = takenFrameDedupeKey(legacy.DedupeKey, legacy.Source, 2)
	legacy.Topic = pending.Topic
	older := bus.SessionMessage{Subject: legacy.Topic, StreamSeq: 2, Data: marshalListenerEnvelope(t, legacy),
		Header: nats.Header{nats.MsgIdHdr: {handedOverMsgID(recipient, legacy.EventID)}}}
	require.Equal(t, frameDrops("handover_pending_notice_refused"),
		rig.relays.controllerDeliveryFrame(ctx, recipient, "stream", older))
	legacy.Source = "agent"
	older.Data = marshalListenerEnvelope(t, legacy)
	require.Equal(t, framePass, rig.relays.controllerDeliveryFrame(ctx, recipient, "stream", older).action)
}

func serveKeptControllerDelivery(t *testing.T, client *bus.Client, gate *dispatchstore.ControllerDeliveryGate, reservations ...func(bus.ControllerDeliveryReserveRequest)) *nats.Subscription {
	t.Helper()
	floor, err := client.ServeHistoricalMailFloor(testwait.Context(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = floor.Unsubscribe() })
	return serveControllerDeliveryAuthority(t, client, gate, reservations...)
}

func serveControllerDeliveryAuthority(t *testing.T, client *bus.Client, gate *dispatchstore.ControllerDeliveryGate, reservations ...func(bus.ControllerDeliveryReserveRequest)) *nats.Subscription {
	t.Helper()
	return serveControllerDeliveryAnswers(t, client, controllerDeliveryAuthority(client, gate, reservations...))
}

func serveControllerDeliveryAnswers(t *testing.T, client *bus.Client, answer func(context.Context, string, []byte) bus.ControllerDeliveryAnswer) *nats.Subscription {
	t.Helper()
	ctx := testwait.Context(t)
	sub, err := client.ServeControllerDelivery(ctx, answer)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, client.Conn.FlushWithContext(ctx))
	return sub
}

func controllerDeliveryAuthority(client *bus.Client, gate *dispatchstore.ControllerDeliveryGate, reservations ...func(bus.ControllerDeliveryReserveRequest)) func(context.Context, string, []byte) bus.ControllerDeliveryAnswer {
	return func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		switch operation {
		case bus.ControllerDeliveryStateOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryStateRequest) (any, error) {
				return gate.State(ctx, req.SessionID)
			})
		case bus.ControllerDeliveryReserveOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryReserveRequest) (any, error) {
				for _, observe := range reservations {
					observe(req)
				}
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
		case bus.ControllerHistoricalMailOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerHistoricalMailRequest) (any, error) {
				return gate.RecordHistoricalDispatchMail(ctx, client, req)
			})
		case bus.ControllerHistoricalMailListOperation:
			return keptDeliveryTestReply(data, func(req bus.ControllerHistoricalMailListRequest) (any, error) {
				return gate.ListHistoricalMailCustody(ctx, client, req)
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
	}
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

func serveControllerAuthority(t *testing.T, client *bus.Client, authority *controllerdeliverytest.Authority, reservations ...func(bus.ControllerDeliveryReserveRequest)) *nats.Subscription {
	t.Helper()
	ctx := testwait.Context(t)
	sub, err := client.ServeControllerDelivery(ctx, func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		if operation == bus.ControllerDeliveryReserveOperation {
			var req bus.ControllerDeliveryReserveRequest
			if err := json.Unmarshal(data, &req); err == nil {
				for _, observe := range reservations {
					observe(req)
				}
			}
		}
		return authority.Answer(ctx, operation, data)
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, client.Conn.FlushWithContext(ctx))
	return sub
}
