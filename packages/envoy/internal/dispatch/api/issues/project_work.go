package issues

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ProjectWorkRow is the entry of a request that asks for no other part.
func ProjectWorkRow(s *core.Server) core.RouteRow {
	row := projectRankOrderRow(s)
	row.Pattern, row.Resource, row.Handler = "/projects/{key}/work/order", "order", (&Server{Server: s}).getProjectWork
	row.Shape = core.RouteShape{Status: http.StatusOK, Response: issues.ProjectWork{}}
	return row
}

func (s *Server) getProjectWork(w http.ResponseWriter, r *http.Request) {
	if work, ok := s.ReadProjectWork(w, r); ok {
		routing.WriteJSON(w, http.StatusOK, work)
	}
}

// ReadProjectWork reads the order of the request's project for its caller, and writes the refusal where it answers false.
func (s *Server) ReadProjectWork(w http.ResponseWriter, r *http.Request) (issues.ProjectWork, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return issues.ProjectWork{}, false
	}
	project, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return issues.ProjectWork{}, false
	}
	_, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return issues.ProjectWork{}, false
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return issues.ProjectWork{}, false
	}
	key := r.PathValue("key")
	readOnly := caller.Credential != nil && caller.Credential.ReadOnly
	asksRanks := project.Allows(key) && !readOnly && core.SignInRefusal(caller, broker) == nil
	var order deliveryrank.ProjectOrder
	var ranks *issues.OpenRanks
	if err := pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, read, err := s.projectRankOrder(r.Context(), tx, key)
		if err != nil {
			return err
		}
		order = read
		if order.Unread != nil && asksRanks {
			ranks, err = openRanksOf(ctx, tx, caller, key)
		}
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return issues.ProjectWork{}, false
	}
	return issues.ProjectWork{Project: key, Revision: order.Revision, Keys: order.Keys, Unread: order.Unread, Ranks: ranks}, true
}

func openRanksOf(ctx context.Context, tx pgx.Tx, caller model.Actor, key string) (*issues.OpenRanks, error) {
	readable, err := DeliveryRankReadable(ctx, tx, caller)
	if err != nil || !readable.Covers(key) {
		return nil, err
	}
	ranks, err := deliveryrank.ReadOpenRanks(ctx, tx, key, readable)
	if err != nil {
		return nil, err
	}
	return &ranks, nil
}
