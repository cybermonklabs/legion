package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/rank-order", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "The committed delivery-rank order of the project, computed at the read from one snapshot: keys, its " +
			"issues whose status is not done, triage, icebox or backlog, in delivery-rank order, and revision, the " +
			"project's delivery-rank revision. " + core.DeliveryRankRule + " Of those links, the ones between issues of this " +
			"project and of public projects count here, less those that row security hides from the caller. An issue write " +
			"that changes the order appends, " +
			"in its own transaction, one quiet project.updated on the project whose changed is [rank_order] and whose " +
			"rank_order is {revision, keys} after the write, with the revision advanced. A change of a blocker's delivery or " +
			"of a project's visibility advances the revision in its own transaction, and that event follows with the newest " +
			"order, whose keys can be the same. A person limited to their projects gets the event without rank_order, and " +
			"withheld names it. A reader that missed an event reads the order here. An order that cannot be read, a " +
			"dependency closure past the delivery-rank bound or a cycle, " +
			"answers 200 {project, revision, unread: {code, reason}}. 404 PROJECT_NOT_FOUND for a project that does not " +
			"exist or that the caller does not see.",
		Handler:  (&server{Server: s}).getProjectRankOrder,
		Resource: "rank-order", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: projectRankOrderAnswer{},
			Also: []core.RouteAnswer{{Status: http.StatusOK, Body: projectRankOrderUnread{}}}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
})

type projectRankOrderAnswer struct {
	Project  string   `json:"project"`
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys" nullable:"false"`
}

type projectRankOrderUnread struct {
	Project  string              `json:"project"`
	Revision int64               `json:"revision"`
	Unread   deliveryrank.Unread `json:"unread"`
}

func (s *server) getProjectRankOrder(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	ctx := r.Context()
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// The gate read an earlier snapshot, so the project is held to the grants of the one that its order is read in.
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err == nil && !access.SeesEveryRow(viewer) && !viewer.Reads(key) {
		err = core.ErrProjectNotFound()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := s.LoadProject(ctx, tx, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	order, err := deliveryrank.ReadProjectOrder(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if order.Unread != nil {
		core.WriteJSON(w, http.StatusOK, projectRankOrderUnread{Project: key, Revision: order.Revision, Unread: *order.Unread})
		return
	}
	core.WriteJSON(w, http.StatusOK, projectRankOrderAnswer{Project: key, Revision: order.Revision, Keys: order.Keys})
}
