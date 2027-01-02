package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	rolestore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func (startup *startupState) startControllerDeliveryService(workerID string, urls []string) (func(), error) {
	if !startup.boot.Roles.Has(dispatchroles.Worker) {
		return func() {}, nil
	}
	if !startup.boot.ControllerDeliveryGate {
		return startup.startHistoricalMailCustody(urls)
	}
	if startup.natsClient == nil {
		return nil, fmt.Errorf("%s=on requires NATS for the Dispatch worker", bus.ControllerDeliveryGateEnvVar)
	}
	ctx, cancel := context.WithCancel(startup.ctx)
	gate := store.NewControllerDeliveryGate(startup.database.Pool)
	if err := initializeControllerDelivery(ctx, startup.natsClient, gate); err != nil {
		cancel()
		return nil, err
	}
	var release chan struct{}
	if startup.boot.WorkerOutboxHold {
		release = make(chan struct{})
		startup.outboxRelease = release
	}
	options, err := serverBus(startup.boot.NATSCredential)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connect the controller delivery service: %w", err)
	}
	conn, err := bus.Dial("dispatch-controller-delivery", urls, startup.env.lookup, options...)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connect the controller delivery service: %w", err)
	}
	closeService := func() {
		cancel()
		conn.Close()
	}
	handle := func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		return handleControllerDelivery(ctx, startup.natsClient, gate, operation, data)
	}
	projection := &controllerProjection{gate: gate, client: startup.natsClient, workerID: workerID, serving: startup.serving, release: release}
	if err := subscribeControllerDelivery(ctx, conn, workerID, handle, projection); err != nil {
		closeService()
		return nil, fmt.Errorf("subscribe the controller delivery service: %w", err)
	}
	if release != nil {
		slog.Info("dispatch: worker outbox held", "process", workerID)
	}
	return closeService, nil
}

func (startup *startupState) startHistoricalMailCustody(urls []string) (func(), error) {
	if startup.natsClient == nil {
		return func() {}, nil
	}
	options, err := serverBus(startup.boot.NATSCredential)
	if err != nil {
		return nil, fmt.Errorf("connect the historical mail custody service: %w", err)
	}
	ctx, cancel := context.WithCancel(startup.ctx)
	gate := store.NewControllerDeliveryGate(startup.database.Pool)
	handle := func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		return handleControllerDelivery(ctx, startup.natsClient, gate, operation, data)
	}
	dial := func() (*nats.Conn, error) {
		return bus.DialContext(ctx, "dispatch-historical-mail-custody", urls, startup.env.lookup, options...)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		keepHistoricalMailCustody(ctx, dial, handle)
	}()
	return func() {
		cancel()
		<-served
	}, nil
}

const historicalMailCustodyRetry = 5 * time.Second

