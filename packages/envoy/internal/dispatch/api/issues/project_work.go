package issues

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ProjectWork is what GET /api/internal/projects/{key}/work always answers: the order, or the ranks
// where there is no order that Dispatch can read.
type ProjectWork struct {
	Project  string                  `json:"project"`
	Revision int64                   `json:"revision"`
	Keys     []string                `json:"keys,omitzero" nullable:"false" description:"The issues that may run, in the order in which they start."`
	Unread   *issues.RankUnread      `json:"unread,omitempty" description:"Why the order cannot be read."`
	Ranks    *deliveryrank.OpenRanks `json:"ranks,omitempty" description:"Without an order: the rank of each issue that is not done, for a caller that may ask for ranks."`
}

// ProjectWorkRow is the entry of a request that asks for no other part.
func ProjectWorkRow(s *core.Server) core.RouteRow {
	row := projectRankOrderRow(s)
	row.Pattern, row.Resource, row.Handler = "/projects/{key}/work/order", "order", (&Server{Server: s}).getProjectWork
	row.Shape = core.RouteShape{Status: http.StatusOK, Response: ProjectWork{}}
	return row
}

func (s *Server) getProjectWork(w http.ResponseWriter, r *http.Request) {
	if work, ok := s.ReadProjectWork(w, r); ok {
		core.WriteJSON(w, http.StatusOK, work)
	}
}

// ReadProjectWork reads the order of the request's project for its caller, and writes the refusal where it answers false.
func (s *Server) ReadProjectWork(w http.ResponseWriter, r *http.Request) (ProjectWork, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return ProjectWork{}, false
	}
	project, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ProjectWork{}, false
	}
	_, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ProjectWork{}, false
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ProjectWork{}, false
	}
	key := r.PathValue("key")
	readOnly := caller.Credential != nil && caller.Credential.ReadOnly
	asksRanks := project.Allows(key) && !readOnly && core.SignInRefusal(caller, broker) == nil
	var order deliveryrank.ProjectOrder
	var ranks *deliveryrank.OpenRanks
	if err := pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, read, err := s.projectRankOrder(r.Context(), tx, key)
		if err != nil {
			return err
		}
		order = read
		if order.Unread != nil && asksRanks {
			ranks, err = openRanksOf(ctx, tx, caller, project, key)
		}
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return ProjectWork{}, false
	}
	return ProjectWork{Project: key, Revision: order.Revision, Keys: order.Keys, Unread: order.Unread, Ranks: ranks}, true
}

func openRanksOf(ctx context.Context, tx pgx.Tx, caller model.Actor, project core.ProjectTie, key string) (*deliveryrank.OpenRanks, error) {
	readable, err := DeliveryRankReadable(ctx, tx, caller, rankProjectNamed(ctx, project, caller, key)...)
	if err != nil || !readable.Covers(key) {
		return nil, err
	}
	ranks, err := deliveryrank.ReadOpenRanks(ctx, tx, key, readable)
	if err != nil {
		return nil, err
	}
	return &ranks, nil
}
