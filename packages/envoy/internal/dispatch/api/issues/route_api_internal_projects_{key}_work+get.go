package issues

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/work", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyInternal,
		Internal:   core.InternalAddress{Programs: []core.Program{core.LegionDaemon, core.RankReaders}},
		Sight:      core.SightPathForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsProjectRankOrder},
		Read:       core.ReadNoHistory,
		Description: "The order in which the issues of the project start, read from one snapshot. " + core.DeliveryRankRule +
			" Where the order can be read, the answer is {project, revision, keys}: keys holds each issue whose status " +
			"is not done, triage, icebox or backlog, in its order, and revision is the revision of the order. Where it " +
			"cannot be read, because of a cycle or of too many dependencies, the answer is {project, revision, unread, " +
			"ranks}. unread gives the code and the reason. ranks.order holds each issue of the project that is not done " +
			"and whose own rank can be read, in the order in which they start, each with rank, its place by rank alone, " +
			"1 the highest. An issue is below another where its rank is the greater number. At one rank, an issue that is " +
			"started comes before one that waits, so order can differ from the order of rank. ranks.unread names each " +
			"other issue that is not done, with its code and reason. ranks.read_set and ranks.rank_revisions say what " +
			"the ranks were read from, as POST /api/v2/projects/{key}/delivery-rank does. Only an issue that the caller " +
			"sees lends its rank. ranks is absent for a caller that the delivery-rank address refuses: a token of another " +
			"project, a read-only token, and a service that acts for no person. 404 PROJECT_NOT_FOUND for a project that " +
			"does not exist or that the caller does not see.",
		Handler:  (&Server{Server: s}).getProjectWork,
		Resource: "work", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: projectRankOrderAnswer{},
			Also: []core.RouteAnswer{{Status: http.StatusOK, Body: projectWorkUnread{}}}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
})

type projectWorkUnread struct {
	projectRankOrderUnread `dispatch:"private"`
	Ranks                  *deliveryrank.OpenRanks `json:"ranks,omitempty"`
}

func (s *Server) getProjectWork(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	project, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	_, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
		return
	}
	if order.Unread != nil {
		core.WriteJSON(w, http.StatusOK, projectWorkUnread{
			projectRankOrderUnread: projectRankOrderUnread{Project: key, Revision: order.Revision, Unread: *order.Unread}, Ranks: ranks})
		return
	}
	core.WriteJSON(w, http.StatusOK, projectRankOrderAnswer{Project: key, Revision: order.Revision, Keys: order.Keys})
}

func openRanksOf(ctx context.Context, tx pgx.Tx, caller model.Actor, project core.ProjectTie, key string) (*deliveryrank.OpenRanks, error) {
	readable, err := core.DeliveryRankReadable(ctx, tx, caller, rankProjectNamed(ctx, project, caller, key)...)
	if err != nil || !readable.Covers(key) {
		return nil, err
	}
	ranks, err := deliveryrank.ReadOpenRanks(ctx, tx, key, readable)
	if err != nil {
		return nil, err
	}
	return &ranks, nil
}