func keepHistoricalMailCustody(ctx context.Context, dial func() (*nats.Conn, error),
	handle func(context.Context, string, []byte) bus.ControllerDeliveryAnswer,
) {
	for {
		conn, err := dial()
		if err == nil {
			if err = subscribeHistoricalMailCustody(ctx, conn, handle); err == nil {
				<-ctx.Done()
			}
			conn.Close()
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("dispatch: start the historical mail custody service; trying again", "error", err, "wait", historicalMailCustodyRetry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(historicalMailCustodyRetry):
		}
	}
}

func subscribeHistoricalMailCustody(ctx context.Context, conn *nats.Conn,
	handle func(context.Context, string, []byte) bus.ControllerDeliveryAnswer,
) error {
	for _, operation := range historicalMailOperations {
		if _, err := bus.SubscribeControllerDeliveryOperation(ctx, conn, operation, handle); err != nil {
			return err
		}
	}
	return nil
}

type workerOutboxReleaseInput struct {
	SessionID string `json:"session_id"`
	Expected  struct {
		Epoch      uint64 `json:"epoch"`
		Controller *bool  `json:"controller"`
		Pending    *bool  `json:"pending"`
	} `json:"expected"`
}

type controllerProjection struct {
	gate     *store.ControllerDeliveryGate
	client   *bus.Client
	workerID string
	serving  <-chan struct{}
	release  chan struct{}

	mu       sync.Mutex
	released bus.WorkerOutboxReleaseRequest
}

// ErrControllerCensusStale means a controller holder changed between the census and the write that
// depends on it. Nothing was written; ask again.
var ErrControllerCensusStale = errors.New("a controller holder changed after the controller census; nothing was written, ask again")

const controllerCensusRecheckBound = 5 * time.Second

func (p *controllerProjection) releaseOutbox(ctx context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(input workerOutboxReleaseInput) (bus.WorkerOutboxReleaseReceipt, error) {
		if p.release == nil {
			return bus.WorkerOutboxReleaseReceipt{}, fmt.Errorf("%s is off", workerOutboxHoldSetting)
		}
		if input.SessionID == "" || input.Expected.Epoch == 0 || input.Expected.Controller == nil || input.Expected.Pending == nil || *input.Expected.Pending {
			return bus.WorkerOutboxReleaseReceipt{}, errors.New("release requires a session and its complete, settled membership state")
		}
		select {
		case <-p.serving:
		default:
			return bus.WorkerOutboxReleaseReceipt{}, errors.New("the worker is not serving yet")
		}
		req := bus.WorkerOutboxReleaseRequest{SessionID: input.SessionID, Expected: listenerwire.ControllerDeliveryState{
			Epoch: input.Expected.Epoch, Controller: *input.Expected.Controller, Pending: *input.Expected.Pending,
		}}
		p.mu.Lock()
		defer p.mu.Unlock()
		answer := bus.WorkerOutboxReleaseReceipt{WorkerID: p.workerID, State: req.Expected}
		if p.released.SessionID != "" {
			if p.released != req {
				return bus.WorkerOutboxReleaseReceipt{}, errors.New("the worker outbox was already released with a different membership witness")
			}
			answer.AlreadyReleased = true
			return answer, nil
		}
		if err := p.gate.RecordOutboxRelease(ctx, p.workerID, req); err != nil {
			return bus.WorkerOutboxReleaseReceipt{}, err
		}
		p.released = req
		close(p.release)
		slog.Info("dispatch: worker outbox released", "process", p.workerID, "epoch", answer.State.Epoch, "controller", answer.State.Controller)
		return answer, nil
	})
}

func refuseMovedOutboxRelease(context.Context, string, []byte) bus.ControllerDeliveryAnswer {
	return bus.ControllerDeliveryAnswer{Error: bus.ErrOutboxReleaseMoved.Error()}
}

func (p *controllerProjection) installProjection(ctx context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(input bus.ControllerProjectionWitnessRequest) (bus.ControllerProjectionInstallReceipt, error) {
		role, err := bus.ControllerProjectionWitnessRole(input.Project)
		if err != nil {
			return bus.ControllerProjectionInstallReceipt{}, err
		}
		if p.release == nil {
			return bus.ControllerProjectionInstallReceipt{}, fmt.Errorf("%s is off", workerOutboxHoldSetting)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.released.SessionID != "" {
			return bus.ControllerProjectionInstallReceipt{}, store.ErrControllerProjectionReleased
		}
		census, err := readControllerDeliveryCensus(ctx, p.client)
		if err != nil {
			return bus.ControllerProjectionInstallReceipt{}, err
		}
		runBeforeControllerProjectionReplace()
		result, err := p.gate.Replace(ctx, census, false, controllerCensusStillCurrent(p.client, census))
		if err != nil {
			return bus.ControllerProjectionInstallReceipt{}, err
		}
		slog.Info("dispatch: controller delivery projection installed", "process", p.workerID, "changed", len(result.ChangedSessions), "membership_digest", result.MembershipDigest)
		witness, err := p.releaseWitness(ctx, census, role)
		if err != nil {
			return bus.ControllerProjectionInstallReceipt{}, err
		}
		return bus.ControllerProjectionInstallReceipt{
			WorkerID: p.workerID, Project: input.Project, ChangedSessions: result.ChangedSessions, MembershipDigest: result.MembershipDigest, Witness: witness,
		}, nil
	})
}

func (p *controllerProjection) verifyProjection(ctx context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(input bus.ControllerProjectionWitnessRequest) (bus.ControllerProjectionVerification, error) {
		role, err := bus.ControllerProjectionWitnessRole(input.Project)
		if err != nil {
			return bus.ControllerProjectionVerification{}, err
		}
		census, err := readControllerDeliveryCensus(ctx, p.client)
		if err != nil {
			return bus.ControllerProjectionVerification{}, err
		}
		membership, err := p.gate.MembershipDigest(ctx)
		if err != nil {
			return bus.ControllerProjectionVerification{}, err
		}
		pending, err := p.gate.PendingClaimChanges(ctx)
		if err != nil {
			return bus.ControllerProjectionVerification{}, err
		}
		witness, err := p.releaseWitness(ctx, census, role)
		if err != nil {
			return bus.ControllerProjectionVerification{}, err
		}
		return bus.ControllerProjectionVerification{
			WorkerID: p.workerID, Project: input.Project, CensusDigest: store.ControllerMembershipDigest(census), MembershipDigest: membership,
			PendingClaimChanges: len(pending), Witness: witness,
		}, nil
	})
}

