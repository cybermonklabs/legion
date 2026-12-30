package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/rank-order", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "The committed delivery-rank order of the project, computed at the read from one snapshot: keys, its " +
			"issues whose status is not done, triage, icebox or backlog, in delivery-rank order, and revision, the " +
			"project's delivery-rank revision. " + deliveryRankRule + " Of those links, the ones between issues of this " +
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
	if _, err := s.loadProject(ctx, tx, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	order, err := deliveryrank.ReadProjectOrder(ctx, tx, key)
	if err != nil {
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
