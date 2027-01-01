package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestControllerDeliveryCrossesLiveAccountLayouts(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			ctx := rigContext(t)
			layout := declaredStep(t, step, productionInputs(t, nil))
			sides, added := storeSides(t, layout, bus.Stream)
			cutover := &rigStatic{name: "fixture-cutover-operator", account: natslayout.ClientsAccount, grant: natsgrant.ControllerCutoverOperator()}
			added = append(added, cutover)
			rig := startStepRig(t, step, nil, "", added...)
			store := connectStatic(t, rig.s.url, sides[bus.Stream])
			require.Equal(t, natslayout.JetStreamAccount, rig.s.account(t, store.Conn))
			stream, err := rigJetStream(t, store.Conn).CreateStream(ctx, jetstream.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage,
				Retention: jetstream.LimitsPolicy, AllowDirect: true, AllowAtomicPublish: true,
			})
			require.NoError(t, err)

			const holder = "ses-layout-ordinary"
			subject := contracts.LegacyAgentSubject(holder)
			canceledSubject := contracts.LegacyAgentSubject("ses-layout-canceled")
			relay := testnats.StartUnansweredRelayOn(t, rig.s.url, canceledSubject)
			primary := bustest.Client(t, relay.URL(), bus.WithEnvironment(testnats.SeedOnly(rig.hub.seeds[rigListener])))
			dispatch := bustest.Client(t, rig.s.url, bus.WithEnvironment(testnats.SeedOnly(rig.hub.seeds[rigDispatch])))
			require.Equal(t, natslayout.ClientsAccount, rig.s.account(t, primary.Conn))
			require.Equal(t, natslayout.ClientsAccount, rig.s.account(t, dispatch.Conn))
			t.Run("targeted_worker_release_grant", func(t *testing.T) {
				const workerID = "worker-for-release-test"
				operation := bus.WorkerOutboxReleaseOperationPrefix + workerID
				var calls atomic.Int32
				responder, err := bus.Dial("controller-delivery-release-grant", []string{rig.s.url}, testnats.SeedOnly(rig.hub.seeds[rigDispatch]))
				require.NoError(t, err)
				t.Cleanup(responder.Close)
				sub, err := bus.SubscribeControllerProjectionOperation(ctx, responder, operation, func(_ context.Context, op string, data []byte) bus.ControllerDeliveryAnswer {
					var request bus.WorkerOutboxReleaseRequest
					if err := json.Unmarshal(data, &request); err != nil || op != operation || request.SessionID != holder || request.Expected.Epoch != 4 {
						return bus.ControllerDeliveryAnswer{Error: "unexpected worker release request"}
					}
					calls.Add(1)
					value, err := json.Marshal(bus.WorkerOutboxReleaseReceipt{WorkerID: workerID, State: request.Expected})
					if err != nil {
						return bus.ControllerDeliveryAnswer{Error: err.Error()}
					}
					return bus.ControllerDeliveryAnswer{Value: value}
				})
				require.NoError(t, err)
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				require.NoError(t, responder.FlushWithContext(ctx))

				request := bus.WorkerOutboxReleaseRequest{SessionID: holder}
				request.Expected.Epoch = 4
				encoded, err := json.Marshal(request)
				require.NoError(t, err)
				subject := bus.ControllerProjectionOperatorPrefix + operation
				daemon := static(t, rig.s.url, rigDaemon, rig.hub.seeds[rigDaemon])
				requireRefusedPublish(t, daemon, subject, bus.ControllerProjectionReplyPrefix+"daemon-control", encoded)
				listener := static(t, rig.s.url, rigListener, rig.hub.seeds[rigListener])
				requireRefusedPublish(t, listener, subject, bus.ControllerProjectionReplyPrefix+"listener-control", encoded)
				require.Zero(t, calls.Load(), "a denied request reached the release responder")

				operator := connectStatic(t, rig.s.url, cutover)
				reply := bus.ControllerProjectionReplyPrefix + "operator-release"
				answers, err := operator.SubscribeSync(reply)
				require.NoError(t, err)
				require.NoError(t, operator.PublishRequest(subject, reply, encoded))
				message, err := answers.NextMsg(testwait.UntilGiveUp(t))
				require.NoError(t, err, "the cutover operator's release got no answer")
				var answer bus.ControllerDeliveryAnswer
				require.NoError(t, json.Unmarshal(message.Data, &answer))
				require.Empty(t, answer.Error)
				var receipt bus.WorkerOutboxReleaseReceipt
				require.NoError(t, json.Unmarshal(answer.Value, &receipt))
				require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: workerID, State: request.Expected}, receipt)
				require.EqualValues(t, 1, calls.Load(), "only the cutover operator reached the release responder")
			})
			reservations := serveLayoutDeliveryReservations(t, dispatch, holder)
			item := contracts.Envelope{EventID: "layout-delivery", Source: "dispatch", Topic: subject, DedupeKey: "layout-copy", Payload: "ordinary notification"}
			item.ControllerDelivery = contracts.ControllerDeliveryRoutine

			for _, row := range []struct {
				name, pattern string
				reserved      bool
				wantErr       error
			}{
				{name: "missing_permit_import", pattern: bus.ControllerDeliveryPermits + ">", wantErr: natsgo.ErrNoStreamResponse},
				{name: "missing_duplicate_import", pattern: bus.ControllerDeliveryDuplicates + ">", reserved: true, wantErr: natsgo.ErrNoResponders},
			} {
				t.Run(row.name, func(t *testing.T) {
					mutant := withoutDeliveryServiceImport(t, rig.l, row.pattern)
					rig.s.reload(t, withStatic(t, rig.hub.text(t, mutant), added...))
					defer rig.s.reload(t, withStatic(t, rig.hub.text(t, rig.l), added...))
					ack, err := primary.PublishAutomaticEnvelope(ctx, holder, subject, item, row.name, bus.Keep{})
					require.ErrorIs(t, err, row.wantErr, "the write through missing %s", row.pattern)
					require.Zero(t, ack.Sequence)
					_, err = stream.GetLastMsgForSubject(ctx, subject)
					require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
					if row.reserved {
						reservation := testwait.Receive(t, "the reservation before the missing duplicate import", reservations)
						settled, err := stream.GetLastMsgForSubject(ctx, bus.ControllerDeliveryPermits+reservation.Permit.ID)
						require.NoError(t, err)
						require.Equal(t, string(bus.DeliveryPermitCanceled), string(settled.Data))
					} else {
						require.Zero(t, streamMsgs(t, stream), "a permit crossed the missing route")
					}
				})
			}

			ack, err := primary.PublishAutomaticEnvelope(ctx, holder, subject, item, "layout-committed", bus.Keep{})
			require.NoError(t, err)
			require.False(t, ack.Duplicate)
			reservation := testwait.Receive(t, "the committed delivery's reservation", reservations)
			permitSubject := bus.ControllerDeliveryPermits + reservation.Permit.ID
			pending, err := stream.GetMsg(ctx, reservation.Permit.Sequence)
			require.NoError(t, err)
			require.Equal(t, permitSubject, pending.Subject)
			require.Equal(t, string(bus.DeliveryPermitPending), string(pending.Data))
			committed, err := stream.GetLastMsgForSubject(ctx, permitSubject)
			require.NoError(t, err)
			require.Equal(t, pending.Sequence+1, committed.Sequence)
			require.Equal(t, string(bus.DeliveryPermitCommitted), string(committed.Data))
			marker, err := stream.GetMsg(ctx, committed.Sequence+1)
			require.NoError(t, err)
			require.Contains(t, marker.Subject, bus.ControllerDeliveryDuplicates)
			require.Equal(t, reservation.Permit.ID, string(marker.Data))
			stored, err := dispatch.LastStoredMessage(ctx, subject)
			require.NoError(t, err)
			require.Equal(t, marker.Sequence+1, stored.Sequence)
			require.Equal(t, ack.Sequence, stored.Sequence)
			require.Equal(t, "layout-committed", stored.MsgID)
			var delivered contracts.Envelope
			require.NoError(t, json.Unmarshal(stored.Data, &delivered))
			require.Equal(t, item, delivered)
			result, err := dispatch.ResolveDeliveryPermit(ctx, reservation.Permit)
			require.NoError(t, err)
			require.Equal(t, bus.DeliveryPermitCommitted, result)

			again, err := dispatch.PublishAutomaticEnvelope(ctx, holder, subject, item, "layout-committed", bus.Keep{})
			require.NoError(t, err)
			require.True(t, again.Duplicate)
			require.Equal(t, ack.Sequence, again.Sequence)
			testwait.Receive(t, "the duplicate delivery's reservation", reservations)
			last, err := stream.GetLastMsgForSubject(ctx, subject)
			require.NoError(t, err)
			require.Equal(t, ack.Sequence, last.Sequence, "the retry stored another session copy")

			permit, err := primary.PrepareDeliveryPermit(ctx, "layout-canceled")
			require.NoError(t, err)
			require.NotZero(t, permit.Sequence)
			cancelSubject := bus.ControllerDeliveryPermits + permit.ID
			release := make(chan struct{})
			unhold := sync.OnceFunc(func() { close(release) })
			defer unhold()
			relay.HoldNext(release)
			type commit struct {
				ack bus.StoredAck
				err error
			}
			done := make(chan commit, 1)
			go func() {
				ack, err := primary.CommitDeliveryPermit(ctx, permit, natsgo.Msg{Subject: canceledSubject, Data: stored.Data})
				done <- commit{ack: ack, err: err}
			}()
			testwait.Eventually(t, "the actual final NATS write to reach the hold", func() bool { return relay.Sent() == 1 })
			before, err := stream.GetLastMsgForSubject(ctx, cancelSubject)
			require.NoError(t, err)
			require.Equal(t, permit.Sequence, before.Sequence)
			require.Equal(t, string(bus.DeliveryPermitPending), string(before.Data))
			result, err = dispatch.ResolveDeliveryPermit(ctx, permit)
			require.NoError(t, err)
			require.Equal(t, bus.DeliveryPermitCanceled, result)
			unhold()
			answer := testwait.Receive(t, "the rejected batch acknowledgement", done)
			require.ErrorIs(t, answer.err, bus.ErrDeliveryPermitLost)
			require.Zero(t, answer.ack.Sequence)
			_, err = stream.GetLastMsgForSubject(ctx, canceledSubject)
			require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
			canceled, err := stream.GetLastMsgForSubject(ctx, cancelSubject)
			require.NoError(t, err)
			require.Equal(t, permit.Sequence+1, canceled.Sequence)
			require.Equal(t, string(bus.DeliveryPermitCanceled), string(canceled.Data))

			daemon := static(t, rig.s.url, rigDaemon, rig.hub.seeds[rigDaemon])
			require.Equal(t, natslayout.ClientsAccount, rig.s.account(t, daemon.Conn))
			for _, record := range []*jetstream.RawStreamMsg{canceled, marker} {
				requireRefusedPublish(t, daemon, record.Subject, daemon.NewInbox(), []byte("forged witness"))
				unchanged, err := stream.GetLastMsgForSubject(ctx, record.Subject)
				require.NoError(t, err)
				require.Equal(t, record.Sequence, unchanged.Sequence)
				require.Equal(t, record.Data, unchanged.Data)
			}
		})
	}
}

