package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/delivery-rank", Auth: authAny,
		Resource: "delivery-rank", Kind: kindComputation,
		NoRequestKey: true,
		Description:  fmt.Sprintf("Read the delivery rank of up to %d issues of any projects from one snapshot. issues is required: each a valid issue key, once. order lists them highest first: by rank, then by own rank. "+deliveryRankRule+" inherits says whether an issue's rank is another issue's own rank, and rank_source names that ultimate source. rank_chain lists a deterministic path of blocked_by links from that source to the requested issue, or an empty array for an own rank. rank_inputs lists all distinct readable unfinished dependents that can affect each key's rank, excluding the key itself, not only the winning source or path. done_boundary lists the distinct readable done issues blocked_by that key or one of its rank_inputs through a stored link; the walk stops at those issues until they reopen. rank_inputs and done_boundary are in key byte order, and all three arrays are present and non-null. Stack lending does not affect this order. The read takes inputs only from projects that the caller may see, by Dispatch's project access rule. An issue of any other project lends no rank and appears in no explanation or count, as if it did not exist. A requested key of such an issue answers unread RANK_INPUT_MISSING, as a key that does not exist does. The refusal names neither key. If a bound stops the read, answer unread instead of a partial order. Writes no row and appends no event.", deliveryrank.MaxCandidates),
		Handler:      s.postDeliveryRankOrder,
		Body:         requestBody{Kind: bodyJSON, Type: deliveryRankOrderRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: deliveryRankOrder{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: deliveryRankOrderUnread{}}}},
		// The issues the body names, of any projects, are read in the handler, which reads only the
		// issues of the projects the caller may see (deliveryRankReadable) and answers a key of
		// any other project as a key no issue holds.
		Scope: scopeProjectInBody,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, valuePastBoundRefusal,
			{Condition: apicode.DeliveryRankBodyInvalid, Code: apicode.InvalidBody},
		},
	}
})

type deliveryRankOrderRequest struct {
	Issues []string `json:"issues" required:"true" nullable:"false"`
}

type deliveryRankOrder struct {
	Order  []deliveryrank.OrderEntry `json:"order" nullable:"false"`
	ReadAt time.Time                 `json:"read_at"`
}

type deliveryRankOrderUnread struct {
	Unread deliveryrank.Unread `json:"unread"`
	ReadAt time.Time           `json:"read_at"`
}

func (s *server) postDeliveryRankOrder(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	request := v2Body[deliveryRankOrderRequest](r)
	if err := request.validate(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)

	var readAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&readAt); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	readable, err := deliveryRankReadable(ctx, tx, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	loaded, err := deliveryrank.LoadAcross(ctx, tx, request.Issues, readable)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := deliveryrank.BuildAcross(request.Issues, loaded)
	if answer.Unread != nil {
		WriteJSON(w, http.StatusOK, deliveryRankOrderUnread{Unread: *answer.Unread, ReadAt: readAt.UTC()})
		return
	}
	WriteJSON(w, http.StatusOK, deliveryRankOrder{Order: answer.Order, ReadAt: readAt.UTC()})
}

func (request deliveryRankOrderRequest) validate() error {
	if request.Issues == nil {
		return errorf(apicode.InvalidBody, "issues must be an array")
	}
	if count := len(request.Issues); count > deliveryrank.MaxCandidates {
		return countExceededError(apicode.CapExceeded, "issues", count, deliveryrank.MaxCandidates)
	}
	seen := make(map[string]struct{}, len(request.Issues))
	for _, key := range request.Issues {
		if !issueKeyPattern.MatchString(key) {
			return errorf(apicode.InvalidBody, "%q is not an issue key", key)
		}
		if _, twice := seen[key]; twice {
			return errorf(apicode.InvalidBody, "an issue key occurs more than once in issues")
		}
		seen[key] = struct{}{}
	}
	return nil
}
