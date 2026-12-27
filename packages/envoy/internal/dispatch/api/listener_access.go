//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-10021
package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ListenerRecipientAuthorization answers whether actor may receive item.
type ListenerRecipientAuthorization func(context.Context, store.Queryer, model.Actor, contracts.Envelope) (bool, error)

// ServeListenerSessionAccess answers listeners' session-use reports and recipient checks over
// client, whose one core subscription it takes, until the returned stop is called.
func ServeListenerSessionAccess(ctx context.Context, client *bus.Client, system *store.Store, authorize ListenerRecipientAuthorization) (func(), error) {
	if system == nil || system.Pool == nil || authorize == nil {
		return nil, errors.New("listener session access requires the system store and recipient authorization")
	}
	return bus.ServeDispatchSessionAccess(ctx, client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return listenerSessionAccess(ctx, system, authorize, request)
	})
}

func listenerSessionAccess(ctx context.Context, system *store.Store, authorize ListenerRecipientAuthorization, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
	ctx = store.WithSystemWork(ctx)
	credential := request.Credential
	if request.Item != nil {
		if request.Item.Source != "dispatch" {
			return bus.DispatchSessionAccessAnswer{}, errors.New("only a Dispatch item has recipient authorization")
		}
		actor := model.Actor{Kind: "session", ID: request.Session}
		if credential != nil {
			actor = access.RecipientActor(request.Session, credential.Person, credential.Projects, credential.Broker, credential.HeldTo)
		}
		allowed, err := authorize(ctx, system.Pool, actor, *request.Item)
		return bus.DispatchSessionAccessAnswer{Allowed: allowed}, err
	}
	if credential == nil {
		return bus.DispatchSessionAccessAnswer{}, errors.New("a session-use report requires its authenticated credential")
	}
	tx, err := system.Pool.Begin(ctx)
	if err != nil {
		return bus.DispatchSessionAccessAnswer{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	settled, err := store.RecordSessionUse(ctx, tx, store.SessionUse{
		Session: request.Session, Person: model.CanonicalLogin(credential.Person),
		Project: credential.HeldTo, Projects: credential.Projects, Broker: credential.Broker,
	})
	if err != nil {
		return bus.DispatchSessionAccessAnswer{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return bus.DispatchSessionAccessAnswer{}, err
	}
	return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: settled}, nil
}
