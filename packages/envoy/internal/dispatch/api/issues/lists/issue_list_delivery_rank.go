package lists

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

type issueDeliveryRank struct {
	SortKey      string                      `json:"sort_key"`
	Inherits     bool                        `json:"inherits"`
	RankSource   string                      `json:"rank_source,omitempty"`
	RankChain    []deliveryrank.RankLink     `json:"rank_chain" nullable:"false"`
	RankInputs   []string                    `json:"rank_inputs" nullable:"false"`
	DoneBoundary []string                    `json:"done_boundary" nullable:"false"`
	StackLending []deliveryrank.StackLending `json:"stack_lending" nullable:"false"`
}

type deliveryRankPage struct {
	items  []issueListItemV2
	total  int
	next   *string
	readAt time.Time
}

func (s *Server) answerDeliveryRankIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead) {
	ctx := r.Context()
	var readable deliveryrank.Readable
	candidatesOf := func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
		inSnapshot, viewer, err := read.snapshotViewer(r, tx)
		if err != nil {
			return nil, err
		}
		ctx, readable = inSnapshot, deliveryrank.ReadableBy(viewer.Sees)
		return readContinuedRouteCandidates(ctx, tx, read)
	}
	var page deliveryRankPage
	if read.routeStatus == "" {
		err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			candidates, err := candidatesOf(tx)
			if err != nil {
				return err
			}
			page, err = s.readDeliveryRankPage(ctx, tx, read, candidates, readable)
			return err
		})
		if err == nil {
			err = s.enrichIssueListV2(ctx, page.items, read.known)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if _, ok := s.readRouteStatusPage(w, r, read.routeStatus, read.known, nil, s.Deps.Store.Pool.InSnapshot, candidatesOf,
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error) {
			var err error
			page, err = s.readDeliveryRankPage(ctx, tx, read, keptRouteCandidates(candidates, roster, read.routeStatus, 0), readable)
			return page.items, err
		}); !ok {
		return
	}
	answer := newIssueListPageV2(page.items, page.total, read.page, page.next)
	answer.ReadAt = &page.readAt
	s.writeIssueListPageV2(w, r.WithContext(ctx), answer, read.include, "")
}

func (s *Server) readDeliveryRankPage(ctx context.Context, tx pgx.Tx, read v2IssueListRead, candidates []v2IssueRouteCandidate, readable deliveryrank.Readable) (deliveryRankPage, error) {
	page := deliveryRankPage{total: len(candidates)}
	if page.total > deliveryrank.MaxCandidates {
		return deliveryRankPage{}, apiform.CountExceeded(apicode.CapExceeded, "the list that sort=delivery_rank orders", page.total, deliveryrank.MaxCandidates)
	}
	loaded, readAt, err := apiissues.ReadDeliveryRank(ctx, tx, routeCandidateKeys(candidates), readable)
	if err != nil {
		return deliveryRankPage{}, err
	}
	if loaded.Unread != nil {
		return deliveryRankPage{}, core.Errorf(apicode.CapExceeded, "sort=delivery_rank orders a list on which at most %d issues wait: %s", deliveryrank.MaxClosure, loaded.Unread.Reason)
	}
	for index := range candidates {
		candidates[index].place = keyset.Place{keyset.TextValue(loaded.SortKey(candidates[index].key))}
	}
	window, skipped := read.window, min(read.page.Offset, len(candidates))
	window.Limit += skipped
	listed, next := keyset.Sort(window, candidates, placeOfCandidate)
	keys := routeCandidateKeys(listed[min(skipped, len(listed)):])
	page.next, page.readAt = next, readAt
	if page.items, err = s.readFirstPageItems(ctx, tx, read, keys); err != nil {
		return deliveryRankPage{}, err
	}
	for _, candidate := range candidates {
		if _, _, err := apiissues.ReadDeliveryRank(ctx, tx, []string{candidate.key}, readable); err != nil {
			return deliveryRankPage{}, err
		}
	}
	ranks := issueDeliveryRanks(keys, loaded)
	for index := range page.items {
		page.items[index].DeliveryRank = ranks[page.items[index].Key]
	}
	return page, nil
}

func issueDeliveryRanks(keys []string, loaded deliveryrank.Loaded) map[string]*issueDeliveryRank {
	across := deliveryrank.BuildAcross(keys, loaded)
	ranks := make(map[string]*issueDeliveryRank, len(keys))
	for _, entry := range across.Order {
		ranks[entry.Issue] = &issueDeliveryRank{
			SortKey: loaded.SortKey(entry.Issue), Inherits: entry.Inherits, RankSource: entry.RankSource,
			RankChain: entry.RankChain, RankInputs: entry.RankInputs, DoneBoundary: entry.DoneBoundary,
			StackLending: []deliveryrank.StackLending{},
		}
	}
	for _, lending := range across.StackLending {
		if rank := ranks[lending.Issue]; rank != nil {
			rank.StackLending = append(rank.StackLending, lending)
		}
	}
	return ranks
}
