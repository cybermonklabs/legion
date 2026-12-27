package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/delivery-rank", Auth: authAny,
		// The handler holds every issue it reads to the projects its caller sees, read in the
		// rank's own snapshot (deliveryRankReadable), and its path names no row.
		Sight:    sightFiltered,
		Resource: "delivery-rank", Kind: kindComputation, DelegationRead: true,
		NoRequestKey: true,
		Description:  fmt.Sprintf("Read the delivery rank of up to %d issues of any projects from one snapshot. issues is required: each a valid issue key, once. order lists them highest first: by rank, then by own rank. "+deliveryRankRule+" inherits says whether an issue's rank is another issue's own rank, and rank_source names that ultimate source. rank_chain lists a deterministic path of blocked_by links from that source to the requested issue, or an empty array for an own rank. rank_inputs lists all distinct readable unfinished dependents that can affect each key's rank, excluding the key itself, not only the winning source or path. done_boundary lists the distinct readable done issues blocked_by that key or one of its rank_inputs through a stored link; the walk stops at those issues until they reopen. rank_inputs and done_boundary are in key byte order, and all three arrays are present and non-null. Beside order and read_at, stack_lending is a non-null list with one entry per open lower-layer pull request of a requested issue to which the repository's last completed merge-window pass lent a rank. Each entry holds issue, the lower layer's issue key; pull_request, its {repository, number}; lender, the stored readable upper layer the caller ranks highest; lender_pull_request, its {repository, number}; stack, the lender's {repository, number, trunk} as the pass read it; and pass_at, that pass's RFC 3339 completion time. The window stores every eligible ready lender, without selecting by its own rank. The read resolves candidate ranks in this same snapshot using the caller's readable projects, so hidden issues cannot affect selection through transitive dependencies. It keeps the requested issues' explanation graph separate. A cycle or closure-bound refusal in any candidate rank refuses the whole answer, never a partial choice. Equal-ranked lenders tie to the lower lender pull-request number. An issue can have entries from multiple pull requests or repositories. stack_lending is ordered by issue, pull_request.repository and pull_request.number, keys and repositories in byte order, and is [] where no lending is stored or no lender is readable. Incomplete passes preserve the previous completed pass's lending. read_at remains the read time, and the read sends no GitHub request. Stack lending does not affect this order. The read takes inputs only from projects that the caller may see, by Dispatch's project access rule. An issue of any other project lends no rank and appears in no explanation, count or stack lending, as if it did not exist; a stack_lending entry is absent when its lower issue or every stored lender is unreadable. A requested key of such an issue answers unread RANK_INPUT_MISSING, as a key that does not exist does. The refusal names neither key. If a bound stops the read, answer unread instead of a partial order. An unread answer holds no stack_lending. Writes no row and appends no event.", deliveryrank.MaxCandidates),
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
	Order        []deliveryrank.OrderEntry   `json:"order" nullable:"false"`
	StackLending []deliveryrank.StackLending `json:"stack_lending" nullable:"false"`
	ReadAt       time.Time                   `json:"read_at"`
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
	// The projects are read first in the rank's snapshot, on its own connection, so the issues it
	// reads are held to the grants of that snapshot (deliveryRankReadable): a project the caller
	// lost after the sight gate's read lends no rank, whatever was written in it since.
	readable, err := deliveryRankReadable(ctx, tx, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var readAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&readAt); err != nil {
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
	WriteJSON(w, http.StatusOK, deliveryRankOrder{Order: answer.Order, StackLending: answer.StackLending, ReadAt: readAt.UTC()})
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
		if !text.IsIssueKey(key) {
			return errorf(apicode.InvalidBody, "%q is not an issue key", key)
		}
		if _, twice := seen[key]; twice {
			return errorf(apicode.InvalidBody, "an issue key occurs more than once in issues")
		}
		seen[key] = struct{}{}
	}
	return nil
}
