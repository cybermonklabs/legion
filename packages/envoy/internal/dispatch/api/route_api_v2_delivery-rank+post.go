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
		Description:  fmt.Sprintf("Read the delivery rank of up to %d issues of any projects from one snapshot. issues is required: each a valid issue key, once. order lists them highest first: by rank, then by own rank. "+deliveryRankRule+" inherits says whether an issue's rank is another issue's own rank, and rank_source names that ultimate source. rank_chain lists a deterministic path of blocked_by links from that source to the requested issue, or an empty array for an own rank. rank_inputs lists all distinct readable unfinished dependents that can affect each key's rank, excluding the key itself, not only the winning source or path. done_boundary lists the distinct readable done issues blocked_by that key or one of its rank_inputs through a stored link; the walk stops at those issues until they reopen. rank_inputs and done_boundary are in key byte order, and all three arrays are present and non-null. Stack lending does not affect this order. A credential that names one project reads each public project and each private project it names, and the read takes no input of any other project, as if its issues did not exist: such an issue lends no rank and appears in no explanation or count, and a key of it is answered unread RANK_INPUT_MISSING, as an issue that does not exist is, with words that name neither. If a bound stops the read, answer unread instead of a partial order. Writes no row and appends no event.", deliveryrank.MaxCandidates),
		Handler:      s.postDeliveryRankOrder,
		Body:         requestBody{Kind: bodyJSON, Type: deliveryRankOrderRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: deliveryRankOrder{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: deliveryRankOrderUnread{}}}},
		// The issues the body names, of any projects, are read in the handler, which reads only the
		// issues of the projects the credential reads (deliveryRankReadable) and answers a key of
		// a private project the credential does not name as a key no issue holds.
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
	if !s.requireAuthenticated(w, r) {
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
	caller, scoped := s.callerProject(r)
	loaded, err := deliveryrank.LoadAcross(ctx, tx, request.Issues, deliveryRankReadable(caller, scoped))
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
