package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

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

const projectionAnswerWait = 10 * time.Second

var projectionRole = contracts.ControllerRoleToken("projection")

var projectionProject = bus.ControllerProjectionWitnessRequest{Project: "PROJECTION"}

type projectionRig struct {
	ctx      context.Context
	database *store.Store
	url      string
	server   *bus.Client
	client   *bus.Client
	claims   bus.KeyValue
}

func startProjectionRig(t *testing.T, holder string) projectionRig {
	t.Helper()
	ctx := testnats.Context(t)
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	server := connectDispatchPublisher(t, url, url)
	options, err := serverClient("controller-projection-test", bootEnvironment(nil).lookup, natscred.Credential{})
	require.NoError(t, err)
	client, err := bus.Connect([]string{url}, options...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	conn := envoybustest.ConnectFixture(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	claims, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	rig := projectionRig{ctx: ctx, database: database, url: url, server: server, client: client, claims: claims}
	rig.writeHolder(t, holder)
	return rig
}

func (r projectionRig) writeHolder(t *testing.T, holder string) {
	t.Helper()
	require.NoError(t, r.putHolder(holder))
}

func (r projectionRig) putHolder(holder string) error {
	_, err := r.claims.Put(projectionRole, []byte(`{"holder_session_id":"`+holder+`"}`))
	return err
}

func (r projectionRig) startWorker(t *testing.T, workerID string, hold bool) *startupState {
	t.Helper()
	startup, _ := r.bootWorker(t, workerID, hold)
	return startup
}

func (r projectionRig) bootWorker(t *testing.T, workerID string, hold bool) (*startupState, func()) {
	t.Helper()
	serving := make(chan struct{})
	close(serving)
	startup := &startupState{
		env: bootEnvironment(nil), ctx: r.ctx, natsClient: r.server, database: r.database, serving: serving,
		boot: bootConfig{Roles: dispatchroles.All, ControllerDeliveryGate: true, WorkerOutboxHold: hold},
	}
	stop, err := startup.startControllerDeliveryService(workerID, []string{r.url})
	require.NoError(t, err, "start the worker %s with the outbox hold setting %t", workerID, hold)
	t.Cleanup(stop)
	require.NoError(t, r.server.Connection().FlushWithContext(r.ctx))
	return startup, stop
}

func (r projectionRig) handOver(t *testing.T, operationID, from, to string) {
	t.Helper()
	revision, err := r.claims.Put(projectionRole, []byte(`{"holder_session_id":"`+from+`"}`))
	require.NoError(t, err)
	value := []byte(`{"holder_session_id":"` + to + `"}`)
	change := listenerwire.ControllerClaimChange{
		ID: operationID, Role: projectionRole, Key: projectionRole, OldHolder: from, NewHolder: to, Revision: revision, Value: value,
	}
	_, err = bus.ControllerDeliveryRequest[[]listenerwire.ControllerDeliveryReservation](r.ctx, r.client, bus.ControllerDeliveryBeginClaimOperation, change)
	require.NoError(t, err)
	_, err = r.claims.Put(projectionRole, value)
	require.NoError(t, err)
	_, err = bus.ControllerDeliveryRequest[struct{}](r.ctx, r.client, bus.ControllerDeliveryCompleteOperation, bus.ControllerDeliveryCompleteRequest{
		Role: projectionRole, OperationID: operationID, ObservedHolder: to,
	})
	require.NoError(t, err)
}

func (r projectionRig) watchReleases(t *testing.T, workerID string) func() int {
	t.Helper()
	conn := envoybustest.ConnectFixture(t, r.url)
	t.Cleanup(conn.Close)
	requests, err := conn.SubscribeSync(bus.ControllerProjectionOperatorPrefix + bus.WorkerOutboxReleaseOperationPrefix + workerID)
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return func() int {
		t.Helper()
		require.NoError(t, conn.Flush())
		count, _, err := requests.Pending()
		require.NoError(t, err)
		return count
	}
}

func (r projectionRig) request(t *testing.T, subject, replyPrefix string, input any) bus.ControllerDeliveryAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, projectionAnswerWait)
	defer cancel()
	answer, err := r.client.RequestControllerDeliveryRPC(ctx, subject, replyPrefix, input)
	require.NoError(t, err, "request %s", subject)
	return answer
}

func (r projectionRig) operate(t *testing.T, operation string, input any) bus.ControllerDeliveryAnswer {
	t.Helper()
	return r.request(t, bus.ControllerProjectionOperatorPrefix+operation, bus.ControllerProjectionReplyPrefix, input)
}

