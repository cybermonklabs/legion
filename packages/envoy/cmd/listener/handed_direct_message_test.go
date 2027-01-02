package main

import (
<<<<<<< HEAD
	"context"
=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestHandoverDeliberateCopyPassesBlockedRoutineCopy(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"gate_off", "authority_unavailable", "retained_unclassified", "architect_return_unavailable", "role_keep_unavailable"} {
		t.Run(fault, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newSessionConsumerRig(t)
			cfg, client := rig.harness.config, rig.harness.client
			const role, previous, successor = "handover-reviewer", "ses_handover_cursor_old", "ses_handover_cursor_new"
			rig.subscribe(t, consumerRegistration(previous, "handover-cursor"))
			require.NoError(t, rig.harness.sessions.Delete(ctx, previous))
			cfg.known = openKnownSessionsOn(t, client.Conn, time.Now)
			registerScoped(t, cfg.known, "person:ada@example.com", []string{"TT"}, previous, successor)
			_, _, err := rig.harness.registry.SetRole(successor, cfg.machineID, role, false)
			require.NoError(t, err)
			cfg.controllerDeliveryGate = fault != "gate_off"
			if fault == "gate_off" || fault == "authority_unavailable" {
				_, err = client.ControllerDeliveryState(ctx, successor)
				require.ErrorIs(t, err, natsgo.ErrNoResponders)
			}

			original := contracts.LegacyAgentSubject(previous)
			destination := contracts.LegacyAgentSubject(successor)
			routine := listenerTestEnvelope(original, "handover-routine-copy")
			routine.EventID, routine.Source = routine.DedupeKey, "dispatch"
			routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
			routine.Payload = `{"type":"issue.updated","issue_key":"TT-1"}`
			if fault == "architect_return_unavailable" {
				routine.EventID, routine.ControllerDelivery = "handover-architect-copy", contracts.ControllerDeliveryArchitect
			}
			failRoleKeep := fault == "role_keep_unavailable"
			if failRoleKeep {
				routine.EventID, routine.Topic = "handover-automatic-role-copy", contracts.RoleTopicPrefix+role
				cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if failRoleKeep && subject == bus.KeptRoleSubject(role) && item.EventID == routine.EventID {
						return bus.StoredAck{}, natsgo.ErrNoResponders
					}
					return client.PublishStoredAckKeptFor(ctx, subject, item, msgID, keep)
				}
			}
			var firstSequence uint64
			recordedUnsettled := func(data []byte) bus.ControllerDeliveryAnswer {
				return keptDeliveryTestReply(data, func(req bus.ControllerHistoricalMailRequest) (any, error) {
					if req.SessionID != previous || req.Sequence != firstSequence {
						return nil, fmt.Errorf("unexpected historical copy %s at %d", req.SessionID, req.Sequence)
					}
					return bus.ControllerHistoricalMailAnswer{Recorded: true}, nil
				})
			}
			if fault == "retained_unclassified" {
				routine.EventID, routine.ControllerDelivery = "handover-retained-unclassified-copy", ""
				ack, err := client.JS().Publish(original, marshalListenerEnvelope(t, routine))
				require.NoError(t, err)
				firstSequence = ack.Sequence
				custody, err := bus.SubscribeControllerDeliveryOperation(ctx, client.Conn, bus.ControllerHistoricalMailOperation,
					func(_ context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
						return recordedUnsettled(data)
					})
				require.NoError(t, err)
				t.Cleanup(func() { _ = custody.Unsubscribe() })
				require.NoError(t, client.Conn.FlushWithContext(ctx))
			} else {
				ack, err := client.PublishStoredAckKeptFor(ctx, original, routine, routine.DedupeKey, bus.Keep{})
				require.NoError(t, err)
				firstSequence = ack.Sequence
			}
			floor, known, err := client.SessionReadFloor(ctx, previous)
			require.NoError(t, err)
			require.True(t, known)
			require.Less(t, floor, firstSequence)

			require.NoError(t, publishHandover(ctx, cfg, role, previous, successor))
			record := func() bus.StoredTakeoverRecord {
				t.Helper()
				records, err := client.TakeoverRecords(ctx, role)
				require.NoError(t, err)
				require.Len(t, records, 1, "handover records for %s", role)
				require.Equal(t, bus.HandoverSubject(role, previous, successor), records[0].Subject)
				return records[0]
			}
			_, firstFailure := runTakeoverPass(ctx, cfg, record())
			copies, err := readStored(ctx, client, destination)
			require.NoError(t, err)
			require.Empty(t, copies, "the successor received the refused copy %s", routine.EventID)

			var recoverable []string
			if fault == "retained_unclassified" {
				firstPass := record()
				require.Equal(t, firstSequence, firstPass.Record.RefusedDirectFrom)
				require.Zero(t, firstPass.Record.AutomaticNext)
				recoverable = []string{"handover-recoverable-first", "handover-recoverable-second"}
				for _, key := range recoverable {
					item := routine
					item.EventID, item.DedupeKey = key, key
					item.ControllerDelivery = contracts.ControllerDeliveryRoutine
					_, err := client.PublishStoredAckKeptFor(ctx, original, item, key, bus.Keep{})
					require.NoError(t, err)
				}
			}

			deliberate := listenerTestEnvelope(original, "handover-deliberate-copy")
			deliberate.EventID, deliberate.Source = deliberate.DedupeKey, "dispatch"
			deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			later, err := client.PublishStoredAckKeptFor(ctx, original, deliberate, deliberate.DedupeKey, bus.Keep{})
			require.NoError(t, err)
			sources, err := readStored(ctx, client, original)
			require.NoError(t, err)
			require.Len(t, sources, 2+len(recoverable))
			require.Equal(t, firstSequence, sources[0].Sequence)
			require.Equal(t, later.Sequence, sources[len(sources)-1].Sequence)

			_, secondFailure := runTakeoverPass(ctx, cfg, record())
			_, thirdFailure := runTakeoverPass(ctx, cfg, record())
			copies, err = readStored(ctx, client, destination)
			require.NoError(t, err)
			require.Len(t, copies, 1, "successor after passes: errors %v, %v, %v", firstFailure, secondFailure, thirdFailure)
			frame := checkedStoredFrame(t, copies[0].Subject, copies[0].Data)
			item := frame.Envelope()
			require.Equal(t, deliberate.EventID, item.EventID)
			require.Equal(t, contracts.ControllerDeliveryDeliberate, item.DispatchDeliveryClass())
			require.Equal(t, destination, item.Topic)
			require.Equal(t, original, copies[0].Keep.Origin)

			pending := record()
			require.Greater(t, pending.Record.Next, later.Sequence)
			require.False(t, pending.Record.Finished)
			stored, err := client.LastStoredMessage(ctx, pending.Subject)
			require.NoError(t, err)
			var custody struct {
				AutomaticNext uint64 `json:"automatic_next"`
			}
			require.NoError(t, json.Unmarshal(stored.Data, &custody))
			if fault == "retained_unclassified" {
				require.Equal(t, sources[1].Sequence, custody.AutomaticNext)
				require.Equal(t, firstSequence, pending.Record.RefusedDirectFrom)
			} else {
				require.Equal(t, firstSequence, custody.AutomaticNext)
			}
			stillOwed, err := client.NextStoredMessage(ctx, original, firstSequence)
			require.NoError(t, err)
			require.Equal(t, firstSequence, stillOwed.Sequence)
			require.Equal(t, sources[0].Data, stillOwed.Data)
			frame = checkedStoredFrame(t, stillOwed.Subject, stillOwed.Data)
			require.Equal(t, routine.EventID, frame.Envelope().EventID)
			require.Equal(t, routine.ControllerDelivery, frame.Envelope().DispatchDeliveryClass())
			afterFloor, known, err := client.SessionReadFloor(ctx, previous)
			require.NoError(t, err)
			require.True(t, known)
			require.Equal(t, floor, afterFloor, "the unread copy must stay with the predecessor")
			if fault == "retained_unclassified" {
				legacy := pending.Record
				legacy.AutomaticNext, legacy.RefusedDirectFrom = firstSequence, 0
				_, err := client.WriteTakeoverRecordAt(ctx, pending, legacy)
				require.NoError(t, err)
			}

			client = bustest.Client(t, client.Conn.ConnectedUrl(), answeredClient(t)...)
			cfg.client = client
			if !failRoleKeep {
				cfg.keepPublish = client.PublishStoredAckKeptFor
			}
			cfg.now = func() time.Time { return takeoverBase(pending.Record).Add(handoverRecordLife + time.Second) }
			_, err = runTakeoverPass(ctx, cfg, record())
			require.NoError(t, err)
			require.False(t, record().Record.Finished, "automatic custody must survive the main scan's last pass")
			active := takenRoles(ctx, cfg)[role]
			require.Len(t, active, 1, "the sweep must still schedule this handover after the main scan ends")

			js, err := jetstream.New(client.Conn)
			require.NoError(t, err)
			stream, err := js.Stream(ctx, bus.Stream)
			require.NoError(t, err)
			info, err := stream.Info(ctx)
			require.NoError(t, err)
			info.Config.AllowAtomicPublish = true
			_, err = js.UpdateStream(ctx, info.Config)
			require.NoError(t, err)
			returned := make(chan bus.ControllerArchitectReturnRequest, 1)
			sub, err := client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
				switch operation {
				case bus.ControllerDeliveryStateOperation:
					return keptDeliveryTestReply(data, func(req bus.ControllerDeliveryStateRequest) (any, error) {
						if req.SessionID != successor {
							return nil, fmt.Errorf("unexpected session %s", req.SessionID)
						}
						return listenerwire.ControllerDeliveryState{Epoch: 7}, nil
					})
				case bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryFinishOperation:
					return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
				case bus.ControllerHistoricalMailOperation:
					return recordedUnsettled(data)
				case bus.ControllerDeliveryReturnArchitectOperation:
					return keptDeliveryTestReply(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
						returned <- req
						return bus.ControllerArchitectReturnAnswer{Recorded: true}, nil
					})
				default:
					return bus.ControllerDeliveryAnswer{Error: "unexpected operation " + operation}
				}
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			require.NoError(t, client.Conn.FlushWithContext(ctx))
			cfg.controllerDeliveryGate = true
			failRoleKeep = false
			_, err = runTakeoverPasses(ctx, cfg, active)
			require.NoError(t, err)
			copies, err = readStored(ctx, client, destination)
			require.NoError(t, err)
			if fault == "retained_unclassified" {
				require.Len(t, copies, 3, "the held unclassified copy must not prevent recovery of the two automatic copies")
				for i, eventID := range append([]string{deliberate.EventID}, recoverable...) {
					frame := checkedStoredFrame(t, copies[i].Subject, copies[i].Data)
					require.Equal(t, eventID, frame.Envelope().EventID)
					require.Equal(t, original, copies[i].Keep.Origin)
					if i != 0 {
						require.Equal(t, contracts.ControllerDeliveryRoutine, frame.Envelope().DispatchDeliveryClass())
					}
				}
				retained, err := client.NextStoredMessage(ctx, original, firstSequence)
				require.NoError(t, err)
				require.Equal(t, firstSequence, retained.Sequence)
				require.Equal(t, stillOwed.Data, retained.Data)
				require.Equal(t, original, retained.Subject)
				require.Equal(t, firstSequence, record().Record.RefusedDirectFrom)
				require.Zero(t, record().Record.AutomaticNext)
			}
			require.True(t, record().Record.Finished)
			require.Empty(t, takenRoles(ctx, cfg)[role])
			if fault == "retained_unclassified" {
				return
			}
			if fault == "architect_return_unavailable" {
				streamID, err := client.StreamID(ctx)
				require.NoError(t, err)
				require.Equal(t, bus.ControllerArchitectReturnRequest{
					SessionID: previous, StreamID: streamID, Sequence: firstSequence, Handover: true, MessageID: stillOwed.MsgID,
				}, testwait.Receive(t, "the return of the exact predecessor copy", returned))
				require.Len(t, copies, 1, "the return must not copy the architect notice to the successor")
				return
			}
			if fault == "role_keep_unavailable" {
				require.Len(t, copies, 1, "the retry must keep the automatic role copy on its role's lane")
				roleCopies, err := readStored(ctx, client, bus.KeptRoleSubject(role))
				require.NoError(t, err)
				require.Len(t, roleCopies, 1)
				frame := checkedStoredFrame(t, roleCopies[0].Subject, roleCopies[0].Data)
				require.Equal(t, role, frame.Role())
				require.Equal(t, routine.EventID, frame.Envelope().EventID)
				require.Equal(t, contracts.ControllerDeliveryRoutine, frame.Envelope().DispatchDeliveryClass())
				return
			}
			require.Len(t, copies, 2)
			frame = checkedStoredFrame(t, copies[1].Subject, copies[1].Data)
			require.Equal(t, routine.EventID, frame.Envelope().EventID)
			require.Equal(t, contracts.ControllerDeliveryRoutine, frame.Envelope().DispatchDeliveryClass())
			header, err := natsgo.DecodeHeadersMsg(copies[1].HeaderBlock)
			require.NoError(t, err)
			require.Equal(t, "7", header.Get(bus.ControllerDeliveryEpochHeader))
		})
	}
}

