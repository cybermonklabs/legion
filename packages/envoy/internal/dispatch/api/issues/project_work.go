package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projectcalls"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ProjectCallOperations binds the calls about a project that read its issues to handlers that run on
// the server that server answers.
func ProjectCallOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(projectcalls.Work, func(ctx context.Context, in *projectcalls.ProjectInput) (*projectcalls.WorkAnswer, error) {
			return Of(server()).projectWork(ctx, in.Key)
		}, routing.Hooks{}),
	}
}

func (s *Server) projectWork(ctx context.Context, key string) (*projectcalls.WorkAnswer, error) {
	caller, err := core.OperationCallerOf(ctx)
	if err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	var work issues.ProjectWork
	if err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, order, err := s.projectRankOrder(ctx, tx, key)
		if err != nil {
			return err
		}
		work = issues.ProjectWork{Project: key, Revision: order.Revision, Keys: order.Keys, Unread: order.Unread}
		if order.Unread != nil && mayAskForRanks(caller, key) {
			work.Ranks, err = openRanksOf(ctx, tx, caller, key)
		}
		return err
	}); err != nil {
		return nil, err
	}
	return &projectcalls.WorkAnswer{Body: work}, nil
}

// mayAskForRanks says whether the layers of POST /projects/{key}/delivery-rank would let the caller
// through. The ranks tell more than the order does, so they go to no other caller.
func mayAskForRanks(caller core.OperationCaller, key string) bool {
	readOnly := caller.Actor.Credential != nil && caller.Actor.Credential.ReadOnly
	return !readOnly && caller.Project.Allows(key) && core.SignInRefusal(caller.Actor, caller.Broker) == nil
}

func openRanksOf(ctx context.Context, tx pgx.Tx, caller core.OperationCaller, key string) (*issues.OpenRanks, error) {
	readable, err := DeliveryRankReadable(ctx, tx, caller.Actor)
	if err != nil || !readable.Covers(key) {
		return nil, err
	}
	ranks, err := deliveryrank.ReadOpenRanks(ctx, tx, key, readable)
	if err != nil {
		return nil, err
	}
	return &ranks, nil
}
