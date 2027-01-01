package issues

import (
	"fmt"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/delivery-rank", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightFiltered,
		Resource: "delivery-rank", Kind: routing.KindComputation, DelegationRead: true,
		NoRequestKey: true,
		Description:  fmt.Sprintf("Read the delivery rank of up to %d issues of any projects from one snapshot. issues is required: each a valid issue key, once. order lists them highest first: by rank, then by own rank. "+DeliveryRankRule+" inherits says whether an issue's rank is another issue's own rank, and rank_source names that ultimate source. rank_chain lists a deterministic path of blocked_by links from that source to the requested issue, or an empty array for an own rank. rank_inputs lists all distinct readable unfinished dependents that can affect each key's rank, excluding the key itself, not only the winning source or path. done_boundary lists the distinct readable done issues blocked_by that key or one of its rank_inputs through a stored link; the walk stops at those issues until they reopen. rank_inputs and done_boundary are in key byte order, and all three arrays are present and non-null. Beside order and read_at, stack_lending is a non-null list with one entry per open lower-layer pull request of a requested issue to which the repository's last completed merge-window pass lent a rank. Each entry holds issue, the lower layer's issue key; pull_request, its {repository, number}; lender, the stored readable upper layer the caller ranks highest; lender_pull_request, its {repository, number}; stack, the lender's {repository, number, trunk} as the pass read it; and pass_at, that pass's RFC 3339 completion time. The window stores every eligible ready lender, without selecting by its own rank. The read resolves candidate ranks in this same snapshot using the caller's readable projects, so hidden issues cannot affect selection through transitive dependencies. It keeps the requested issues' explanation graph separate. A cycle or closure-bound refusal in any candidate rank refuses the whole answer, never a partial choice. Equal-ranked lenders tie to the lower lender pull-request number. An issue can have entries from multiple pull requests or repositories. stack_lending is ordered by issue, pull_request.repository and pull_request.number, keys and repositories in byte order, and is [] where no lending is stored or no lender is readable. Incomplete passes preserve the previous completed pass's lending. read_at remains the read time, and the read sends no GitHub request. Stack lending does not affect this order. The read takes inputs only from projects that the caller may see, by Dispatch's project access rule. An issue of any other project lends no rank and appears in no explanation, count or stack lending, as if it did not exist; a stack_lending entry is absent when its lower issue or every stored lender is unreadable. A requested key of such an issue answers unread RANK_INPUT_MISSING, as a key that does not exist does. The refusal names neither key. If a bound stops the read, answer unread instead of a partial order. An unread answer holds no stack_lending. Writes no row and appends no event.", deliveryrank.MaxCandidates),
		Handler:      (&Server{Server: s}).postDeliveryRankOrder,
		GoingExempt:  GoingWriteReadAsPost,
		Body:         routing.RequestBody{Kind: routing.BodyJSON, Type: deliveryRankOrderRequest{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: deliveryRankOrder{},
			Also: []routing.StatusBody{{Status: http.StatusOK, Body: deliveryRankOrderUnread{}}}},
		Scope: routing.ScopeProjectInBody,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ValuePastBoundRefusal,
			{Condition: apicode.DeliveryRankBodyInvalid, Code: apicode.InvalidBody},
		},
		RefusalForm: routing.RefusalProblem,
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
	Unread issues.RankUnread `json:"unread"`
	ReadAt time.Time         `json:"read_at"`
}

func (s *Server) postDeliveryRankOrder(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	request := core.V2Body[deliveryRankOrderRequest](r)
	if err := request.validate(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	readable, err := DeliveryRankReadable(ctx, tx, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var readAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&readAt); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	loaded, err := deliveryrank.LoadAcross(ctx, tx, request.Issues, readable)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := deliveryrank.BuildAcross(request.Issues, loaded)
	if answer.Unread != nil {
		routing.WriteJSON(w, http.StatusOK, deliveryRankOrderUnread{Unread: *answer.Unread, ReadAt: readAt.UTC()})
		return
	}
	routing.WriteJSON(w, http.StatusOK, deliveryRankOrder{Order: answer.Order, StackLending: answer.StackLending, ReadAt: readAt.UTC()})
}

func (request deliveryRankOrderRequest) validate() error {
	if request.Issues == nil {
		return core.Errorf(apicode.InvalidBody, "issues must be an array")
	}
	if count := len(request.Issues); count > deliveryrank.MaxCandidates {
		return apiform.CountExceeded(apicode.CapExceeded, "issues", count, deliveryrank.MaxCandidates)
	}
	seen := make(map[string]struct{}, len(request.Issues))
	for _, key := range request.Issues {
		if !text.IsIssueKey(key) {
			return core.Errorf(apicode.InvalidBody, "%q is not an issue key", key)
		}
		if _, twice := seen[key]; twice {
			return core.Errorf(apicode.InvalidBody, "an issue key occurs more than once in issues")
		}
		seen[key] = struct{}{}
	}
	return nil
}