func TestRoleTakeoverDeliberateCopyPassesBlockedAutomaticCopy(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"routine_keep_refused", "feed_acceptance_unreadable"} {
		t.Run(fault, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newSessionConsumerRig(t)
			cfg, client := rig.harness.config, rig.harness.client
			const previous, holder = "ses_takeover_cursor_old", "ses_takeover_cursor_new"
			role := "takeover-reviewer"
			if fault == "feed_acceptance_unreadable" {
				role = contracts.ControllerRoleToken("tt")
			}
			rig.subscribe(t, consumerRegistration(previous, "takeover-cursor"))
			require.NoError(t, rig.harness.sessions.Delete(ctx, previous))
			_, _, err := rig.harness.registry.SetRole(previous, cfg.machineID, role, false)
			require.NoError(t, err)
			require.NoError(t, publishTakeover(ctx, cfg, role, previous))
			_, _, err = rig.harness.registry.SetRole(holder, cfg.machineID, role, false)
			require.NoError(t, err)
			record := func() bus.StoredTakeoverRecord {
				t.Helper()
				records, err := client.TakeoverRecords(ctx, role)
				require.NoError(t, err)
				require.Len(t, records, 1)
				_, handover := bus.TakeoverSuccessor(records[0].Subject)
				require.False(t, handover)
				require.Equal(t, previous, records[0].Record.Previous)
				return records[0]
			}

			source := contracts.LegacyAgentSubject(previous)
			destination := bus.KeptRoleSubject(role)
			topic := contracts.RoleTopicPrefix + role
			store := func(item contracts.Envelope) uint64 {
				t.Helper()
				ack, err := client.PublishStoredAckKeptFor(ctx, source, item, item.DedupeKey, bus.Keep{})
				require.NoError(t, err)
				return ack.Sequence
			}
			first := listenerTestEnvelope(topic, "takeover-first-automatic")
			first.EventID, first.Source = first.DedupeKey, "dispatch"
			first.ControllerDelivery = contracts.ControllerDeliveryRoutine
			var recoverFirst func()
			if fault == "routine_keep_refused" {
				refuse := true
				cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if refuse && subject == destination && item.EventID == first.EventID {
						return bus.StoredAck{}, natsgo.ErrNoResponders
					}
					return client.PublishStoredAckKeptFor(ctx, subject, item, msgID, keep)
				}
				recoverFirst = func() { refuse = false }
			} else {
				first.EventID, first.SourceEventID, first.ControllerDelivery = "dispatch-41", "41", ""
				first.Payload = `{"id":41,"type":"controller.feed","project":"TT","actor":{"kind":"system","id":"controller-feed"},"payload":{"project":"TT"}}`
				feedID, ok := bus.ControllerFeedOf(first)
				require.True(t, ok)
				_, err := client.JS().AddStream(&natsgo.StreamConfig{
					Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
					MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
				})
				require.NoError(t, err)
				require.NoError(t, client.StoreControllerFeedReceipt(ctx, feedID, bus.ControllerFeedReceipt{}))
				_, _, err = client.ReadControllerFeedReceipt(ctx, feedID)
				require.ErrorContains(t, err, "invalid controller feed receipt")
				recoverFirst = func() {
					require.NoError(t, client.JS().PurgeStream(topology.ControllerFeedReceiptsStream))
				}
			}
			firstSequence := store(first)
			_, firstFailure := runTakeoverPass(ctx, cfg, record())
			copies, err := readStored(ctx, client, destination)
			require.NoError(t, err)
			require.Empty(t, copies, "the named automatic copy is refused")

			second := listenerTestEnvelope(topic, "takeover-second-automatic")
			second.EventID, second.Source = second.DedupeKey, "dispatch"
			second.ControllerDelivery = contracts.ControllerDeliveryRoutine
			foreign := second
			foreign.EventID, foreign.DedupeKey = "takeover-other-role", "takeover-other-role"
			foreign.Topic = contracts.RoleTopicPrefix + "takeover-other"
			store(foreign)
			require.Greater(t, store(second), firstSequence)
			deliberate := listenerTestEnvelope(topic, "takeover-deliberate")
			deliberate.EventID, deliberate.Source = deliberate.DedupeKey, "dispatch"
			deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			laterSequence := store(deliberate)
			_, secondFailure := runTakeoverPass(ctx, cfg, record())
			copies, err = readStored(ctx, client, destination)
			require.NoError(t, err)
			require.Len(t, copies, 1, "the deliberate copy must pass the named refusal: errors %v, %v", firstFailure, secondFailure)
			frame := checkedStoredFrame(t, copies[0].Subject, copies[0].Data)
			require.Equal(t, deliberate.EventID, frame.Envelope().EventID)
			require.Equal(t, contracts.ControllerDeliveryDeliberate, frame.Envelope().DispatchDeliveryClass())
			pending := record()
			require.Greater(t, pending.Record.Next, laterSequence)
			require.Equal(t, firstSequence, pending.Record.AutomaticNext)
			owed, err := client.NextStoredMessage(ctx, source, firstSequence)
			require.NoError(t, err)
			require.Equal(t, firstSequence, owed.Sequence)
			require.Equal(t, marshalListenerEnvelope(t, first), owed.Data)

			cfg.now = func() time.Time { return takeoverBase(pending.Record).Add(takeoverRecordLife + time.Second) }
			_, err = runTakeoverPass(ctx, cfg, record())
			require.NoError(t, err)
			require.False(t, record().Record.Finished)
			late := second
			late.EventID, late.DedupeKey = "takeover-after-final-scan", "takeover-after-final-scan"
			store(late)
			cfg.keptScanMax = 2
			recoverFirst()
			for range 2 {
				_, err = runTakeoverPasses(ctx, cfg, takenRoles(ctx, cfg)[role])
				require.NoError(t, err)
			}
			copies, err = readStored(ctx, client, destination)
			require.NoError(t, err)
			require.Len(t, copies, 3)
			for i, eventID := range []string{deliberate.EventID, first.EventID, second.EventID} {
				frame := checkedStoredFrame(t, copies[i].Subject, copies[i].Data)
				require.Equal(t, role, frame.Role())
				require.Equal(t, eventID, frame.Envelope().EventID)
			}
			require.True(t, record().Record.Finished)
			outsideRole, err := readStored(ctx, client, bus.KeptRoleSubject("takeover-other"))
			require.NoError(t, err)
			require.Empty(t, outsideRole, "a role-only takeover may retry copies of its own role")
		})
	}
}

