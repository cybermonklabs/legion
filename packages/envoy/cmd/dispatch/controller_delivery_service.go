//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-9487
//envoyboundary:allow import github.com/sjawhar/envoy/internal/store dispatch://INFRA-9487
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-9487
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-9487
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	rolestore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func (startup *startupState) startControllerDeliveryService() (func(), error) {
	if !startup.boot.ControllerDeliveryGate || !startup.boot.Roles.Has(dispatchroles.Worker) {
		return func() {}, nil
	}
	if startup.natsClient == nil {
		return nil, fmt.Errorf("%s=on requires NATS for the Dispatch worker", bus.ControllerDeliveryGateEnvVar)
	}
	ctx, cancel := context.WithCancel(startup.ctx)
	gate := store.NewControllerDeliveryGate(startup.database.Pool)
	sub, err := openControllerDeliveryService(ctx, startup.natsClient, gate)
	if err != nil {
		cancel()
		return nil, err
	}
	return func() {
		cancel()
		if sub != nil {
			_ = sub.Unsubscribe()
		}
	}, nil
}

func openControllerDeliveryService(ctx context.Context, client *bus.Client, gate *store.ControllerDeliveryGate) (*nats.Subscription, error) {
	_, err := gate.PendingClaimChanges(ctx)
	if errors.Is(err, store.ErrControllerDeliveryUninitialized) {
		holders, readErr := readControllerDeliveryCensus(ctx, client)
		if readErr != nil {
			return nil, fmt.Errorf("initialize controller delivery projection: %w", readErr)
		}
		err = gate.Initialize(ctx, holders)
	}
	if err != nil {
		return nil, fmt.Errorf("read or install the controller delivery projection: %w", err)
	}
	return client.ServeControllerDelivery(ctx, func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		return handleControllerDelivery(ctx, client, gate, operation, data)
	})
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
	keys, err := kv.StoredKeys(ctx, ">", before.LastSeq)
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
	after, err := kv.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	if !after.FromLeader || !before.Unchanged(after) {
		return nil, errors.New("the authoritative role bucket changed during the controller census")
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