func withoutDeliveryServiceImport(t *testing.T, layout natslayout.Layout, subject string) natslayout.Layout {
	t.Helper()
	layout.Accounts = slices.Clone(layout.Accounts)
	for i, account := range layout.Accounts {
		if account.Name == natslayout.ClientsAccount {
			account.ServiceImports = slices.DeleteFunc(slices.Clone(account.ServiceImports), func(imp natslayout.ServiceImport) bool {
				return imp.From == natslayout.JetStreamAccount && imp.Subject == subject
			})
			require.Len(t, account.ServiceImports, len(layout.Accounts[i].ServiceImports)-1, "remove exactly the %s import", subject)
			layout.Accounts[i] = account
			return layout
		}
	}
	t.Fatalf("%s has no %s account", layout.Step, natslayout.ClientsAccount)
	return layout
}

func serveLayoutDeliveryReservations(t *testing.T, dispatch *bus.Client, holder string) <-chan bus.ControllerDeliveryReserveRequest {
	t.Helper()
	ctx := rigContext(t)
	const epoch = 4
	reservations := make(chan bus.ControllerDeliveryReserveRequest, 3)
	sub, err := dispatch.ServeControllerDelivery(ctx, func(_ context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		switch operation {
		case bus.ControllerDeliveryStateOperation:
			var req bus.ControllerDeliveryStateRequest
			if err := json.Unmarshal(data, &req); err != nil || req.SessionID != holder {
				return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected state request %q: %v", data, err)}
			}
			return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`{"epoch":4}`)}
		case bus.ControllerDeliveryReserveOperation:
			var req bus.ControllerDeliveryReserveRequest
			if err := json.Unmarshal(data, &req); err != nil || req.SessionID != holder || req.Epoch != epoch || req.Permit.Sequence == 0 {
				return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected reservation %q: %v", data, err)}
			}
			select {
			case reservations <- req:
			default:
				return bus.ControllerDeliveryAnswer{Error: "too many outstanding test reservations"}
			}
		case bus.ControllerDeliveryFinishOperation:
			var req bus.ControllerDeliveryFinishRequest
			if err := json.Unmarshal(data, &req); err != nil || req.Permit.Sequence == 0 ||
				req.Result != bus.DeliveryPermitCommitted && req.Result != bus.DeliveryPermitCanceled {
				return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected settlement %q: %v", data, err)}
			}
		default:
			return bus.ControllerDeliveryAnswer{Error: "unexpected delivery operation " + operation}
		}
		return bus.ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, dispatch.Conn.FlushWithContext(ctx))
	return reservations
}
