//go:build testhooks

package main

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnotherProjectsHandoverDuringTheReleaseWaitsForTheGate(t *testing.T) {
	const holderA, oldB, newB = "ses_release_a", "ses_release_b_old", "ses_release_b_new"
	rig := startProjectionRig(t, holderA)
	conn := envoybustest.ConnectFixture(t, rig.url)
	t.Cleanup(conn.Close)
	takeNoAtomicBatches(t, conn)
	streams, err := jetstream.New(conn)
	require.NoError(t, err)
	stream, err := streams.Stream(rig.ctx, bus.Stream)
	require.NoError(t, err)
	deliveries := func(holder string) uint64 {
		t.Helper()
		info, err := stream.Info(rig.ctx, jetstream.WithSubjectFilter(">"))
		require.NoError(t, err)
		var stored uint64
		for subject, count := range info.State.Subjects {
			if strings.Contains(subject, holder) {
				stored += count
			}
		}
		return stored
	}
	requireDeliveries := func(when string, toOld, toNew uint64) {
		t.Helper()
		require.Equal(t, toOld, deliveries(oldB), "deliveries to the old holder %s %s", oldB, when)
		require.Equal(t, toNew, deliveries(newB), "deliveries to the new holder %s %s", newB, when)
	}
	routine := func(holder string) error {
		subject := contracts.LegacyAgentSubject(holder)
		item := contracts.Envelope{
			Source: "dispatch", SourceEventID: "handover-" + holder, EventID: "dispatch-handover-" + holder,
			Topic: subject, ControllerDelivery: bus.ControllerDeliveryRoutine,
		}
		_, err := rig.client.PublishAutomaticEnvelope(rig.ctx, holder, subject, item, bus.StoredMsgID(item), bus.Keep{})
		return err
	}

	roleB := contracts.ControllerRoleToken("bravo")
	revision, err := rig.claims.Put(roleB, []byte(`{"holder_session_id":"`+oldB+`"}`))
	require.NoError(t, err)
	first := rig.startWorker(t, "handover-first", true)
	second := rig.startWorker(t, "handover-second", true)
	before := map[string]listenerwire.ControllerDeliveryState{oldB: rig.state(t, oldB), newB: rig.state(t, newB)}
	require.True(t, before[oldB].Controller)
	require.False(t, before[newB].Controller)

	change := listenerwire.ControllerClaimChange{
		ID: "handover-during-release", Role: roleB, Key: roleB, OldHolder: oldB, NewHolder: newB,
		Revision: revision, Value: []byte(`{"holder_session_id":"` + newB + `"}`),
	}
	began := make(chan error, 1)
	setProjectionHook(t, &betweenCutoverVerifyAndRelease, func() {
		_, err := bus.ControllerDeliveryRequest[[]listenerwire.ControllerDeliveryReservation](rig.ctx, rig.client, bus.ControllerDeliveryBeginClaimOperation, change)
		began <- err
	})
	code, output := runCutover(t, rig.url, cutoverProjectionArgs("release", projectionProject.Project)...)
	require.NoError(t, testwait.Receive(t, "the other project's claim change between verify and release", began))
	require.Zero(t, code, "release with another project's handover open:\n%s", output)
	requireOutboxReleased(t, first)
	requireOutboxReleased(t, second)
	_, _, witness := readRecordedOutboxRelease(t, rig)
	require.Equal(t, holderA, witness)
	requireDeliveries("after the release", 0, 0)

	for i, holder := range []string{oldB, newB} {
		require.True(t, rig.state(t, holder).Pending, "%s is pending while the handover is open", holder)
		permit, err := rig.client.PrepareDeliveryPermit(rig.ctx, "handover-single-"+string(rune('a'+i)))
		require.NoError(t, err)
		_, err = bus.ControllerDeliveryRequest[struct{}](rig.ctx, rig.client, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryReserveRequest{
			SessionID: holder, Epoch: before[holder].Epoch, Permit: permit,
		})
		require.ErrorContains(t, err, store.ErrControllerDeliveryPending.Error(), "single Reserve path: a routine reservation for the pending holder %s", holder)
	}
	gate := store.NewControllerDeliveryGate(rig.database.Pool)
	pending, err := gate.PendingClaimChange(rig.ctx, roleB)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Empty(t, pending.Reservations, "single Reserve path: a permit is bound for a pending holder")

	for i, holder := range []string{oldB, newB} {
		permit, err := rig.client.PrepareDeliveryPermit(rig.ctx, "handover-batch-"+string(rune('a'+i)))
		require.NoError(t, err)
		admissions, err := bus.ControllerDeliveryRequest[[]bus.ControllerDeliveryBatchAdmission](rig.ctx, rig.client, bus.ControllerDeliveryBatchReserveOperation,
			bus.ControllerDeliveryBatchReserveRequest{Reservations: []bus.ControllerDeliveryBatchReservation{{SessionID: holder, Permit: permit}}})
		require.NoError(t, err)
		require.Equal(t, []bus.ControllerDeliveryBatchAdmission{{Pending: true}}, admissions, "batch path: the admission of the pending holder %s", holder)
	}
	pending, err = gate.PendingClaimChange(rig.ctx, roleB)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Empty(t, pending.Reservations, "batch path: a permit is bound for a pending holder")

	for range 2 {
		err = routine(newB)
		require.ErrorIs(t, err, bus.ErrAutomaticDeliveryNotStarted, "the outbox keeps the copy to the incoming holder waiting")
		require.ErrorIs(t, err, bus.ErrDeliveryPermitLost, "the outbox keeps the copy to the incoming holder waiting")
		require.NotErrorIs(t, err, bus.ErrAutomaticDeliveryIneligible)
		require.ErrorIs(t, routine(oldB), bus.ErrAutomaticDeliveryIneligible, "the outgoing holder is still the controller recipient")
		requireDeliveries("while the handover is open", 0, 0)
	}

	_, err = rig.claims.Put(roleB, change.Value)
	require.NoError(t, err)
	_, err = bus.ControllerDeliveryRequest[struct{}](rig.ctx, rig.client, bus.ControllerDeliveryCompleteOperation, bus.ControllerDeliveryCompleteRequest{
		Role: roleB, OperationID: change.ID, ObservedHolder: newB,
	})
	require.NoError(t, err, "the handover completes once no permit of either holder is open")
	incoming, outgoing := rig.state(t, newB), rig.state(t, oldB)
	require.Equal(t, listenerwire.ControllerDeliveryState{Epoch: incoming.Epoch, Controller: true}, incoming)
	require.Equal(t, listenerwire.ControllerDeliveryState{Epoch: outgoing.Epoch}, outgoing)
	require.Greater(t, outgoing.Epoch, before[oldB].Epoch)
	census, err := readControllerDeliveryCensus(rig.ctx, rig.client)
	require.NoError(t, err)
	require.Equal(t, newB, census[roleB], "the controller recipient of the project is the new holder")
	requireDeliveries("after the handover completes", 0, 0)

	for range 2 {
		require.ErrorIs(t, routine(newB), bus.ErrAutomaticDeliveryIneligible, "the new holder is now the controller recipient")
		require.NoError(t, routine(oldB), "the old holder gets the copy as an ordinary session")
		requireDeliveries("after a routine copy to each holder and a repeat", 1, 0)
	}
}
