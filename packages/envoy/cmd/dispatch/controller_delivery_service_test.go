package main

import (
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

func TestControllerDeliveryService(t *testing.T) {
	t.Parallel()
	t.Run("cutover setting", func(t *testing.T) {
		setting := bus.ControllerDeliveryGateEnvVar
		require.False(t, resolveWith(t, nil).ControllerDeliveryGate)
		require.False(t, resolveWith(t, map[string]string{setting: "off"}).ControllerDeliveryGate)
		require.True(t, resolveWith(t, map[string]string{setting: "on"}).ControllerDeliveryGate)
		refusedWith(t, map[string]string{setting: "true"}, setting)
	})
	t.Run("worker outbox hold setting", func(t *testing.T) {
		setting := "DISPATCH_WORKER_OUTBOX_HOLD"
		require.False(t, resolveWith(t, nil).WorkerOutboxHold)
		require.False(t, resolveWith(t, map[string]string{setting: "off"}).WorkerOutboxHold)
		require.True(t, resolveWith(t, map[string]string{
			"DISPATCH_ROLES": "worker", bus.ControllerDeliveryGateEnvVar: "on", setting: "on",
		}).WorkerOutboxHold)
		refusedWith(t, map[string]string{setting: "true"}, setting)
		refusedWith(t, map[string]string{setting: "on"}, setting)
		refusedWith(t, map[string]string{"DISPATCH_ROLES": "api", bus.ControllerDeliveryGateEnvVar: "on", setting: "on"}, setting)
	})
	ctx := testnats.Context(t)
	database := storetest.Open(t)
	gate := store.NewControllerDeliveryGate(database.Pool)
	_, url := testnats.Start(t)
	server := connectDispatchPublisher(t, url, url)
	options, err := serverClient("controller-delivery-test", bootEnvironment(nil).lookup, natscred.Credential{})
	require.NoError(t, err)
	client, err := bus.Connect([]string{url}, options...)
	require.NoError(t, err)
	t.Cleanup(client.Close)

	const oldHolder, newHolder = "ses_old_controller", "ses_new_controller"
	const role = "legion-test-controller"
	err = initializeControllerDelivery(ctx, server, gate)
	require.Error(t, err, "a missing authoritative role bucket must not initialize the projection")
	_, err = gate.State(ctx, oldHolder)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)

	conn := envoybustest.ConnectFixture(t, url)
	t.Cleanup(conn.Close)
	streams, err := jetstream.New(conn)
	require.NoError(t, err)
	streamHandle, err := streams.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	streamInfo, err := streamHandle.Info(ctx)
	require.NoError(t, err)
	streamInfo.Config.AllowAtomicPublish = false
	_, err = streams.UpdateStream(ctx, streamInfo.Config)
	require.NoError(t, err)
	js, err := conn.JetStream()
	require.NoError(t, err)
	claims, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	_, err = claims.Put(role, []byte(`{}`))
	require.NoError(t, err)
	err = initializeControllerDelivery(ctx, server, gate)
	require.ErrorContains(t, err, "decode the listed controller claim "+role)
	_, err = gate.State(ctx, oldHolder)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)

	oldRevision, err := claims.Put(role, []byte(`{"holder_session_id":"ses_old_controller"}`))
	require.NoError(t, err)
	require.NotZero(t, oldRevision)

	_, err = claims.Put("reviewer", []byte(`{}`))
	require.NoError(t, err)
	const deletedRole = "legion-deleted-controller"
	_, err = claims.Put(deletedRole, []byte(`{"holder_session_id":"ses_deleted_controller"}`))
	require.NoError(t, err)
	require.NoError(t, claims.Delete(deletedRole))

	startup := startupState{
		env: bootEnvironment(nil),
		ctx: ctx, natsClient: server, database: database,
		boot: bootConfig{Roles: dispatchroles.All, ControllerDeliveryGate: true},
	}
	stop, err := startup.startControllerDeliveryService("test-worker", []string{url})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, server.Connection().FlushWithContext(ctx))
	old, err := client.ControllerDeliveryState(ctx, oldHolder)
	require.NoError(t, err)
	require.True(t, old.Controller)
	deleted, err := client.ControllerDeliveryState(ctx, "ses_deleted_controller")
	require.NoError(t, err)
	require.False(t, deleted.Controller)
	before, err := client.ControllerDeliveryState(ctx, newHolder)
	require.NoError(t, err)
	require.False(t, before.Controller)
	var eventID int64
	require.NoError(t, database.Pool.QueryRow(ctx, `
		insert into events (type, actor, payload, notify, seq)
		values ('comment.created', '{"kind":"user","id":"alice"}', '{}', true, 0)
		returning id
	`).Scan(&eventID))
	source := strconv.FormatInt(eventID, 10)
	subject := contracts.LegacyAgentSubject(newHolder)
	item := contracts.Envelope{
		Source: "dispatch", SourceEventID: source, EventID: "dispatch-" + source,
		Topic: subject, ControllerDelivery: bus.ControllerDeliveryArchitect,
	}
	ack, err := client.PublishAutomaticEnvelope(ctx, newHolder, subject, item, bus.StoredMsgID(item), bus.Keep{})
	require.NoError(t, err)
	stream, err := client.StreamID(ctx)
	require.NoError(t, err)
	returnCopy := func(request bus.ControllerArchitectReturnRequest) (bus.ControllerArchitectReturnAnswer, error) {
		return bus.ControllerDeliveryRequest[bus.ControllerArchitectReturnAnswer](ctx, client, bus.ControllerDeliveryReturnArchitectOperation, request)
	}
	architectReturn := bus.ControllerArchitectReturnRequest{SessionID: newHolder, StreamID: stream, Sequence: ack.Sequence}
	_, err = returnCopy(architectReturn)
	require.ErrorContains(t, err, "still eligible")
	wrongStream := architectReturn
	wrongStream.StreamID += "-replaced"
	_, err = returnCopy(wrongStream)
	require.ErrorContains(t, err, "another broker stream")
	var returns int
	require.NoError(t, database.Pool.QueryRow(ctx, `select count(*) from outbox_architect_returns`).Scan(&returns))
	require.Zero(t, returns)

	permit, err := client.PrepareDeliveryPermit(ctx, "controller-delivery-service-test")
	require.NoError(t, err)
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryReserveRequest{
		SessionID: newHolder, Epoch: before.Epoch, Permit: permit,
	})
	require.NoError(t, err)

	change := listenerwire.ControllerClaimChange{
		ID: "controller-delivery-service-change", Role: role, Key: role, OldHolder: oldHolder, NewHolder: newHolder,
		Revision: oldRevision, Value: []byte(`{"holder_session_id":"ses_new_controller"}`),
	}
	blocked, err := bus.ControllerDeliveryRequest[[]listenerwire.ControllerDeliveryReservation](ctx, client, bus.ControllerDeliveryBeginClaimOperation, change)
	require.NoError(t, err)
	require.Equal(t, []listenerwire.ControllerDeliveryReservation{{Permit: permit, SessionID: newHolder, Epoch: before.Epoch}}, blocked)
	pending, err := bus.ControllerDeliveryRequest[[]listenerwire.ControllerPendingClaimChange](ctx, client, bus.ControllerDeliveryPendingClaimsOperation, struct{}{})
	require.NoError(t, err)
	require.Equal(t, []listenerwire.ControllerPendingClaimChange{{Change: change, Reservations: blocked}}, pending)
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryReserveRequest{
		SessionID: newHolder, Epoch: before.Epoch, Permit: permit,
	})
	require.ErrorContains(t, err, store.ErrControllerDeliveryPending.Error())
	require.NotErrorIs(t, err, bus.ErrAutomaticDeliveryIneligible)

	t.Run("batch reserve and finish", func(t *testing.T) {
		const ordinary = "ses_ordinary"
		batchPermit, err := client.PrepareDeliveryPermit(ctx, "batch-ordinary")
		require.NoError(t, err)
		pendingPermit, err := client.PrepareDeliveryPermit(ctx, "batch-pending")
		require.NoError(t, err)
		request := bus.ControllerDeliveryBatchReserveRequest{Reservations: []bus.ControllerDeliveryBatchReservation{
			{SessionID: newHolder, Permit: pendingPermit},
			{SessionID: ordinary, Permit: batchPermit},
		}}
		want := []bus.ControllerDeliveryBatchAdmission{{Pending: true}, {Epoch: 1}}
		for range 2 {
			admissions, err := bus.ControllerDeliveryRequest[[]bus.ControllerDeliveryBatchAdmission](ctx, client, bus.ControllerDeliveryBatchReserveOperation, request)
			require.NoError(t, err)
			require.Equal(t, want, admissions)
		}
		batchResult, err := client.ResolveDeliveryPermit(ctx, batchPermit)
		require.NoError(t, err)
		require.Equal(t, bus.DeliveryPermitCanceled, batchResult)
		finish := bus.ControllerDeliveryBatchFinishRequest{Results: []bus.ControllerDeliveryFinishRequest{
			{Permit: batchPermit, Result: batchResult},
		}}
		for range 2 {
			_, err := bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryBatchFinishOperation, finish)
			require.NoError(t, err)
		}
		_, err = bus.ControllerDeliveryRequest[[]bus.ControllerDeliveryBatchAdmission](ctx, client, bus.ControllerDeliveryBatchReserveOperation, request)
		require.ErrorContains(t, err, store.ErrControllerDeliveryPermit.Error())
		_, err = client.ResolveDeliveryPermit(ctx, pendingPermit)
		require.NoError(t, err)
	})

	completion := bus.ControllerDeliveryCompleteRequest{Role: role, OperationID: change.ID, ObservedHolder: newHolder}
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryCompleteOperation, completion)
	require.ErrorContains(t, err, store.ErrControllerClaimReservations.Error())
	result, err := client.ResolveDeliveryPermit(ctx, permit)
	require.NoError(t, err)
	require.Equal(t, bus.DeliveryPermitCanceled, result)
	require.NoError(t, client.FinishControllerDelivery(ctx, permit, result))
	newRevision, err := claims.UpdateWithin(ctx, change.Key, change.Value, change.Revision)
	require.NoError(t, err)
	require.Greater(t, newRevision, oldRevision)
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryCompleteOperation, completion)
	require.NoError(t, err)

	after, err := client.ControllerDeliveryState(ctx, newHolder)
	require.NoError(t, err)
	require.True(t, after.Controller)
	require.False(t, after.Pending)
	require.Greater(t, after.Epoch, before.Epoch)
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryReserveRequest{
		SessionID: newHolder, Epoch: before.Epoch, Permit: permit,
	})
	require.ErrorContains(t, err, store.ErrControllerDeliveryStale.Error())
	require.NotErrorIs(t, err, bus.ErrAutomaticDeliveryIneligible)
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryReserveRequest{
		SessionID: newHolder, Epoch: after.Epoch, Permit: permit,
	})
	require.ErrorIs(t, err, bus.ErrAutomaticDeliveryIneligible)
	wrongSession := architectReturn
	wrongSession.SessionID = oldHolder
	_, err = returnCopy(wrongSession)
	require.Error(t, err)
	for range 2 {
		answer, err := returnCopy(architectReturn)
		require.NoError(t, err)
		require.True(t, answer.Recorded)
	}
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4
	`, stream, ack.Sequence, eventID, subject).Scan(&returns))
	require.Equal(t, 1, returns)
	old, err = client.ControllerDeliveryState(ctx, oldHolder)
	require.NoError(t, err)
	require.False(t, old.Controller)

	stop()
	require.NoError(t, server.Connection().FlushWithContext(ctx))
	_, err = client.ControllerDeliveryState(ctx, newHolder)
	require.ErrorIs(t, err, nats.ErrNoResponders)
}
