package lists

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

type v2IssueRouteCandidate struct {
	key         string
	route       *string
	place       keyset.Place
	lastEventID int64
}

func placeOfCandidate(candidate v2IssueRouteCandidate) keyset.Place { return candidate.place }

func cutRouteCandidates(window keyset.Page, offset int, kept []v2IssueRouteCandidate) ([]v2IssueRouteCandidate, *string) {
	if window.After != nil {
		return keyset.Sort(window, kept, placeOfCandidate)
	}
	rest := kept[min(offset, len(kept)):]
	return keyset.Cut(window, rest[:min(window.Fetch(), len(rest))], placeOfCandidate)
}

func scanIssueRouteCandidatesV2(ctx context.Context, q core.Queryer, listQuery string, arguments []any, order v2Order) ([]v2IssueRouteCandidate, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	return collectIssueRouteCandidatesV2(rows, order)
}

func collectIssueRouteCandidatesV2(rows pgx.Rows, order v2Order) ([]v2IssueRouteCandidate, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v2IssueRouteCandidate, error) {
		var candidate v2IssueRouteCandidate
		var values []*string
		if err := row.Scan(&candidate.key, &candidate.route, &values); err != nil {
			return v2IssueRouteCandidate{}, err
		}
		var err error
		candidate.place, err = order.keyset().ReadPlace(values)
		return candidate, err
	})
}

func (s *Server) ReadListingRoster(ctx context.Context, routeStatus string) (core.RouteRoster, error) {
	roster, err := s.ReadRouteRosterOnArrival(ctx)
	if err == nil {
		roster, err = s.SeeEveryAgent(ctx, roster)
	}
	return listingRosterOrUnknown(ctx, roster, err, routeStatus)
}

func (s *Server) readListingRosterOnArrival(ctx context.Context, routeStatus string) (core.RouteRoster, error) {
	roster, err := s.ReadRouteRosterOnArrival(ctx)
	return listingRosterOrUnknown(ctx, roster, err, routeStatus)
}

func (s *Server) listingRosterIn(ctx context.Context, tx pgx.Tx, roster core.RouteRoster, err error, routeStatus string) (core.RouteRoster, error) {
	if err == nil && roster.Answered {
		roster, err = s.SeeEveryAgentIn(ctx, tx, roster)
	}
	return listingRosterOrUnknown(ctx, roster, err, routeStatus)
}

func listingRosterOrUnknown(ctx context.Context, roster core.RouteRoster, err error, routeStatus string) (core.RouteRoster, error) {
	if routeStatus == "" || routeStatus == model.RouteUnknown {
		return core.RouteRosterOrUnknown(ctx, roster, err), nil
	}
	return roster, err
}

func ListingRosterJudges(roster core.RouteRoster, err error, routeStatus string) bool {
	return err == nil && (routeStatus == "" || routeStatus == model.RouteUnknown || roster.Answered)
}

func (s *Server) AdmitListingRoster(w http.ResponseWriter, r *http.Request, roster core.RouteRoster, err error, routeStatus string) bool {
	switch {
	case ListingRosterJudges(roster, err, routeStatus):
		return true
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return false
	case roster.Reason == model.RouteReasonRefilling:
		core.WriteEnvoyRefilling(w, r, roster.RetryAfter)
		return false
	}
	accesslog.ClosedByClient(w, roster.Err)
	core.WriteError(w, r, apicode.EnvoyUnavailable,
		"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues")
	return false
}

func (s *Server) readRouteStatusSummaries(ctx context.Context, tx pgx.Tx, listed []v2IssueRouteCandidate, viewer []byte, moved bool, order v2Order) ([]issueListItemV2, error) {
	keys := make([]string, len(listed))
	for index, candidate := range listed {
		keys[index] = candidate.key
	}
	s.Hooks.BeforeRouteStatusSummaries()
	return readPageSummaries(ctx, tx, viewer, moved, keys, order)
}

func routedCandidate(candidate v2IssueRouteCandidate) bool { return candidate.route != nil }

func keptRouteCandidates(candidates []v2IssueRouteCandidate, roster core.RouteRoster, routeStatus string, limit int) []v2IssueRouteCandidate {
	kept := make([]v2IssueRouteCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if limit > 0 && len(kept) == limit {
			break
		}
		reach := roster.Reach(candidate.route)
		if reach.RouteStatus != nil && *reach.RouteStatus == routeStatus {
			kept = append(kept, candidate)
		}
	}
	return kept
}

func routeCandidateKeys(candidates []v2IssueRouteCandidate) []string {
	keys := make([]string, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.key
	}
	return keys
}

func (s *Server) readRouteStatusPage(
	w http.ResponseWriter, r *http.Request, routeStatus string, fetched *core.RouteRoster, fetchErr error,
	inSnapshot func(ctx context.Context, read func(tx pgx.Tx) error) error,
	referenceHasKeys func(tx pgx.Tx) (bool, error),
	snapshotViewer func(tx pgx.Tx) (context.Context, error),
	candidatesOf func(tx pgx.Tx, roster core.RouteRoster, judges bool) ([]v2IssueRouteCandidate, error),
	page func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error),
) ([]issueListItemV2, bool) {
	ctx := r.Context()
	var roster core.RouteRoster
	var rosterErr error
	if fetched != nil {
		roster, rosterErr = *fetched, fetchErr
	} else {
		if referenceHasKeys != nil {
			var hasKeys bool
			err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
				var err error
				hasKeys, err = referenceHasKeys(tx)
				return err
			})
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return nil, false
			}
			if !hasKeys {
				return nil, true
			}
		}
		roster, rosterErr = s.readListingRosterOnArrival(ctx, routeStatus)
	}
	if !ListingRosterJudges(roster, rosterErr, routeStatus) && ctx.Err() != nil {
		s.AdmitListingRoster(w, r, roster, rosterErr, routeStatus)
		return nil, false
	}
	var items []issueListItemV2
	unjudged := false
	err := inSnapshot(ctx, func(tx pgx.Tx) error {
		snapshotCtx, err := snapshotViewer(tx)
		if err != nil {
			return err
		}
		roster, rosterErr = s.listingRosterIn(snapshotCtx, tx, roster, rosterErr, routeStatus)
		judges := ListingRosterJudges(roster, rosterErr, routeStatus)
		candidates, err := candidatesOf(tx, roster, judges)
		if err != nil {
			return err
		}
		if !judges && slices.ContainsFunc(candidates, routedCandidate) {
			unjudged = true
			return nil
		}
		items, err = page(tx, candidates, roster)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if unjudged {
		s.AdmitListingRoster(w, r, roster, rosterErr, routeStatus)
		return nil, false
	}
	s.judgeIssueListV2(items, roster)
	return items, true
}

func (s *Server) judgeKeptIssueRoutes(ctx context.Context, tx pgx.Tx, items []issueListItemV2, roster core.RouteRoster, err error) {
	if err == nil {
		shown := routesAndClaimsOf(len(items), func(index int) *displaymodel.IssueSummary { return &items[index].IssueSummary })
		roster, err = s.SeeAgentsOfIn(ctx, tx, roster, shown)
	}
	s.judgeIssueListV2(items, core.RouteRosterOrUnknown(ctx, roster, err))
}
