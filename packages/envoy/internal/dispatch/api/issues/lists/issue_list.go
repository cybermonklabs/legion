package lists

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) listIssues(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, issueListingAtCutReadBound)
	if refuseListingFilterAtCut(w, r) {
		return
	}
	query := r.URL.Query()
	order := strings.TrimSpace(query.Get("order"))
	if order != "" && order != issuelist.SortStatus && order != issuelist.SortRank {
		core.WriteError(w, r, apicode.InvalidQuery, "order must be status or rank")
		return
	}
	page, pageErr := parseIssuePage(query)
	cut, atCut := asof.CutFrom(r.Context())
	streamed := pageErr == nil && page == nil && !atCut
	pinned := query.Get("pinned") == "true"
	login := ""
	if pinned {
		if streamed {
			httpanswer.DeclareReadBound(w, apiissues.Of(s.Server).IssueStreamReadBound())
		}
		actor, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		login = actor.ID
	}
	projects := core.ParseRepeatedIssueFilter(query["project"])
	statuses := ParseStatusFilter(query["status"])
	parent := strings.TrimSpace(query.Get("parent"))
	apiform.WarnLoneCR(r.Context(), "label", query["label"]...)
	labels, err := issuekit.NormalizeLabels(query["label"], LabelFilterLimit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for index, label := range labels {
		labels[index] = issuekit.LabelKey(label)
	}
	labelsFrom, labelsTo := LabelFoldMap(labels)
	var updatedSince *time.Time
	if query.Has("updated_since") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("updated_since")))
		if err != nil {
			core.WriteError(w, r, apicode.InvalidUpdatedSince, "updated_since must be an RFC3339 timestamp")
			return
		}
		updatedSince = &parsed
	}
	var closedSince *time.Time
	if query.Has("closed_since") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("closed_since")))
		if err != nil {
			core.WriteError(w, r, apicode.InvalidClosedSince, "closed_since must be an RFC3339 timestamp")
			return
		}
		closedSince = &parsed
	}
	var closedBefore *time.Time
	if query.Has("closed_before") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("closed_before")))
		if err != nil {
			core.WriteError(w, r, apicode.InvalidClosedBefore, "closed_before must be an RFC3339 timestamp")
			return
		}
		closedBefore = &parsed
	}
	if closedSince != nil && closedBefore != nil && !closedSince.Before(*closedBefore) {
		core.WriteError(w, r, apicode.InvalidClosedWindow, "closed_since must be before closed_before")
		return
	}
	priorities, unsetPriority, err := ParsePriorityFilter(query["priority"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := ParseAdvancesFilter(query["advances"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
	routeStatus, err := parseRouteStatusFilter(query.Get("route_status"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if pageErr != nil {
		s.WriteHandlerError(w, r, pageErr)
		return
	}
	open := query.Get("open") == "true" || routeStatus != ""
	moved := query.Get("moved") == "true"
	own := query.Get("own") == "true"
	var project any = ""
	everyRow, limited := listingTextsV1, listingTextsV1Limited
	switch len(projects) {
	case 0:
		if order == issuelist.SortRank {
			everyRow, limited = rankListingsV1, rankListingsV1Limited
		}
	case 1:
		project = projects[0]
		if order == issuelist.SortRank {
			everyRow, limited = rankProjectListingsV1, rankProjectListingsV1Limited
		}
	default:
		project = projects
		everyRow, limited = listingProjectsV1, listingProjectsV1Limited
		if order == issuelist.SortRank {
			everyRow, limited = rankProjectsListingsV1, rankProjectsListingsV1Limited
		}
	}
	texts, viewerArgument := apiissues.TextsForViewer(r.Context(), everyRow, limited)
	arguments := []any{project, statuses, parent, store.MicrosecondCeiling(updatedSince), labels, open, priorities, unsetPriority,
		store.MicrosecondCeiling(closedSince), store.MicrosecondCeiling(closedBefore), advances, noAdvances, anyAdvances, moved, own,
		labelsFrom, labelsTo}
	arguments = append(arguments, viewerArgument...)
	if pinned {
		arguments = append(arguments, login)
	}
	deadline := time.Now().Add(apiissues.Of(s.Server).IssueStreamBound())
	if streamed {
		httpanswer.DeclareReadBound(w, apiissues.Of(s.Server).IssueStreamReadBound())
	}
	if priority, onePriority := priorityPageRequest(query, advances, noAdvances, anyAdvances); onePriority && s.servesPriorityPage(r.Context()) {
		if page == nil {
			listing, viewerArgument := apiissues.TextsForViewer(r.Context(), priorityListings, priorityListingsLimited)
			s.streamIssues(w, r, deadline, listing.keys, append([]any{priority, open}, viewerArgument...), false, nil)
			return
		}
		s.listPriorityPage(w, r, priority, open, page)
		return
	}
	if page != nil && page.after != nil {
		refusal := priorityPageAfterRefused
		if atCut {
			refusal = priorityPageAfterAtCut
		}
		core.WriteError(w, r, apicode.InvalidQuery, refusal)
		return
	}
	read := texts.now.pick(pinned)
	var roster *core.RouteRoster
	if routeStatus != "" {
		bounded := r
		if streamed {
			ctx, cancel := context.WithDeadline(r.Context(), deadline)
			defer cancel()
			bounded = r.WithContext(ctx)
		}
		judged, argument, ok := s.routeStatusRoster(w, bounded, routeStatus, read, arguments)
		if !ok {
			return
		}
		read, roster, arguments = texts.routed.pick(pinned), &judged, append(arguments, argument)
	}
	if streamed {
		s.streamIssues(w, r, deadline, read.keys, arguments, moved, roster)
		return
	}
	var issues []displaymodel.IssueSummary
	total := 0
	switch {
	case !atCut:
		issues, total, err = s.ReadIssuePage(r.Context(), read, arguments, page, moved)
	case page != nil:
		issues, total, err = s.ScanIssuePage(r.Context(), texts.pagedAtCut, append(arguments, cut.Time(), page.limit, page.offset))
	default:
		issues, err = s.ScanIssueSummaries(r.Context(), texts.atCut, append(arguments, cut.Time()))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.FinishIssueListing(w, r, issues, page != nil, roster) {
		return
	}
	s.ShapeComponentsReasons(r, issues)
	if page == nil {
		routing.WriteJSON(w, http.StatusOK, issues)
		return
	}
	routing.WriteJSON(w, http.StatusOK, page.holding(issues, total))
}

func (s *Server) FinishIssueListing(w http.ResponseWriter, r *http.Request, issues []displaymodel.IssueSummary, paged bool, roster *core.RouteRoster) bool {
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		prefix := ""
		if paged {
			prefix = "/issues"
		}
		listed := make([]*displaymodel.IssueSummary, len(issues))
		for index := range issues {
			listed[index] = &issues[index]
		}
		if err := s.issueSummariesAtTheCut(r.Context(), listed, asof.ElementsOf(prefix)); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	} else if issueSummariesNeedRoster(issues) {
		if roster == nil {
			current := s.RouteRosterOrUnknown(r.Context(), routesAndClaimsOf(issues)...)
			roster = &current
		}
		now := s.Clock().Now()
		for index := range issues {
			roster.Judge(&issues[index], now)
		}
	}
	projectIssueSummaries(r.Context(), issues)
	return true
}

func (s *Server) ShapeComponentsReasons(r *http.Request, rows []displaymodel.IssueSummary) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		ComponentsReasonOf(reader, &rows[index])
	}
	reader.Resolve()
}

func routesAndClaimsOf(issues []displaymodel.IssueSummary) []core.RouteAndClaim {
	shown := make([]core.RouteAndClaim, len(issues))
	for index := range issues {
		shown[index] = core.RouteAndClaimOf(&issues[index])
	}
	return shown
}

func issueSummariesNeedRoster(issues []displaymodel.IssueSummary) bool {
	for index := range issues {
		if issues[index].Route != nil || issues[index].Claim != nil && issues[index].Claim.Actor.Kind == "session" {
			return true
		}
	}
	return false
}

const (
	maxRepoLabel16      = len(issuekit.RepoLabelPrefix) + 39 + 1 + 100
	unsetPriorityFilter = "none"
)

func ParseStatusFilter(values []string) []string {
	return core.ParseRepeatedIssueFilter(values)
}

func ParsePriorityFilter(values []string) (priorities []int16, unset bool, err error) {
	priorities = []int16{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == unsetPriorityFilter {
			unset = true
			continue
		}
		switch value {
		case "0", "1", "2", "3":
			priorities = append(priorities, int16(value[0]-'0'))
		default:
			return nil, false, core.Errorf(apicode.InvalidPriority, "priority filter values must be 0 to 3 or %s, got %q", unsetPriorityFilter, raw)
		}
	}
	return priorities, unset, nil
}

func namesEveryPriorityLevel(priorities []int16) bool {
	for level := int16(0); level <= 3; level++ {
		if !slices.Contains(priorities, level) {
			return false
		}
	}
	return true
}

func ParseAdvancesFilter(values []string) (ids []string, none, some bool, err error) {
	ids = []string{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		switch value {
		case apiissues.NoAdvancesFilter:
			none = true
		case apiissues.AnyAdvancesFilter:
			some = true
		case "":
			return nil, false, false, core.Errorf(apicode.InvalidAdvances,
				"advances filter values must be a priority id, %s or %s, got %q", apiissues.NoAdvancesFilter, apiissues.AnyAdvancesFilter, raw)
		default:
			ids = append(ids, value)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), none, some, nil
}

// AdvancesFilterWithoutPriorities are the ids that an advances filter asks for, with neither NoAdvancesFilter nor
// AnyAdvancesFilter, for a reader to whom no issue names a priority: a filter for issues without a priority lets every issue
// through, and any other matches none. ParseAdvancesFilter refuses a blank value, so the blank id stands for no priority.
func AdvancesFilterWithoutPriorities(ids []string, none, some, own bool) []string {
	if len(ids) == 0 && !none && !some || none && !own {
		return []string{}
	}
	return []string{""}
}

func LabelFoldMap(labels []string) (from, to string) {
	var fromRunes, toRunes strings.Builder
	seen := make(map[rune]struct{})
	for _, label := range labels {
		for _, r := range label {
			if _, added := seen[r]; added {
				continue
			}
			least := issuekit.LeastFold(r)
			f := r
			for {
				seen[f] = struct{}{}
				fromRunes.WriteRune(f)
				toRunes.WriteRune(least)
				if f = unicode.SimpleFold(f); f == r {
					break
				}
			}
		}
	}
	return fromRunes.String(), toRunes.String()
}

func LabelFilterLimit(key string) (int, bool) {
	if strings.HasPrefix(key, issuekit.RepoLabelPrefix) {
		return maxRepoLabel16, true
	}
	return contracts.IssueLabelMax, true
}