type handedRoute struct {
	client       *bus.Client
	cfg          listenerDeliveryHandlerConfig
	holds, lacks string
	notHeld      string
	mark         func(t *testing.T) string
	next         func(t *testing.T) string
	withheld     func(reason string) float64
}

func (r handedRoute) awaitWithheld(t *testing.T, reason string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the relay to count %d frames withheld for %s", want, reason), func() (float64, bool) {
		count := r.withheld(reason)
		return count, count == float64(want)
	})
}

func handedIssueSubject(project string) string {
	return contracts.DispatchIssueSubject(project, project+"-1", "message.created")
}

func withheldByReason(met *metrics.Registry, series string) func(string) float64 {
	return func(reason string) float64 {
		count, _ := bodySeriesValue(string(met.Text(series)), series+`{reason="`+reason+`"}`)
		return count
	}
}

func throughTheSharedRelay(t *testing.T, sessionID string) handedRoute {
	t.Helper()
	const holds, lacks = "INFRA", "PRIV"
	rig := newGateRig(t)
	private := newPrivateProjects(nil, nil)
	private.view.Store(&privateProjectsView{projects: []string{lacks}, readAt: private.now(), known: true})
	rig.relays.private = private
	rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
	standIn := startCopiesStandIn(t, rig.url, sessionID, answerDone)
	registration := consumerRegistration(sessionID, "epoch-1", handedIssueSubject(holds))
	if recorder := rig.postOn(t, rig.personPodToken(sessionID, gatePerson, holds), "/v1/interests/subscribe", registration); recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d %s; want 200", sessionID, recorder.Code, recorder.Body.String())
	}
	return handedRoute{client: rig.harness.client, cfg: rig.harness.config, holds: holds, lacks: lacks, notHeld: withheldPrivateProject,
		withheld: withheldByReason(rig.harness.metrics, "envoy_private_frames_withheld_total"),
		mark: func(t *testing.T) string {
			t.Helper()
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			return marker.EventID
		},
		next: func(t *testing.T) string {
			t.Helper()
			return receiveFrames(t, standIn, 1)[0].item.EventID
		}}
}

