package api

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
)

// evals_layout.go serves GET /api/v1/projects/{key}/evals-layout, served at the same path under
// /api/v2 too as a row of the INFRA-979 tree (OfINFRA979), and the body of the `evals-layout` live
// view kind (live_frames.go's evalsLayoutView): the small part of one project's evals list that
// the Evals tab's boxes are sized from (dispatch://INFRA-2918), so the large `evals` frames can be
// applied after the first screen has painted without a box changing size. It is the list read of
// the same query (readProjectEvalList), cut down by one function, evalLayoutOf, which the route,
// the live view that follows the evals view and the live view that reads alone all call, so each
// answers one body for one query. The path is no `/evals/layout`, which the route of an eval whose
// slug is `layout` would shadow.

const (
	// evalLayoutCardMax is the most evals a query's `card` names, and evalLayoutCardBytes the most
	// bytes one of them holds, the bound of a slug (evalRepoBytes' reason): so a page that names the
	// two Legion cards, or a few more, is answered, and one that names the whole project is refused.
	evalLayoutCardMax   = 10
	evalLayoutCardBytes = 512

	// evalLayoutCardKey is the key whose values name the evals whose primary series the answer
	// carries whole.
	evalLayoutCardKey = "card"
)

// evalLayoutQueryKeys is the query keys the layout read takes (evalFacetQueryKeysOf: the list
// read's, which takes `session` as a facet and so reads it any number of times; the layout takes
// none, parseEvalLayoutQuery).
var evalLayoutQueryKeys = evalFacetQueryKeysOf(evalLayoutQuery{})

// evalLayoutResponse is GET /api/v1/projects/{key}/evals-layout and GET
// /api/v2/projects/{key}/evals-layout, one row served in both versions (OfINFRA979), and the
// `evals-layout` live view's body: the evals list's page of the same query, each eval cut down to
// what a box is sized from (evalLayoutItem), with the list's window and compare range and page.
// It carries no freshness, since no box reads it. Mirrors packages/contracts/src/dispatch-api.ts's
// EvalLayoutResponse exactly.
type evalLayoutResponse struct {
	Items   []evalLayoutItem `json:"items"`
	Total   int              `json:"total"`
	Limit   int              `json:"limit"`
	Offset  int              `json:"offset"`
	Window  evalRange        `json:"window"`
	Compare *evalRange       `json:"compare"`
}

// evalLayoutItem is one eval of the layout: its id as the list states it (`<project>/<slug>`, what
// the live view tells the evals apart by), the five fields of its definition a box reads, its
// verdict, each listed series cut down to what a box reads (evalLayoutSeries), and, for an eval
// the query names in `card`, Card: its primary series exactly as the list answers it (the same
// value, never one built again), which a target card draws whole, and null for every other eval.
type evalLayoutItem struct {
	ID         string               `json:"id"`
	Definition evalLayoutDefinition `json:"definition"`
	Verdict    *evals.Verdict       `json:"verdict"`
	Series     []evalLayoutSeries   `json:"series"`
	Card       *evals.SeriesValues  `json:"card"`
}

