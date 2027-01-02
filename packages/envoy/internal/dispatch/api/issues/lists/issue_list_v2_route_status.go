package lists

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	if routeStatus == "" || routeStatus == model.RouteUnknown {
		return core.RouteRosterOrUnknown(ctx, roster, err), nil
	}
	return roster, err
}

// listingRoster is the listener's answer for one issue list, which takes it before its snapshot begins: a snapshot holds
// a connection, so no call to the listener may wait inside it. Which agents the reader sees is read in the snapshot.
type listingRoster struct {
	roster    core.RouteRoster
	err       error
	orUnknown bool
}

func (s *Server) takeListingRoster(ctx context.Context, routeStatus string) *listingRoster {
	taken := &listingRoster{orUnknown: routeStatus == "" || routeStatus == model.RouteUnknown}
	if routeStatus == "" {
		return taken
	}
	roster, err := s.ReadRouteRosterOnArrival(ctx)
	taken.err = taken.keep(ctx, roster, err)
	return taken
}

func (taken *listingRoster) keep(ctx context.Context, roster core.RouteRoster, err error) error {
	if taken.orUnknown {
		roster, err = core.RouteRosterOrUnknown(ctx, roster, err), nil
	}
	taken.roster = roster
	return err
}

func (s *Server) seeListingAgentsIn(ctx context.Context, tx pgx.Tx, viewer model.Viewer, taken *listingRoster, routeStatus string, takeable bool) error {
	if routeStatus == "" && (!takeable || viewer.Open) {
		return nil
	}
	roster, err := s.SeeEveryAgentIn(ctx, tx, taken.roster)
	return taken.keep(ctx, roster, err)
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
	w http.ResponseWriter, r *http.Request, routeStatus string, taken *listingRoster,
	inSnapshot func(ctx context.Context, read func(tx pgx.Tx) error) error,
	viewerOf func(tx pgx.Tx) (context.Context, error),
	candidatesOf func(tx pgx.Tx) ([]v2IssueRouteCandidate, error),
	page func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error),
) ([]issueListItemV2, bool) {
	ctx := r.Context()
	judges := ListingRosterJudges(taken.roster, taken.err, routeStatus)
	if !judges && ctx.Err() != nil {
		s.AdmitListingRoster(w, r, taken.roster, taken.err, routeStatus)
		return nil, false
	}
	var items []issueListItemV2
	unjudged := false
	err := inSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, err := viewerOf(tx)
		if err != nil {
			return err
		}
		candidates, err := candidatesOf(tx)
		if err != nil {
			return err
		}
		if !judges && slices.ContainsFunc(candidates, routedCandidate) {
			unjudged = true
			return nil
		}
		if items, err = page(tx, candidates, taken.roster); err != nil {
			return err
		}
		return s.enrichIssueListV2(ctx, tx, items, taken)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if unjudged {
		s.AdmitListingRoster(w, r, taken.roster, taken.err, routeStatus)
		return nil, false
	}
	return items, true
}