func throughTheEdgeSocket(t *testing.T, sessionID string) handedRoute {
	t.Helper()
	const holds, lacks = relaySocketProject, relaySocketOtherProject
	met := metrics.New()
	rig := newRelayScopeRig(t, func(relays *sessionRelays) { relays.repositories.withheld = newEdgeWithheldCounter(met) })
	client, _ := rig.open(t, sessionID, []string{holds}, []string{holds})
	rig.owner.subscribe(t, consumerRegistration(sessionID, "epoch-1", handedIssueSubject(holds)))
	rig.owner.storeProjects(t, sessionID, holds)
	return handedRoute{client: rig.owner.harness.client, cfg: rig.cfg, holds: holds, lacks: lacks, notHeld: withheldProjectNotHeld,
		withheld: withheldByReason(met, "envoy_edge_github_withheld_total"),
		mark: func(t *testing.T) string {
			t.Helper()
			marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			return marker.EventID
		},
		next: func(t *testing.T) string {
			t.Helper()
			frame := nextMsgFrame(t, client)
			client.pub(frame.Reply, bus.RelayReplyDone)
			return envelopeOf(t, frame).EventID
		}}
}

func (r handedRoute) store(t *testing.T, subject string, item contracts.Envelope, origin string) bus.StoredMessage {
	t.Helper()
	msg := &natsgo.Msg{Subject: subject, Data: marshalListenerEnvelope(t, item)}
	if origin != "" {
		msg.Header = natsgo.Header{native.HeaderOriginSubject: {origin}}
	}
	ack, err := r.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return r.storedAt(t, subject, ack.Sequence)
}