// evalLayoutDefinition is the fields of an eval's definition a box reads: its slug and name, its
// unit, its kind and its source.
type evalLayoutDefinition struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Unit   string `json:"unit"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

// evalLayoutSeries is one listed series of an eval as the layout states it: the list's own
// statistics over the window, over the compare range and the change between them, its data_since,
// via_repository and narrowed, each as the list states them, and the two facts a box reads of its
// per-day arrays, which the layout does not carry: day_statistics, the sorted ids of the statistics
// any day of the window states (a null value among them), and compare_stated, null where the list's
// compare_days is, and else the sorted ids of the statistics some day of the compare range, as a
// chart lays it against the window's, holds a value of (compareStatedOf).
type evalLayoutSeries struct {
	Series        string           `json:"series"`
	Unit          string           `json:"unit"`
	Agg           string           `json:"agg"`
	Listed        bool             `json:"listed"`
	DataSince     *string          `json:"data_since"`
	ViaRepository int              `json:"via_repository"`
	Window        evals.Statistics `json:"window"`
	Compare       evals.Statistics `json:"compare"`
	Change        evals.Statistics `json:"change"`
	Narrowed      []string         `json:"narrowed"`
	DayStatistics []string         `json:"day_statistics"`
	CompareStated []string         `json:"compare_stated"`
}

// evalLayoutOf is the layout of answer, a list read's body, for cards, the slugs whose primary
// series it carries whole: the one function that builds it, so the route's body, the live view that
// follows the evals view of the same query and the one that reads alone are each other's byte for
// byte. Everything it states is read from answer: the figures are the list's own values, shared
// and never computed again, and a card is the very series the list's item holds.
func evalLayoutOf(answer evalListResponse, cards []string) evalLayoutResponse {
	items := make([]evalLayoutItem, len(answer.Items))
	for index := range answer.Items {
		item := &answer.Items[index]
		layout := evalLayoutItem{
			ID: item.ID,
			Definition: evalLayoutDefinition{
				Slug: item.Definition.Slug, Name: item.Definition.Name, Unit: item.Definition.Unit,
				Kind: item.Definition.Kind, Source: item.Definition.Source,
			},
			Verdict: item.Verdict,
			Series:  make([]evalLayoutSeries, len(item.Series)),
		}
		for at := range item.Series {
			layout.Series[at] = evalLayoutSeriesOf(item.Series[at], answer.Window, answer.Compare)
		}
		if slices.Contains(cards, item.Definition.Slug) {
			layout.Card = primarySeriesOf(item.Series)
		}
		items[index] = layout
	}
	return evalLayoutResponse{
		Items: items, Total: answer.Total, Limit: answer.Limit, Offset: answer.Offset,
		Window: answer.Window, Compare: answer.Compare,
	}
}

// primarySeriesOf is the series of an eval a card draws: the first one marked primary, else the
// first, the rule the page's primarySeries reads, nil for an eval that lists none. It answers the
// list's own element, not a copy.
func primarySeriesOf(series []evals.SeriesValues) *evals.SeriesValues {
	if at := slices.IndexFunc(series, func(values evals.SeriesValues) bool { return values.IsPrimary }); at >= 0 {
		return &series[at]
	}
	if len(series) > 0 {
		return &series[0]
	}
	return nil
}

// evalLayoutSeriesOf is one series of the list as the layout states it, over the window and the
// compare range the list answered (null for none).
func evalLayoutSeriesOf(values evals.SeriesValues, window evalRange, compare *evalRange) evalLayoutSeries {
	return evalLayoutSeries{
		Series: values.Series.Series, Unit: values.Unit, Agg: values.Agg, Listed: values.Listed,
		DataSince: values.DataSince, ViaRepository: values.ViaRepository,
		Window: values.Window, Compare: values.Compare, Change: values.Change, Narrowed: values.Narrowed,
		DayStatistics: dayStatisticsOf(values.Days),
		CompareStated: compareStatedOf(values.CompareDays, window, compare),
	}
}

// dayStatisticsOf is the sorted ids of the statistics any of days holds, a key whose value is null
// among them: what a chart of the series offers a person to pick from, which it reads of the
// window's per-day array (everySeriesSpec). It is `[]` for none.
func dayStatisticsOf(days []evals.DayPoint) []string {
	ids := map[string]struct{}{}
	for _, day := range days {
		for id := range day.Statistics {
			ids[id] = struct{}{}
		}
	}
	return sortedIDs(ids)
}

// compareStatedOf is whether, and where, a compare range states a value, as a chart lays it
// against the window (compareEmptyOf, chart-model.ts): null where days, the list's compare_days, is
// null (no compare range); else the sorted ids of the statistics that some day of the compare range
// holds a value of, among the days at an offset from its first of at least 0 and under the shorter
// of the two ranges' lengths, a day with two points holding the last. A chart's legend says the
// compare range holds nothing where this is empty for every series it draws.
func compareStatedOf(days []evals.DayPoint, window evalRange, compare *evalRange) []string {
	if days == nil {
		return nil
	}
	stated := map[string]struct{}{}
	if compare != nil {
		last := make(map[string]evals.Statistics, len(days))
		for _, point := range days {
			last[point.Day] = point.Statistics
		}
		first := measures.Midnight(compare.From)
		span := min(window.Days, compare.Days)
		for day, statistics := range last {
			moment, err := time.Parse(time.DateOnly, day)
			if err != nil {
				continue
			}
			elapsed := moment.Sub(first)
			at := int(elapsed / (24 * time.Hour))
			if elapsed%(24*time.Hour) != 0 || at < 0 || at >= span {
				continue
			}
			for id, value := range statistics {
				if value != nil {
					stated[id] = struct{}{}
				}
			}
		}
	}
	return sortedIDs(stated)
}

// sortedIDs is the members of ids in order, `[]` for none, as a JSON list that is never null.
func sortedIDs(ids map[string]struct{}) []string {
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	slices.Sort(sorted)
	return sorted
}

// parseEvalLayoutQuery reads the layout route's query: the evals named in `card`, each once or
// repeated as sent, and the query the list read answers, which is the layout's own but for `card`.
// A key the route does not take is refused (undeclaredQueryKey), the search and the facets among
// them, as is `session`, which the list read takes as a facet and the layout, which is never
// narrowed, takes none of, and a key named more than once that the route takes one value of
// (repeatedQueryKey). A `card` that is empty, longer than evalLayoutCardBytes bytes, or more than
// evalLayoutCardMax of them, is 400 INVALID_QUERY. A slug no eval of the page holds is no refusal:
// the answer carries no card for it.
func parseEvalLayoutQuery(query url.Values) (cards []string, list url.Values, err error) {
	if err := undeclaredQueryKey(query, evalLayoutQueryKeys.declared); err != nil {
		return nil, nil, err
	}
	if err := repeatedQueryKey(query, evalLayoutQueryKeys.oneValue); err != nil {
		return nil, nil, err
	}
	if query.Has("session") {
		return nil, nil, errorf(apicode.InvalidQuery, "%s is a facet of the evals list, and the layout is never narrowed, so this route takes none", evalSessionQueryKey)
	}
	cards = query["card"]
	if slices.Contains(cards, "") {
		return nil, nil, errorf(apicode.InvalidQuery, "%s names an eval by its slug, and an empty card names none", evalLayoutCardKey)
	}
	if at := slices.IndexFunc(cards, func(card string) bool { return len(card) > evalLayoutCardBytes }); at >= 0 {
		return nil, nil, errorf(apicode.InvalidQuery, "%s %q holds %d bytes, and a slug holds at most %d",
			evalLayoutCardKey, evals.BoundedField(cards[at]), len(cards[at]), evalLayoutCardBytes)
	}
	if len(cards) > evalLayoutCardMax {
		return nil, nil, errorf(apicode.InvalidQuery, "%s names %d evals, and the layout carries at most %d", evalLayoutCardKey, len(cards), evalLayoutCardMax)
	}
	list = maps.Clone(query)
	delete(list, evalLayoutCardKey)
	return cards, list, nil
}

// listProjectEvalLayout answers GET /api/v1/projects/{key}/evals-layout and its /api/v2 twin: the
// list read of the project's evals for the query but its `card` (readProjectEvalList), as the
// layout states it (evalLayoutOf).
func (s *server) listProjectEvalLayout(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	cards, list, err := parseEvalLayoutQuery(r.URL.Query())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, _, err := s.readProjectEvalList(r.Context(), list, r.PathValue("key"), time.Now().UTC(), nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, evalLayoutOf(answer, cards))
}