func (p *controllerProjection) releaseWitness(ctx context.Context, census map[string]string, role string) (*bus.WorkerOutboxReleaseRequest, error) {
	session := census[role]
	if session == "" {
		return nil, nil
	}
	state, err := p.gate.State(ctx, session)
	if err != nil {
		return nil, err
	}
	return &bus.WorkerOutboxReleaseRequest{SessionID: session, Expected: state}, nil
}

func (p *controllerProjection) heldWorker(_ context.Context, _ string, data []byte) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(struct{}) (bus.ControllerProjectionHeldWorker, error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		answer := bus.ControllerProjectionHeldWorker{WorkerID: p.workerID}
		if p.released.SessionID != "" {
			released := p.released
			answer.Released, answer.Witness = true, &released
		}
		return answer, nil
	})
}

func controllerCensusStillCurrent(client *bus.Client, census map[string]string) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, controllerCensusRecheckBound)
		defer cancel()
		kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.RoleClaimBucket)
		if err != nil {
			return err
		}
		state, err := kv.ReadStreamState(ctx)
		if err != nil {
			return err
		}
		if !state.FromLeader {
			return fmt.Errorf("%w: the role bucket recheck did not read its leader", ErrControllerCensusStale)
		}
		holders, err := readControllerHolders(ctx, kv, state.LastSeq)
		if err != nil {
			return err
		}
		if !maps.Equal(holders, census) {
			return ErrControllerCensusStale
		}
		return nil
	}
}

func initializeControllerDelivery(ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate) error {
	_, err := gate.PendingClaimChanges(ctx)
	if errors.Is(err, store.ErrControllerDeliveryUninitialized) {
		holders, readErr := readControllerDeliveryCensus(ctx, client)
		if readErr != nil {
			return fmt.Errorf("initialize controller delivery projection: %w", readErr)
		}
		err = gate.Initialize(ctx, holders)
	}
	if err != nil {
		return fmt.Errorf("read or install the controller delivery projection: %w", err)
	}
	return nil
}

var historicalMailOperations = []string{
	bus.ControllerHistoricalMailOperation, bus.ControllerHistoricalMailListOperation, bus.ControllerHistoricalMailTakenOperation,
}

func subscribeControllerDelivery(ctx context.Context, conn *nats.Conn, workerID string,
	handle func(context.Context, string, []byte) bus.ControllerDeliveryAnswer, projection *controllerProjection,
) error {
	operations := append([]string{
		bus.ControllerDeliveryStateOperation,
		bus.ControllerDeliveryReserveOperation,
		bus.ControllerDeliveryFinishOperation,
		bus.ControllerDeliveryBatchReserveOperation,
		bus.ControllerDeliveryBatchFinishOperation,
		bus.ControllerDeliveryReturnArchitectOperation,
		bus.ControllerDeliveryAcceptArchitectOperation,
		bus.ControllerDeliveryArchitectDispositionOperation,
		bus.ControllerDeliveryBeginClaimOperation,
		bus.ControllerDeliveryPendingClaimsOperation,
		bus.ControllerDeliveryCompleteOperation,
	}, historicalMailOperations...)
	if _, err := bus.SubscribeControllerDeliveryOperation(ctx, conn, bus.WorkerOutboxReleaseOperationPrefix+workerID, refuseMovedOutboxRelease); err != nil {
		return err
	}
	for operation, serve := range map[string]func(context.Context, string, []byte) bus.ControllerDeliveryAnswer{
		bus.WorkerOutboxReleaseOperationPrefix + workerID:         projection.releaseOutbox,
		bus.ControllerProjectionInstallOperationPrefix + workerID: projection.installProjection,
		bus.ControllerProjectionVerifyOperationPrefix + workerID:  projection.verifyProjection,
	} {
		if _, err := bus.SubscribeControllerProjectionOperation(ctx, conn, operation, serve); err != nil {
			return err
		}
	}
	if projection.release != nil {
		if _, err := bus.SubscribeControllerProjectionOperation(ctx, conn, bus.ControllerProjectionHeldWorkersOperation, projection.heldWorker); err != nil {
			return err
		}
	}
	return subscribeControllerDeliveryOperations(ctx, conn, operations, handle)
}