func (r projectionRig) state(t *testing.T, session string) listenerwire.ControllerDeliveryState {
	t.Helper()
	state, err := r.client.ControllerDeliveryState(r.ctx, session)
	require.NoError(t, err)
	return state
}

func (r projectionRig) membershipDigest(t *testing.T) string {
	t.Helper()
	digest, err := store.NewControllerDeliveryGate(r.database.Pool).MembershipDigest(r.ctx)
	require.NoError(t, err)
	return digest
}

func (r projectionRig) release(t *testing.T, workerID, session string) bus.WorkerOutboxReleaseReceipt {
	t.Helper()
	answer := r.operate(t, bus.WorkerOutboxReleaseOperationPrefix+workerID, bus.WorkerOutboxReleaseRequest{SessionID: session, Expected: r.state(t, session)})
	require.Empty(t, answer.Error)
	var receipt bus.WorkerOutboxReleaseReceipt
	require.NoError(t, json.Unmarshal(answer.Value, &receipt))
	return receipt
}

func installProjection(workerID string) string {
	return bus.ControllerProjectionInstallOperationPrefix + workerID
}

func requireOutboxHeld(t *testing.T, startup *startupState) {
	t.Helper()
	require.NotNil(t, startup.outboxRelease)
	select {
	case <-startup.outboxRelease:
		t.Fatal("the worker outbox was released")
	default:
	}
}

func requireOutboxReleased(t *testing.T, startup *startupState) {
	t.Helper()
	select {
	case <-startup.outboxRelease:
	default:
		t.Fatal("the worker outbox is still held")
	}
}

func readRecordedOutboxRelease(t *testing.T, r projectionRig) (recorded bool, worker, session string) {
	t.Helper()
	require.NoError(t, r.database.Pool.QueryRow(r.ctx, `
		select outbox_released_at is not null, coalesce(outbox_released_worker, ''), coalesce(outbox_released_session, '')
		from public.controller_delivery_projection where singleton
	`).Scan(&recorded, &worker, &session))
	return recorded, worker, session
}

func TestAnOldWriterHolderChangeAfterInstallIsRepairedByTheOperator(t *testing.T) {
	t.Parallel()
	const oldHolder, newHolder, worker = "ses_projection_old", "ses_projection_new", "projection-repair"
	rig := startProjectionRig(t, oldHolder)
	rig.startWorker(t, worker, true)
	require.True(t, rig.state(t, oldHolder).Controller)

	rig.writeHolder(t, newHolder)
	before := rig.state(t, newHolder)
	require.False(t, before.Controller, "a holder written past the gate stays outside the installed projection until the operator installs it again")

	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.Empty(t, answer.Error)
	var receipt bus.ControllerProjectionInstallReceipt
	require.NoError(t, json.Unmarshal(answer.Value, &receipt))
	require.Equal(t, worker, receipt.WorkerID)
	require.Equal(t, []string{newHolder, oldHolder}, receipt.ChangedSessions)
	require.Equal(t, store.ControllerMembershipDigest(map[string]string{projectionRole: newHolder}), receipt.MembershipDigest)

	after := rig.state(t, newHolder)
	require.True(t, after.Controller)
	require.Greater(t, after.Epoch, before.Epoch)
	require.False(t, rig.state(t, oldHolder).Controller)
}

func TestInstallProjectionRefusesAfterRelease(t *testing.T) {
	t.Parallel()
	const oldHolder, newHolder, ordinary, worker = "ses_released_old", "ses_released_new", "ses_released_ordinary", "projection-released"
	rig := startProjectionRig(t, oldHolder)
	startup := rig.startWorker(t, worker, true)
	rig.release(t, worker, ordinary)
	requireOutboxReleased(t, startup)
	digest := rig.membershipDigest(t)

	rig.writeHolder(t, newHolder)
	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.Equal(t, store.ErrControllerProjectionReleased.Error(), answer.Error)
	require.False(t, rig.state(t, newHolder).Controller)
	require.True(t, rig.state(t, oldHolder).Controller)
	require.Equal(t, digest, rig.membershipDigest(t))
}

func TestInstallProjectionRefusesOnAHeldWorkerOnceAnotherWorkerIsReleased(t *testing.T) {
	t.Parallel()
	const oldHolder, newHolder, ordinary = "ses_two_workers_old", "ses_two_workers_new", "ses_two_workers_ordinary"
	const first, second = "projection-first", "projection-second"
	rig := startProjectionRig(t, oldHolder)
	released := rig.startWorker(t, first, true)
	held := rig.startWorker(t, second, true)
	rig.release(t, first, ordinary)
	requireOutboxReleased(t, released)
	requireOutboxHeld(t, held)
	digest := rig.membershipDigest(t)

	rig.writeHolder(t, newHolder)
	answer := rig.operate(t, installProjection(second), projectionProject)
	require.Equal(t, store.ErrControllerProjectionReleased.Error(), answer.Error)
	requireOutboxHeld(t, held)
	require.False(t, rig.state(t, newHolder).Controller)
	require.Equal(t, digest, rig.membershipDigest(t))
}

