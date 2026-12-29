package main

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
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
	ctx := testnats.Context(t)
	database := storetest.Open(t)
	gate := store.NewControllerDeliveryGate(database.Pool)
	_, url := testnats.Start(t)
	server := connectDispatchPublisher(t, url, url)
	client, err := bus.Connect([]string{url}, serverClient(bus.WithEnvironment(bootEnvironment(nil).lookup), bus.WithName("controller-delivery-test"))...)
	require.NoError(t, err)
	t.Cleanup(client.Close)

	const oldHolder, newHolder = "ses_old_controller", "ses_new_controller"
	const role = "legion-test-controller"
	_, err = openControllerDeliveryService(ctx, server, gate)
	require.Error(t, err, "a missing authoritative role bucket must not initialize the projection")
	_, err = gate.State(ctx, oldHolder)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)

	conn := bustest.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	claims, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	_, err = claims.Put(role, []byte(`{}`))
	require.NoError(t, err)
	_, err = openControllerDeliveryService(ctx, server, gate)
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
		ctx: ctx, natsClient: server, database: database,
		boot: bootConfig{Roles: dispatchroles.All, ControllerDeliveryGate: true},
	}
	stop, err := startup.startControllerDeliveryService()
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
	old, err = client.ControllerDeliveryState(ctx, oldHolder)
	require.NoError(t, err)
	require.False(t, old.Controller)

	stop()
	require.NoError(t, server.Connection().FlushWithContext(ctx))
	_, err = client.ControllerDeliveryState(ctx, newHolder)
	require.ErrorIs(t, err, nats.ErrNoResponders)
}
