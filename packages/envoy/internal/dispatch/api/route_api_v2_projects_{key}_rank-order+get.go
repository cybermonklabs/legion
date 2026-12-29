package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/rank-order", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:      sightPath,
		OwnerRules: []store.OwnerRule{store.OwnerReadsProjectRankOrder},
		Read:       readNoHistory,
		Description: "The committed delivery-rank order of the project, computed at the read from one snapshot: keys, its " +
			"issues whose status is not done, triage, icebox or backlog, in delivery-rank order, and revision, the " +
			"project's delivery-rank revision. " + deliveryRankRule + " Each write that changes the order appends, in its " +
			"own transaction, one quiet project.updated on the project whose changed is [rank_order] and whose rank_order " +
			"is {revision, keys} after the write, with the revision advanced, so a reader that missed an event reads the " +
			"order here. An order that cannot be read, a dependency closure past the delivery-rank bound or a cycle, " +
			"answers 200 {project, revision, unread: {code, reason}}. 404 PROJECT_NOT_FOUND for a project that does not " +
			"exist or that the caller does not see.",
		Handler:  s.getProjectRankOrder,
		Resource: "rank-order", Kind: kindSingleton,
		Shape: routeShape{Status: http.StatusOK, Response: projectRankOrderAnswer{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: projectRankOrderUnread{}}}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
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
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// The policy on issues does not hold the keys that the owner reads, so the project is held to the grants of the
	// snapshot that they are read in: the gate read an earlier one.
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err == nil && !access.SeesEveryRow(viewer) && !viewerReads(viewer, key) {
		err = errProjectNotFound()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := s.loadProject(ctx, tx, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var order deliveryrank.ProjectOrder
	if err := store.AsOwner(ctx, tx, store.OwnerReadsProjectRankOrder, func(tx pgx.Tx) error {
		var err error
		order, err = deliveryrank.ReadProjectOrder(ctx, tx, key)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if order.Unread != nil {
		WriteJSON(w, http.StatusOK, projectRankOrderUnread{Project: key, Revision: order.Revision, Unread: *order.Unread})
		return
	}
	WriteJSON(w, http.StatusOK, projectRankOrderAnswer{Project: key, Revision: order.Revision, Keys: order.Keys})
}