func TestInstallProjectionRefusesAnUnheldWorker(t *testing.T) {
	t.Parallel()
	const oldHolder, newHolder, worker = "ses_unheld_old", "ses_unheld_new", "projection-unheld"
	rig := startProjectionRig(t, oldHolder)
	startup := rig.startWorker(t, worker, false)
	require.Nil(t, startup.outboxRelease)

	rig.writeHolder(t, newHolder)
	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.Equal(t, fmt.Sprintf("%s is off", workerOutboxHoldSetting), answer.Error)
	require.False(t, rig.state(t, newHolder).Controller)
	require.True(t, rig.state(t, oldHolder).Controller)
}

func TestAReleaseOnTheOldSubjectIsRefusedAndTheOutboxStaysHeld(t *testing.T) {
	t.Parallel()
	const holder, ordinary, worker = "ses_old_subject_holder", "ses_old_subject_ordinary", "projection-old-subject"
	rig := startProjectionRig(t, holder)
	startup := rig.startWorker(t, worker, true)
	witness := bus.WorkerOutboxReleaseRequest{SessionID: ordinary, Expected: rig.state(t, ordinary)}

	answer := rig.request(t, bus.ControllerDeliveryServicePrefix+bus.WorkerOutboxReleaseOperationPrefix+worker, bus.ControllerDeliveryReplyPrefix, witness)
	require.Equal(t, bus.ErrOutboxReleaseMoved.Error(), answer.Error)
	require.Empty(t, answer.Value)
	requireOutboxHeld(t, startup)
	recorded, _, _ := readRecordedOutboxRelease(t, rig)
	require.False(t, recorded)

	receipt := rig.release(t, worker, ordinary)
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: worker, State: witness.Expected}, receipt, "the same witness releases on the projection subject")
	requireOutboxReleased(t, startup)
}

func TestTheOperatorReleasesOnTheProjectionSubject(t *testing.T) {
	t.Parallel()
	const holder, ordinary, worker = "ses_projection_release_holder", "ses_projection_release_ordinary", "projection-release"
	rig := startProjectionRig(t, holder)
	startup := rig.startWorker(t, worker, true)
	requireOutboxHeld(t, startup)
	state := rig.state(t, ordinary)

	receipt := rig.release(t, worker, ordinary)
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: worker, State: state}, receipt)
	requireOutboxReleased(t, startup)
	recorded, releasedBy, releasedFor := readRecordedOutboxRelease(t, rig)
	require.True(t, recorded)
	require.Equal(t, worker, releasedBy)
	require.Equal(t, ordinary, releasedFor)

	again := rig.release(t, worker, ordinary)
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: worker, State: state, AlreadyReleased: true}, again)
}

func TestVerifyProjectionReportsAMismatch(t *testing.T) {
	t.Parallel()
	const oldHolder, newHolder, worker = "ses_verify_old", "ses_verify_new", "projection-verify"
	rig := startProjectionRig(t, oldHolder)
	rig.startWorker(t, worker, true)
	verify := func() bus.ControllerProjectionVerification {
		t.Helper()
		answer := rig.operate(t, bus.ControllerProjectionVerifyOperationPrefix+worker, projectionProject)
		require.Empty(t, answer.Error)
		var verification bus.ControllerProjectionVerification
		require.NoError(t, json.Unmarshal(answer.Value, &verification))
		require.Equal(t, worker, verification.WorkerID)
		require.Equal(t, projectionProject.Project, verification.Project)
		require.NotNil(t, verification.Witness, "a census with a holder names a release witness")
		verification.WorkerID, verification.Project, verification.Witness = "", "", nil
		return verification
	}
	installed := store.ControllerMembershipDigest(map[string]string{projectionRole: oldHolder})
	require.Equal(t, bus.ControllerProjectionVerification{CensusDigest: installed, MembershipDigest: installed}, verify())

	rig.writeHolder(t, newHolder)
	census := store.ControllerMembershipDigest(map[string]string{projectionRole: newHolder})
	mismatch := verify()
	require.NotEqual(t, mismatch.CensusDigest, mismatch.MembershipDigest)
	require.Equal(t, bus.ControllerProjectionVerification{CensusDigest: census, MembershipDigest: installed}, mismatch)

	answer := rig.operate(t, installProjection(worker), projectionProject)
	require.Empty(t, answer.Error)
	require.Equal(t, bus.ControllerProjectionVerification{CensusDigest: census, MembershipDigest: census}, verify())
}