func (r handedRoute) storedAt(t *testing.T, subject string, from uint64) bus.StoredMessage {
	t.Helper()
	stored, err := r.client.NextStoredMessage(testwait.Context(t), subject, from)
	if err != nil {
		t.Fatalf("read the message stored on %s from %d: %v", subject, from, err)
	}
	return stored
}

func (r handedRoute) handOver(t *testing.T, previous, successor string, message bus.StoredMessage) bus.StoredMessage {
	t.Helper()
	frame := checkedStoredFrame(t, message.Subject, message.Data)
	if err := handOverDirectFrame(testwait.Context(t), r.cfg, previous, successor, frame, message); err != nil {
		t.Fatalf("hand %s's message over to %s: %v", previous, successor, err)
	}
	return r.storedAt(t, contracts.LegacyAgentSubject(successor), message.Sequence+1)
}

func personsMessage(t *testing.T, target, thread, topic string) contracts.Envelope {
	t.Helper()
	return formsEnvelope(t, withTopic(t, personsSend(t, target, target, "", "Look at the build.", thread, id.New()+":steer"), topic))
}

func TestAPersonsDirectMessageReachesTheSuccessorOfTheSessionItNames(t *testing.T) {
	t.Parallel()
	const replaced, between, successor, third = "ses_handed_replaced", "ses_handed_between", "ses_handed_successor", "ses_handed_third"
	own := contracts.LegacyAgentSubject(successor)
	form := formSubject(t, contracts.NoProject, replaced)
	rows := []struct {
		name     string
		withheld string
		store    func(t *testing.T, route handedRoute) string
	}{
		{"handed over once", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, "", form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"handed over once, in a thread of the replaced session", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, replaced, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"handed over twice", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, replaced, form)
			once := route.handOver(t, replaced, between, route.store(t, form, item, ""))
			route.handOver(t, between, successor, once)
			return item.EventID
		}},
		{"first published on the replaced session's agent subject", "", func(t *testing.T, route handedRoute) string {
			subject := contracts.LegacyAgentSubject(replaced)
			item := personsMessage(t, replaced, replaced, subject)
			route.handOver(t, replaced, successor, route.store(t, subject, item, ""))
			return item.EventID
		}},
		{"a payload that names the successor itself", "", func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, successor, successor, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a copy with no origin header", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, "", own)
			route.store(t, own, item, "")
			return item.EventID
		}},
		{"a payload that names a third session", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, third, "", form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a thread of a third session", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, third, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a message to the replaced session in a thread of the successor", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			item := personsMessage(t, replaced, successor, form)
			route.handOver(t, replaced, successor, route.store(t, form, item, ""))
			return item.EventID
		}},
		{"a form of a project the successor does not hold", withheldProjectNotHeld, func(t *testing.T, route handedRoute) string {
			subject := formSubject(t, route.lacks, replaced)
			item := personsMessage(t, replaced, "", subject)
			route.handOver(t, replaced, successor, route.store(t, subject, item, ""))
			return item.EventID
		}},
		{"a subject that is not the successor's own", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			subject := handedIssueSubject(route.holds)
			item := personsMessage(t, replaced, "", subject)
			route.store(t, subject, item, form)
			return item.EventID
		}},
		{"an origin on a subject where it is not trusted", withheldDispatchProjectUnread, func(t *testing.T, route handedRoute) string {
			subject := contracts.AgentSubject(route.holds, successor)
			item := personsMessage(t, replaced, "", subject)
			route.store(t, subject, item, form)
			return item.EventID
		}},
	}
	for _, through := range []struct {
		name string
		open func(*testing.T, string) handedRoute
	}{{"a shared listener's relay", throughTheSharedRelay}, {"an edge listener's relay socket", throughTheEdgeSocket}} {
		t.Run(through.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					route := through.open(t, successor)
					eventID := row.store(t, route)
					marker := route.mark(t)
					next := route.next(t)
					if shown := next == eventID; shown != (row.withheld == "") {
						t.Fatalf("the successor's next message is %s; the handed message %s shown = %t, want it withheld for %q before the marker %s", next, eventID, shown, row.withheld, marker)
					}
					if row.withheld == "" {
						next = route.next(t)
					}
					if next != marker {
						t.Fatalf("the successor's message after it is %s, want the marker %s", next, marker)
					}
					reason := row.withheld
					if reason == withheldProjectNotHeld {
						reason = route.notHeld
					}
					if reason != "" {
						route.awaitWithheld(t, reason, 1)
					}
				})
			}
		})
	}
}

