package main

import (
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestControllerClaimAuthorityRecovery(t *testing.T) {
	t.Parallel()
	t.Run("replays the fixed mutation", func(t *testing.T) {
		testControllerClaimAuthorityRecovery(t, false)
	})
	t.Run("same holder renewed the key", func(t *testing.T) {
		testControllerClaimAuthorityRecovery(t, true)
	})
}

func testControllerClaimAuthorityRecovery(t *testing.T, renew bool) {
	t.Helper()
	ctx := testwait.Context(t)
	const role, oldHolder, newHolder = "legion-test-controller", "ses_recovery_previous", "ses_recovery_successor"
	_, uri := testnats.Start(t)
	reader := bustest.Client(t, uri, answeredClient(t)...)
	js, err := jetstream.New(reader.Conn)
	require.NoError(t, err)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, AllowAtomicPublish: true,
	})
	require.NoError(t, err)
	claims := bustest.OpenTestBucket(t, reader, nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.FileStorage})
	oldClaim := store.RoleClaim{HolderSessionID: oldHolder, ClientInstanceID: "old-claimant", ClaimedAt: time.Now().UnixMilli()}
	originalValue, err := json.Marshal(oldClaim)
	require.NoError(t, err)
	originalRevision, err := claims.Put(role, originalValue)
	require.NoError(t, err)
	require.NotZero(t, originalRevision)

	gate := dispatchstore.NewControllerDeliveryGate(storetest.Open(t).Pool)
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: oldHolder}))
	serveKeptControllerDelivery(t, reader, gate)
	formerWriter := bustest.Client(t, uri, answeredClient(t)...)
	beforeNew, err := formerWriter.ControllerDeliveryState(ctx, newHolder)
	require.NoError(t, err)
	require.False(t, beforeNew.Controller)
	beforeOld, err := formerWriter.ControllerDeliveryState(ctx, oldHolder)
	require.NoError(t, err)
	require.True(t, beforeOld.Controller)

	target := contracts.LegacyAgentSubject(newHolder)
	relay := testnats.StartUnansweredRelayOn(t, uri, target)
	sender := bustest.Client(t, relay.URL(), heldClient(t)...)
	permit, err := sender.PrepareDeliveryPermit(ctx, "claim-recovery-permit")
	require.NoError(t, err)
	require.NotZero(t, permit.Sequence)
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, sender, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryReserveRequest{
		SessionID: newHolder, Epoch: beforeNew.Epoch, Permit: permit,
	})
	require.NoError(t, err)
	pendingSubject := bus.ControllerDeliveryPermits + permit.ID
	witness, err := stream.GetLastMsgForSubject(ctx, pendingSubject)
	require.NoError(t, err)
	require.Equal(t, permit.Sequence, witness.Sequence)
	require.Equal(t, string(bus.DeliveryPermitPending), string(witness.Data))

	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	relay.HoldNext(release)
	type sendResult struct {
		ack bus.StoredAck
		err error
	}
	delivered := make(chan sendResult, 1)
	go func() {
		ack, err := sender.CommitDeliveryPermit(ctx, permit, nats.Msg{Subject: target, Data: []byte("old routine delivery")})
		delivered <- sendResult{ack: ack, err: err}
	}()
	testwait.Eventually(t, "the final atomic publish to wait before reaching JetStream", func() bool { return relay.Sent() == 1 })

	fixed := listenerwire.ControllerClaimChange{
		ID: "pending-claim-from-vanished-writer", Role: role, Key: role, OldHolder: oldHolder, NewHolder: newHolder,
		Revision: originalRevision, Value: []byte("{\n  \"holder_session_id\":\"ses_recovery_successor\",\n  \"client_instance_id\":\"fixed-claimant\"\n}"),
	}
	reservations, err := bus.ControllerDeliveryRequest[[]listenerwire.ControllerDeliveryReservation](ctx, formerWriter, bus.ControllerDeliveryBeginClaimOperation, fixed)
	require.NoError(t, err)
	require.Equal(t, []listenerwire.ControllerDeliveryReservation{{Permit: permit, SessionID: newHolder, Epoch: beforeNew.Epoch}}, reservations)
	formerWriter.Close()

	wantRevision, wantValue := originalRevision+1, fixed.Value
	if renew {
		oldClaim.RenewedAt = time.Now().UnixMilli()
		wantValue, err = json.Marshal(oldClaim)
		require.NoError(t, err)
		wantRevision, err = claims.UpdateWithin(ctx, role, wantValue, originalRevision)
		require.NoError(t, err)
		require.Greater(t, wantRevision, originalRevision)
	}

	restarted := bustest.Client(t, uri, answeredClient(t)...)
	registry, err := store.Open(ctx, bustest.Fixture(restarted.Conn), store.WithReplicas(1), store.WithControllerDeliveryClaims(restarted))
	require.NoError(t, err)
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	require.NoError(t, registry.RecoverControllerClaimChanges(ctx))

	terminal, err := stream.GetLastMsgForSubject(ctx, pendingSubject)
	require.NoError(t, err)
	require.Greater(t, terminal.Sequence, permit.Sequence)
	require.Equal(t, string(bus.DeliveryPermitCanceled), string(terminal.Data))
	resume()
	lost := testwait.Receive(t, "the stale sender to receive the broker refusal", delivered)
	require.ErrorIs(t, lost.err, bus.ErrDeliveryPermitLost)
	require.Zero(t, lost.ack.Sequence)
	_, err = stream.GetLastMsgForSubject(ctx, target)
	require.ErrorIs(t, err, jetstream.ErrMsgNotFound)

	standing, err := claims.NewestFromLeader(ctx, role)
	require.NoError(t, err)
	require.Equal(t, wantRevision, standing.Revision())
	require.Equal(t, wantValue, standing.Value())
	pending, err := gate.PendingClaimChange(ctx, role)
	require.NoError(t, err)
	require.Nil(t, pending)
	require.NoError(t, registry.RecoverControllerClaimChanges(ctx))
	var advanced uint64
	if !renew {
		advanced = 1
	}
	currentNew, err := gate.State(ctx, newHolder)
	require.NoError(t, err)
	require.Equal(t, listenerwire.ControllerDeliveryState{Epoch: beforeNew.Epoch + advanced, Controller: !renew}, currentNew)
	currentOld, err := gate.State(ctx, oldHolder)
	require.NoError(t, err)
	require.Equal(t, listenerwire.ControllerDeliveryState{Epoch: beforeOld.Epoch + advanced, Controller: renew}, currentOld)
}