func subscribeControllerDeliveryOperations(ctx context.Context, conn *nats.Conn, operations []string,
	handle func(context.Context, string, []byte) bus.ControllerDeliveryAnswer,
) error {
	for _, operation := range operations {
		if _, err := bus.SubscribeControllerDeliveryOperation(ctx, conn, operation, handle); err != nil {
			return err
		}
	}
	ready, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	if err := conn.FlushWithContext(ready); err != nil {
		return err
	}
	return conn.LastError()
}

func readControllerDeliveryCensus(ctx context.Context, client *bus.Client) (map[string]string, error) {
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.RoleClaimBucket)
	if err != nil {
		return nil, err
	}
	before, err := kv.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	if !before.FromLeader {
		return nil, errors.New("the role bucket census did not start at its leader")
	}
	holders, err := readControllerHolders(ctx, kv, before.LastSeq)
	if err != nil {
		return nil, err
	}
	runAfterControllerCensusKeys()
	after, err := kv.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	if !after.FromLeader || !before.Unchanged(after) {
		return nil, errors.New("the authoritative role bucket changed during the controller census")
	}
	return holders, nil
}

func readControllerHolders(ctx context.Context, kv bus.KeyValue, lastSeq uint64) (map[string]string, error) {
	keys, err := kv.StoredKeys(ctx, ">", lastSeq)
	if err != nil {
		return nil, err
	}
	holders := make(map[string]string)
	for _, key := range keys {
		if _, controller := bus.ControllerNoticeLane(key); !controller {
			continue
		}
		entry, err := kv.NewestFromLeader(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("read the listed controller claim %s: %w", key, err)
		}
		if entry.Operation() != nats.KeyValuePut {
			continue
		}
		claim, err := rolestore.DecodeRoleClaim(entry.Value())
		if err != nil {
			return nil, fmt.Errorf("decode the listed controller claim %s: %w", key, err)
		}
		holders[key] = claim.HolderSessionID
	}
	return holders, nil
}

func handleControllerDelivery(ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate, operation string, data []byte) bus.ControllerDeliveryAnswer {
	switch operation {
	case bus.ControllerDeliveryStateOperation:
		return answerControllerDelivery(data, func(req bus.ControllerDeliveryStateRequest) (listenerwire.ControllerDeliveryState, error) {
			return gate.State(ctx, req.SessionID)
		})
	case bus.ControllerDeliveryReserveOperation:
		return answerControllerDelivery(data, func(req bus.ControllerDeliveryReserveRequest) (struct{}, error) {
			return struct{}{}, gate.Reserve(ctx, req.SessionID, req.Epoch, req.Permit)
		})
	case bus.ControllerDeliveryFinishOperation:
		return answerControllerDelivery(data, func(req bus.ControllerDeliveryFinishRequest) (struct{}, error) {
			return struct{}{}, gate.FinishReservation(ctx, req.Permit, req.Result)
		})
	case bus.ControllerDeliveryBatchReserveOperation:
		return answerControllerDelivery(data, func(req bus.ControllerDeliveryBatchReserveRequest) ([]bus.ControllerDeliveryBatchAdmission, error) {
			return gate.ReserveBatch(ctx, req.Reservations)
		})
	case bus.ControllerDeliveryBatchFinishOperation:
		return answerControllerDelivery(data, func(req bus.ControllerDeliveryBatchFinishRequest) (struct{}, error) {
			return struct{}{}, gate.FinishBatch(ctx, req.Results)
		})
	case bus.ControllerDeliveryReturnArchitectOperation:
		return answerControllerDelivery(data, func(req bus.ControllerArchitectReturnRequest) (bus.ControllerArchitectReturnAnswer, error) {
			err := gate.ReturnArchitectDelivery(ctx, client, req)
			return bus.ControllerArchitectReturnAnswer{Recorded: err == nil}, err
		})
	case bus.ControllerDeliveryAcceptArchitectOperation:
		return answerControllerDelivery(data, func(req bus.ControllerArchitectReturnRequest) (bus.ControllerArchitectReturnAnswer, error) {
			err := gate.AcceptArchitectDelivery(ctx, client, req)
			return bus.ControllerArchitectReturnAnswer{Recorded: err == nil}, err
		})
	case bus.ControllerDeliveryArchitectDispositionOperation:
		return answerControllerDelivery(data, func(req bus.ControllerArchitectReturnRequest) (bus.ControllerArchitectDispositionAnswer, error) {
			return gate.ArchitectDeliveryDisposition(ctx, client, req)
		})
	case bus.ControllerHistoricalMailOperation:
		return answerHistoricalMailCustody(ctx, client, gate, data, true)
	case bus.ControllerHistoricalMailListOperation:
		return answerHistoricalMailCustodyList(ctx, client, gate, data)
	case bus.ControllerHistoricalMailTakenOperation:
		return answerHistoricalMailTaken(ctx, gate, data)
	case bus.ControllerDeliveryBeginClaimOperation:
		return answerControllerDelivery(data, func(req listenerwire.ControllerClaimChange) ([]listenerwire.ControllerDeliveryReservation, error) {
			if _, controller := bus.ControllerNoticeLane(req.Role); !controller || req.Key != req.Role {
				return nil, store.ErrControllerClaimConflict
			}
			return gate.BeginClaimChange(ctx, req)
		})
	case bus.ControllerDeliveryPendingClaimsOperation:
		return answerControllerDelivery(data, func(struct{}) ([]listenerwire.ControllerPendingClaimChange, error) {
			return gate.PendingClaimChanges(ctx)
		})
	case bus.ControllerDeliveryCompleteOperation:
		return answerControllerDelivery(data, func(req bus.ControllerDeliveryCompleteRequest) (struct{}, error) {
			return struct{}{}, gate.CompleteClaimChange(ctx, req.Role, req.OperationID, req.ObservedHolder)
		})
	default:
		return bus.ControllerDeliveryAnswer{Error: "unknown controller delivery operation"}
	}
}