func TestADirectPostReachesOnlyTheSuccessorOfTheSessionItNames(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []releaseOneFrame
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(releaseOneFrameKinds) {
		t.Fatalf("%d kinds of frame, want %d", len(entries), len(releaseOneFrameKinds))
	}
	const between, successor, third = "ses_post_between", "ses_post_successor", "ses_post_third"
	own := contracts.LegacyAgentSubject(successor)
	rows := []struct {
		name  string
		shown bool
		store func(t *testing.T, route handedRoute, named string, item contracts.Envelope)
	}{
		{"handed over from the session it names", true, func(t *testing.T, route handedRoute, named string, item contracts.Envelope) {
			route.handOver(t, named, successor, route.store(t, contracts.LegacyAgentSubject(named), item, ""))
		}},
		{"handed over twice", true, func(t *testing.T, route handedRoute, named string, item contracts.Envelope) {
			once := route.handOver(t, named, between, route.store(t, contracts.LegacyAgentSubject(named), item, ""))
			route.handOver(t, between, successor, once)
		}},
		{"handed over from a third session", false, func(t *testing.T, route handedRoute, _ string, item contracts.Envelope) {
			route.handOver(t, third, successor, route.store(t, contracts.LegacyAgentSubject(third), item, ""))
		}},
		{"on the subject of a session that did not take over", false, func(t *testing.T, route handedRoute, _ string, item contracts.Envelope) {
			route.store(t, own, item, "")
		}},
	}
	for _, through := range []struct {
		name string
		open func(*testing.T, string) handedRoute
	}{{"a shared listener's relay", throughTheSharedRelay}, {"an edge listener's relay socket", throughTheEdgeSocket}} {
		for _, row := range rows {
			t.Run(through.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				route := through.open(t, successor)
				withheld := 0
				for _, entry := range entries {
					named := releaseOneDirectSession(t, entry.Frame)
					item := releaseOneSent(t, named, entry.Kind, entry.Frame)
					row.store(t, route, named, item)
					marker, next := route.mark(t), route.next(t)
					shown := next != marker
					if shown && next != item.EventID {
						t.Fatalf("%s: the successor got %s, neither the post %s nor the marker %s", entry.Kind, next, item.EventID, marker)
					}
					if shown != row.shown {
						t.Errorf("%s: the successor got the post = %t, want %t", entry.Kind, shown, row.shown)
					}
					if shown {
						if next = route.next(t); next != marker {
							t.Fatalf("%s: after the post came %s, want the marker %s", entry.Kind, next, marker)
						}
					} else {
						withheld++
					}
				}
				route.awaitWithheld(t, withheldDispatchProjectUnread, withheld)
				if marker, next := route.mark(t), route.next(t); next != marker {
					t.Errorf("after the relay counted %d withheld frames came %s, want the marker %s", withheld, next, marker)
				}
			})
		}
	}
}