func TestAWorkerThatStartsHeldAfterARecordedReleaseStaysHeldUntilTheOperatorReleasesIt(t *testing.T) {
	t.Parallel()
	const holder, first, replacement = "ses_restart_holder", "restart-first", "restart-replacement"
	rig := startProjectionRig(t, holder)
	released, stopFirst := rig.bootWorker(t, first, true)
	witness := rig.state(t, holder)
	rig.release(t, first, holder)
	requireOutboxReleased(t, released)
	stopFirst()
	heldWorker := func() bus.ControllerProjectionHeldWorker {
		t.Helper()
		answer := rig.operate(t, bus.ControllerProjectionHeldWorkersOperation, struct{}{})
		require.Empty(t, answer.Error)
		var held bus.ControllerProjectionHeldWorker
		require.NoError(t, json.Unmarshal(answer.Value, &held))
		require.Equal(t, replacement, held.WorkerID)
		return held
	}

	restarted := rig.startWorker(t, replacement, true)
	requireOutboxHeld(t, restarted)
	require.False(t, heldWorker().Released, "a worker that starts with the hold on after a recorded release answers the find as held")
	answer := rig.operate(t, installProjection(replacement), projectionProject)
	require.Equal(t, store.ErrControllerProjectionReleased.Error(), answer.Error)
	requireOutboxHeld(t, restarted)

	receipt := rig.release(t, replacement, holder)
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: replacement, State: witness}, receipt)
	requireOutboxReleased(t, restarted)
	require.True(t, heldWorker().Released)
	recorded, by, session := readRecordedOutboxRelease(t, rig)
	require.True(t, recorded)
	require.Equal(t, first, by, "the durable release record keeps the first release")
	require.Equal(t, holder, session)
}

func TestAnUnheldWorkerServesTheReleasedProjectionWithoutAnInstall(t *testing.T) {
	t.Parallel()
	const holder, ordinary, held, unheld = "ses_unheld_holder", "ses_unheld_ordinary", "unheld-before", "unheld-after"
	rig := startProjectionRig(t, holder)
	conn := envoybustest.ConnectFixture(t, rig.url)
	t.Cleanup(conn.Close)
	takeNoAtomicBatches(t, conn)
	streams, err := jetstream.New(conn)
	require.NoError(t, err)
	stream, err := streams.Stream(rig.ctx, bus.Stream)
	require.NoError(t, err)
	stored := func(session string) uint64 {
		t.Helper()
		info, err := stream.Info(rig.ctx, jetstream.WithSubjectFilter(">"))
		require.NoError(t, err)
		var count uint64
		for subject, messages := range info.State.Subjects {
			if strings.Contains(subject, session) {
				count += messages
			}
		}
		return count
	}
	routine := func(session string) error {
		subject := contracts.LegacyAgentSubject(session)
		item := contracts.Envelope{
			Source: "dispatch", SourceEventID: "unheld-" + session, EventID: "dispatch-unheld-" + session,
			Topic: subject, ControllerDelivery: bus.ControllerDeliveryRoutine,
		}
		_, err := rig.client.PublishAutomaticEnvelope(rig.ctx, session, subject, item, bus.StoredMsgID(item), bus.Keep{})
		return err
	}

	released, stopHeld := rig.bootWorker(t, held, true)
	rig.release(t, held, holder)
	requireOutboxReleased(t, released)
	digest := rig.membershipDigest(t)
	stopHeld()

	startup := rig.startWorker(t, unheld, false)
	require.Nil(t, startup.outboxRelease, "a worker without the hold setting starts its outbox unheld")
	require.NoError(t, routine(ordinary), "the unheld worker admits a routine copy to an ordinary session through the installed projection")
	require.Equal(t, uint64(1), stored(ordinary))
	require.ErrorIs(t, routine(holder), bus.ErrAutomaticDeliveryIneligible, "the unheld worker reads the controller from the installed projection")
	require.Zero(t, stored(holder))
	require.Equal(t, digest, rig.membershipDigest(t), "the unheld worker installed nothing")
	recorded, by, session := readRecordedOutboxRelease(t, rig)
	require.True(t, recorded)
	require.Equal(t, held, by)
	require.Equal(t, holder, session)
}