func answerHistoricalMailCustody(ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate, data []byte, allowQuarantine bool) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(req bus.ControllerHistoricalMailRequest) (bus.ControllerHistoricalMailAnswer, error) {
		req.Quarantined = req.Quarantined && allowQuarantine
		answer, err := gate.RecordHistoricalDispatchMail(ctx, client, req)
		if err != nil && !errors.Is(err, bus.ErrHistoricalMailCoordinates) {
			return bus.ControllerHistoricalMailAnswer{}, errors.New("could not confirm durable custody for the retained Dispatch copy")
		}
		return answer, err
	})
}

func answerHistoricalMailCustodyList(ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate, data []byte) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(req bus.ControllerHistoricalMailListRequest) (bus.ControllerHistoricalMailListAnswer, error) {
		answer, err := gate.ListHistoricalMailCustody(ctx, client, req)
		if err != nil && !errors.Is(err, bus.ErrHistoricalMailListCoordinates) {
			return bus.ControllerHistoricalMailListAnswer{}, errors.New("could not list unresolved historical Dispatch mail")
		}
		return answer, err
	})
}

func answerHistoricalMailTaken(ctx context.Context, gate *store.ControllerDeliveryGate, data []byte) bus.ControllerDeliveryAnswer {
	return answerControllerDelivery(data, func(req bus.ControllerArchitectReturnRequest) (bus.ControllerArchitectReturnAnswer, error) {
		recorded, err := gate.RecordHistoricalDispatchMailTaken(ctx, req)
		if err != nil {
			return bus.ControllerArchitectReturnAnswer{}, errors.New("could not record the take of a copy released from historical Dispatch mail custody")
		}
		return bus.ControllerArchitectReturnAnswer{Recorded: recorded}, nil
	})
}

func answerControllerDelivery[Request, Response any](data []byte, run func(Request) (Response, error)) bus.ControllerDeliveryAnswer {
	var req Request
	if err := json.Unmarshal(data, &req); err != nil {
		return bus.ControllerDeliveryAnswer{Error: "invalid controller delivery request"}
	}
	value, err := run(req)
	if err != nil {
		answer := bus.ControllerDeliveryAnswer{Error: err.Error()}
		if errors.Is(err, store.ErrControllerDeliveryMember) {
			answer.Code = "ineligible"
		}
		return answer
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: "cannot encode controller delivery result"}
	}
	return bus.ControllerDeliveryAnswer{Value: encoded}
}
