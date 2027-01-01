package issues

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(projectRankOrderRow)

func projectRankOrderRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/rank-order", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsProjectRankOrder},
		Read:       core.ReadNoHistory,
		Description: "The committed delivery-rank order of the project, computed at the read from one snapshot: keys, its " +
			"issues whose status is not done, triage, icebox or backlog, in delivery-rank order, and revision, the " +
			"project's delivery-rank revision. " + DeliveryRankRule + " Each write that changes the order appends, in its " +
			"own transaction, one quiet project.updated on the project whose changed is [rank_order] and whose rank_order " +
			"is {revision, keys} after the write, with the revision advanced, so a reader that missed an event reads the " +
			"order here. An order that cannot be read, a dependency closure past the delivery-rank bound or a cycle, " +
			"answers 200 {project, revision, unread: {code, reason}}. 404 PROJECT_NOT_FOUND for a project that does not " +
			"exist or that the caller does not see.",
		Handler:  (&Server{Server: s}).getProjectRankOrder,
		Resource: "rank-order", Kind: routing.KindSingleton,
		Shape: core.RouteShape{Status: http.StatusOK, Response: projectRankOrderAnswer{},
			Also: []routing.StatusBody{{Status: http.StatusOK, Body: projectRankOrderUnread{}}}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
}

type projectRankOrderAnswer struct {
	Project  string   `json:"project"`
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys" nullable:"false"`
}

type projectRankOrderUnread struct {
	Project  string            `json:"project"`
	Revision int64             `json:"revision"`
	Unread   issues.RankUnread `json:"unread"`
}

func (s *Server) getProjectRankOrder(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	ctx := r.Context()
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	ctx, order, err := s.projectRankOrder(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if order.Unread != nil {
		routing.WriteJSON(w, http.StatusOK, projectRankOrderUnread{Project: key, Revision: order.Revision, Unread: *order.Unread})
		return
	}
	routing.WriteJSON(w, http.StatusOK, projectRankOrderAnswer{Project: key, Revision: order.Revision, Keys: order.Keys})
}

func (s *Server) projectRankOrder(ctx context.Context, tx pgx.Tx, key string) (context.Context, deliveryrank.ProjectOrder, error) {
	// The policy on issues does not hold the keys that the owner reads, so the project is held to the grants of the
	// snapshot that they are read in: the gate read an earlier one.
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err == nil && !access.SeesEveryRow(viewer) && !viewer.Reads(key) {
		err = core.ErrProjectNotFound()
	}
	if err != nil {
		return ctx, deliveryrank.ProjectOrder{}, err
	}
	if _, err := s.LoadProject(ctx, tx, key); err != nil {
		return ctx, deliveryrank.ProjectOrder{}, err
	}
	var order deliveryrank.ProjectOrder
	err = store.AsOwner(ctx, tx, store.OwnerReadsProjectRankOrder, func(tx pgx.Tx) error {
		var err error
		order, err = deliveryrank.ReadProjectOrder(ctx, tx, key)
		return err
	})
	return ctx, order, err
}
